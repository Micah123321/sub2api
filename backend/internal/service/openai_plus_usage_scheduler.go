package service

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

func (s *OpenAIGatewayService) isOpenAIPlusUsageSchedulerEnabled(ctx context.Context) bool {
	return s != nil && s.openAIAdvancedSchedulerRuntimeSettings(ctx).plusUsageSchedulerEnabled
}

// ShouldWaitForOpenAIPlusUsageSession preserves the existing account while a Plus session waits for capacity.
func (s *OpenAIGatewayService) ShouldWaitForOpenAIPlusUsageSession(ctx context.Context, account *Account) bool {
	return s.isOpenAIPlusUsageSchedulerEnabled(ctx) && isOpenAIPlusUsageAccount(account)
}

func isOpenAIPlusUsageAccount(a *Account) bool {
	return a != nil && a.IsOpenAIOAuth() && !a.IsShadow() && !a.IsOpenAIDotEnabled() && supportsOpenAIUsagePlan(openAIUsageAccountPlan(a))
}

// Match the panel: explicit credentials take precedence over older metadata.
func openAIUsageAccountPlan(a *Account) string {
	for _, source := range []map[string]any{a.Credentials, a.Extra} {
		for _, key := range [...]string{"plan_type", "chatgpt_plan_type", "subscription_tier", "subscription_type"} {
			if value, ok := source[key].(string); ok && strings.TrimSpace(value) != "" {
				return strings.ToLower(strings.TrimSpace(value))
			}
		}
	}
	return ""
}

func supportsOpenAIUsagePlan(plan string) bool {
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "plus", "team", "business":
		return true
	default:
		return false
	}
}

func openAIPlusUsageUpdatedAt(a *Account, now time.Time) (time.Time, bool) {
	if !isOpenAIPlusUsageAccount(a) {
		return time.Time{}, false
	}
	updated, err := parseTime(fmt.Sprint(a.Extra["codex_usage_updated_at"]))
	return updated, err == nil && !updated.After(now) && now.Sub(updated) < 8*time.Hour
}

// Only normalized windows are accepted. Relative resets require a valid collection time.
func openAIPlusUsageWindow(a *Account, window string, updated, now time.Time) (float64, time.Time, bool) {
	used, ok := resolveAccountExtraNumber(a.Extra, "codex_"+window+"_used_percent")
	if !ok || math.IsNaN(used) || math.IsInf(used, 0) || used < 0 || used > 100 {
		return 0, time.Time{}, false
	}
	var reset time.Time
	if raw, exists := a.Extra["codex_"+window+"_reset_at"]; exists {
		var err error
		reset, err = parseTime(fmt.Sprint(raw))
		if err != nil {
			return 0, time.Time{}, false
		}
	} else {
		seconds, valid := resolveAccountExtraNumber(a.Extra, "codex_"+window+"_reset_after_seconds")
		if !valid || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 || seconds > 7*24*3600 {
			return 0, time.Time{}, false
		}
		reset = updated.Add(time.Duration(seconds * float64(time.Second)))
	}
	if reset.After(now.Add(7 * 24 * time.Hour)) {
		return 0, time.Time{}, false
	}
	return used, reset, true
}

func openAIPlusUsageExhausted(a *Account, now time.Time) bool {
	updated, ok := openAIPlusUsageUpdatedAt(a, now)
	if !ok {
		return false
	}
	for _, window := range []string{"5h", "7d"} {
		used, reset, valid := openAIPlusUsageWindow(a, window, updated, now)
		if valid && used >= 100 && reset.After(now) {
			return true
		}
	}
	return false
}

type openAIPlusUsageRank struct {
	expiryBucket    int64
	zeroUsage       bool
	resetBucket     int64
	remainingBucket int
}

func openAIPlusUsageRanking(a *Account, now time.Time) (openAIPlusUsageRank, bool) {
	updated, ok := openAIPlusUsageUpdatedAt(a, now)
	if !ok || openAIPlusUsageExhausted(a, now) {
		return openAIPlusUsageRank{}, false
	}
	used, reset, ok := openAIPlusUsageWindow(a, "7d", updated, now)
	if !ok || !reset.After(now) {
		return openAIPlusUsageRank{}, false
	}
	expiryBucket := int64(math.MaxInt64)
	if expires, known := openAIPlusSchedulingExpiry(a, now); known {
		expiryBucket = (expires.Unix() + 8*3600) / 86400
	}
	return openAIPlusUsageRank{expiryBucket: expiryBucket, zeroUsage: used == 0, resetBucket: reset.Unix() / 300, remainingBucket: int(math.Floor((100 - used) / 5))}, true
}

// Reorder only eligible Plus slots within the existing hard tiers. Unknown accounts
// retain their positions, and stable ties preserve score/load/queue/LRU ordering.
func reorderOpenAIPlusUsage[T any](items []T, account func(T) *Account, now time.Time, requireCompact bool) {
	type tier struct{ priority, compact int }
	slots := make(map[tier][]int)
	ranks := make(map[int64]openAIPlusUsageRank)
	for i, item := range items {
		a := account(item)
		rank, ok := openAIPlusUsageRanking(a, now)
		if !ok {
			continue
		}
		key := tier{priority: a.Priority}
		if requireCompact {
			key.compact = openAICompactSupportTier(a)
		}
		slots[key] = append(slots[key], i)
		ranks[a.ID] = rank
	}
	for _, indexes := range slots {
		values := make([]T, len(indexes))
		for i, index := range indexes {
			values[i] = items[index]
		}
		sort.SliceStable(values, func(i, j int) bool {
			a, b := ranks[account(values[i]).ID], ranks[account(values[j]).ID]
			if a.expiryBucket != b.expiryBucket {
				return a.expiryBucket < b.expiryBucket
			}
			if a.zeroUsage != b.zeroUsage {
				return a.zeroUsage
			}
			if a.resetBucket != b.resetBucket {
				return a.resetBucket < b.resetBucket
			}
			return a.remainingBucket > b.remainingBucket
		})
		for i, index := range indexes {
			items[index] = values[i]
		}
	}
}

func (s *OpenAIGatewayService) orderOpenAIPlusUsageAccounts(ctx context.Context, accounts []*Account, requireCompact bool) {
	if s.isOpenAIPlusUsageSchedulerEnabled(ctx) {
		reorderOpenAIPlusUsage(accounts, func(a *Account) *Account { return a }, time.Now(), requireCompact)
	}
}

// Resolve retained response ownership before selecting a replacement. A response
// chain that cannot move must fail on its owner rather than lose upstream state.
func (s *OpenAIGatewayService) selectProtectedOpenAIPlusPrevious(ctx context.Context, req OpenAIAccountScheduleRequest) (*AccountSelectionResult, bool, error) {
	responseID := strings.TrimSpace(req.PreviousResponseID)
	if !s.isOpenAIPlusUsageSchedulerEnabled(ctx) || NormalizeOpenAICompatiblePlatform(req.Platform) != PlatformOpenAI || responseID == "" {
		return nil, false, nil
	}
	store := s.getOpenAIWSStateStore()
	if store == nil {
		return nil, false, nil
	}
	accountID, err := store.GetResponseAccount(ctx, derefGroupID(req.GroupID), responseID)
	if err != nil || accountID <= 0 {
		return nil, false, nil
	}
	var owner *Account
	if s.schedulerSnapshot != nil {
		owner, err = s.schedulerSnapshot.GetAccount(ctx, accountID)
	} else if s.accountRepo != nil {
		owner, err = s.accountRepo.GetByID(ctx, accountID)
	}
	if err != nil || !isOpenAIPlusUsageAccount(owner) {
		return nil, false, nil
	}
	if s.checkChannelPricingRestriction(ctx, req.GroupID, req.RequestedModel) {
		return nil, true, fmt.Errorf("%w: channel pricing restriction", ErrNoAvailableAccounts)
	}
	selection, err := s.selectAccountByPreviousResponseIDForCapability(ctx, req.GroupID, responseID, req.RequestedModel, req.ExcludedIDs, req.RequiredCapability, req.RequireCompact)
	if err != nil {
		return nil, true, err
	}
	if selection != nil && selection.Account != nil {
		// Retained Plus ownership must pass the production request and profit gates too.
		req.RequirePrivacySet = req.RequirePrivacySet || s.openAIGroupRequiresPrivacySet(ctx, req.GroupID)
		scheduler := &defaultOpenAIAccountScheduler{service: s}
		compatible := s.openAIAccountMatchesSchedulingGroup(selection.Account, req.GroupID) &&
			s.isOpenAIAccountTransportCompatible(selection.Account, req.RequiredTransport) &&
			scheduler.isAccountRequestCompatible(ctx, selection.Account, req)
		if compatible {
			return selection, true, nil
		}
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
	}
	if !req.PreviousResponseCanMove {
		return nil, true, fmt.Errorf("%w: previous_response_id is pinned to an unavailable Plus account", ErrNoAvailableAccounts)
	}
	return nil, true, nil
}

func (s *OpenAIGatewayService) isOpenAIPlusUsageBlocked(ctx context.Context, a *Account) bool {
	if a == nil || a.IsOpenAIDotEnabled() {
		return false
	}
	return s.isOpenAIPlusUsageSchedulerEnabled(ctx) && openAIPlusUsageExhausted(a, time.Now())
}
