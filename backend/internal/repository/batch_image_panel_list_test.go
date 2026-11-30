//go:build unit

package repository

import (
	"context"
	"database/sql/driver"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func batchImagePanelMockRows(first, last int) *sqlmock.Rows {
	columns := strings.Split(batchImageJobColumns, ",")
	for i := range columns {
		columns[i] = strings.TrimSpace(columns[i])
	}
	rows := sqlmock.NewRows(columns)
	createdAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for id := first; id >= last; id-- {
		values := make([]driver.Value, len(columns))
		for i, column := range columns {
			switch column {
			case "id":
				values[i] = int64(id)
			case "batch_id":
				values[i] = fmt.Sprintf("batch-%02d", id)
			case "user_id":
				values[i] = int64(7)
			case "api_key_id":
				values[i] = int64(11 + id%2)
			case "provider":
				values[i] = service.BatchImageProviderGeminiAPI
			case "model":
				values[i] = "image-model"
			case "task_name":
				values[i] = "cover"
			case "status":
				values[i] = service.BatchImageJobStatusCompleted
			case "currency":
				values[i] = "USD"
			case "created_at", "updated_at":
				values[i] = createdAt
			case "item_count", "success_count", "fail_count", "cancelled_count", "pricing_snapshot_version", "retry_count", "version":
				values[i] = int64(0)
			case "estimated_cost", "base_unit_price", "group_rate_multiplier", "account_rate_multiplier", "batch_discount_multiplier", "hold_multiplier", "billable_unit_price", "hold_unit_price":
				values[i] = float64(0)
			}
		}
		rows.AddRow(values...)
	}
	return rows
}

func TestBatchImagePanelRepository_GlobalPagesAcrossTwoKeysWithTies(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	query := batchImageJobSelectSQL + " WHERE user_id = $1 AND user_deleted_at IS NULL ORDER BY created_at DESC, id DESC LIMIT $2 OFFSET $3"
	// Thirty jobs: fifteen per key, all timestamps tied. The SQL owns global order and pagination.
	mock.ExpectQuery(query).WithArgs(int64(7), 21, 0).WillReturnRows(batchImagePanelMockRows(30, 10))
	mock.ExpectQuery(query).WithArgs(int64(7), 21, 20).WillReturnRows(batchImagePanelMockRows(10, 1))
	svc := &service.BatchImagePublicService{Repo: NewBatchImageRepository(db)}
	first, err := svc.ListForUser(context.Background(), 7, service.BatchImagePanelJobsQuery{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, first.Items, 20)
	require.True(t, first.HasMore)
	second, err := svc.ListForUser(context.Background(), 7, service.BatchImagePanelJobsQuery{Page: 2, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, second.Items, 10)
	require.False(t, second.HasMore)
	seen := make(map[string]bool)
	keyCounts := make(map[int64]int)
	for i, job := range append(first.Items, second.Items...) {
		require.Equal(t, fmt.Sprintf("batch-%02d", 30-i), job.ID)
		require.False(t, seen[job.ID], "duplicate across pages")
		seen[job.ID] = true
		keyCounts[*job.APIKeyID]++
	}
	require.Equal(t, map[int64]int{11: 15, 12: 15}, keyCounts)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBatchImagePanelRepository_FiltersAlwaysKeepUserAndSoftDeleteScope(t *testing.T) {
	for _, downloaded := range []bool{false, true} {
		t.Run(fmt.Sprint(downloaded), func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			to := from.Add(time.Hour)
			keyID := int64(12)
			downloadClause := "downloaded_at IS NULL"
			if downloaded {
				downloadClause = "downloaded_at IS NOT NULL"
			}
			query := batchImageJobSelectSQL + " WHERE user_id = $1 AND user_deleted_at IS NULL AND api_key_id = $2 AND status = $3 AND task_name ILIKE $4 AND " + downloadClause + " AND created_at >= $5 AND created_at < $6 ORDER BY created_at DESC, id DESC LIMIT $7 OFFSET $8"
			mock.ExpectQuery(query).WithArgs(int64(8), keyID, service.BatchImageJobStatusCompleted, "%cover%", from, to, 101, 200).WillReturnRows(batchImagePanelMockRows(0, 1))
			repo := NewBatchImageRepository(db).(service.BatchImagePanelListRepository)
			jobs, err := repo.ListBatchImageJobsForUser(context.Background(), 8, &keyID, service.BatchImageJobFilter{
				Status: service.BatchImageJobStatusCompleted, TaskNameLike: "cover", Downloaded: &downloaded,
				CreatedAfter: &from, CreatedBefore: &to, Limit: 101, Offset: 200,
				// Even callers omitting ExcludeDeleted retain the mandatory user panel scope.
				ExcludeDeleted: false,
			})
			require.NoError(t, err)
			require.Empty(t, jobs)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
