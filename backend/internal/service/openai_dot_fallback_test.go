package service

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fallbackEnabledSettingRepo struct{ SettingRepository }

func (*fallbackEnabledSettingRepo) GetValue(context.Context, string) (string, error) {
	return "true", nil
}

func fallbackFixture(id int64, plan string, five, seven any, now time.Time) Account {
	return Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"plan_type": plan, "chatgpt_account_id": "fixture"}, Extra: map[string]any{"codex_5h_used_percent": five, "codex_7d_used_percent": seven, "codex_5h_reset_at": now.Add(time.Hour).Format(time.RFC3339), "codex_7d_reset_at": now.Add(24 * time.Hour).Format(time.RFC3339), "codex_usage_updated_at": now.Format(time.RFC3339)}}
}

func TestOpenAIDotFallbackNestedWeeklyAndPartialRecovery(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := fallbackFixture(1, "plus", 95.0, nil, now)
	delete(a.Extra, "codex_7d_used_percent")
	a.Extra["seven_day"] = map[string]any{"used_percent": 100.0}
	p := planDotFallback([]Account{a}, true, now)
	require.Nil(t, p.weighted5h)
	require.Equal(t, "7d_exhausted", p.reasons[1])
	a = fallbackFixture(1, "plus", nil, 20.0, now)
	b := fallbackFixture(2, "plus", 20.0, 20.0, now)
	for _, x := range []*Account{&a, &b} {
		x.Extra[OpenAIDotFallbackActiveKey] = true
		x.Extra[OpenAIDotFallbackReasonKey] = "5h_pool_pressure"
	}
	p = planDotFallback([]Account{a, b}, true, now)
	require.Equal(t, 20.0, *p.weighted5h)
	require.Equal(t, map[int64]string{1: "5h_pool_pressure"}, p.reasons)
}

func TestOpenAIDotManualCapturedOrdinaryCooldown(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			a := fallbackFixture(5346, "plus", 0.0, 100.0, now)
			a.Extra["openai_dot_enabled"] = true
			reset := now.Add(24*time.Hour + 758289*time.Microsecond)
			a.RateLimitResetAt = &reset
			require.True(t, a.IsRateLimited())
			plan := planDotFallback([]Account{a}, enabled, now)
			for k, v := range dotFallbackUpdates(&a, plan.reasons[a.ID], now) {
				a.Extra[k] = v
			}
			require.True(t, a.IsSchedulable())
			require.False(t, a.IsRateLimited())
			require.True(t, a.Extra["openai_dot_enabled"].(bool))
			require.False(t, a.IsOpenAIDotFallbackActive())
			require.Empty(t, dotFallbackUpdates(&a, "", now))
			s := &OpenAIGatewayService{}
			s.BlockAccountScheduling(&a, reset, "ordinary_quota")
			require.False(t, s.isOpenAIAccountRuntimeBlocked(&a))
			require.False(t, s.isOpenAIAccountRequestRuntimeBlocked(&a, "gpt-6-astra"))
			require.True(t, s.handleOpenAIDotSchedulingError(&a, 429, http.Header{}, nil, "gpt-6-astra"))
			require.True(t, s.isOpenAIAccountRequestRuntimeBlocked(&a, "gpt-6-astra"))
			later := reset.Add(time.Microsecond)
			a.RateLimitResetAt = &later
			require.True(t, a.IsRateLimited())
			require.Empty(t, dotFallbackUpdates(&a, "", now))
			a.RateLimitResetAt = &reset
			a.Extra["openai_dot_enabled"] = false
			require.True(t, a.IsRateLimited())
			require.False(t, a.IsSchedulable())
			a.Extra["openai_dot_enabled"] = true
			until := now.Add(time.Hour)
			a.TempUnschedulableUntil = &until
			require.False(t, a.IsSchedulable())
			a.TempUnschedulableUntil = nil
			a.OverloadUntil = &until
			require.False(t, a.IsSchedulable())
		})
	}
	a := fallbackFixture(1, "plus", 0.0, 99.0, now)
	a.Extra["openai_dot_enabled"] = true
	reset := now.Add(24 * time.Hour)
	a.RateLimitResetAt = &reset
	require.Empty(t, dotFallbackUpdates(&a, "", now))
	require.True(t, a.IsRateLimited(), "unproven cooldown stays blocking")
}

func TestOpenAIDotFallbackLateOrdinaryCooldown(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := fallbackFixture(1, "plus", 0.0, 100.0, now)
	for k, v := range dotFallbackUpdates(&a, "7d_exhausted", now) {
		a.Extra[k] = v
	}
	reset := now.Add(24 * time.Hour)
	a.RateLimitResetAt = &reset
	updates := dotFallbackUpdates(&a, "7d_exhausted", now)
	require.Equal(t, strconv.FormatInt(reset.UnixMicro(), 10), updates[OpenAIDotFallbackNormalResetKey])
}

func TestOpenAIDotFallbackRefreshOrdinaryQuotaWhileDot(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		t.Run(fmt.Sprint(exhausted), func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			payload := quotaRefreshPayload(now)
			if exhausted {
				payload = fmt.Sprintf(`{"rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_at":%d},"secondary_window":{"used_percent":100,"limit_window_seconds":604800,"reset_at":%d}}}`, now.Add(time.Hour).Unix(), now.Add(24*time.Hour).Unix())
			}
			quota, repo := newQuotaRefreshTestService(t, payload, http.StatusOK)
			a := repo.accounts[42]
			a.Status = StatusActive
			a.Schedulable = true
			a.Credentials["plan_type"] = "plus"
			a.Extra[OpenAIDotFallbackActiveKey] = true
			a.Extra[OpenAIDotFallbackReasonKey] = "7d_exhausted"
			a.Extra[OpenAIDotFallbackNormalResetKey] = strconv.FormatInt(a.RateLimitResetAt.UnixMicro(), 10)
			svc := &OpenAIQuotaAutoResetService{accountRepo: repo, quota: quota, settings: &SettingService{settingRepo: &fallbackEnabledSettingRepo{}}}
			require.NoError(t, svc.refreshDotFallbackQuota(context.Background(), a))
			require.Equal(t, 1, repo.writes)
			w := dotFallbackUsage(a, "7d", now)
			require.True(t, w.known)
			require.WithinDuration(t, now.Add(24*time.Hour), w.reset, time.Second)
			if exhausted {
				require.Equal(t, 100.0, w.used)
				require.NotNil(t, a.RateLimitResetAt)
			} else {
				require.Zero(t, w.used)
				require.Nil(t, a.RateLimitResetAt)
			}
			require.NoError(t, svc.refreshDotFallbackQuota(context.Background(), a))
			require.Equal(t, 1, repo.writes, "fresh observation must not query or write again")
		})
	}
}

func TestOpenAIDotFallbackUnknownSelectionsCountTowardHalf(t *testing.T) {
	now := time.Now()
	accounts := []Account{fallbackFixture(1, "plus", nil, 30.0, now), fallbackFixture(2, "plus", nil, 30.0, now), fallbackFixture(3, "plus", 95.0, 30.0, now), fallbackFixture(4, "plus", 95.0, 30.0, now)}
	for i := 0; i < 2; i++ {
		accounts[i].Extra[OpenAIDotFallbackActiveKey] = true
		accounts[i].Extra[OpenAIDotFallbackReasonKey] = "5h_pool_pressure"
	}
	require.Equal(t, map[int64]string{1: "5h_pool_pressure", 2: "5h_pool_pressure"}, planDotFallback(accounts, true, now).reasons)
}

func TestOpenAIDotFallbackPreservesWeeklyOnlyPanelScope(t *testing.T) {
	now := time.Now()
	a := fallbackFixture(1, "plus", 100.0, 20.0, now)
	a.Extra["codex_quota_usage_snapshot"] = map[string]any{"plan_type": "plus", "rate_limit": map[string]any{"primary_window": map[string]any{"limit_window_seconds": 604800.0}}}
	p := planDotFallback([]Account{a, fallbackFixture(2, "plus", 20.0, 20.0, now)}, true, now)
	require.Equal(t, 20.0, *p.weighted5h)
	require.Empty(t, p.reasons)
	a.Extra["codex_7d_used_percent"] = 100.0
	p = planDotFallback([]Account{a}, true, now)
	require.Equal(t, "7d_exhausted", p.reasons[1])
	a.Extra["codex_5h_window_minutes"] = 300.0
	require.True(t, dotFallbackUsage(&a, "5h", now).known, "contradictory observations stay unknown rather than claiming no window")
}

func TestOpenAIDotFallbackWeightedPool(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	// The panel weights Plus at 15 and Team at 70, not an account-count mean.
	pool := []Account{fallbackFixture(1, "plus", 100.0, 20.0, now), fallbackFixture(2, "team", 70.0, 20.0, now), fallbackFixture(3, "plus", 100.0, 100.0, now)}
	p := planDotFallback(pool, true, now)
	require.InDelta(t, (100.0*15+70.0*70)/85, *p.weighted5h, 0.000001)
	require.Equal(t, map[int64]string{3: "7d_exhausted"}, p.reasons)
	pool[1].Extra["codex_5h_used_percent"] = 81.0
	p = planDotFallback(pool, true, now)
	require.Equal(t, map[int64]string{1: "5h_pool_pressure", 3: "7d_exhausted"}, p.reasons)
	pool[0].Extra[OpenAIDotFallbackActiveKey] = true
	pool[0].Extra[OpenAIDotFallbackReasonKey] = "5h_pool_pressure"
	require.Equal(t, p.reasons, planDotFallback(pool, true, now).reasons, "switching channels must not lower the weighted sample")
}

func TestOpenAIDotFallbackStableHalfAndRecovery(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	pool := []Account{fallbackFixture(10, "plus", 90.0, 10.0, now), fallbackFixture(11, "plus", 91.0, 10.0, now), fallbackFixture(12, "plus", 92.0, 10.0, now)}
	p := planDotFallback(pool, true, now)
	require.Len(t, p.reasons, 2)
	for i := range pool {
		if p.reasons[pool[i].ID] != "" {
			pool[i].Extra[OpenAIDotFallbackActiveKey] = true
			pool[i].Extra[OpenAIDotFallbackReasonKey] = p.reasons[pool[i].ID]
		}
	}
	pool[0].Extra["codex_5h_used_percent"] = 100.0
	require.Equal(t, p.reasons, planDotFallback(pool, true, now).reasons, "retain selected accounts under continuing pressure")
	for i := range pool {
		pool[i].Extra["codex_5h_used_percent"] = 80.0
	}
	require.Empty(t, planDotFallback(pool, true, now).reasons, "strictly greater than 80 triggers")
	for i := range pool {
		pool[i].Extra["codex_5h_used_percent"] = 100.0
		pool[i].Extra["codex_5h_reset_at"] = now.Add(-time.Second).Format(time.RFC3339)
	}
	require.Empty(t, planDotFallback(pool, true, now).reasons)
}

func TestOpenAIDotFallbackUnknownAndManual(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := fallbackFixture(1, "plus", nil, nil, now)
	a.Extra[OpenAIDotFallbackActiveKey] = true
	a.Extra[OpenAIDotFallbackReasonKey] = "7d_exhausted"
	p := planDotFallback([]Account{a}, true, now)
	require.Equal(t, "7d_exhausted", p.reasons[1])
	a.Extra["openai_dot_fallback_until"] = now.Add(-time.Second).Format(time.RFC3339)
	require.Empty(t, planDotFallback([]Account{a}, true, now).reasons)
	a.Extra[OpenAIDotFallbackReasonKey] = "5h_pool_pressure"
	require.Equal(t, "5h_pool_pressure", planDotFallback([]Account{a}, true, now).reasons[1])
	require.Empty(t, planDotFallback([]Account{a}, false, now).reasons)
	a.Extra["openai_dot_enabled"] = true
	updates := dotFallbackUpdates(&a, "", now)
	require.NotContains(t, updates, "openai_dot_enabled")
	for k, v := range updates {
		a.Extra[k] = v
	}
	require.True(t, a.IsOpenAIDotEnabled())
	a.Extra["codex_7d_used_percent"] = 100.0
	require.Empty(t, planDotFallback([]Account{a}, true, now).reasons, "manual Dot is not managed")
}

func TestOpenAIDotFallbackEligibility(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, mutate := range []func(*Account){func(a *Account) { a.Status = "disabled" }, func(a *Account) { a.Schedulable = false }, func(a *Account) { a.Platform = "anthropic" }, func(a *Account) { a.Type = "apikey" }, func(a *Account) { a.Credentials["plan_type"] = "free" }, func(a *Account) { id := int64(99); a.ParentAccountID = &id }} {
		a := fallbackFixture(1, "plus", 100.0, 100.0, now)
		mutate(&a)
		require.Empty(t, planDotFallback([]Account{a}, true, now).reasons)
	}
	a := fallbackFixture(1, "plus", 100.0, 100.0, now)
	a.Extra["codex_7d_reset_at"] = now.Add(8 * 24 * time.Hour).Format(time.RFC3339)
	require.Empty(t, planDotFallback([]Account{a}, true, now).reasons)
}

func TestOpenAIDotFallbackCooldownIsolation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := fallbackFixture(1, "plus", 10.0, 100.0, now)
	reset := now.Add(24 * time.Hour)
	a.RateLimitResetAt = &reset
	require.False(t, a.IsSchedulable())
	updates := dotFallbackUpdates(&a, "7d_exhausted", now)
	require.Equal(t, strconv.FormatInt(reset.UnixMicro(), 10), updates[OpenAIDotFallbackNormalResetKey])
	for k, v := range updates {
		a.Extra[k] = v
	}
	require.True(t, a.IsSchedulable())
	require.False(t, a.IsRateLimited())
	s := &OpenAIGatewayService{}
	s.BlockAccountScheduling(&a, reset, "ordinary_quota")
	require.False(t, s.isOpenAIAccountRuntimeBlocked(&a))
	require.False(t, s.isOpenAIAccountRequestRuntimeBlocked(&a, "gpt-6-astra"))
	require.True(t, s.handleOpenAIDotSchedulingError(&a, http.StatusTooManyRequests, http.Header{}, nil, "gpt-6-astra"))
	require.True(t, s.isOpenAIAccountRuntimeBlocked(&a), "actual Dot 429 must still block")
	require.True(t, s.isOpenAIAccountRequestRuntimeBlocked(&a, "gpt-6-astra"))
	// Recovery of ordinary quota must not inherit the independent Dot cooldown.
	a.Extra[OpenAIDotFallbackActiveKey] = false
	a.RateLimitResetAt = nil
	s.ClearAccountSchedulingBlock(a.ID)
	require.False(t, s.isOpenAIAccountRuntimeBlocked(&a))
	require.False(t, s.isOpenAIAccountRequestRuntimeBlocked(&a, "gpt-6-astra"))
	a.Extra[OpenAIDotFallbackActiveKey] = true
	require.True(t, s.isOpenAIAccountRuntimeBlocked(&a), "a later Dot turn still observes its cooldown")
	other := reset.Add(time.Minute)
	a.RateLimitResetAt = &other
	require.False(t, a.IsSchedulable())
}

func TestOpenAIDotFallbackUpdatesIdempotent(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := fallbackFixture(1, "plus", 0.0, 100.0, now)
	changes := dotFallbackUpdates(&a, "7d_exhausted", now)
	require.Equal(t, now.Add(24*time.Hour).Format(time.RFC3339), changes["openai_dot_fallback_until"])
	for k, v := range changes {
		a.Extra[k] = v
	}
	require.Nil(t, dotFallbackUpdates(&a, "7d_exhausted", now.Add(time.Minute)))
	require.Equal(t, false, dotFallbackUpdates(&a, "", now)[OpenAIDotFallbackActiveKey])
}

type fallbackSnapshotRepo struct {
	AccountRepository
	writes int
}

func (r *fallbackSnapshotRepo) UpdateExtra(_ context.Context, _ int64, _ map[string]any) error {
	r.writes++
	return fmt.Errorf("fixture write rejected")
}

func TestOpenAIDotFallbackWriteFailurePreservesInMemoryState(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := fallbackFixture(1, "plus", 0.0, 100.0, now)
	repo := &fallbackSnapshotRepo{}
	s := &OpenAIQuotaAutoResetService{accountRepo: repo}
	pool := []Account{a}
	s.reconcileDotFallback(context.Background(), pool, true)
	require.Equal(t, 1, repo.writes)
	require.False(t, pool[0].IsOpenAIDotEnabled())
}
