package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func plusUsageTestAccount(id int64, now time.Time, reset time.Duration, used float64) Account {
	return Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 2,
		Credentials: map[string]any{"plan_type": "plus"}, Extra: map[string]any{
			"codex_usage_updated_at": now.Add(-time.Minute).Format(time.RFC3339Nano),
			"codex_7d_reset_at":      now.Add(reset).Format(time.RFC3339Nano), "codex_7d_used_percent": used,
			"openai_oauth_responses_websockets_v2_enabled": true,
		}}
}
func plusUsageTestSettings(t *testing.T, enabled bool) {
	t.Helper()
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	oauthRate := 1.0
	openAIAdvancedSchedulerSettingCache.Store(&cachedOpenAIAdvancedSchedulerSetting{enabled: true, stickyWeightedEnabled: true, plusUsageSchedulerEnabled: enabled, oauthSchedulingRateMultiplier: &oauthRate, expiresAt: time.Now().Add(time.Hour).UnixNano()})
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
}
func TestPlusUsageSchedulerPreviousBindingWithoutAdvanced(t *testing.T) {
	plusUsageTestSettings(t, true)
	cached, ok := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
	require.True(t, ok)
	require.NotNil(t, cached)
	cached.enabled = false
	now := time.Now()
	bound := plusUsageTestAccount(1, now, 4*time.Hour, 10)
	bound.Priority = 100
	other := plusUsageTestAccount(2, now, time.Hour, 20)
	svc := &OpenAIGatewayService{cfg: newSchedulerTestOpenAIWSV2Config(), accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{bound, other}}, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{})}
	require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(context.Background(), 0, "resp_legacy_plus", 1, time.Hour))
	result, decision, err := svc.selectAccountWithSchedulerOnce(context.Background(), nil, "resp_legacy_plus", "", "", nil, OpenAIUpstreamTransportAny, "", "", false, PlatformOpenAI, false, false)
	require.NoError(t, err)
	require.NotNil(t, result)
	if result.ReleaseFunc != nil {
		defer result.ReleaseFunc()
	}
	require.Equal(t, int64(1), result.Account.ID)
	require.True(t, decision.StickyPreviousHit)
}

func TestPlusUsageSchedulerLegacySessionReportsAffinityForWait(t *testing.T) {
	for _, transport := range []OpenAIUpstreamTransport{OpenAIUpstreamTransportAny, OpenAIUpstreamTransportResponsesWebsocketV2} {
		t.Run(string(transport), func(t *testing.T) {
			plusUsageTestSettings(t, true)
			cached, ok := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
			require.True(t, ok)
			require.NotNil(t, cached)
			cached.enabled = false
			now := time.Now()
			owner := plusUsageTestAccount(1, now, 4*time.Hour, 10)
			other := plusUsageTestAccount(2, now, time.Hour, 20)
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:legacy_plus": 1}}
			cfg := newSchedulerTestOpenAIWSV2Config()
			cfg.Gateway.Scheduling.StickySessionWaitTimeout = 45 * time.Second
			cfg.Gateway.Scheduling.StickySessionMaxWaiting = 2
			svc := &OpenAIGatewayService{cfg: cfg, cache: cache, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{owner, other}}, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{1: false, 2: true}})}
			result, decision, err := svc.selectAccountWithSchedulerOnce(context.Background(), nil, "", "legacy_plus", "", nil, transport, "", "", false, PlatformOpenAI, false, false)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, int64(1), result.Account.ID)
			require.NotNil(t, result.WaitPlan)
			require.True(t, decision.StickySessionHit)
			require.Equal(t, openAIAccountScheduleLayerSessionSticky, decision.Layer)
		})
	}
}

func TestPlusUsageSchedulerImmovablePreviousExhausted(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		t.Run(fmt.Sprint(advanced), func(t *testing.T) {
			plusUsageTestSettings(t, true)
			cached, ok := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
			require.True(t, ok)
			require.NotNil(t, cached)
			cached.enabled = advanced
			now := time.Now()
			bound := plusUsageTestAccount(1, now, 4*time.Hour, 100)
			other := plusUsageTestAccount(2, now, time.Hour, 20)
			svc := &OpenAIGatewayService{cfg: newSchedulerTestOpenAIWSV2Config(), accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{bound, other}}, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{})}
			require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(context.Background(), 0, "resp_exhausted_plus", 1, time.Hour))
			result, _, err := svc.selectAccountWithSchedulerOnce(context.Background(), nil, "resp_exhausted_plus", "", "", nil, OpenAIUpstreamTransportAny, "", "", false, PlatformOpenAI, false, false)
			if result != nil && result.ReleaseFunc != nil {
				result.ReleaseFunc()
			}
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			require.Nil(t, result)
		})
	}
}

func TestPlusUsageSchedulerValidation(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		mutate         func(*Account)
		valid, blocked bool
	}{
		{"valid", func(a *Account) {}, true, false},
		{"stale", func(a *Account) { a.Extra["codex_usage_updated_at"] = now.Add(-8 * time.Hour).Format(time.RFC3339) }, false, false},
		{"future_collection", func(a *Account) { a.Extra["codex_usage_updated_at"] = now.Add(time.Second).Format(time.RFC3339) }, false, false},
		{"missing_collection", func(a *Account) { delete(a.Extra, "codex_usage_updated_at") }, false, false},
		{"invalid_collection", func(a *Account) { a.Extra["codex_usage_updated_at"] = "bad" }, false, false},
		{"far_reset", func(a *Account) {
			a.Extra["codex_7d_reset_at"] = now.Add(7*24*time.Hour + time.Second).Format(time.RFC3339)
		}, false, false},
		{"reset_passed", func(a *Account) { a.Extra["codex_7d_reset_at"] = now.Format(time.RFC3339) }, false, false},
		{"nan", func(a *Account) { a.Extra["codex_7d_used_percent"] = math.NaN() }, false, false},
		{"inf", func(a *Account) { a.Extra["codex_7d_used_percent"] = math.Inf(1) }, false, false},
		{"negative", func(a *Account) { a.Extra["codex_7d_used_percent"] = -1 }, false, false},
		{"over100", func(a *Account) { a.Extra["codex_7d_used_percent"] = 101 }, false, false},
		{"raw_primary", func(a *Account) { delete(a.Extra, "codex_7d_used_percent"); a.Extra["codex_primary_used_percent"] = 10 }, false, false},
		{"relative", func(a *Account) { delete(a.Extra, "codex_7d_reset_at"); a.Extra["codex_7d_reset_after_seconds"] = 3600 }, true, false},
		{"relative_expired", func(a *Account) { delete(a.Extra, "codex_7d_reset_at"); a.Extra["codex_7d_reset_after_seconds"] = 30 }, false, false},
		{"relative_nan", func(a *Account) {
			delete(a.Extra, "codex_7d_reset_at")
			a.Extra["codex_7d_reset_after_seconds"] = math.NaN()
		}, false, false},
		{"week_exhausted", func(a *Account) { a.Extra["codex_7d_used_percent"] = 100 }, false, true},
		{"5h_exhausted", func(a *Account) {
			a.Extra["codex_5h_used_percent"] = 100
			a.Extra["codex_5h_reset_at"] = now.Add(time.Hour).Format(time.RFC3339)
		}, false, true},
		{"5h_expired_restores", func(a *Account) {
			a.Extra["codex_5h_used_percent"] = 100
			a.Extra["codex_5h_reset_at"] = now.Add(-time.Second).Format(time.RFC3339)
		}, true, false},
		{"shadow", func(a *Account) { id := int64(10); a.ParentAccountID = &id }, false, false},
		{"team", func(a *Account) { a.Credentials["plan_type"] = "team" }, true, false},
		{"business", func(a *Account) { a.Credentials["plan_type"] = " Business " }, true, false},
		{"team in metadata", func(a *Account) {
			delete(a.Credentials, "plan_type")
			a.Extra["subscription_tier"] = "TEAM"
		}, true, false},
		{"free overrides legacy team", func(a *Account) {
			a.Credentials["plan_type"] = "free"
			a.Extra["subscription_tier"] = "team"
		}, false, false},
		{"exhausted team", func(a *Account) { a.Credentials["plan_type"] = "team"; a.Extra["codex_7d_used_percent"] = 100 }, false, true},
		{"apikey", func(a *Account) { a.Type = AccountTypeAPIKey }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := plusUsageTestAccount(1, now, time.Hour, 20)
			tc.mutate(&a)
			_, valid := openAIPlusUsageRanking(&a, now)
			require.Equal(t, tc.valid, valid)
			require.Equal(t, tc.blocked, openAIPlusUsageExhausted(&a, now))
		})
	}
}
func TestPlusUsageSchedulerOrdering(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	a := plusUsageTestAccount(1, now, 4*time.Hour, 10)
	b := plusUsageTestAccount(2, now, time.Hour, 70)
	c := plusUsageTestAccount(3, now, time.Hour+time.Minute, 20)
	d := plusUsageTestAccount(4, now, time.Hour+2*time.Minute, 21)
	unknown := plusUsageTestAccount(5, now, time.Hour, 10)
	unknown.Extra = nil
	priority := plusUsageTestAccount(6, now, 30*time.Minute, 10)
	priority.Priority = 5
	shadow := plusUsageTestAccount(7, now, time.Minute, 10)
	parent := int64(99)
	shadow.ParentAccountID = &parent
	items := []*Account{&a, &unknown, &b, &d, &priority, &c, &shadow}
	reorderOpenAIPlusUsage(items, func(a *Account) *Account { return a }, now, false)
	var ids []int64
	for _, a := range items {
		ids = append(ids, a.ID)
	}
	require.Equal(t, []int64{3, 5, 4, 2, 6, 1, 7}, ids)
	c.Extra["codex_7d_used_percent"] = 22
	items = []*Account{&d, &c}
	reorderOpenAIPlusUsage(items, func(a *Account) *Account { return a }, now, false)
	require.Equal(t, int64(4), items[0].ID)
}
func TestPlusUsageSchedulerZeroUsagePriority(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	zero := plusUsageTestAccount(1, now, 6*time.Hour, 0)
	used := plusUsageTestAccount(2, now, time.Hour, 10)
	items := []*Account{&used, &zero}
	reorderOpenAIPlusUsage(items, func(a *Account) *Account { return a }, now, false)
	require.Equal(t, []int64{1, 2}, []int64{items[0].ID, items[1].ID})
	zero.Priority = 1
	items = []*Account{&used, &zero}
	reorderOpenAIPlusUsage(items, func(a *Account) *Account { return a }, now, false)
	require.Equal(t, []int64{2, 1}, []int64{items[0].ID, items[1].ID})
}

func TestPlusUsageSchedulerAdvancedTopKAndSampling(t *testing.T) {
	now := time.Now().UTC().Truncate(5 * time.Minute)
	a := plusUsageTestAccount(1, now, 4*time.Hour, 10)
	b := plusUsageTestAccount(2, now, time.Hour, 70)
	svc := &OpenAIGatewayService{cfg: newSchedulerTestSubscriptionPriorityConfig()}
	scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
	for _, enabled := range []bool{false, true} {
		plusUsageTestSettings(t, enabled)
		plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), OpenAIAccountScheduleRequest{}, []*Account{&a, &b}, map[int64]*AccountLoadInfo{1: {LoadRate: 0}, 2: {LoadRate: 90}})
		want := int64(1)
		if enabled {
			want = 2
		}
		require.Equal(t, want, plan.selectionOrder[0].account.ID)
		if enabled {
			plan.topK = 2
			for i := 0; i < 100; i++ {
				order := scheduler.buildOpenAISelectionOrder(OpenAIAccountScheduleRequest{}, plan)
				require.Equal(t, int64(2), order[0].account.ID)
			}
		}
	}
}
func TestPlusUsageSchedulerLegacyPaths(t *testing.T) {
	for _, mode := range []string{"plain", "load", "load_error", "wait", "disabled", "exhausted", "expired_5h"} {
		t.Run(mode, func(t *testing.T) {
			plusUsageTestSettings(t, mode != "disabled")
			now := time.Now()
			a := plusUsageTestAccount(1, now, 4*time.Hour, 10)
			b := plusUsageTestAccount(2, now, time.Hour, 70)
			if mode == "exhausted" || mode == "expired_5h" {
				b.Extra["codex_5h_used_percent"] = 100
				reset := now.Add(time.Hour)
				if mode == "expired_5h" {
					reset = now.Add(-time.Hour)
				}
				b.Extra["codex_5h_reset_at"] = reset.Format(time.RFC3339)
			}
			cache := schedulerTestConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{1: {LoadRate: 0}, 2: {LoadRate: 80}}}
			if mode == "load_error" {
				cache.loadBatchErr = errors.New("load unavailable")
			}
			if mode == "wait" {
				cache.acquireResults = map[int64]bool{1: false, 2: false}
				cache.loadMap = map[int64]*AccountLoadInfo{1: {LoadRate: 100}, 2: {LoadRate: 100}}
			}
			cfg := newSchedulerTestSubscriptionPriorityConfig()
			cfg.Gateway.Scheduling.LoadBatchEnabled = mode != "plain"
			svc := &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{a, b}}, concurrencyService: NewConcurrencyService(cache)}
			result, err := svc.selectAccountWithLoadAwareness(context.Background(), nil, PlatformOpenAI, "", "", nil, false, "", false)
			require.NoError(t, err)
			require.NotNil(t, result)
			want := int64(2)
			if mode == "disabled" || mode == "exhausted" {
				want = 1
			}
			require.Equal(t, want, result.Account.ID)
			if mode == "wait" {
				require.NotNil(t, result.WaitPlan)
			}
			if result.ReleaseFunc != nil {
				result.ReleaseFunc()
			}
		})
	}
}
func TestPlusUsageSchedulerStickyOutsideTopK(t *testing.T) {
	for _, mode := range []string{"session", "busy", "ttft", "reset", "previous", "previous_immovable", "excluded"} {
		t.Run(mode, func(t *testing.T) {
			plusUsageTestSettings(t, true)
			now := time.Now()
			a := plusUsageTestAccount(1, now, 4*time.Hour, 10)
			b := plusUsageTestAccount(2, now, time.Hour, 70)
			a.Priority = 100
			if mode == "reset" {
				a.Extra["codex_7d_reset_at"] = now.Add(-time.Minute).Format(time.RFC3339)
				a.Extra["codex_7d_used_percent"] = 100
			}
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:plus_sticky": 1}}
			concurrency := schedulerTestConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{1: {LoadRate: 90}, 2: {LoadRate: 0}}}
			if mode == "busy" {
				concurrency.acquireResults = map[int64]bool{1: false, 2: true}
			}
			cfg := newSchedulerTestOpenAIWSV2Config()
			cfg.Gateway.OpenAIWS.LBTopK = 1
			cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled = true
			cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs = 1000
			cfg.Gateway.Scheduling.StickySessionWaitTimeout = 45 * time.Second
			cfg.Gateway.Scheduling.StickySessionMaxWaiting = 2
			svc := &OpenAIGatewayService{cfg: cfg, cache: cache, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{a, b}}, concurrencyService: NewConcurrencyService(concurrency)}
			scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
			req := OpenAIAccountScheduleRequest{Platform: PlatformOpenAI, SessionHash: "plus_sticky", StickyAccountID: 1, StickyWeighted: true, PreviousResponseCanMove: true}
			if mode == "previous" || mode == "previous_immovable" {
				req.PreviousResponseID = "resp_plus"
				req.PreviousResponseCanMove = mode != "previous_immovable"
				require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(context.Background(), 0, "resp_plus", 1, time.Hour))
			}
			if mode == "ttft" {
				ttft := 2000
				scheduler.stats.report(1, true, &ttft)
			}
			if mode == "excluded" {
				req.ExcludedIDs = map[int64]struct{}{1: {}}
			}
			result, decision, err := scheduler.Select(context.Background(), req)
			require.NoError(t, err)
			require.NotNil(t, result)
			want := int64(1)
			if mode == "excluded" {
				want = 2
			}
			require.Equal(t, want, result.Account.ID)
			if mode == "busy" {
				require.NotNil(t, result.WaitPlan)
				require.Equal(t, 45*time.Second, result.WaitPlan.Timeout)
			}
			if mode == "previous" || mode == "previous_immovable" {
				require.True(t, decision.StickyPreviousHit)
			}
			if result.ReleaseFunc != nil {
				result.ReleaseFunc()
			}
		})
	}
}

type plusUsageFallbackSettingRepo struct {
	*openAIAdvancedSchedulerSettingRepoStub
	fail bool
}

func (r *plusUsageFallbackSettingRepo) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	if r.fail {
		return nil, errors.New("batch unavailable")
	}
	return r.openAIAdvancedSchedulerSettingRepoStub.GetMultiple(ctx, keys)
}
func TestPlusUsageSchedulerSettingsBatchFallbackAndCache(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "batch", true: "fallback"}[fail], func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
			repo := &plusUsageFallbackSettingRepo{openAIAdvancedSchedulerSettingRepoStub: &openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyOpenAIPlusUsageSchedulerEnabled: "true"}}, fail: fail}
			svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{settingService: NewSettingService(repo, newSchedulerTestOpenAIWSV2Config())}}
			require.True(t, svc.isOpenAIPlusUsageSchedulerEnabled(context.Background()))
			repo.values[SettingKeyOpenAIPlusUsageSchedulerEnabled] = "false"
			require.True(t, svc.isOpenAIPlusUsageSchedulerEnabled(context.Background()), "runtime cache must retain value until invalidated")
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			require.False(t, svc.isOpenAIPlusUsageSchedulerEnabled(context.Background()))
			delete(repo.values, SettingKeyOpenAIPlusUsageSchedulerEnabled)
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			require.False(t, svc.isOpenAIPlusUsageSchedulerEnabled(context.Background()))
		})
	}
}
func TestPlusUsageSchedulerCompactAndPriorityTiers(t *testing.T) {
	plusUsageTestSettings(t, true)
	now := time.Now()
	a := plusUsageTestAccount(1, now, 4*time.Hour, 10)
	a.Extra["openai_compact_supported"] = true
	b := plusUsageTestAccount(2, now, time.Hour, 10)
	c := plusUsageTestAccount(3, now, 30*time.Minute, 10)
	c.Extra["openai_compact_supported"] = false
	d := plusUsageTestAccount(4, now, 20*time.Minute, 10)
	d.Extra["openai_compact_supported"] = false
	svc := &OpenAIGatewayService{cfg: newSchedulerTestSubscriptionPriorityConfig(), schedulerSnapshot: &SchedulerSnapshotService{}}
	scheduler := &defaultOpenAIAccountScheduler{service: svc, stats: newOpenAIAccountRuntimeStats()}
	plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), OpenAIAccountScheduleRequest{RequireCompact: true}, []*Account{&a, &b, &c, &d}, nil)
	var ids []int64
	for _, candidate := range plan.selectionOrder {
		ids = append(ids, candidate.account.ID)
	}
	require.Equal(t, []int64{1, 2, 4, 3}, ids, "compact known/unknown/retry tiers remain separate")
	a.Priority = 0
	b.Priority = 1
	items := []*Account{&a, &b}
	svc.orderOpenAIPlusUsageAccounts(context.Background(), items, false)
	require.Equal(t, int64(1), items[0].ID, "manual priority is not rewritten")
	require.Equal(t, 0, a.Priority)
	require.Equal(t, 1, b.Priority)
}
