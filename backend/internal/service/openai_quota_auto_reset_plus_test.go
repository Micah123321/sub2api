package service

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

func TestOpenAIPlusAutoResetUsageBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		change func(*OpenAIQuotaUsage)
		want   bool
	}{
		{"36h minus one second", func(u *OpenAIQuotaUsage) {
			u.RateLimit.SecondaryWindow.ResetAt = now.Add(36*time.Hour - time.Second).Unix()
		}, false},
		{"exactly 36h", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.ResetAt = now.Add(36 * time.Hour).Unix() }, false},
		{"36h plus one second", func(u *OpenAIQuotaUsage) {}, true},
		{"swapped windows", func(u *OpenAIQuotaUsage) {
			u.RateLimit.PrimaryWindow, u.RateLimit.SecondaryWindow = u.RateLimit.SecondaryWindow, u.RateLimit.PrimaryWindow
		}, true},
		{"5h full weekly below full", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.UsedPercent = 99.99 }, false},
		{"weekly invalid percent", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.UsedPercent = math.NaN() }, false},
		{"weekly above 100", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.UsedPercent = 101 }, false},
		{"unknown duration", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.LimitWindowSeconds = 0 }, false},
		{"non weekly duration", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.LimitWindowSeconds = 24 * 3600 }, false},
		{"unknown reset", func(u *OpenAIQuotaUsage) {
			u.RateLimit.SecondaryWindow.ResetAt = 0
			u.RateLimit.SecondaryWindow.ResetAfterSeconds = 0
		}, false},
		{"relative reset", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.ResetAt = 0 }, true},
		{"relative reset needs collection time", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.ResetAt = 0; u.FetchedAt = 0 }, false},
		{"relative reset anchored to collection", func(u *OpenAIQuotaUsage) {
			u.RateLimit.SecondaryWindow.ResetAt = 0
			u.FetchedAt = now.Add(-time.Hour).Unix()
		}, false},
		{"absolute reset wins", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.ResetAt = now.Add(time.Hour).Unix() }, false},
		{"elapsed reset", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.ResetAt = now.Add(-time.Second).Unix() }, false},
		{"free downgrade", func(u *OpenAIQuotaUsage) { u.PlanType = "free" }, false},
		{"missing plan", func(u *OpenAIQuotaUsage) { u.PlanType = "" }, false},
		{"missing weekly", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow = nil }, false},
		{"missing envelope", func(u *OpenAIQuotaUsage) { u.RateLimit = nil }, false},
		{"ambiguous weekly windows", func(u *OpenAIQuotaUsage) { u.RateLimit.PrimaryWindow = u.RateLimit.SecondaryWindow }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := newPlusAutoResetUsage(now, 36*time.Hour+time.Second)
			tt.change(u)
			got := assessOpenAIPlusAutoResetUsage(u, now)
			require.Equal(t, tt.want, got.resetReached)
			if tt.want {
				require.Equal(t, "7d", got.triggerWindow)
			}
		})
	}
	require.False(t, assessOpenAIPlusAutoResetUsage(nil, now).resetReached)
}

func newPlusAutoResetUsage(now time.Time, remaining time.Duration) *OpenAIQuotaUsage {
	expiry := now.Add(72 * time.Hour).Format(time.RFC3339)
	return &OpenAIQuotaUsage{
		PlanType: "plus", FetchedAt: now.Unix(),
		RateLimit: &OpenAIRateLimit{
			PrimaryWindow:   &OpenAIRateLimitWindow{UsedPercent: 100, LimitWindowSeconds: 5 * 3600, ResetAt: now.Add(time.Hour).Unix(), ResetAfterSeconds: 3600},
			SecondaryWindow: &OpenAIRateLimitWindow{UsedPercent: 100, LimitWindowSeconds: 7 * 24 * 3600, ResetAt: now.Add(remaining).Unix(), ResetAfterSeconds: int64(remaining / time.Second)},
		},
		RateLimitResetCredits: &OpenAIRateLimitResetCredits{AvailableCount: 1, Credits: []OpenAIRateLimitResetCreditDetail{{ExpiresAt: expiry}}},
		autoResetCandidates:   []openAIAutoResetCreditCandidate{{ID: "mock-plus-credit", ExpiresAt: expiry}},
	}
}

func newPlusAutoResetAccount(now time.Time) *Account {
	return &Account{
		ID: 801, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"plan_type": "plus"},
		Extra: map[string]any{
			"codex_5h_used_percent": 100.0, "codex_7d_used_percent": 100.0,
			"codex_usage_updated_at": now.Add(-openAIAutoResetSnapshotTTL - time.Minute).Format(time.RFC3339),
			"codex_7d_reset_at":      now.Add(48 * time.Hour).Format(time.RFC3339),
			"codex_5h_reset_at":      now.Add(time.Hour).Format(time.RFC3339),
		},
	}
}

func TestOpenAIPlusAutoResetPolicy(t *testing.T) {
	now := time.Now().UTC()
	tests := []struct {
		name            string
		enabled         bool
		change          func(*Account)
		want, inherited bool
	}{
		{"default plus", true, func(a *Account) {}, true, true},
		{"global off", false, func(a *Account) {}, false, false},
		{"explicit off wins", true, func(a *Account) { a.Extra[OpenAIAutoResetCreditEnabledExtraKey] = false }, false, false},
		{"explicit true independent of global", false, func(a *Account) { a.Extra[OpenAIAutoResetCreditEnabledExtraKey] = true }, true, false},
		{"explicit true uses weekly policy with global on", true, func(a *Account) { a.Extra[OpenAIAutoResetCreditEnabledExtraKey] = true }, true, true},
		{"manual scheduling disabled", true, func(a *Account) { a.Schedulable = false }, false, false},
		{"inactive", true, func(a *Account) { a.Status = "disabled" }, false, false},
		{"shadow", true, func(a *Account) { id := int64(2); a.ParentAccountID = &id }, false, false},
		{"free", true, func(a *Account) { a.Credentials["plan_type"] = "free" }, false, false},
		{"quota cooldown included", true, func(a *Account) {
			reset := now.Add(time.Hour)
			a.RateLimitResetAt = &reset
			a.TempUnschedulableUntil = &reset
		}, true, true},
		{"elapsed plus expiry included", true, func(a *Account) { a.Credentials["subscription_expires_at"] = now.Add(-time.Hour).Format(time.RFC3339) }, true, true},
		{"missing extra inherits", true, func(a *Account) { a.Extra = nil }, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newPlusAutoResetAccount(now)
			tt.change(a)
			cfg := resolveOpenAIAutoResetCreditPolicy(a, tt.enabled)
			require.Equal(t, tt.want, cfg.Enabled)
			require.Equal(t, tt.inherited, cfg.plusSchedulerDefault)
		})
	}
	require.False(t, resolveOpenAIAutoResetCreditPolicy(nil, true).Enabled)
}

type plusAutoResetTestAccountRepo struct {
	*autoResetTestAccountRepo
	beforeGet func(int)
	gets      int
	accounts  []Account
}

func (r *plusAutoResetTestAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	r.gets++
	if r.beforeGet != nil {
		r.beforeGet(r.gets)
	}
	return r.autoResetTestAccountRepo.GetByID(ctx, id)
}

func (r *plusAutoResetTestAccountRepo) ListWithFilters(_ context.Context, _ pagination.PaginationParams, _, _, _, _ string, _ int64, _ string) ([]Account, *pagination.PaginationResult, error) {
	return r.accounts, &pagination.PaginationResult{Pages: 1}, nil
}

func newPlusAutoResetFixture(t *testing.T) (*OpenAIQuotaAutoResetService, *plusAutoResetTestAccountRepo, *autoResetTestQuota, *openAIAdvancedSchedulerSettingRepoStub) {
	t.Helper()
	now := time.Now().UTC()
	repo := &plusAutoResetTestAccountRepo{autoResetTestAccountRepo: &autoResetTestAccountRepo{account: newPlusAutoResetAccount(now)}}
	quota := &autoResetTestQuota{usage: newPlusAutoResetUsage(now, 48*time.Hour)}
	settings := &openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyOpenAIPlusUsageSchedulerEnabled: "true"}}
	cfg := DefaultIdempotencyConfig()
	cfg.ObserveOnly = false
	svc := NewOpenAIQuotaAutoResetService(repo, quota, autoResetTestRecoverer{}, NewIdempotencyCoordinator(newInMemoryIdempotencyRepo(), cfg), nil, &SettingService{settingRepo: settings}, nil)
	t.Cleanup(svc.cancel)
	return svc, repo, quota, settings
}

func TestOpenAIPlusAutoResetServiceLiveQualification(t *testing.T) {
	tests := []struct {
		name   string
		change func(*OpenAIQuotaUsage)
		want   int32
	}{
		{"full weekly with credit", func(u *OpenAIQuotaUsage) {}, 1},
		{"swapped windows", func(u *OpenAIQuotaUsage) {
			u.RateLimit.PrimaryWindow, u.RateLimit.SecondaryWindow = u.RateLimit.SecondaryWindow, u.RateLimit.PrimaryWindow
		}, 1},
		{"5h must not spend early", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.UsedPercent = 99 }, 0},
		{"36h must not spend", func(u *OpenAIQuotaUsage) { u.RateLimit.SecondaryWindow.ResetAt = time.Now().Add(36 * time.Hour).Unix() }, 0},
		{"no credits", func(u *OpenAIQuotaUsage) { u.RateLimitResetCredits.AvailableCount = 0; u.autoResetCandidates = nil }, 0},
		{"live free downgrade", func(u *OpenAIQuotaUsage) { u.PlanType = "free" }, 0},
		{"unknown reset", func(u *OpenAIQuotaUsage) {
			u.RateLimit.SecondaryWindow.ResetAt = 0
			u.RateLimit.SecondaryWindow.ResetAfterSeconds = 0
		}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, repo, quota, _ := newPlusAutoResetFixture(t)
			tt.change(quota.usage)
			require.NoError(t, svc.evaluateAccount(context.Background(), repo.account.ID))
			require.Equal(t, tt.want, quota.resetCalls.Load())
			require.Positive(t, quota.queryCalls.Load())
		})
	}
}

func TestOpenAIPlusAutoResetServiceRechecksBeforeQueryAndConsume(t *testing.T) {
	for _, stage := range []int{1, 2, 3, 4, 5} {
		for _, action := range []string{"global off", "explicit off", "manual scheduling off", "inactive", "free", "shadow"} {
			t.Run(action+" at read "+string(rune('0'+stage)), func(t *testing.T) {
				svc, repo, quota, settings := newPlusAutoResetFixture(t)
				repo.beforeGet = func(read int) {
					if read != stage {
						return
					}
					switch action {
					case "global off":
						settings.values[SettingKeyOpenAIPlusUsageSchedulerEnabled] = "false"
					case "explicit off":
						repo.account.Extra[OpenAIAutoResetCreditEnabledExtraKey] = false
					case "manual scheduling off":
						repo.account.Schedulable = false
					case "inactive":
						repo.account.Status = "disabled"
					case "free":
						repo.account.Credentials["plan_type"] = "free"
					case "shadow":
						id := int64(9)
						repo.account.ParentAccountID = &id
					}
				}
				require.NoError(t, svc.evaluateAccount(context.Background(), repo.account.ID))
				require.Zero(t, quota.resetCalls.Load())
				if stage <= 2 {
					require.Zero(t, quota.queryCalls.Load())
				}
			})
		}
	}
}

func TestOpenAIPlusAutoResetServiceExplicitPolicyPreserved(t *testing.T) {
	tests := []struct {
		name              string
		weeklyUsed        float64
		remaining         time.Duration
		wantWithScheduler int32
	}{
		{"weekly 10 percent with 1h remaining", 10, time.Hour, 0},
		{"weekly below full with 48h remaining", 99, 48 * time.Hour, 0},
		{"weekly full with 36h remaining", 100, 36 * time.Hour, 0},
		{"weekly full with 48h remaining", 100, 48 * time.Hour, 1},
	}
	for _, enabled := range []string{"true", "false"} {
		for _, tt := range tests {
			t.Run("global "+enabled+"/"+tt.name, func(t *testing.T) {
				svc, repo, quota, settings := newPlusAutoResetFixture(t)
				settings.values[SettingKeyOpenAIPlusUsageSchedulerEnabled] = enabled
				repo.account.Extra[OpenAIAutoResetCreditEnabledExtraKey] = true
				repo.account.Extra[OpenAIAutoResetCredit5hThresholdExtraKey] = 0.8
				repo.account.Extra[OpenAIAutoResetCredit7dThresholdExtraKey] = 0.9
				quota.usage.RateLimit.PrimaryWindow.UsedPercent = 80
				quota.usage.RateLimit.SecondaryWindow.UsedPercent = tt.weeklyUsed
				quota.usage.RateLimit.SecondaryWindow.ResetAt = time.Now().Add(tt.remaining).Unix()
				quota.usage.RateLimit.SecondaryWindow.ResetAfterSeconds = int64(tt.remaining / time.Second)
				want := int32(1)
				if enabled == "true" {
					want = tt.wantWithScheduler
				}
				require.NoError(t, svc.evaluateAccount(context.Background(), repo.account.ID))
				require.Equal(t, want, quota.resetCalls.Load())
				require.Positive(t, quota.queryCalls.Load())
			})
		}
	}
}

func TestOpenAIPlusAutoResetServiceTimeoutRetryKeepsWeeklyRequestID(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		for _, mode := range []string{"absolute", "relative", "swapped"} {
			name := "default/"
			if explicit {
				name = "explicit true/"
			}
			t.Run(name+mode, func(t *testing.T) {
				svc, repo, quota, _ := newPlusAutoResetFixture(t)
				if explicit {
					repo.account.Extra[OpenAIAutoResetCreditEnabledExtraKey] = true
				}
				weekly := quota.usage.RateLimit.SecondaryWindow
				fiveHour := quota.usage.RateLimit.PrimaryWindow
				switch mode {
				case "relative":
					weekly.ResetAt = 0
				case "swapped":
					quota.usage.RateLimit.PrimaryWindow, quota.usage.RateLimit.SecondaryWindow = weekly, fiveHour
				}
				cfg := DefaultIdempotencyConfig()
				cfg.ObserveOnly = false
				cfg.FailedRetryBackoff = 0
				svc.idempotency = NewIdempotencyCoordinator(newInMemoryIdempotencyRepo(), cfg)
				quota.failFirst = true
				require.Error(t, svc.evaluateAccount(context.Background(), repo.account.ID))
				firstState := openAIAutoResetStateFromExtra(repo.account.Extra)
				require.NotNil(t, firstState)
				require.Equal(t, OpenAIAutoResetStatusFailed, firstState.Status)
				require.NotEmpty(t, firstState.AttemptCycleHash)
				legacySeed := openAIAutoResetCycleSeed(quota.usage)

				fiveHour.ResetAt += 5 * 3600
				fiveHour.ResetAfterSeconds += 5 * 3600
				quota.usage.FetchedAt += 3600
				weekly.ResetAfterSeconds -= 3600
				require.NotEqual(t, legacySeed, openAIAutoResetCycleSeed(quota.usage), "independent account policy keeps its existing seed")
				require.NoError(t, svc.evaluateAccount(context.Background(), repo.account.ID))
				quota.mu.Lock()
				args := append([][2]string(nil), quota.resetArgs...)
				quota.mu.Unlock()
				require.Len(t, args, 2)
				require.Equal(t, args[0], args[1], "same weekly reset must reuse credit_id and redeem_request_id after a 5h rollover")
				finalState := openAIAutoResetStateFromExtra(repo.account.Extra)
				require.NotNil(t, finalState)
				require.Equal(t, firstState.AttemptCycleHash, finalState.AttemptCycleHash)
			})
		}
	}
}

func TestOpenAIPlusAutoResetScannerIncludesQuotaBlockedAndPrioritizesExpiry(t *testing.T) {
	svc, repo, _, _ := newPlusAutoResetFixture(t)
	now := time.Now().UTC()
	makeAccount := func(id int64, expiry time.Duration) Account {
		a := newPlusAutoResetAccount(now)
		a.ID = id
		a.Credentials["subscription_expires_at"] = now.Add(expiry).Format(time.RFC3339)
		return *a
	}
	later, elapsed, soon := makeAccount(1, 72*time.Hour), makeAccount(2, -time.Hour), makeAccount(3, time.Hour)
	cooldown := now.Add(48 * time.Hour)
	elapsed.RateLimitResetAt = &cooldown
	elapsed.TempUnschedulableUntil = &cooldown
	disabled, free, shadow, explicitOff := makeAccount(4, -2*time.Hour), makeAccount(5, -3*time.Hour), makeAccount(6, -4*time.Hour), makeAccount(7, -5*time.Hour)
	disabled.Schedulable = false
	free.Credentials["plan_type"] = "free"
	shadow.ParentAccountID = &later.ID
	explicitOff.Extra[OpenAIAutoResetCreditEnabledExtraKey] = false
	repo.accounts = []Account{later, disabled, soon, free, elapsed, shadow, explicitOff}
	svc.scanEnabledAccounts(context.Background())
	var queued []int64
	for len(svc.queue) > 0 {
		queued = append(queued, <-svc.queue)
	}
	require.Equal(t, []int64{2, 3, 1}, queued)
}
