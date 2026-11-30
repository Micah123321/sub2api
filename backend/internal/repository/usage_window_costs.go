package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func buildUsageWindowCostsQuery(windows []service.UsageCostWindow) (string, []any) {
	values := make([]string, 0, len(windows))
	args := make([]any, 0, 4*len(windows))
	for _, window := range windows {
		index := len(args)
		values = append(values, fmt.Sprintf("($%d::text, $%d::bigint, $%d::timestamptz, $%d::timestamptz)", index+1, index+2, index+3, index+4))
		// PostgreSQL stores microseconds. Round inward so sub-microsecond bounds
		// preserve inclusive comparisons instead of widening either edge.
		start := window.StartAt.Truncate(time.Microsecond)
		if start.Before(window.StartAt) {
			start = start.Add(time.Microsecond)
		}
		end := window.EndAt.Truncate(time.Microsecond)
		args = append(args, window.Key, window.AccountID, start, end)
	}
	query := `WITH windows(key, account_id, start_at, end_at) AS (VALUES ` + strings.Join(values, ", ") + `)
 SELECT w.key, COALESCE(SUM(ul.total_cost), 0) AS total_cost,
  COALESCE(BOOL_OR(ul.id IS NOT NULL AND (ul.total_cost IS NULL OR ul.total_cost < 0 OR ul.total_cost::text IN ('NaN', 'Infinity', '-Infinity'))), false) AS invalid_cost
 FROM windows w
 LEFT JOIN usage_logs ul ON ul.account_id = w.account_id
  AND ul.created_at >= w.start_at AND ul.created_at <= w.end_at
 GROUP BY w.key`
	return query, args
}

func (r *usageLogRepository) GetWindowCosts(ctx context.Context, windows []service.UsageCostWindow) ([]service.UsageWindowCost, error) {
	if err := service.ValidateUsageCostWindows(windows); err != nil {
		return nil, err
	}
	query, args := buildUsageWindowCostsQuery(windows)
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	costs := make(map[string]float64, len(windows))
	expected := make(map[string]bool, len(windows))
	for _, window := range windows {
		expected[window.Key] = true
	}
	for rows.Next() {
		var cost service.UsageWindowCost
		var invalid bool
		if err := rows.Scan(&cost.Key, &cost.TotalCost, &invalid); err != nil {
			return nil, err
		}
		_, duplicate := costs[cost.Key]
		if invalid || duplicate || !expected[cost.Key] || cost.TotalCost < 0 || math.IsNaN(cost.TotalCost) || math.IsInf(cost.TotalCost, 0) {
			return nil, errors.New("invalid usage window aggregate")
		}
		costs[cost.Key] = cost.TotalCost
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(costs) != len(windows) {
		return nil, errors.New("incomplete usage window aggregates")
	}
	result := make([]service.UsageWindowCost, 0, len(windows))
	for _, window := range windows {
		result = append(result, service.UsageWindowCost{Key: window.Key, TotalCost: costs[window.Key]})
	}
	return result, nil
}
