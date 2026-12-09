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
 WITH boundary AS (SELECT COALESCE((SELECT value::timestamptz FROM settings WHERE key='openai_dot_usage_tracking_started_at'),$4::timestamptz) AS started_at)
 SELECT account_id, CASE WHEN upstream_endpoint='/grpc' THEN 'dot' WHEN created_at>=boundary.started_at AND upstream_endpoint IS NOT NULL THEN 'normal' ELSE 'unknown' END AS mode,
 COUNT(*) FILTER(WHERE created_at >= $2), COALESCE(SUM(input_tokens) FILTER(WHERE created_at >= $2),0), COALESCE(SUM(output_tokens) FILTER(WHERE created_at >= $2),0), COALESCE(SUM(input_tokens+output_tokens+cache_creation_tokens+cache_read_tokens) FILTER(WHERE created_at >= $2),0), COALESCE(SUM(COALESCE(account_stats_cost,total_cost)*COALESCE(account_rate_multiplier,1)) FILTER(WHERE created_at >= $2),0),
 COUNT(*),COALESCE(SUM(input_tokens),0),COALESCE(SUM(output_tokens),0),COALESCE(SUM(input_tokens+output_tokens+cache_creation_tokens+cache_read_tokens),0),COALESCE(SUM(COALESCE(account_stats_cost,total_cost)*COALESCE(account_rate_multiplier,1)),0)
 FROM usage_logs CROSS JOIN boundary WHERE account_id=ANY($1::bigint[]) AND created_at >= $3 AND created_at < $4 GROUP BY account_id,mode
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
		result[id] = service.OpenAIDotAccountUsage{Normal: &service.OpenAIModeUsage{}}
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
		var usage service.OpenAIModeUsage
		var mode string
		if err := rows.Scan(&id, &mode,
			&usage.FiveHour.Requests, &usage.FiveHour.InputTokens, &usage.FiveHour.OutputTokens, &usage.FiveHour.TotalTokens, &usage.FiveHour.CostUSD,
			&usage.SevenDay.Requests, &usage.SevenDay.InputTokens, &usage.SevenDay.OutputTokens, &usage.SevenDay.TotalTokens, &usage.SevenDay.CostUSD,
		); err != nil {
			return nil, fmt.Errorf("scan Dot window usage: %w", err)
		}
		entry := result[id]
		switch mode {
		case "dot":
			usage.FiveHour.UnclassifiedRequests = entry.FiveHour.UnclassifiedRequests
			usage.SevenDay.UnclassifiedRequests = entry.SevenDay.UnclassifiedRequests
			entry.FiveHour = usage.FiveHour
			entry.SevenDay = usage.SevenDay
		case "normal":
			usage.FiveHour.UnclassifiedRequests = entry.Normal.FiveHour.UnclassifiedRequests
			usage.SevenDay.UnclassifiedRequests = entry.Normal.SevenDay.UnclassifiedRequests
			entry.Normal = &usage
		case "unknown":
			entry.FiveHour.UnclassifiedRequests = usage.FiveHour.Requests
			entry.SevenDay.UnclassifiedRequests = usage.SevenDay.Requests
			entry.Normal.FiveHour.UnclassifiedRequests = usage.FiveHour.Requests
			entry.Normal.SevenDay.UnclassifiedRequests = usage.SevenDay.Requests
		}
		result[id] = entry
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read Dot window usage: %w", err)
	}
	return result, nil
}
