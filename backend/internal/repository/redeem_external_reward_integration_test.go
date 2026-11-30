//go:build integration

package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestExternalRewardPermanentConcurrentBinding(t *testing.T) {
	ctx := context.Background()
	ref := fmt.Sprintf("integration:%d", time.Now().UnixNano())
	var before int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM redeem_codes").Scan(&before))
	// Separate repository/client instances, without shared application locking or caches.
	makeRepo := func() *redeemCodeRepository {
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, integrationDB)))
		return NewRedeemCodeRepository(client).(*redeemCodeRepository)
	}
	const workers = 16
	out := make([]*service.ExternalReward, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(i int) { defer wg.Done(); out[i], errs[i] = makeRepo().IssueExternalReward(ctx, ref, 1234) }(i)
	}
	wg.Wait()
	for i := range workers {
		require.NoError(t, errs[i])
		require.Equal(t, out[0].ID, out[i].ID)
		require.Equal(t, out[0].Code, out[i].Code)
	}
	var after, bindings int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM redeem_codes").Scan(&after))
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM redeem_external_rewards WHERE external_ref=$1", ref).Scan(&bindings))
	require.Equal(t, before+1, after)
	require.Equal(t, 1, bindings)
	// Discard the issuance response and reconstruct the repository as after a restart.
	replay, err := makeRepo().IssueExternalReward(ctx, ref, 1234)
	require.NoError(t, err)
	require.Equal(t, out[0].ID, replay.ID)
	require.Equal(t, out[0].Code, replay.Code)
	_, err = makeRepo().IssueExternalReward(ctx, ref, 1235)
	require.ErrorIs(t, err, service.ErrExternalRewardConflict)
	_, err = integrationDB.ExecContext(ctx, "DELETE FROM redeem_codes WHERE id=$1", replay.ID)
	require.Error(t, err)
	_, err = integrationDB.ExecContext(ctx, "DELETE FROM redeem_external_rewards WHERE external_ref=$1", ref)
	require.Error(t, err)
	_, err = integrationDB.ExecContext(ctx, "UPDATE redeem_external_rewards SET amount_cents=1 WHERE external_ref=$1", ref)
	require.Error(t, err)
	_, err = integrationDB.ExecContext(ctx, "UPDATE redeem_codes SET value=99 WHERE id=$1", replay.ID)
	require.Error(t, err)
	_, err = integrationDB.ExecContext(ctx, "UPDATE redeem_codes SET code='CHANGED' WHERE id=$1", replay.ID)
	require.Error(t, err)
	_, err = integrationDB.ExecContext(ctx, "UPDATE redeem_codes SET type='concurrency' WHERE id=$1", replay.ID)
	require.Error(t, err)
	// Time-derived expiry and actual redemption updates remain observable through the ledger.
	_, err = integrationDB.ExecContext(ctx, "UPDATE redeem_codes SET expires_at=NOW()-INTERVAL '1 day' WHERE id=$1", replay.ID)
	require.NoError(t, err)
	expired, err := makeRepo().GetExternalReward(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, "expired", expired.Status)
	require.NotNil(t, expired.ExpiresAt)
	_, err = integrationDB.ExecContext(ctx, "UPDATE redeem_codes SET status='used',used_at=NOW() WHERE id=$1", replay.ID)
	require.NoError(t, err)
	used, err := makeRepo().IssueExternalReward(ctx, ref, 1234)
	require.NoError(t, err)
	require.Equal(t, "used", used.Status)
	require.NotNil(t, used.UsedAt)
	require.Equal(t, replay.Code, used.Code)
	_, err = makeRepo().GetExternalReward(ctx, ref+":missing")
	require.ErrorIs(t, err, service.ErrRedeemCodeNotFound)
}

func TestExternalRewardExpirationSerializesWithRedemption(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo := NewRedeemCodeRepository(integrationEntClient).(*redeemCodeRepository)
	for _, commit := range []bool{true, false} {
		t.Run(map[bool]string{true: "redemption-commits", false: "redemption-rolls-back"}[commit], func(t *testing.T) {
			ref := fmt.Sprintf("expire-race:%d", time.Now().UnixNano())
			reward, err := repo.IssueExternalReward(ctx, ref, 123)
			require.NoError(t, err)
			user, err := integrationEntClient.User.Create().SetEmail(ref + "@test.invalid").SetPasswordHash("test-hash").Save(ctx)
			require.NoError(t, err)
			tx, err := integrationEntClient.Tx(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			txCtx := dbent.NewTxContext(ctx, tx)
			require.NoError(t, repo.Use(txCtx, reward.ID, user.ID))
			_, err = tx.Client().ExecContext(ctx, "UPDATE users SET balance=balance+$1 WHERE id=$2", reward.Value, user.ID)
			require.NoError(t, err)
			type result struct {
				reward *service.ExternalReward
				err    error
			}
			done := make(chan result, 1)
			go func() { out, err := repo.ExpireExternalReward(ctx, ref); done <- result{out, err} }()
			// The expiration must not pass the uncommitted redemption's row lock.
			select {
			case out := <-done:
				t.Fatalf("expiration completed before redemption transaction: %+v", out)
			case <-time.After(100 * time.Millisecond):
			}
			if commit {
				require.NoError(t, tx.Commit())
			} else {
				require.NoError(t, tx.Rollback())
			}
			var out result
			select {
			case out = <-done:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			stored, err := repo.GetExternalReward(ctx, ref)
			require.NoError(t, err)
			var balance float64
			require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT balance FROM users WHERE id=$1", user.ID).Scan(&balance))
			if commit {
				require.ErrorIs(t, out.err, service.ErrRedeemCodeUsed)
				require.Nil(t, out.reward)
				require.Equal(t, "used", stored.Status)
				require.NotNil(t, stored.UsedAt)
				require.InDelta(t, 1.23, balance, 0.000001)
			} else {
				require.NoError(t, out.err)
				require.Equal(t, "expired", stored.Status)
				require.Nil(t, stored.UsedAt)
				require.Zero(t, balance)
				replay, err := repo.ExpireExternalReward(ctx, ref)
				require.NoError(t, err)
				require.Equal(t, out.reward, replay)
			}
			require.Equal(t, reward.Code, stored.Code)
			require.Equal(t, reward.Value, stored.Value)
			require.Equal(t, reward.Type, stored.Type)
			replay, err := repo.IssueExternalReward(ctx, ref, 123)
			require.NoError(t, err)
			require.Equal(t, stored, replay)
		})
	}
}
func TestExternalRewardExpirationPreventsStaleRedemption(t *testing.T) {
	ctx := context.Background()
	repo := NewRedeemCodeRepository(integrationEntClient).(*redeemCodeRepository)
	ref := fmt.Sprintf("expire-first:%d", time.Now().UnixNano())
	reward, err := repo.IssueExternalReward(ctx, ref, 123)
	require.NoError(t, err)
	user, err := integrationEntClient.User.Create().SetEmail(ref + "@test.invalid").SetPasswordHash("test-hash").Save(ctx)
	require.NoError(t, err)
	// A time-derived expiry must also persist expired status, guarding a stale pre-expiry read.
	_, err = integrationDB.ExecContext(ctx, "UPDATE redeem_codes SET expires_at=NOW()-INTERVAL '1 day' WHERE id=$1", reward.ID)
	require.NoError(t, err)
	expired, err := repo.ExpireExternalReward(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, "expired", expired.Status)
	require.NotNil(t, expired.ExpiresAt)
	tx, err := integrationEntClient.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.ErrorIs(t, repo.Use(dbent.NewTxContext(ctx, tx), reward.ID, user.ID), service.ErrRedeemCodeUsed)
	require.NoError(t, tx.Rollback())
	replay, err := repo.ExpireExternalReward(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, expired, replay)
	var balance float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT balance FROM users WHERE id=$1", user.ID).Scan(&balance))
	require.Zero(t, balance)
	_, err = repo.ExpireExternalReward(ctx, ref+":missing")
	require.ErrorIs(t, err, service.ErrRedeemCodeNotFound)
}
