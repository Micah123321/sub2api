package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
			if tc.complete {
				snapshot := repo.accounts[42].Extra["codex_quota_usage_snapshot"].(map[string]any)
				limits := snapshot["rate_limit"].(map[string]any)
				if strings.Contains(tc.name, "allowed") && (strings.Contains(tc.name, "missing") || strings.Contains(tc.name, "null")) {
					require.NotContains(t, limits, "allowed")
				}
				if strings.Contains(tc.name, "limit reached") && (strings.Contains(tc.name, "missing") || strings.Contains(tc.name, "null")) {
					require.NotContains(t, limits, "limit_reached")
				}
			} else {
				require.NotContains(t, repo.accounts[42].Extra, "codex_quota_usage_snapshot")
				require.NotContains(t, repo.accounts[42].Extra, "codex_usage_updated_at")
			}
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
			payload := strings.Replace(quotaRefreshPayload(time.Now()), `{`, `{"plan_type":"plus",`, 1)
			svc, repo := newQuotaRefreshTestService(t, payload, status)
			current := repo.accounts[42]
			current.Credentials["plan_type"] = "free"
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
			require.NotContains(t, current.Extra, "codex_quota_usage_snapshot")
			require.Equal(t, "free", current.Credentials["plan_type"])
		})
	}
}

func TestOpenAIQuotaRefreshNullEnvelopeAndWindow(t *testing.T) {
	for _, input := range []string{`{}`, `{"rate_limit":null}`, `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":null,"secondary_window":null}}`} {
		var payload map[string]any
		require.NoError(t, json.Unmarshal([]byte(input), &payload))
		payload["plan_type"] = "plus"
		data, err := json.Marshal(payload)
		require.NoError(t, err)
		svc, repo := newQuotaRefreshTestService(t, string(data), http.StatusOK)
		previousSnapshot := map[string]any{"fixture": "previous"}
		repo.accounts[42].Extra["codex_quota_usage_snapshot"] = previousSnapshot
		repo.accounts[42].Extra["codex_usage_updated_at"] = "previous"
		result, err := svc.RefreshQuota(context.Background(), 42)
		require.NoError(t, err)
		require.False(t, result.UsageSnapshotPersisted)
		require.False(t, result.RateLimitCleared)
		require.NotEmpty(t, result.WarningCode)
		require.Equal(t, 100.0, repo.accounts[42].Extra["codex_7d_used_percent"])
		require.Equal(t, previousSnapshot, repo.accounts[42].Extra["codex_quota_usage_snapshot"])
		require.Equal(t, "previous", repo.accounts[42].Extra["codex_usage_updated_at"])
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

func TestOpenAIQuotaRefreshProductionSingleWindows(t *testing.T) {
	for _, tc := range []struct {
		name, plan, prefix string
		duration           int64
		percent            float64
		allowed, reached   bool
		clear              bool
	}{
		{"4660 free monthly", "free", "codex_30d_", 2592000, 0, true, false, true},
		{"2977 plus weekly available", "plus", "codex_7d_", 604800, 0, true, false, true},
		{"4763 plus weekly exhausted", "plus", "codex_7d_", 604800, 100, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			payload := fmt.Sprintf(`{"plan_type":%q,"email":"fixture@example.invalid","user_id":"fixture-user","account_id":"fixture-account","rate_limit":{"allowed":%t,"limit_reached":%t,"primary_window":{"used_percent":%g,"limit_window_seconds":%d,"reset_after_seconds":%d,"reset_at":%d,"identity":"discard"}},"credits":{"has_credits":false,"unlimited":false,"balance":"0"}}`,
				tc.plan, tc.allowed, tc.reached, tc.percent, tc.duration, tc.duration, now.Unix()+tc.duration)
			svc, repo := newQuotaRefreshTestService(t, payload, http.StatusOK)
			account := repo.accounts[42]
			for _, prefix := range []string{"codex_5h_", "codex_7d_", "codex_30d_"} {
				for _, suffix := range []string{"used_percent", "window_minutes", "reset_at", "reset_after_seconds"} {
					account.Extra[prefix+suffix] = "stale"
				}
			}
			result, err := svc.RefreshQuota(context.Background(), 42)
			require.NoError(t, err)
			require.True(t, result.UsageSnapshotPersisted)
			require.True(t, result.CreditsCachePersisted)
			require.True(t, result.CachePersisted)
			require.Empty(t, result.WarningCode)
			require.Equal(t, tc.clear, result.RateLimitCleared)
			require.Equal(t, tc.clear, account.RateLimitResetAt == nil)
			require.Equal(t, tc.percent, account.Extra[tc.prefix+"used_percent"])
			require.Equal(t, tc.duration/60, account.Extra[tc.prefix+"window_minutes"])
			for _, prefix := range []string{"codex_5h_", "codex_7d_", "codex_30d_"} {
				if prefix == tc.prefix {
					continue
				}
				for _, suffix := range []string{"used_percent", "window_minutes", "reset_at", "reset_after_seconds"} {
					require.Contains(t, account.Extra, prefix+suffix)
					require.Nil(t, account.Extra[prefix+suffix])
				}
			}
			data, err := json.Marshal(account.Extra["codex_quota_usage_snapshot"])
			require.NoError(t, err)
			var snapshot map[string]any
			require.NoError(t, json.Unmarshal(data, &snapshot))
			require.Len(t, snapshot, 3)
			require.Equal(t, tc.plan, snapshot["plan_type"])
			require.EqualValues(t, result.FetchedAt, snapshot["fetched_at"])
			limits := snapshot["rate_limit"].(map[string]any)
			require.Equal(t, tc.allowed, limits["allowed"])
			require.Equal(t, tc.reached, limits["limit_reached"])
			require.Nil(t, limits["secondary_window"])
			window := limits["primary_window"].(map[string]any)
			require.Len(t, window, 4)
			require.EqualValues(t, tc.duration, window["limit_window_seconds"])
			require.Equal(t, tc.percent, window["used_percent"])
			require.NotContains(t, string(data), "fixture")
			require.NotContains(t, string(data), "identity")
			require.Equal(t, 1, repo.writes)
			require.Zero(t, repo.extraUpdateCalls)
		})
	}
}

func TestOpenAIQuotaRefreshSingleWindowSlots(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, duration := range []int64{18000, 604800, 2592000} {
		for _, slot := range []string{"missing secondary", "null secondary", "only secondary"} {
			t.Run(fmt.Sprintf("%d/%s", duration, slot), func(t *testing.T) {
				window := fmt.Sprintf(`{"used_percent":0,"limit_window_seconds":%d,"reset_after_seconds":%d}`, duration, duration)
				windows := `"primary_window":` + window
				switch slot {
				case "null secondary":
					windows += `,"secondary_window":null`
				case "only secondary":
					windows = `"primary_window":null,"secondary_window":` + window
				}
				var usage OpenAIQuotaUsage
				require.NoError(t, json.Unmarshal([]byte(`{"plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,`+windows+"}}"), &usage))
				usage.FetchedAt = now.Unix()
				updates, complete, available := buildOpenAIQuotaRefreshUpdates(&Account{}, &usage, now)
				require.True(t, complete)
				require.True(t, available)
				require.Contains(t, updates, "codex_quota_usage_snapshot")
				require.Equal(t, now.Format(time.RFC3339), updates["codex_usage_updated_at"])
			})
		}
	}
}

func TestOpenAIQuotaRefreshRejectsInvalidPresentWindows(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name   string
		mutate func(*OpenAIQuotaUsage)
	}{
		{"all null", func(u *OpenAIQuotaUsage) { u.RateLimit.PrimaryWindow, u.RateLimit.SecondaryWindow = nil, nil }},
		{"unknown duration", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.LimitWindowSeconds = 86400 }},
		{"duplicate 5h", func(u *OpenAIQuotaUsage) {
			u.RateLimit.SecondaryWindow.LimitWindowSeconds = 18000
			u.RateLimit.SecondaryWindow.ResetAt = now.Add(time.Hour).Unix()
			u.RateLimit.SecondaryWindow.ResetAfterSeconds = 3600
		}},
		{"duplicate 7d", func(u *OpenAIQuotaUsage) { u.RateLimit.PrimaryWindow.LimitWindowSeconds = 604800 }},
		{"duplicate 30d", func(u *OpenAIQuotaUsage) {
			u.RateLimit.PrimaryWindow.LimitWindowSeconds = 2592000
			u.RateLimit.SecondaryWindow.LimitWindowSeconds = 2592000
		}},
		{"one missing percent", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.usedPercentPresent = false }},
		{"nan percent", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.UsedPercent = math.NaN() }},
		{"infinite percent", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.UsedPercent = math.Inf(1) }},
		{"absolute past", func(u *OpenAIQuotaUsage) { u.RateLimit.PrimaryWindow.ResetAt = now.Add(-time.Second).Unix() }},
		{"absolute at now", func(u *OpenAIQuotaUsage) { u.RateLimit.PrimaryWindow.ResetAt = now.Unix() }},
		{"absolute negative", func(u *OpenAIQuotaUsage) { u.RateLimit.PrimaryWindow.ResetAt = -1 }},
		{"absolute beyond window", func(u *OpenAIQuotaUsage) {
			u.RateLimit.PrimaryWindow.ResetAt = now.Add(5*time.Hour + time.Second).Unix()
		}},
		{"relative zero", func(u *OpenAIQuotaUsage) {
			u.RateLimit.PrimaryWindow.ResetAt, u.RateLimit.PrimaryWindow.ResetAfterSeconds = 0, 0
		}},
		{"relative negative", func(u *OpenAIQuotaUsage) {
			u.RateLimit.PrimaryWindow.ResetAt, u.RateLimit.PrimaryWindow.ResetAfterSeconds = 0, -1
		}},
		{"relative beyond window", func(u *OpenAIQuotaUsage) {
			u.RateLimit.PrimaryWindow.ResetAt, u.RateLimit.PrimaryWindow.ResetAfterSeconds = 0, 18001
		}},
		{"relative expired during query", func(u *OpenAIQuotaUsage) {
			u.FetchedAt = now.Add(-2 * time.Hour).Unix()
			u.RateLimit.PrimaryWindow.ResetAt = 0
		}},
		{"future fetched at", func(u *OpenAIQuotaUsage) { u.FetchedAt = now.Add(time.Second).Unix() }},
		{"missing fetched at", func(u *OpenAIQuotaUsage) { u.FetchedAt = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var usage OpenAIQuotaUsage
			require.NoError(t, json.Unmarshal([]byte(quotaRefreshPayload(now)), &usage))
			usage.FetchedAt = now.Unix()
			tc.mutate(&usage)
			updates, complete, available := buildOpenAIQuotaRefreshUpdates(&Account{}, &usage, now)
			require.False(t, complete)
			require.False(t, available)
			require.NotContains(t, updates, "codex_usage_updated_at")
			require.NotContains(t, updates, "codex_quota_usage_snapshot")
			for key, value := range updates {
				require.NotNil(t, value, "partial observations must not clear absent windows: %s", key)
			}
		})
	}
}

func TestOpenAIQuotaRefreshSingleWindowDoesNotReviveRawSlots(t *testing.T) {
	now := time.Now()
	var usage OpenAIQuotaUsage
	require.NoError(t, json.Unmarshal([]byte(`{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":0,"limit_window_seconds":604800,"reset_after_seconds":604800}}}`), &usage))
	usage.FetchedAt = now.Unix()
	updates, complete, available := buildOpenAIQuotaRefreshUpdates(&Account{}, &usage, now)
	require.True(t, complete)
	require.True(t, available)
	extra := map[string]any{"codex_primary_used_percent": 100.0, "codex_primary_window_minutes": 300, "codex_primary_reset_after_seconds": 3600}
	for key, value := range updates {
		extra[key] = value
	}
	five, week := openAICanonicalQuotaWindows(extra, now)
	require.False(t, five.hasUsed)
	require.True(t, week.hasUsed)
	require.Equal(t, 0.0, week.usedPercent)
}
