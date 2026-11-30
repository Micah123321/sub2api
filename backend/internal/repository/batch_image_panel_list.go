package repository

import (
	"context"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.BatchImagePanelListRepository = (*batchImageRepository)(nil)

func (r *batchImageRepository) ListBatchImageJobsForUser(ctx context.Context, userID int64, apiKeyID *int64, filter service.BatchImageJobFilter) ([]*service.BatchImageJob, error) {
	limit := filter.Limit
	// The extra row is the panel's has_more sentinel, including at page_size=100.
	if limit <= 0 || limit > 101 {
		limit = 21
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	query := batchImageJobSelectSQL + " WHERE user_id = $1 AND user_deleted_at IS NULL"
	args := []any{userID}
	if apiKeyID != nil {
		query += " AND api_key_id = $" + strconv.Itoa(len(args)+1)
		args = append(args, *apiKeyID)
	}
	if filter.Status != "" {
		query += " AND status = $" + strconv.Itoa(len(args)+1)
		args = append(args, filter.Status)
	}
	if filter.TaskNameLike != "" {
		query += " AND task_name ILIKE $" + strconv.Itoa(len(args)+1)
		args = append(args, "%"+filter.TaskNameLike+"%")
	}
	if filter.Downloaded != nil {
		if *filter.Downloaded {
			query += " AND downloaded_at IS NOT NULL"
		} else {
			query += " AND downloaded_at IS NULL"
		}
	}
	if filter.CreatedAfter != nil {
		query += " AND created_at >= $" + strconv.Itoa(len(args)+1)
		args = append(args, *filter.CreatedAfter)
	}
	if filter.CreatedBefore != nil {
		query += " AND created_at < $" + strconv.Itoa(len(args)+1)
		args = append(args, *filter.CreatedBefore)
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT $" + strconv.Itoa(len(args)+1) + " OFFSET $" + strconv.Itoa(len(args)+2)
	args = append(args, limit, filter.Offset)
	rows, err := r.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanBatchImageJobs(rows)
}
