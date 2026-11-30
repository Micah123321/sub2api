package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func usageLogFilterConditions(filters UsageLogFilters) ([]string, []any) {
	conditions := make([]string, 0, 9)
	args := make([]any, 0, 9)

	if filters.UserID > 0 {
		conditions = append(conditions, fmt.Sprintf("user_id = $%d", len(args)+1))
		args = append(args, filters.UserID)
	}
	if filters.APIKeyID > 0 {
		conditions = append(conditions, fmt.Sprintf("api_key_id = $%d", len(args)+1))
		args = append(args, filters.APIKeyID)
	}
	if filters.AccountID > 0 {
		conditions = append(conditions, fmt.Sprintf("account_id = $%d", len(args)+1))
		args = append(args, filters.AccountID)
	}
	if filters.GroupID > 0 {
		conditions = append(conditions, fmt.Sprintf("group_id = $%d", len(args)+1))
		args = append(args, filters.GroupID)
	}
	if requestID := strings.TrimSpace(filters.RequestID); requestID != "" {
		conditions = append(conditions, fmt.Sprintf("request_id = $%d", len(args)+1))
		args = append(args, requestID)
	}
	conditions, args = appendUsageLogModelWhereCondition(conditions, args, filters.Model, filters.ModelFilterSource)
	conditions, args = appendRequestTypeOrStreamWhereCondition(conditions, args, filters.RequestType, filters.Stream)
	conditions, args = appendNativeCompactionV2WhereCondition(conditions, args, filters.NativeCompactionV2, "")
	if filters.BillingType != nil {
		conditions = append(conditions, fmt.Sprintf("billing_type = $%d", len(args)+1))
		args = append(args, int16(*filters.BillingType))
	}
	conditions, args = appendUsageLogBillingModeWhereCondition(conditions, args, filters.BillingMode)
	if filters.UpstreamModelMismatch != nil {
		conditions = append(conditions, upstreamModelMismatchCondition("upstream_model_mismatch", *filters.UpstreamModelMismatch))
	}
	if filters.StartTime != nil {
		conditions = append(conditions, fmt.Sprintf("created_at >= $%d", len(args)+1))
		args = append(args, *filters.StartTime)
	}
	if filters.EndTime != nil {
		conditions = append(conditions, fmt.Sprintf("created_at < $%d", len(args)+1))
		args = append(args, *filters.EndTime)
	}

	return conditions, args
}

var _ service.UsageExportRepository = (*usageLogRepository)(nil)

func (r *usageLogRepository) ExportUsageLogs(ctx context.Context, query service.UsageExportQuery, filters UsageLogFilters) (*service.UsageExportBatch, error) {
	batch, err := r.queryUsageLogExport(ctx, query, filters)
	if err != nil {
		return nil, err
	}
	if err := r.hydrateUsageLogAssociations(ctx, batch.Items); err != nil {
		return nil, err
	}
	return batch, nil
}

func (r *usageLogRepository) queryUsageLogExport(ctx context.Context, query service.UsageExportQuery, filters UsageLogFilters) (*service.UsageExportBatch, error) {
	conditions, args := usageLogFilterConditions(filters)
	batch := &service.UsageExportBatch{Items: make([]service.UsageLog, 0), HighWaterID: query.HighWaterID}
	if query.After == nil {
		// One aggregate establishes the count and ID ceiling from the same statement snapshot.
		var total int64
		aggregate := "SELECT COUNT(*), COALESCE(MAX(id), 0) FROM usage_logs " + buildWhere(conditions)
		if err := scanSingleRow(ctx, r.sql, aggregate, args, &total, &batch.HighWaterID); err != nil {
			return nil, err
		}
		batch.Total = &total
	}
	if batch.HighWaterID == 0 {
		return batch, nil
	}
	conditions = append(conditions, fmt.Sprintf("id <= $%d", len(args)+1))
	args = append(args, batch.HighWaterID)
	column := "id"
	switch query.SortBy {
	case "created_at":
		column = "created_at"
	case "model":
		column = "COALESCE(NULLIF(TRIM(requested_model), ''), model)"
	}
	if query.After != nil {
		op := "<"
		if query.SortOrder == pagination.SortOrderAsc {
			op = ">"
		}
		if column == "id" {
			conditions = append(conditions, fmt.Sprintf("id %s $%d", op, len(args)+1))
			args = append(args, query.After.ID)
		} else {
			value := any(query.After.CreatedAt)
			if query.SortBy == "model" {
				value = query.After.Model
			}
			conditions = append(conditions, fmt.Sprintf("(%s, id) %s ($%d, $%d)", column, op, len(args)+1, len(args)+2))
			args = append(args, value, query.After.ID)
		}
	}
	limit := query.PageSize
	if limit < 1 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	limitPos := len(args) + 1
	args = append(args, limit+1)
	orderBy := usageLogOrderBy(pagination.PaginationParams{SortBy: query.SortBy, SortOrder: query.SortOrder})
	// Read the exact SQL model key; Go whitespace trimming differs from PostgreSQL TRIM.
	statement := fmt.Sprintf("SELECT %s, COALESCE(NULLIF(TRIM(requested_model), ''), model) FROM usage_logs %s ORDER BY %s LIMIT $%d", usageLogSelectColumns, buildWhere(conditions), orderBy, limitPos)
	rows, err := r.sql.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var modelKey string
		log, err := scanUsageLog(usageExportScanner{rows: rows, modelKey: &modelKey})
		if err != nil {
			return nil, err
		}
		if len(batch.Items) == limit {
			batch.HasMore = true
			break
		}
		batch.Items = append(batch.Items, *log)
		batch.Last = service.UsageExportPosition{ID: log.ID, CreatedAt: log.CreatedAt, Model: modelKey}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return batch, nil
}

type usageExportScanner struct {
	rows     *sql.Rows
	modelKey *string
}

func (s usageExportScanner) Scan(dest ...any) error {
	return s.rows.Scan(append(dest, s.modelKey)...)
}
