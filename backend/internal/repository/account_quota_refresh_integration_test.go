//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Uses only the synthetic Docker database created by integration_harness_test.go.
func TestAccountQuotaRefreshAtomicCAS(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	cache := &schedulerCacheRecorder{}
	repo := newAccountRepositoryWithSQL(tx.Client(), tx, cache)
	account := mustCreateAccount(t, tx.Client(), &service.Account{Name: "quota-refresh-cas", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Extra: map[string]any{"codex_7d_used_percent": 100.0, "model_rate_limits": map[string]any{"fixture": "keep"}}})
	until := time.Now().Add(time.Hour)
	_, err := tx.ExecContext(ctx, "UPDATE accounts SET rate_limited_at = $1, rate_limit_reset_at = $2, overload_until = $2, temp_unschedulable_until = $2, status = $3, schedulable = false WHERE id = $4", time.Now().Add(-time.Minute), until, service.StatusDisabled, account.ID)
	require.NoError(t, err)
	observed, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	updates := map[string]any{"codex_5h_used_percent": 0.0, "codex_7d_used_percent": 0.0, "codex_usage_updated_at": time.Now().UTC().Format(time.RFC3339)}
	applied, err := repo.PersistOpenAIQuotaRefreshIfUnchanged(ctx, observed, updates, true)
	require.NoError(t, err)
	require.True(t, applied)
	after, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Nil(t, after.RateLimitedAt)
	require.Nil(t, after.RateLimitResetAt)
	require.Equal(t, 0.0, after.Extra["codex_7d_used_percent"])
	require.NotEqual(t, observed.UpdatedAt, after.UpdatedAt)
	require.Equal(t, service.StatusDisabled, after.Status)
	require.False(t, after.Schedulable)
	require.NotNil(t, after.OverloadUntil)
	require.NotNil(t, after.TempUnschedulableUntil)
	require.Equal(t, observed.Extra["model_rate_limits"], after.Extra["model_rate_limits"])
	require.NotEmpty(t, cache.setAccounts)
	require.Nil(t, cache.setAccounts[len(cache.setAccounts)-1].RateLimitResetAt)
	rows, err := tx.QueryContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1 AND event_type = $2", account.ID, service.SchedulerOutboxEventAccountChanged)
	require.NoError(t, err)
	var count int
	require.True(t, rows.Next())
	require.NoError(t, rows.Scan(&count))
	require.NoError(t, rows.Close())
	require.Positive(t, count)

	// Same observed generation must be invalidated by the refresh itself, even
	// inside a transaction where NOW() would otherwise retain the old timestamp.
	applied, err = repo.PersistOpenAIQuotaRefreshIfUnchanged(ctx, observed, updates, false)
	require.NoError(t, err)
	require.False(t, applied)

	// A newly persisted 429 keeps both its cooldown and new usage observation.
	newLimited, newReset := time.Now(), time.Now().Add(2*time.Hour)
	_, err = tx.ExecContext(ctx, `UPDATE accounts SET rate_limited_at=$1, rate_limit_reset_at=$2, extra=extra || '{"codex_7d_used_percent":99}'::jsonb, updated_at=clock_timestamp() WHERE id=$3`, newLimited, newReset, account.ID)
	require.NoError(t, err)
	applied, err = repo.PersistOpenAIQuotaRefreshIfUnchanged(ctx, after, updates, false)
	require.NoError(t, err)
	require.False(t, applied)
	current, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, 99.0, current.Extra["codex_7d_used_percent"])
	require.NotNil(t, current.RateLimitResetAt)
	require.WithinDuration(t, newReset, *current.RateLimitResetAt, time.Microsecond)
	// Isolate timestamp generation checks from UpdatedAt.
	staleGeneration := *current
	staleGeneration.RateLimitedAt = observed.RateLimitedAt
	staleGeneration.RateLimitResetAt = observed.RateLimitResetAt
	applied, err = repo.PersistOpenAIQuotaRefreshIfUnchanged(ctx, &staleGeneration, updates, true)
	require.NoError(t, err)
	require.False(t, applied)

	// A newer usage-only write also invalidates an earlier query.
	_, err = tx.ExecContext(ctx, `UPDATE accounts SET extra=extra || '{"codex_7d_used_percent":88}'::jsonb, updated_at=clock_timestamp() WHERE id=$1`, account.ID)
	require.NoError(t, err)
	applied, err = repo.PersistOpenAIQuotaRefreshIfUnchanged(ctx, current, updates, true)
	require.NoError(t, err)
	require.False(t, applied)
	current, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, 88.0, current.Extra["codex_7d_used_percent"])
}

func TestAccountQuotaRefreshOutboxFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	repo := newAccountRepositoryWithSQL(tx.Client(), tx, nil)
	account := mustCreateAccount(t, tx.Client(), &service.Account{Name: "quota-refresh-rollback", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Extra: map[string]any{"codex_7d_used_percent": 100.0}})
	require.NoError(t, repo.SetRateLimited(ctx, account.ID, time.Now().Add(time.Hour)))
	observed, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "SAVEPOINT quota_refresh_failure")
	require.NoError(t, err)
	failing := newAccountRepositoryWithSQL(tx.Client(), &failAtomicSchedulerOutboxSQLExecutor{sqlExecutor: tx}, nil)
	applied, err := failing.PersistOpenAIQuotaRefreshIfUnchanged(ctx, observed, map[string]any{"codex_7d_used_percent": 0.0}, true)
	require.Error(t, err)
	require.False(t, applied)
	_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT quota_refresh_failure")
	require.NoError(t, err)
	after, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, observed.UpdatedAt, after.UpdatedAt)
	require.Equal(t, observed.RateLimitedAt, after.RateLimitedAt)
	require.Equal(t, observed.RateLimitResetAt, after.RateLimitResetAt)
	require.Equal(t, 100.0, after.Extra["codex_7d_used_percent"])
}
