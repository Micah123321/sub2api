package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type quotaRefreshRepo struct {
	*stubQuotaAccountRepo
	writes      int
	writeErr    error
	beforeWrite func()
}

func (r *quotaRefreshRepo) PersistOpenAIQuotaRefreshIfUnchanged(_ context.Context, observed *Account, updates map[string]any, clear bool) (bool, error) {
	r.writes++
	if r.beforeWrite != nil {
		r.beforeWrite()
	}
	if r.writeErr != nil {
		return false, r.writeErr
	}
	current := r.accounts[observed.ID]
	sameTime := func(a, b *time.Time) bool {
		if a == nil || b == nil {
			return a == nil && b == nil
		}
		return a.Equal(*b)
	}
	if !current.UpdatedAt.Equal(observed.UpdatedAt) || !sameTime(current.RateLimitedAt, observed.RateLimitedAt) || !sameTime(current.RateLimitResetAt, observed.RateLimitResetAt) {
		return false, nil
	}
	for k, v := range updates {
		current.Extra[k] = v
	}
	current.UpdatedAt = time.Now()
	if clear {
		current.RateLimitedAt = nil
		current.RateLimitResetAt = nil
	}
	return true, nil
}

func quotaRefreshPayload(now time.Time) string {
	return fmt.Sprintf(`{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_after_seconds":3600,"reset_at":%d},"secondary_window":{"used_percent":0,"limit_window_seconds":604800,"reset_after_seconds":86400,"reset_at":%d}},"rate_limit_reset_credits":{"available_count":0}}`, now.Add(time.Hour).Unix(), now.Add(24*time.Hour).Unix())
}

func newQuotaRefreshTestService(t *testing.T, payload string, status int) (*OpenAIQuotaService, *quotaRefreshRepo) {
	t.Helper()
	now := time.Now().UTC()
	limited, reset := now.Add(-time.Minute), now.Add(7*24*time.Hour)
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth, UpdatedAt: now,
		Credentials: map[string]any{"chatgpt_account_id": "fixture-account"},
		Extra:       map[string]any{"codex_7d_used_percent": 100.0}, RateLimitedAt: &limited, RateLimitResetAt: &reset}
	repo := &quotaRefreshRepo{stubQuotaAccountRepo: &stubQuotaAccountRepo{accounts: map[int64]*Account{42: account}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every quota request in this workflow is a GET. No credit consumption,
		// reset call or external network is used by this fixture.
		require.Equal(t, http.MethodGet, r.Method)
		w.Header().Set("content-type", "application/json")
		switch r.URL.Path {
		case "/backend-api/wham/usage":
			w.WriteHeader(status)
			_, _ = w.Write([]byte(payload))
		case "/backend-api/wham/rate-limit-reset-credits":
			_, _ = w.Write([]byte(`{"available_count":0,"credits":[]}`))
		default:
			t.Errorf("unexpected upstream path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	cache := &stubQuotaTokenCache{tokens: map[string]string{OpenAITokenCacheKey(account): "fixture-token"}}
	return NewOpenAIQuotaService(repo, nil, NewOpenAITokenProvider(repo, cache, nil), newQuotaRedirectingFactory(server), nil), repo
}

func TestOpenAIQuotaRefreshZeroRecoversOnlyGlobalCooldown(t *testing.T) {
	notifier := &OpenAIQuotaAutoResetService{ctx: context.Background(), queue: make(chan int64, 1)}
	openAIAutoResetNotifierRegistry.Lock()
	previousNotifier := openAIAutoResetNotifierRegistry.service
	openAIAutoResetNotifierRegistry.service = notifier
	openAIAutoResetNotifierRegistry.Unlock()
	t.Cleanup(func() {
		openAIAutoResetNotifierRegistry.Lock()
		openAIAutoResetNotifierRegistry.service = previousNotifier
		openAIAutoResetNotifierRegistry.Unlock()
	})
	svc, repo := newQuotaRefreshTestService(t, quotaRefreshPayload(time.Now()), http.StatusOK)
	account := repo.accounts[42]
	until := time.Now().Add(time.Hour)
	account.Status = StatusDisabled
	account.Schedulable = false
	account.OverloadUntil = &until
	account.TempUnschedulableUntil = &until
	account.Extra["model_rate_limits"] = map[string]any{"fixture": "preserved"}
	result, err := svc.RefreshQuota(context.Background(), 42)
	require.NoError(t, err)
	require.True(t, result.UsageSnapshotPersisted)
	require.True(t, result.RateLimitCleared)
	require.True(t, result.CachePersisted)
	require.True(t, result.CreditsCachePersisted)
	require.Empty(t, result.WarningCode)
	require.Nil(t, account.RateLimitResetAt)
	require.Nil(t, account.RateLimitedAt)
	require.Equal(t, 0.0, account.Extra["codex_7d_used_percent"])
	require.Equal(t, 0.0, account.Extra["codex_5h_used_percent"])
	require.Equal(t, StatusDisabled, account.Status)
	require.False(t, account.Schedulable)
	require.Equal(t, &until, account.OverloadUntil)
	require.Equal(t, &until, account.TempUnschedulableUntil)
	require.Equal(t, map[string]any{"fixture": "preserved"}, account.Extra["model_rate_limits"])
	require.Equal(t, 1, repo.writes)
	require.Zero(t, repo.extraUpdateCalls, "the refresh must not move its own CAS version through UpdateExtra")
	require.Empty(t, notifier.queue, "manual refresh must not enqueue automatic credit consumption")
}

func TestOpenAIQuotaRefreshRequiresExplicitRecoveryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, old, replacement string
		complete               bool
	}{
		{"still exhausted", `"used_percent":0`, `"used_percent":100`, true},
		{"denied", `"allowed":true`, `"allowed":false`, true},
		{"limit reached", `"limit_reached":false`, `"limit_reached":true`, true},
		{"missing allowed", `"allowed":true,`, "", true},
		{"null allowed", `"allowed":true`, `"allowed":null`, true},
		{"missing limit reached", `"limit_reached":false,`, "", true},
		{"null limit reached", `"limit_reached":false`, `"limit_reached":null`, true},
		{"missing percent", `"used_percent":0,`, "", false},
		{"null percent", `"used_percent":0`, `"used_percent":null`, false},
		{"negative percent", `"used_percent":0`, `"used_percent":-1`, false},
		{"invalid percent", `"used_percent":0`, `"used_percent":101`, false},
		{"missing duration", `"limit_window_seconds":18000,`, "", false},
		{"missing window", `"secondary_window":`, `"unused_window":`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := strings.ReplaceAll(quotaRefreshPayload(time.Now()), tc.old, tc.replacement)
			svc, repo := newQuotaRefreshTestService(t, payload, http.StatusOK)
			before := *repo.accounts[42].RateLimitResetAt
			result, err := svc.RefreshQuota(context.Background(), 42)
			require.NoError(t, err)
			require.False(t, result.RateLimitCleared)
			require.Equal(t, tc.complete, result.UsageSnapshotPersisted)
			require.Equal(t, before, *repo.accounts[42].RateLimitResetAt)
			if !tc.complete || strings.Contains(tc.name, "missing") || strings.Contains(tc.name, "null") {
				require.NotEmpty(t, result.WarningCode)
			}
		})
	}
}

func TestOpenAIQuotaRefreshNewerGenerationAndFailuresPreserved(t *testing.T) {
	for _, tc := range []string{"new 429", "new usage", "write failure", "query failure"} {
		t.Run(tc, func(t *testing.T) {
			status := http.StatusOK
			if tc == "query failure" {
				status = http.StatusBadGateway
			}
			svc, repo := newQuotaRefreshTestService(t, quotaRefreshPayload(time.Now()), status)
			current := repo.accounts[42]
			original := *current.RateLimitResetAt
			if tc == "new 429" || tc == "new usage" {
				repo.beforeWrite = func() {
					current.UpdatedAt = current.UpdatedAt.Add(time.Second)
					if tc == "new 429" {
						limited, reset := time.Now(), original.Add(time.Hour)
						current.RateLimitedAt = &limited
						current.RateLimitResetAt = &reset
					}
					current.Extra["codex_7d_used_percent"] = 99.0
				}
			}
			if tc == "write failure" {
				repo.writeErr = errors.New("synthetic write failure")
			}
			result, err := svc.RefreshQuota(context.Background(), 42)
			if tc == "query failure" {
				require.Error(t, err)
				require.Nil(t, result)
				require.Zero(t, repo.writes)
			} else {
				require.NoError(t, err)
				require.False(t, result.RateLimitCleared)
				require.False(t, result.UsageSnapshotPersisted)
				require.False(t, result.CachePersisted)
				require.False(t, result.CreditsCachePersisted)
				require.NotEmpty(t, result.WarningCode)
			}
			require.NotNil(t, current.RateLimitResetAt)
			if tc == "new 429" {
				require.True(t, current.RateLimitResetAt.After(original))
			} else {
				require.Equal(t, original, *current.RateLimitResetAt)
			}
			if tc == "new 429" || tc == "new usage" {
				require.Equal(t, 99.0, current.Extra["codex_7d_used_percent"])
			} else {
				require.Equal(t, 100.0, current.Extra["codex_7d_used_percent"])
			}
			require.NotContains(t, current.Extra, openaiQuotaCreditsKey)
		})
	}
}

func TestOpenAIQuotaRefreshNullEnvelopeAndWindow(t *testing.T) {
	for _, input := range []string{`{}`, `{"rate_limit":null}`, `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":null,"secondary_window":null}}`} {
		svc, repo := newQuotaRefreshTestService(t, input, http.StatusOK)
		result, err := svc.RefreshQuota(context.Background(), 42)
		require.NoError(t, err)
		require.False(t, result.UsageSnapshotPersisted)
		require.False(t, result.RateLimitCleared)
		require.NotEmpty(t, result.WarningCode)
		require.Equal(t, 100.0, repo.accounts[42].Extra["codex_7d_used_percent"])
		require.NotNil(t, repo.accounts[42].RateLimitResetAt)
	}
}

func TestOpenAIQuotaRefreshMalformedUpstreamPreservesState(t *testing.T) {
	svc, repo := newQuotaRefreshTestService(t, `{"rate_limit":`, http.StatusOK)
	result, err := svc.RefreshQuota(context.Background(), 42)
	require.Error(t, err)
	require.Nil(t, result)
	require.Zero(t, repo.writes)
	require.Equal(t, 100.0, repo.accounts[42].Extra["codex_7d_used_percent"])
	require.NotNil(t, repo.accounts[42].RateLimitResetAt)
}

func TestOpenAIQuotaRefreshWindowMappingAndResetValidation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var usage OpenAIQuotaUsage
	require.NoError(t, json.Unmarshal([]byte(quotaRefreshPayload(now)), &usage))
	usage.FetchedAt = now.Unix()
	account := &Account{}
	usage.RateLimit.PrimaryWindow, usage.RateLimit.SecondaryWindow = usage.RateLimit.SecondaryWindow, usage.RateLimit.PrimaryWindow
	updates, complete, available := buildOpenAIQuotaRefreshUpdates(account, &usage, now)
	require.True(t, complete)
	require.True(t, available)
	require.Equal(t, now.Add(time.Hour).Format(time.RFC3339), updates["codex_5h_reset_at"])
	require.Equal(t, now.Add(24*time.Hour).Format(time.RFC3339), updates["codex_7d_reset_at"])
	// Absolute reset wins over relative reset, including an expired boundary.
	usage.RateLimit.SecondaryWindow.ResetAt = now.Add(-time.Second).Unix()
	_, complete, available = buildOpenAIQuotaRefreshUpdates(account, &usage, now)
	require.False(t, complete)
	require.False(t, available)
	usage.RateLimit.SecondaryWindow.ResetAt = 0
	updates, complete, available = buildOpenAIQuotaRefreshUpdates(account, &usage, now.Add(time.Minute))
	require.True(t, complete)
	require.True(t, available)
	require.Equal(t, now.Add(time.Hour).Format(time.RFC3339), updates["codex_5h_reset_at"])
	usage.RateLimit.SecondaryWindow.ResetAfterSeconds = 0
	_, complete, available = buildOpenAIQuotaRefreshUpdates(account, &usage, now)
	require.False(t, complete)
	require.False(t, available)
}

func TestOpenAIQuotaRefreshSparkUsesAdditionalWindowsWithoutRecovery(t *testing.T) {
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(quotaRefreshPayload(time.Now())), &payload))
	spark := payload["rate_limit"]
	payload["rate_limit"] = map[string]any{"primary_window": map[string]any{"used_percent": 100}}
	payload["additional_rate_limits"] = []any{map[string]any{"metered_feature": "codex_bengalfox", "rate_limit": spark}}
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	svc, repo := newQuotaRefreshTestService(t, string(data), http.StatusOK)
	parentID := int64(43)
	repo.accounts[42].ParentAccountID = &parentID
	repo.accounts[42].QuotaDimension = QuotaDimensionSpark
	repo.accounts[43] = &Account{ID: 43, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"chatgpt_account_id": "fixture-parent"}}
	svc.tokenProvider = NewOpenAITokenProvider(repo, &stubQuotaTokenCache{tokens: map[string]string{OpenAITokenCacheKey(repo.accounts[43]): "fixture-token"}}, nil)
	result, err := svc.RefreshQuota(context.Background(), 42)
	require.NoError(t, err)
	require.True(t, result.UsageSnapshotPersisted)
	require.False(t, result.RateLimitCleared)
	require.Equal(t, 0.0, repo.accounts[42].Extra["codex_7d_used_percent"])
	require.NotNil(t, repo.accounts[42].RateLimitResetAt)
}
