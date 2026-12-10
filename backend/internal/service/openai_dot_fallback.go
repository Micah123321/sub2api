package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const SettingKeyOpenAIDotFallbackEnabled = "openai_dot_fallback_enabled"
const OpenAIDotFallbackActiveKey = "openai_dot_fallback_active"
const OpenAIDotFallbackReasonKey = "openai_dot_fallback_reason"
const OpenAIDotFallbackNormalResetKey = "openai_dot_fallback_normal_reset_at"
const dotFallbackCheckedKey = "openai_dot_fallback_checked_at"

func (s *OpenAIGatewayService) blockDotQuotaScheduling(a *Account, until time.Time) {
	if s == nil || a == nil {
		return
	}
	for {
		value, loaded := s.openaiDotQuotaBlockUntil.LoadOrStore(a.ID, until)
		if !loaded {
			return
		}
		old, ok := value.(time.Time)
		if ok && !until.After(old) {
			return
		}
		if s.openaiDotQuotaBlockUntil.CompareAndSwap(a.ID, value, until) {
			return
		}
	}
}
func (s *OpenAIGatewayService) isDotQuotaSchedulingBlocked(a *Account) bool {
	if s == nil || !a.IsOpenAIDotEnabled() {
		return false
	}
	value, ok := s.openaiDotQuotaBlockUntil.Load(a.ID)
	if !ok {
		return false
	}
	until, ok := value.(time.Time)
	if ok && time.Now().Before(until) {
		return true
	}
	s.openaiDotQuotaBlockUntil.CompareAndDelete(a.ID, value)
	return false
}

func (a *Account) IsOpenAIDotFallbackActive() bool {
	if a == nil || !a.IsOpenAIOAuth() || a.IsShadow() || a.IsOpenAIPersonalAccessToken() || a.IsOpenAIAgentIdentity() {
		return false
	}
	enabled, _ := a.Extra[OpenAIDotFallbackActiveKey].(bool)
	return enabled
}

// Match only the ordinary quota cooldown captured on entry. A later Dot 429
// with a different deadline must continue blocking the account.
func (a *Account) ignoresDotFallbackNormalRateLimit() bool {
	return a.IsOpenAIDotEnabled() && a.RateLimitResetAt != nil &&
		fmt.Sprint(a.Extra[OpenAIDotFallbackNormalResetKey]) == strconv.FormatInt(a.RateLimitResetAt.UnixMicro(), 10)
}

func (s *OpenAIQuotaAutoResetService) dotFallbackEnabled(ctx context.Context) (bool, error) {
	if s.settings == nil || s.settings.settingRepo == nil {
		return false, nil
	}
	value, err := s.settings.settingRepo.GetValue(ctx, SettingKeyOpenAIDotFallbackEnabled)
	if errors.Is(err, ErrSettingNotFound) {
		return false, nil
	}
	return strings.EqualFold(strings.TrimSpace(value), "true"), err
}

type dotFallbackWindow struct {
	used  float64
	reset time.Time
	known bool
}

// Keep the same observation precedence and reset semantics as the Plus/Team
// panel's currentCodexUsage; explicit null means unknown, never zero.
// Match the live panel's confirmed absence of a Plus five-hour window.
func dotFallbackNoFiveHour(a *Account) bool {
	if openAIUsageAccountPlan(a) != "plus" {
		return false
	}
	snapshot, ok := a.Extra["codex_quota_usage_snapshot"].(map[string]any)
	if !ok {
		return false
	}
	if plan := snapshot["plan_type"]; plan != nil && plan != "" && plan != "plus" {
		return false
	}
	limits, ok := snapshot["rate_limit"].(map[string]any)
	if !ok {
		return false
	}
	durations := map[float64]bool{}
	for _, key := range []string{"primary_window", "secondary_window"} {
		if limits[key] == nil {
			continue
		}
		slot, ok := limits[key].(map[string]any)
		if !ok {
			return false
		}
		seconds, ok := resolveAccountExtraNumber(slot, "limit_window_seconds")
		if !ok || (seconds != 18000 && seconds != 604800 && seconds != 2592000) || durations[seconds] {
			return false
		}
		durations[seconds] = true
	}
	observed, _ := resolveAccountExtraNumber(a.Extra, "codex_5h_window_minutes")
	return len(durations) > 0 && !durations[18000] && observed != 300
}

func dotFallbackUsage(a *Account, window string, now time.Time) dotFallbackWindow {
	if window == "5h" && dotFallbackNoFiveHour(a) {
		return dotFallbackWindow{}
	}
	prefix := "codex_" + window
	alternate := "primary"
	if window == "7d" {
		alternate = "secondary"
	}
	w := dotFallbackWindow{}
	if raw, exists := a.Extra[prefix+"_used_percent"]; !exists || raw != nil {
		keys := []string{prefix + "_used_percent", "codex_" + alternate + "_used_percent"}
		if window == "5h" {
			keys = append(keys, "five_hour_used_percent")
		} else {
			keys = append(keys, "seven_day_used_percent", "usage_7d_percent")
		}
		for _, source := range []map[string]any{a.Extra, a.Credentials} {
			for _, key := range keys {
				if n, ok := resolveAccountExtraNumber(source, key); ok && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 {
					w.used = n
					w.known = true
					break
				}
			}
			if w.known {
				break
			}
		}
		if !w.known && window == "7d" {
			for _, source := range []map[string]any{a.Extra, a.Credentials} {
				for _, key := range []string{"seven_day", "7d", "codex_7d"} {
					if nested, ok := source[key].(map[string]any); ok {
						for _, field := range []string{"used_percent", "usage_percent", "percent", "utilization"} {
							if n, ok := resolveAccountExtraNumber(nested, field); ok && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 {
								w.used = n
								w.known = true
								break
							}
						}
					}
					if w.known {
						break
					}
				}
				if w.known {
					break
				}
			}
		}
		if !w.known {
			legacy := "session_window_utilization"
			if window == "7d" {
				legacy = "passive_usage_7d_utilization"
			}
			if n, ok := resolveAccountExtraNumber(a.Extra, legacy); ok && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 {
				if n > 0 && n <= 1 {
					n *= 100
				}
				w.used = n
				w.known = true
			}
		}
	}
	if raw, exists := a.Extra[prefix+"_reset_at"]; !exists || raw != nil {
		for _, source := range []map[string]any{a.Extra, a.Credentials} {
			if t, err := parseTime(fmt.Sprint(source[prefix+"_reset_at"])); err == nil {
				w.reset = t
				break
			}
		}
		if w.reset.IsZero() {
			observed, err := parseTime(fmt.Sprint(a.Extra["codex_usage_updated_at"]))
			if err == nil {
				for _, key := range []string{prefix + "_reset_after_seconds", "codex_" + alternate + "_reset_after_seconds"} {
					if n, ok := resolveAccountExtraNumber(a.Extra, key); ok && n >= 0 && n <= 365*24*3600 {
						w.reset = observed.Add(time.Duration(n * float64(time.Second)))
						break
					}
				}
			}
		}
	}
	if w.known && !w.reset.IsZero() && !now.Before(w.reset) {
		w.used = 0
	}
	return w
}

func dotFallbackPanelAccount(a *Account, now time.Time) bool {
	if a == nil || !a.IsOpenAIOAuth() || a.IsShadow() || !supportsOpenAIUsagePlan(openAIUsageAccountPlan(a)) {
		return false
	}
	return openAIUsageAccountPlan(a) != "plus" || !dotFallbackUsage(a, "7d", now).reset.After(now.Add(7*24*time.Hour))
}

func dotFallbackEligible(a *Account, now time.Time) bool {
	return dotFallbackPanelAccount(a, now) && !a.IsOpenAIPersonalAccessToken() && !a.IsOpenAIAgentIdentity() && a.IsActive() && a.Schedulable &&
		!(a.AutoPauseOnExpired && a.ExpiresAt != nil && !now.Before(*a.ExpiresAt))
}

type dotFallbackPlan struct {
	reasons    map[int64]string
	weighted5h *float64
}

func planDotFallback(accounts []Account, enabled bool, now time.Time) dotFallbackPlan {
	p := dotFallbackPlan{reasons: map[int64]string{}}
	if !enabled {
		return p
	}
	var total, capacity float64
	for i := range accounts {
		a := &accounts[i]
		if !dotFallbackPanelAccount(a, now) {
			continue
		}
		five, seven := dotFallbackUsage(a, "5h", now), dotFallbackUsage(a, "7d", now)
		if !five.known || (seven.known && seven.used >= 100) {
			continue
		}
		weight := 15.0
		if plan := openAIUsageAccountPlan(a); plan == "team" || plan == "business" {
			weight = 70
		}
		total += five.used * weight
		capacity += weight
	}
	if capacity > 0 {
		v := total / capacity
		p.weighted5h = &v
	}
	candidates := make([]*Account, 0, len(accounts))
	retainedUnknown := 0
	for i := range accounts {
		a := &accounts[i]
		if !dotFallbackEligible(a, now) {
			continue
		}
		manual, _ := a.Extra["openai_dot_enabled"].(bool)
		if manual {
			continue
		}
		five, seven := dotFallbackUsage(a, "5h", now), dotFallbackUsage(a, "7d", now)
		oldReason, _ := a.Extra[OpenAIDotFallbackReasonKey].(string)
		if seven.known && seven.used >= 100 {
			p.reasons[a.ID] = "7d_exhausted"
			continue
		}
		if a.IsOpenAIDotFallbackActive() && oldReason == "7d_exhausted" && !seven.known {
			until, err := parseTime(fmt.Sprint(a.Extra["openai_dot_fallback_until"]))
			if err != nil || now.Before(until) {
				p.reasons[a.ID] = oldReason
				continue
			}
		}
		if a.IsOpenAIDotFallbackActive() && oldReason == "5h_pool_pressure" && !five.known {
			retainedUnknown++
			p.reasons[a.ID] = oldReason
			continue
		}
		if five.known {
			candidates = append(candidates, a)
		}
	}
	if p.weighted5h == nil {
		for _, a := range candidates {
			if a.IsOpenAIDotFallbackActive() && a.Extra[OpenAIDotFallbackReasonKey] == "5h_pool_pressure" {
				p.reasons[a.ID] = "5h_pool_pressure"
			}
		}
		return p
	}
	if *p.weighted5h <= 80 {
		return p
	}
	sort.Slice(candidates, func(i, j int) bool {
		ai, aj := candidates[i], candidates[j]
		oldI := ai.IsOpenAIDotFallbackActive() && ai.Extra[OpenAIDotFallbackReasonKey] == "5h_pool_pressure"
		oldJ := aj.IsOpenAIDotFallbackActive() && aj.Extra[OpenAIDotFallbackReasonKey] == "5h_pool_pressure"
		if oldI != oldJ {
			return oldI
		}
		ui, uj := dotFallbackUsage(ai, "5h", now).used, dotFallbackUsage(aj, "5h", now).used
		if ui != uj {
			return ui > uj
		}
		return ai.ID < aj.ID
	})
	remaining := max(0, (len(candidates)+retainedUnknown+1)/2-retainedUnknown)
	for _, a := range candidates[:remaining] {
		p.reasons[a.ID] = "5h_pool_pressure"
	}
	return p
}

func dotFallbackUpdates(a *Account, reason string, now time.Time) map[string]any {
	// Manual Dot needs the same ordinary-cooldown capture even when automatic
	// fallback is disabled. Preserve the underlying deadline for switching back.
	manual, _ := a.Extra["openai_dot_enabled"].(bool)
	if manual && a.IsOpenAIDotEnabled() {
		updates := map[string]any{}
		if a.IsOpenAIDotFallbackActive() || a.Extra[OpenAIDotFallbackReasonKey] != nil && a.Extra[OpenAIDotFallbackReasonKey] != "" {
			updates[OpenAIDotFallbackActiveKey] = false
			updates[OpenAIDotFallbackReasonKey] = ""
			updates["openai_dot_fallback_until"] = nil
		}
		if a.RateLimitResetAt != nil && now.Before(*a.RateLimitResetAt) && a.Extra[OpenAIDotFallbackNormalResetKey] == nil {
			for _, window := range []string{"5h", "7d"} {
				w := dotFallbackUsage(a, window, now)
				delta := a.RateLimitResetAt.Sub(w.reset)
				if w.known && w.used >= 100 && !w.reset.IsZero() && delta >= -5*time.Second && delta <= 5*time.Second {
					updates[OpenAIDotFallbackNormalResetKey] = strconv.FormatInt(a.RateLimitResetAt.UnixMicro(), 10)
					break
				}
			}
		}
		return updates
	}
	active := reason != ""
	oldReason, _ := a.Extra[OpenAIDotFallbackReasonKey].(string)
	if a.IsOpenAIDotFallbackActive() == active && oldReason == reason {
		if active && a.RateLimitResetAt != nil && now.Before(*a.RateLimitResetAt) && a.Extra[OpenAIDotFallbackNormalResetKey] == nil {
			for _, window := range []string{"5h", "7d"} {
				w := dotFallbackUsage(a, window, now)
				delta := a.RateLimitResetAt.Sub(w.reset)
				if w.known && w.used >= 100 && !w.reset.IsZero() && delta >= -5*time.Second && delta <= 5*time.Second {
					return map[string]any{OpenAIDotFallbackNormalResetKey: strconv.FormatInt(a.RateLimitResetAt.UnixMicro(), 10)}
				}
			}
		}
		return nil
	}
	updates := map[string]any{OpenAIDotFallbackActiveKey: active, OpenAIDotFallbackReasonKey: reason, "openai_dot_fallback_changed_at": now.UTC().Format(time.RFC3339), "openai_dot_fallback_until": nil}
	if !active {
		updates[OpenAIDotFallbackNormalResetKey] = nil
		return updates
	}
	if reason == "7d_exhausted" {
		if reset := dotFallbackUsage(a, "7d", now).reset; !reset.IsZero() {
			updates["openai_dot_fallback_until"] = reset.UTC().Format(time.RFC3339)
		}
	}
	if !a.IsOpenAIDotFallbackActive() {
		updates[OpenAIDotFallbackNormalResetKey] = nil
		if a.RateLimitResetAt != nil && now.Before(*a.RateLimitResetAt) {
			for _, window := range []string{"5h", "7d"} {
				w := dotFallbackUsage(a, window, now)
				delta := a.RateLimitResetAt.Sub(w.reset)
				if w.known && w.used >= 100 && !w.reset.IsZero() && delta >= -5*time.Second && delta <= 5*time.Second {
					updates[OpenAIDotFallbackNormalResetKey] = strconv.FormatInt(a.RateLimitResetAt.UnixMicro(), 10)
					break
				}
			}
		}
	}
	return updates
}

func (s *OpenAIQuotaAutoResetService) reconcileDotFallback(ctx context.Context, accounts []Account, enabled bool) {
	now := time.Now()
	plan := planDotFallback(accounts, enabled, now)
	for i := range accounts {
		a := &accounts[i]
		updates := dotFallbackUpdates(a, plan.reasons[a.ID], now)
		if len(updates) == 0 {
			continue
		}
		if err := s.accountRepo.UpdateExtra(ctx, a.ID, updates); err != nil {
			slog.Warn("openai_dot_fallback_update_failed", "account_id", a.ID, "error", err)
			continue
		}
		if a.Extra == nil {
			a.Extra = map[string]any{}
		}
		for k, v := range updates {
			a.Extra[k] = v
		}
	}
}

// This only reads ordinary quota and updates its snapshot. It never redeems
// credits, and remains active after switching the request channel to Dot.
func (s *OpenAIQuotaAutoResetService) refreshDotFallbackQuota(ctx context.Context, a *Account) error {
	now := time.Now()
	enabled, err := s.dotFallbackEnabled(ctx)
	if err != nil || !enabled || !dotFallbackEligible(a, now) {
		return err
	}
	for _, key := range []string{"codex_usage_updated_at", dotFallbackCheckedKey} {
		if t, e := parseTime(fmt.Sprint(a.Extra[key])); e == nil && !t.After(now) && now.Sub(t) < 5*time.Minute {
			return nil
		}
	}
	if err := s.accountRepo.UpdateExtra(ctx, a.ID, map[string]any{dotFallbackCheckedKey: now.UTC().Format(time.RFC3339)}); err != nil {
		return err
	}
	observed, err := s.accountRepo.GetByID(ctx, a.ID)
	if err != nil || observed == nil {
		return err
	}
	usage, err := s.quota.QueryUsage(ctx, a.ID)
	if err != nil || usage == nil {
		return err
	}
	updates, _, quotaAvailable := buildOpenAIQuotaRefreshUpdates(observed, usage, time.Now())
	if len(updates) == 0 {
		return nil
	}
	repo, ok := s.accountRepo.(openAIQuotaRefreshRepository)
	if !ok {
		return fmt.Errorf("Dot quota observation requires atomic snapshot persistence")
	}
	clearOrdinaryCooldown := quotaAvailable && observed.ignoresDotFallbackNormalRateLimit()
	persisted, err := repo.PersistOpenAIQuotaRefreshIfUnchanged(ctx, observed, updates, clearOrdinaryCooldown)
	if err != nil || !persisted {
		return err
	}
	if clearOrdinaryCooldown {
		a.RateLimitResetAt = nil
		a.RateLimitedAt = nil
	}
	if a.Extra == nil {
		a.Extra = map[string]any{}
	}
	for k, v := range updates {
		a.Extra[k] = v
	}
	return nil
}
