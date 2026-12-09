package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// Both windows share one snapshot and are [start, now). Historical Responses
// rows are deliberately excluded even if the account now has Dot enabled.
const openAIDotWindowUsageQuery = `
	SELECT account_id,
		COUNT(*) FILTER (WHERE created_at >= $2),
		COALESCE(SUM(input_tokens) FILTER (WHERE created_at >= $2), 0),
		COALESCE(SUM(output_tokens) FILTER (WHERE created_at >= $2), 0),
		COALESCE(SUM((COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1))) FILTER (WHERE created_at >= $2), 0),
		COUNT(*),
		COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(output_tokens), 0),
		COALESCE(SUM((COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1))), 0)
	FROM usage_logs
	WHERE account_id = ANY($1::bigint[])
		AND upstream_endpoint = '/grpc'
		AND created_at >= $3 AND created_at < $4
	GROUP BY account_id
`

func (r *usageLogRepository) GetOpenAIDotWindowUsage(ctx context.Context, accountIDs []int64, now time.Time) (map[int64]service.OpenAIDotAccountUsage, error) {
	if len(accountIDs) > service.OpenAIDotUsageBatchLimit {
		return nil, fmt.Errorf("Dot usage batch exceeds %d account IDs", service.OpenAIDotUsageBatchLimit)
	}
	result := make(map[int64]service.OpenAIDotAccountUsage, len(accountIDs))
	for _, id := range accountIDs {
		if id <= 0 {
			return nil, fmt.Errorf("Dot usage account IDs must be positive")
		}
		result[id] = service.OpenAIDotAccountUsage{}
	}
	if len(accountIDs) == 0 {
		return result, nil
	}
	rows, err := r.sql.QueryContext(ctx, openAIDotWindowUsageQuery, pq.Array(accountIDs), now.Add(-5*time.Hour), now.Add(-7*24*time.Hour), now)
	if err != nil {
		return nil, fmt.Errorf("query Dot window usage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var usage service.OpenAIDotAccountUsage
		if err := rows.Scan(&id,
			&usage.FiveHour.Requests, &usage.FiveHour.InputTokens, &usage.FiveHour.OutputTokens, &usage.FiveHour.CostUSD,
			&usage.SevenDay.Requests, &usage.SevenDay.InputTokens, &usage.SevenDay.OutputTokens, &usage.SevenDay.CostUSD,
		); err != nil {
			return nil, fmt.Errorf("scan Dot window usage: %w", err)
		}
		result[id] = usage
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read Dot window usage: %w", err)
	}
	return result, nil
}
