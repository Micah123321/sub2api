package repository

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpenAIDotFallbackRateLimitPredicate(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 123456000, time.UTC)
	for _, alias := range []string{"accounts", "candidate"} {
		t.Run(alias, func(t *testing.T) {
			builder := entsql.Dialect(dialect.Postgres)
			table := builder.Table("accounts")
			if alias != "accounts" {
				table.As(alias)
			}
			selector := builder.Select(table.C("id")).From(table)
			dotFallbackRateLimitPredicate(now)(selector)
			query, args := selector.Query()
			query = strings.ReplaceAll(normalizeSQLWhitespace(query), `"`, "")
			_, where, found := strings.Cut(query, " WHERE ")
			require.True(t, found, query)
			require.Equal(t, []any{now}, args, "the ordinary cooldown cutoff must remain a bound parameter")
			for _, fragment := range []string{
				alias + ".rate_limit_reset_at IS NULL",
				alias + ".rate_limit_reset_at <= $1",
				alias + ".platform = 'openai'",
				alias + ".type = 'oauth'",
				alias + ".parent_account_id IS NULL",
				alias + ".extra->'openai_dot_fallback_active' = 'true'::jsonb",
				alias + ".extra->>'openai_dot_fallback_normal_reset_at' = (extract(epoch FROM " + alias + ".rate_limit_reset_at) * 1000000)::bigint::text",
			} {
				require.Contains(t, where, fragment)
			}
			require.Equal(t, 3, strings.Count(where, " OR "), "manual or automatic Dot still requires the exact captured ordinary deadline")
			require.Equal(t, 4, strings.Count(where, " AND "), "all automatic fallback guards must be required together")
			require.Contains(t, where, "openai_dot_enabled", "manual Dot uses the same captured cooldown isolation")
		})
	}
}

func TestOpenAIDotFallbackCapacityQueryArgumentsAndManualState(t *testing.T) {
	var capturedSQL string
	var capturedArgs []any
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(captureEntQueryMatcher{actual: &capturedSQL}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	repo := newAccountRepositoryWithSQL(nil, captureQuerySQL{db: db, args: &capturedArgs}, nil)

	mock.ExpectQuery("schedulable capacity").
		WithArgs("{17,29}", service.StatusActive, sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{
			"group_id", "account_id", "concurrency", "extra", "session_window_start", "session_window_end", "session_window_status",
		}).AddRow(int64(17), int64(11), 3, `{"openai_dot_enabled":true,"openai_dot_fallback_active":false}`, nil, nil, ""))

	before := time.Now()
	rows, err := repo.ListSchedulableCapacityByGroupIDs(context.Background(), []int64{17, 29})
	after := time.Now()
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet(), "a scheduling read must not issue account or manual-flag writes")
	require.Len(t, rows, 1)
	require.Equal(t, int64(17), rows[0].GroupID)
	require.Equal(t, int64(11), rows[0].AccountID)
	require.Equal(t, map[string]any{"openai_dot_enabled": true, service.OpenAIDotFallbackActiveKey: false}, rows[0].Extra)
	require.Len(t, capturedArgs, 3)
	cutoff, ok := capturedArgs[2].(time.Time)
	require.True(t, ok)
	require.False(t, cutoff.Before(before))
	require.False(t, cutoff.After(after))

	query := normalizeSQLWhitespace(capturedSQL)
	for _, fragment := range []string{
		"ag.group_id = ANY($1)",
		"a.status = $2",
		"a.schedulable = TRUE",
		"a.temp_unschedulable_until <= $3",
		"a.expires_at > $3",
		"a.overload_until <= $3",
		"a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at <= $3 OR (",
		"a.platform = 'openai' AND a.type = 'oauth' AND a.parent_account_id IS NULL",
		"(a.extra->'openai_dot_fallback_active' = 'true'::jsonb OR a.extra->'openai_dot_enabled' = 'true'::jsonb) AND a.extra->>'openai_dot_fallback_normal_reset_at' = (extract(epoch FROM a.rate_limit_reset_at) * 1000000)::bigint::text",
	} {
		require.Contains(t, query, fragment)
	}
	require.Contains(t, query, "openai_dot_enabled")
}

func TestOpenAIDotFallbackMetadataPreservesIndependentCooldowns(t *testing.T) {
	normalReset := time.Now().UTC().Truncate(time.Microsecond).Add(24 * time.Hour)
	captured := strconv.FormatInt(normalReset.UnixMicro(), 10)
	for _, tc := range []struct {
		name        string
		active      any
		manual      bool
		captured    string
		delta       time.Duration
		wantLimited bool
		wantDot     bool
	}{
		{"captured ordinary cooldown", true, false, captured, 0, false, true},
		{"Dot deadline one microsecond later", true, false, captured, time.Microsecond, true, true},
		{"Dot deadline one microsecond earlier", true, false, captured, -time.Microsecond, true, true},
		{"missing captured deadline", true, false, "", 0, true, true},
		{"milliseconds do not match microseconds", true, false, strconv.FormatInt(normalReset.UnixMilli(), 10), 0, true, true},
		{"string active is not automatic fallback", "true", false, captured, 0, true, false},
		{"manual Dot isolates captured ordinary cooldown", false, true, captured, 0, false, true},
		{"manual Dot keeps uncaptured cooldown", false, true, "", 0, true, true},
		{"manual Dot keeps changed deadline", false, true, captured, time.Microsecond, true, true},
		{"disabled fallback retains ordinary cooldown", false, false, captured, 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetAt := normalReset.Add(tc.delta)
			account := service.Account{
				ID: 11, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, RateLimitResetAt: &resetAt,
				Credentials: map[string]any{"plan_type": "plus", "access_token": "fixture-secret"},
				Extra: map[string]any{
					"openai_dot_enabled":               tc.manual,
					service.OpenAIDotFallbackActiveKey: tc.active,
					service.OpenAIDotFallbackReasonKey: "7d_exhausted",
				},
			}
			if tc.captured != "" {
				account.Extra[service.OpenAIDotFallbackNormalResetKey] = tc.captured
			}
			original, err := json.Marshal(account)
			require.NoError(t, err)
			fullPayload, metadataPayload, err := marshalSchedulerCacheAccount(account)
			require.NoError(t, err)
			require.NotContains(t, string(metadataPayload), "fixture-secret")
			for name, payload := range map[string][]byte{"full": fullPayload, "metadata": metadataPayload} {
				t.Run(name, func(t *testing.T) {
					var restored service.Account
					require.NoError(t, json.Unmarshal(payload, &restored))
					require.NotNil(t, restored.RateLimitResetAt)
					require.True(t, resetAt.Equal(*restored.RateLimitResetAt))
					require.Equal(t, account.Extra, restored.Extra)
					require.Equal(t, tc.wantDot, restored.IsOpenAIDotEnabled())
					require.Equal(t, tc.wantLimited, restored.IsRateLimited())
					require.Equal(t, !tc.wantLimited, restored.IsSchedulable())
				})
			}
			after, err := json.Marshal(account)
			require.NoError(t, err)
			require.JSONEq(t, string(original), string(after), "cache projection must not rewrite source cooldowns or manual Dot state")
		})
	}
}
