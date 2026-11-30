package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

const MaxUsageCostWindows = 200
const MaxUsageCostWindowDuration = 31 * 24 * time.Hour

var ErrUsageWindowCostsUnsupported = errors.New("usage window cost aggregation is unavailable")
var usageWindowTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$`)

type UsageCostWindow struct {
	Key       string
	AccountID int64
	StartAt   time.Time
	EndAt     time.Time
}

type UsageWindowCost struct {
	Key       string  `json:"key"`
	TotalCost float64 `json:"total_cost"`
}

// Optional capability: existing UsageLogRepository implementations remain compatible.
type UsageWindowCostRepository interface {
	GetWindowCosts(context.Context, []UsageCostWindow) ([]UsageWindowCost, error)
}

func ParseUsageWindowTimestamp(value string) (time.Time, error) {
	if !usageWindowTimestamp.MatchString(value) {
		return time.Time{}, errors.New("timestamp must be RFC3339 with an explicit timezone and at most 9 fractional digits")
	}
	// time.Parse accepts zone offsets outside RFC3339's range.
	if value[len(value)-1] != 'Z' {
		zone := value[len(value)-6:]
		if zone[1:3] > "23" || zone[4:6] > "59" {
			return time.Time{}, errors.New("invalid timestamp timezone")
		}
	}
	return time.Parse(time.RFC3339Nano, value)
}

func ValidateUsageCostWindows(windows []UsageCostWindow) error {
	if len(windows) == 0 || len(windows) > MaxUsageCostWindows {
		return fmt.Errorf("windows must contain between 1 and %d entries", MaxUsageCostWindows)
	}
	seen := make(map[string]bool, len(windows))
	for _, window := range windows {
		if window.Key == "" || len(window.Key) > 128 || strings.TrimSpace(window.Key) != window.Key || strings.ContainsAny(window.Key, "\x00\r\n") || seen[window.Key] {
			return errors.New("window keys must be unique, nonempty strings of at most 128 bytes without surrounding whitespace or control delimiters")
		}
		seen[window.Key] = true
		if window.AccountID <= 0 {
			return errors.New("account_id must be positive")
		}
		if window.StartAt.IsZero() || window.EndAt.IsZero() || window.StartAt.Year() < 1 || window.EndAt.Year() > 9999 || window.EndAt.Before(window.StartAt) || window.EndAt.Sub(window.StartAt) > MaxUsageCostWindowDuration {
			return errors.New("window must be ordered and no longer than 31 days")
		}
	}
	return nil
}

func (s *UsageService) GetWindowCosts(ctx context.Context, windows []UsageCostWindow) ([]UsageWindowCost, error) {
	if err := ValidateUsageCostWindows(windows); err != nil {
		return nil, err
	}
	repo, ok := s.usageRepo.(UsageWindowCostRepository)
	if !ok {
		return nil, ErrUsageWindowCostsUnsupported
	}
	costs, err := repo.GetWindowCosts(ctx, windows)
	if err != nil {
		return nil, err
	}
	if len(costs) != len(windows) {
		return nil, errors.New("incomplete window costs")
	}
	expected := make(map[string]bool, len(windows))
	for _, window := range windows {
		expected[window.Key] = true
	}
	for _, cost := range costs {
		if !expected[cost.Key] || math.IsNaN(cost.TotalCost) || math.IsInf(cost.TotalCost, 0) || cost.TotalCost < 0 {
			return nil, errors.New("invalid window costs")
		}
		delete(expected, cost.Key)
	}
	return costs, nil
}
