package repository

import (
	"context"
	"database/sql/driver"
	"errors"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func costWindowsFixture() []service.UsageCostWindow {
	start := time.Date(2026, 11, 1, 0, 0, 0, 123456000, time.UTC)
	return []service.UsageCostWindow{
		{Key: "7:5h", AccountID: 7, StartAt: start, EndAt: start.Add(5 * time.Hour)},
		{Key: "8:7d", AccountID: 8, StartAt: start, EndAt: start.Add(7 * 24 * time.Hour)},
	}
}

func TestUsageWindowCostsSingleQueryAndZero(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := newUsageLogRepositoryWithSQL(nil, db)
	windows := costWindowsFixture()
	query, args := buildUsageWindowCostsQuery(windows)
	require.Contains(t, query, "COALESCE(SUM(ul.total_cost), 0)")
	require.Contains(t, query, "LEFT JOIN usage_logs")
	require.Contains(t, query, "ul.created_at >= w.start_at AND ul.created_at <= w.end_at")
	require.Contains(t, query, "GROUP BY w.key")
	require.NotContains(t, query, "actual_cost")
	require.NotContains(t, query, "LIMIT")
	require.Len(t, args, 8)
	driverArgs := make([]driver.Value, len(args))
	for i, arg := range args {
		driverArgs[i] = arg
	}
	mock.ExpectQuery(regexp.QuoteMeta(query)).WithArgs(driverArgs...).WillReturnRows(sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("8:7d", 0, false).AddRow("7:5h", 10001.25, false))
	result, err := repo.GetWindowCosts(context.Background(), windows)
	require.NoError(t, err)
	require.Equal(t, []service.UsageWindowCost{{Key: "7:5h", TotalCost: 10001.25}, {Key: "8:7d", TotalCost: 0}}, result)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageWindowCostsExactInclusiveDatabaseBounds(t *testing.T) {
	window := costWindowsFixture()[0]
	query, args := buildUsageWindowCostsQuery([]service.UsageCostWindow{window})
	require.Equal(t, window.StartAt, args[2])
	require.Equal(t, window.EndAt, args[3])
	// These comparisons are executed by PostgreSQL against its native microsecond
	// timestamp, never against Date.parse-truncated log timestamps in the panel.
	require.Contains(t, query, "ul.created_at >= w.start_at AND ul.created_at <= w.end_at")
	start, ok := args[2].(time.Time)
	require.True(t, ok)
	end, ok := args[3].(time.Time)
	require.True(t, ok)
	for _, tc := range []struct {
		at       time.Time
		included bool
	}{
		{start.Add(-time.Microsecond), false}, {start, true},
		{end.Add(-time.Microsecond), true}, {end, true}, {end.Add(time.Microsecond), false},
	} {
		require.Equal(t, tc.included, !tc.at.Before(start) && !tc.at.After(end))
	}
	window.StartAt = window.StartAt.Add(time.Nanosecond)
	window.EndAt = window.EndAt.Add(999 * time.Nanosecond)
	_, args = buildUsageWindowCostsQuery([]service.UsageCostWindow{window})
	require.Equal(t, start.Add(time.Microsecond), args[2])
	require.Equal(t, end, args[3])
}

func TestUsageWindowCostsParameterizedAndBounded(t *testing.T) {
	windows := costWindowsFixture()
	windows[0].Key = "quote'--"
	query, args := buildUsageWindowCostsQuery(windows)
	require.NotContains(t, query, windows[0].Key)
	require.Equal(t, windows[0].Key, args[0])
	require.Contains(t, query, "$8::timestamptz")
	db, mock := newSQLMock(t)
	repo := newUsageLogRepositoryWithSQL(nil, db)
	for _, invalid := range [][]service.UsageCostWindow{nil, {windows[0], windows[0]}, make([]service.UsageCostWindow, 201)} {
		result, err := repo.GetWindowCosts(context.Background(), invalid)
		require.Error(t, err)
		require.Nil(t, result)
	}
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageWindowCostsRejectsPartialOrInvalidData(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rows     *sqlmock.Rows
		queryErr error
	}{
		{name: "missing", rows: sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("7:5h", 1, false)},
		{name: "negative", rows: sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("7:5h", -1, false).AddRow("8:7d", 2, false)},
		{name: "nan", rows: sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("7:5h", math.NaN(), false).AddRow("8:7d", 2, false)},
		{name: "infinity", rows: sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("7:5h", math.Inf(1), false).AddRow("8:7d", 2, false)},
		{name: "negative constituent masked by positive sum", rows: sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("7:5h", 10, true).AddRow("8:7d", 2, false)},
		{name: "duplicate", rows: sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("7:5h", 1, false).AddRow("7:5h", 1, false)},
		{name: "unexpected", rows: sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("other", 1, false)},
		{name: "scan", rows: sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("7:5h", "invalid", false)},
		{name: "rows", rows: sqlmock.NewRows([]string{"key", "total_cost", "invalid_cost"}).AddRow("7:5h", 1, false).AddRow("8:7d", 2, false).RowError(1, errors.New("synthetic row error"))},
		{name: "query", queryErr: errors.New("synthetic query error")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newSQLMock(t)
			repo := newUsageLogRepositoryWithSQL(nil, db)
			expected := mock.ExpectQuery("WITH windows")
			if tc.queryErr != nil {
				expected.WillReturnError(tc.queryErr)
			} else {
				expected.WillReturnRows(tc.rows)
			}
			result, err := repo.GetWindowCosts(context.Background(), costWindowsFixture())
			require.Error(t, err)
			require.Nil(t, result)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestUsageExportPreservesNativeCompactionV2SQL(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			db, mock := newSQLMock(t)
			repo := newUsageLogRepositoryWithSQL(nil, db)
			filters := UsageLogFilters{NativeCompactionV2: &enabled}
			countQuery := "SELECT COUNT(*), COALESCE(MAX(id), 0) FROM usage_logs WHERE native_compaction_v2 = $1"
			mock.ExpectQuery(regexp.QuoteMeta(countQuery)).WithArgs(enabled).WillReturnRows(sqlmock.NewRows([]string{"count", "max"}).AddRow(0, 0))
			first, err := repo.queryUsageLogExport(context.Background(), service.UsageExportQuery{PageSize: 2}, filters)
			require.NoError(t, err)
			require.NotNil(t, first.Total)
			require.Zero(t, *first.Total)

			query := "SELECT " + usageLogSelectColumns + ", COALESCE(NULLIF(TRIM(requested_model), ''), model) FROM usage_logs WHERE native_compaction_v2 = $1 AND id <= $2 AND id < $3 ORDER BY id DESC LIMIT $4"
			mock.ExpectQuery(regexp.QuoteMeta(query)).WithArgs(enabled, int64(9), int64(8), 3).WillReturnRows(sqlmock.NewRows(strings.Split(usageLogSelectColumns+", export_model", ",")))
			batch, err := repo.queryUsageLogExport(context.Background(), service.UsageExportQuery{PageSize: 2, SortBy: "id", SortOrder: "desc", HighWaterID: 9, After: &service.UsageExportPosition{ID: 8}}, filters)
			require.NoError(t, err)
			require.Nil(t, batch.Total)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
