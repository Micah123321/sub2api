//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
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
		Credentials: map[string]any{"plan_type": "free", "access_token": "fixture-token", "refresh_token": "fixture-refresh", "nested": map[string]any{"fixture": "keep"}},
		Extra:       map[string]any{"codex_5h_used_percent": 100.0, "codex_7d_used_percent": 100.0, "model_rate_limits": map[string]any{"fixture": "keep"}}})
	until := time.Now().Add(time.Hour)
	_, err := tx.ExecContext(ctx, "UPDATE accounts SET rate_limited_at = $1, rate_limit_reset_at = $2, overload_until = $2, temp_unschedulable_until = $2, status = $3, schedulable = false WHERE id = $4", time.Now().Add(-time.Minute), until, service.StatusDisabled, account.ID)
	require.NoError(t, err)
	observed, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	updates := quotaRefreshIntegrationUpdates("plus")
	applied, err := repo.PersistOpenAIQuotaRefreshIfUnchanged(ctx, observed, updates, true)
	require.NoError(t, err)
	require.True(t, applied)
	after, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Nil(t, after.RateLimitedAt)
	require.Nil(t, after.RateLimitResetAt)
	require.Nil(t, after.Extra["codex_5h_used_percent"])
	require.Nil(t, after.Extra["codex_7d_used_percent"])
	require.Contains(t, after.Extra, "codex_5h_used_percent")
	require.Contains(t, after.Extra, "codex_7d_used_percent")
	require.Equal(t, 0.0, after.Extra["codex_30d_used_percent"])
	require.Equal(t, "plus", after.Credentials["plan_type"])
	for _, key := range []string{"access_token", "refresh_token", "nested"} {
		require.Equal(t, observed.Credentials[key], after.Credentials[key])
	}
	expectedSnapshot, err := json.Marshal(updates["codex_quota_usage_snapshot"])
	require.NoError(t, err)
	actualSnapshot, err := json.Marshal(after.Extra["codex_quota_usage_snapshot"])
	require.NoError(t, err)
	require.JSONEq(t, string(expectedSnapshot), string(actualSnapshot))
	require.NotEqual(t, observed.UpdatedAt, after.UpdatedAt)
	require.Equal(t, service.StatusDisabled, after.Status)
	require.False(t, after.Schedulable)
	require.NotNil(t, after.OverloadUntil)
	require.NotNil(t, after.TempUnschedulableUntil)
	require.Equal(t, observed.Extra["model_rate_limits"], after.Extra["model_rate_limits"])
	require.NotEmpty(t, cache.setAccounts)
	require.Nil(t, cache.setAccounts[len(cache.setAccounts)-1].RateLimitResetAt)
	require.Equal(t, "plus", cache.setAccounts[len(cache.setAccounts)-1].Credentials["plan_type"])
	rows, err := tx.QueryContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1 AND event_type = $2", account.ID, service.SchedulerOutboxEventAccountChanged)
	require.NoError(t, err)
	var count int
	require.True(t, rows.Next())
	require.NoError(t, rows.Scan(&count))
	require.NoError(t, rows.Close())
	require.Positive(t, count)

	// Same observed generation must be invalidated by the refresh itself, even
	// inside a transaction where NOW() would otherwise retain the old timestamp.
	updates = quotaRefreshIntegrationUpdates("pro")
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
	require.Equal(t, "plus", current.Credentials["plan_type"])
	require.Equal(t, after.Extra["codex_quota_usage_snapshot"], current.Extra["codex_quota_usage_snapshot"])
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
	require.Equal(t, "plus", current.Credentials["plan_type"])
	require.Equal(t, after.Extra["codex_quota_usage_snapshot"], current.Extra["codex_quota_usage_snapshot"])
}

func TestAccountQuotaRefreshOutboxFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	repo := newAccountRepositoryWithSQL(tx.Client(), tx, nil)
	account := mustCreateAccount(t, tx.Client(), &service.Account{Name: "quota-refresh-rollback", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Credentials: map[string]any{"plan_type": "free", "access_token": "fixture-token"}, Extra: map[string]any{"codex_7d_used_percent": 100.0}})
	require.NoError(t, repo.SetRateLimited(ctx, account.ID, time.Now().Add(time.Hour)))
	observed, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "SAVEPOINT quota_refresh_failure")
	require.NoError(t, err)
	failing := newAccountRepositoryWithSQL(tx.Client(), &failAtomicSchedulerOutboxSQLExecutor{sqlExecutor: tx}, nil)
	applied, err := failing.PersistOpenAIQuotaRefreshIfUnchanged(ctx, observed, quotaRefreshIntegrationUpdates("plus"), true)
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
	require.Equal(t, observed.Credentials, after.Credentials)
	require.NotContains(t, after.Extra, "codex_quota_usage_snapshot")
}

func quotaRefreshIntegrationUpdates(plan string) map[string]any {
	fetchedAt := time.Now().UTC().Truncate(time.Second)
	updates := map[string]any{
		"codex_usage_updated_at":        fetchedAt.Format(time.RFC3339),
		"codex_30d_used_percent":        0.0,
		"codex_30d_window_minutes":      43200,
		"codex_30d_reset_after_seconds": 2592000,
		"codex_30d_reset_at":            fetchedAt.Add(30 * 24 * time.Hour).Format(time.RFC3339),
		"codex_quota_usage_snapshot": map[string]any{
			"plan_type":  plan,
			"fetched_at": fetchedAt.Unix(),
			"rate_limit": map[string]any{
				"allowed":       true,
				"limit_reached": false,
				"primary_window": map[string]any{
					"used_percent":         0,
					"limit_window_seconds": 2592000,
					"reset_after_seconds":  2592000,
					"reset_at":             fetchedAt.Unix() + 2592000,
				},
				"secondary_window": nil,
			},
		},
	}
	for _, prefix := range []string{"codex_5h_", "codex_7d_"} {
		for _, suffix := range []string{"used_percent", "window_minutes", "reset_at", "reset_after_seconds"} {
			updates[prefix+suffix] = nil
		}
	}
	return updates
}

func TestAccountQuotaRefreshPlanMergeBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, plan, want string
		shadow           bool
		omitSnapshot     bool
		nullSnapshot     bool
	}{
		{name: "free", plan: "free", want: "free"},
		{name: "plus", plan: "plus", want: "plus"},
		{name: "pro", plan: "pro", want: "pro"},
		{name: "team", plan: "team", want: "team"},
		{name: "business", plan: "business", want: "business"},
		{name: "enterprise", plan: "enterprise", want: "enterprise"},
		{name: "edu", plan: "edu", want: "edu"},
		{name: "unknown", plan: "future_plan", want: "existing"},
		{name: "empty", plan: "", want: "existing"},
		{name: "noncanonical", plan: "PLUS", want: "existing"},
		{name: "shadow", plan: "plus", want: "existing", shadow: true},
		{name: "incomplete observation", plan: "plus", want: "existing", omitSnapshot: true},
		{name: "null snapshot", plan: "plus", want: "existing", nullSnapshot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tx := testEntTx(t)
			repo := newAccountRepositoryWithSQL(tx.Client(), tx, nil)
			account := &service.Account{Name: "quota-refresh-plan", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Credentials: map[string]any{"plan_type": "existing", "access_token": "fixture-token", "refresh_token": "fixture-refresh", "nested": map[string]any{"fixture": true}}}
			if tc.shadow {
				parent := mustCreateAccount(t, tx.Client(), &service.Account{Name: "quota-refresh-parent", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth})
				account.ParentAccountID = &parent.ID
				account.QuotaDimension = service.QuotaDimensionSpark
			}
			account = mustCreateAccount(t, tx.Client(), account)
			require.NoError(t, repo.SetRateLimited(ctx, account.ID, time.Now().Add(time.Hour)))
			observed, err := repo.GetByID(ctx, account.ID)
			require.NoError(t, err)
			updates := quotaRefreshIntegrationUpdates(tc.plan)
			if tc.omitSnapshot {
				updates = map[string]any{"codex_credits_snapshot": map[string]any{"fetched_at": time.Now().Unix()}}
			}
			if tc.nullSnapshot {
				updates["codex_quota_usage_snapshot"] = nil
			}
			applied, err := repo.PersistOpenAIQuotaRefreshIfUnchanged(ctx, observed, updates, false)
			require.NoError(t, err)
			require.True(t, applied)
			after, err := repo.GetByID(ctx, account.ID)
			require.NoError(t, err)
			require.Len(t, after.Credentials, len(observed.Credentials))
			require.Equal(t, tc.want, after.Credentials["plan_type"])
			for _, key := range []string{"access_token", "refresh_token", "nested"} {
				require.Equal(t, observed.Credentials[key], after.Credentials[key])
			}
			require.Equal(t, observed.RateLimitedAt, after.RateLimitedAt)
			require.Equal(t, observed.RateLimitResetAt, after.RateLimitResetAt)
			if tc.omitSnapshot {
				require.NotContains(t, after.Extra, "codex_quota_usage_snapshot")
			} else if !tc.nullSnapshot {
				snapshot := after.Extra["codex_quota_usage_snapshot"].(map[string]any)
				require.Equal(t, tc.plan, snapshot["plan_type"])
			}
		})
	}
}

func TestAccountQuotaRefreshSQLBindsPlanToCAS(t *testing.T) {
	for _, affected := range []int64{0, 1} {
		t.Run(fmt.Sprintf("affected=%d", affected), func(t *testing.T) {
			var statements []string
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(_, actual string) error {
				statements = append(statements, strings.Join(strings.Fields(actual), " "))
				return nil
			})))
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			repo := newAccountRepositoryWithSQL(nil, db, nil)
			now := time.Now().UTC().Truncate(time.Microsecond)
			limited, reset := now.Add(-time.Minute), now.Add(time.Hour)
			observed := &service.Account{ID: 42, UpdatedAt: now, RateLimitedAt: &limited, RateLimitResetAt: &reset}
			updates := quotaRefreshIntegrationUpdates("plus")
			payload, err := json.Marshal(updates)
			require.NoError(t, err)
			mock.ExpectExec("atomic refresh").WithArgs(string(payload), true, observed.ID, service.PlatformOpenAI, service.AccountTypeOAuth,
				observed.UpdatedAt, observed.RateLimitedAt, observed.RateLimitResetAt, service.SchedulerOutboxEventAccountChanged).
				WillReturnResult(sqlmock.NewResult(0, affected))
			applied, err := repo.PersistOpenAIQuotaRefreshIfUnchanged(context.Background(), observed, updates, true)
			require.NoError(t, err)
			require.Equal(t, affected > 0, applied)
			require.NoError(t, mock.ExpectationsWereMet())
			require.Len(t, statements, 1, "plan merge must share the snapshot/cooldown statement")
			query := statements[0]
			for _, fragment := range []string{
				"WITH updated AS ( UPDATE accounts AS a SET extra =",
				"credentials = CASE WHEN a.parent_account_id IS NULL",
				"$1::jsonb->'codex_quota_usage_snapshot'->>'plan_type'",
				"IN ('free', 'plus', 'pro', 'team', 'business', 'enterprise', 'edu')",
				"THEN COALESCE(a.credentials, '{}'::jsonb) || jsonb_build_object(",
				"ELSE a.credentials END",
				"AND a.updated_at = $6",
				"AND a.rate_limited_at IS NOT DISTINCT FROM $7::timestamptz",
				"AND a.rate_limit_reset_at IS NOT DISTINCT FROM $8::timestamptz",
				"INSERT INTO scheduler_outbox",
				"SELECT $9, updated.id, NULL, NULL FROM updated",
			} {
				require.Contains(t, query, fragment)
			}
			require.Equal(t, 1, strings.Count(query, "UPDATE accounts"))
		})
	}
}
