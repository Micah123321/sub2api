package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Presence is kept separately to preserve the existing public JSON/Go types.
// A missing or null percent/boolean must never become evidence of recovery.
func (w *OpenAIRateLimitWindow) UnmarshalJSON(data []byte) error {
	type plain OpenAIRateLimitWindow
	var value plain
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	var fields struct {
		UsedPercent *float64 `json:"used_percent"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*w = OpenAIRateLimitWindow(value)
	w.usedPercentPresent = fields.UsedPercent != nil
	return nil
}

func (r *OpenAIRateLimit) UnmarshalJSON(data []byte) error {
	type plain OpenAIRateLimit
	var value plain
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	var fields struct {
		Allowed      *bool `json:"allowed"`
		LimitReached *bool `json:"limit_reached"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*r = OpenAIRateLimit(value)
	r.allowedPresent = fields.Allowed != nil
	r.limitReachedPresent = fields.LimitReached != nil
	return nil
}

// OpenAIQuotaRefreshResult keeps the query payload and both legacy cache flags.
// Warnings describe a successful read whose local synchronization was partial.
type OpenAIQuotaRefreshResult struct {
	OpenAIQuotaUsage
	CachePersisted         bool   `json:"cache_persisted"`
	CreditsCachePersisted  bool   `json:"credits_cache_persisted"`
	UsageSnapshotPersisted bool   `json:"usage_snapshot_persisted"`
	RateLimitCleared       bool   `json:"rate_limit_cleared"`
	WarningCode            string `json:"warning_code,omitempty"`
}

// This optional repository capability avoids expanding AccountRepository and
// ensures no caller can fall back to an unconditional extra write or clear.
type openAIQuotaRefreshRepository interface {
	PersistOpenAIQuotaRefreshIfUnchanged(context.Context, *Account, map[string]any, bool) (bool, error)
}

// RefreshQuota reads upstream and atomically applies its observation. In
// particular, it never notifies the automatic credit consumer.
func (s *OpenAIQuotaService) RefreshQuota(ctx context.Context, accountID int64) (*OpenAIQuotaRefreshResult, error) {
	if s == nil || s.accountRepo == nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "OPENAI_QUOTA_NOT_CONFIGURED", "openai quota service is not configured")
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if account == nil {
		return nil, ErrAccountNotFound
	}
	// Capture BEFORE QueryUsage; token rotation or any concurrent writer makes
	// this observation stale. No preliminary UpdateExtra may advance its version.
	observed := *account
	observed.RateLimitedAt = cloneQuotaRefreshTime(account.RateLimitedAt)
	observed.RateLimitResetAt = cloneQuotaRefreshTime(account.RateLimitResetAt)
	usage, err := s.QueryUsage(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if usage == nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_QUOTA_EMPTY_USAGE", "openai quota query returned an empty result")
	}
	result := &OpenAIQuotaRefreshResult{OpenAIQuotaUsage: *usage}
	repo, ok := s.accountRepo.(openAIQuotaRefreshRepository)
	if !ok {
		result.WarningCode = "OPENAI_QUOTA_REFRESH_PERSIST_UNSUPPORTED"
		return result, nil
	}
	now := time.Now()
	updates, complete, available := buildOpenAIQuotaRefreshUpdates(&observed, usage, now)
	resetCreditsValid := usage.RateLimitResetCredits != nil && usage.RateLimitResetCredits.AvailableCount >= 0 &&
		(usage.RateLimitResetCredits.AvailableCount == 0 || len(usage.RateLimitResetCredits.Credits) > 0)
	if resetCreditsValid {
		updates[openaiQuotaResetCreditsKey] = usage.RateLimitResetCredits
	}
	updates[openaiQuotaCreditsKey] = openAICreditsSnapshot{Credits: usage.Credits, FetchedAt: usage.FetchedAt}
	clear := available && !observed.IsShadow() && observed.RateLimitedAt != nil &&
		observed.RateLimitResetAt != nil && observed.RateLimitResetAt.After(now)
	persisted, err := repo.PersistOpenAIQuotaRefreshIfUnchanged(ctx, &observed, updates, clear)
	if err != nil {
		slog.Warn("openai_quota_refresh_persist_failed", "account_id", accountID, "error", err)
		result.WarningCode = "OPENAI_QUOTA_REFRESH_WRITE_FAILED"
		return result, nil
	}
	if !persisted {
		result.WarningCode = "OPENAI_QUOTA_REFRESH_STALE"
		return result, nil
	}
	result.CachePersisted = resetCreditsValid
	result.CreditsCachePersisted = true
	result.UsageSnapshotPersisted = complete
	result.RateLimitCleared = clear
	if !complete {
		result.WarningCode = "OPENAI_QUOTA_REFRESH_USAGE_INCOMPLETE"
	} else if limits := quotaRefreshRateLimit(&observed, usage); limits == nil || !limits.allowedPresent || !limits.limitReachedPresent {
		result.WarningCode = "OPENAI_QUOTA_REFRESH_RECOVERY_UNCONFIRMED"
	} else if !resetCreditsValid {
		result.WarningCode = "OPENAI_QUOTA_RESET_CREDITS_REFRESH_FAILED"
	}
	return result, nil
}

func cloneQuotaRefreshTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// Windows are identified by their actual duration, never their slot order.
// A complete observation has at least one window and validates every present
// window; unused slots do not imply an incomplete upstream response.
func buildOpenAIQuotaRefreshUpdates(account *Account, usage *OpenAIQuotaUsage, now time.Time) (map[string]any, bool, bool) {
	updates := make(map[string]any)
	limits := quotaRefreshRateLimit(account, usage)
	if limits == nil {
		return updates, false, false
	}
	fetchedAt := time.Unix(usage.FetchedAt, 0)
	if usage.FetchedAt <= 0 || fetchedAt.After(now) {
		return updates, false, false
	}
	valid := true
	available := limits.allowedPresent && limits.Allowed && limits.limitReachedPresent && !limits.LimitReached
	seen := make(map[string]bool, 2)
	for _, window := range []*OpenAIRateLimitWindow{limits.PrimaryWindow, limits.SecondaryWindow} {
		if window == nil {
			continue
		}
		prefix := ""
		switch window.LimitWindowSeconds {
		case 5 * 60 * 60:
			prefix = "codex_5h_"
		case 7 * 24 * 60 * 60:
			prefix = "codex_7d_"
		case 30 * 24 * 60 * 60:
			prefix = "codex_30d_"
		default:
			valid = false
			continue
		}
		if seen[prefix] {
			valid = false
			continue
		}
		seen[prefix] = true
		reset, ok := openAIQuotaRefreshWindowReset(window, fetchedAt, now)
		if !window.usedPercentPresent || math.IsNaN(window.UsedPercent) || math.IsInf(window.UsedPercent, 0) ||
			window.UsedPercent < 0 || window.UsedPercent > 100 || !ok {
			valid = false
			continue
		}
		updates[prefix+"used_percent"] = window.UsedPercent
		updates[prefix+"window_minutes"] = window.LimitWindowSeconds / 60
		updates[prefix+"reset_at"] = reset.UTC().Format(time.RFC3339)
		updates[prefix+"reset_after_seconds"] = reset.Unix() - fetchedAt.Unix()
		available = available && window.UsedPercent < 100
	}
	complete := valid && len(seen) > 0
	if complete {
		// Canonical windows replace the raw slot cache, whose slot meaning may have changed.
		for _, prefix := range []string{"codex_primary_", "codex_secondary_"} {
			for _, suffix := range []string{"used_percent", "window_minutes", "reset_at", "reset_after_seconds"} {
				updates[prefix+suffix] = nil
			}
		}
		// Null absent canonical windows so old exhaustion cannot survive a plan change.
		for _, prefix := range []string{"codex_5h_", "codex_7d_", "codex_30d_"} {
			if !seen[prefix] {
				for _, suffix := range []string{"used_percent", "window_minutes", "reset_at", "reset_after_seconds"} {
					updates[prefix+suffix] = nil
				}
			}
		}
		rateLimit := map[string]any{
			"primary_window":   limits.PrimaryWindow,
			"secondary_window": limits.SecondaryWindow,
		}
		if limits.allowedPresent {
			rateLimit["allowed"] = limits.Allowed
		}
		if limits.limitReachedPresent {
			rateLimit["limit_reached"] = limits.LimitReached
		}
		updates["codex_quota_usage_snapshot"] = map[string]any{
			"plan_type":  usage.PlanType,
			"rate_limit": rateLimit,
			"fetched_at": usage.FetchedAt,
		}
		updates["codex_usage_updated_at"] = fetchedAt.UTC().Format(time.RFC3339)
	}
	return updates, complete, complete && available
}

func quotaRefreshRateLimit(account *Account, usage *OpenAIQuotaUsage) *OpenAIRateLimit {
	if !account.IsShadow() {
		return usage.RateLimit
	}
	for _, additional := range usage.AdditionalRateLimits {
		if additional.MeteredFeature == "codex_bengalfox" {
			return additional.RateLimit
		}
	}
	return nil
}

func openAIQuotaRefreshWindowReset(window *OpenAIRateLimitWindow, fetchedAt, now time.Time) (time.Time, bool) {
	// An explicit absolute boundary is authoritative; do not mask an expired
	// boundary with a relative value or extend it by the credit-detail latency.
	if window.ResetAt != 0 {
		reset := time.Unix(window.ResetAt, 0)
		return reset, window.ResetAt > 0 && reset.After(now) && reset.Year() <= 9999 &&
			!reset.After(fetchedAt.Add(time.Duration(window.LimitWindowSeconds)*time.Second))
	}
	if window.ResetAfterSeconds <= 0 || window.ResetAfterSeconds > window.LimitWindowSeconds {
		return time.Time{}, false
	}
	reset := fetchedAt.Add(time.Duration(window.ResetAfterSeconds) * time.Second)
	return reset, reset.After(now)
}
