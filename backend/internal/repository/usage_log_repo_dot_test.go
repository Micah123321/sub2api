package repository

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

var dotUsageColumns = []string{"account_id", "five_requests", "five_input", "five_output", "five_cost", "seven_requests", "seven_input", "seven_output", "seven_cost"}

func TestOpenAIDotWindowUsageQueryScopeAndCost(t *testing.T) {
	query := strings.Join(strings.Fields(openAIDotWindowUsageQuery), " ")
	require.Contains(t, query, "FROM usage_logs WHERE account_id = ANY($1::bigint[]) AND upstream_endpoint = '/grpc' AND created_at >= $3 AND created_at < $4 GROUP BY account_id")
	require.Equal(t, 4, strings.Count(query, "FILTER (WHERE created_at >= $2)"))
	require.Equal(t, 2, strings.Count(query, "(COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1))"))
	require.NotContains(t, query, "JOIN")
	require.NotContains(t, query, "date_trunc")
	require.NotContains(t, query, "actual_cost >")
}

func TestOpenAIDotWindowUsageRollingBoundsAndScan(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	// A non-midnight instant with an offset ensures these are elapsed windows.
	now := time.Date(2026, 12, 9, 16, 43, 21, 123000000, time.FixedZone("fixture", 8*60*60))
	mock.ExpectQuery(regexp.QuoteMeta(openAIDotWindowUsageQuery)).
		WithArgs("{7,8,9}", now.Add(-5*time.Hour), now.Add(-168*time.Hour), now).
		WillReturnRows(sqlmock.NewRows(dotUsageColumns).
			AddRow(7, 2, 24, 6, 0.75, 5, 60, 15, 1.5).
			AddRow(8, 0, 0, 0, 0, 3, 36, 9, 0.25)).RowsWillBeClosed()
	got, err := repo.GetOpenAIDotWindowUsage(context.Background(), []int64{7, 8, 9}, now)
	require.NoError(t, err)
	require.Equal(t, service.OpenAIDotAccountUsage{
		FiveHour: service.OpenAIDotWindowUsage{Requests: 2, InputTokens: 24, OutputTokens: 6, CostUSD: 0.75},
		SevenDay: service.OpenAIDotWindowUsage{Requests: 5, InputTokens: 60, OutputTokens: 15, CostUSD: 1.5},
	}, got[7])
	require.Equal(t, service.OpenAIDotWindowUsage{}, got[8].FiveHour)
	require.Equal(t, int64(3), got[8].SevenDay.Requests)
	require.Contains(t, got, int64(9))
	require.Equal(t, service.OpenAIDotAccountUsage{}, got[9])
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpenAIDotWindowUsageDoesNotMaskDatabaseErrors(t *testing.T) {
	for _, failure := range []string{"query", "scan", "rows"} {
		t.Run(failure, func(t *testing.T) {
			db, mock := newSQLMock(t)
			repo := &usageLogRepository{sql: db}
			expected := mock.ExpectQuery(regexp.QuoteMeta(openAIDotWindowUsageQuery))
			fixtureErr := errors.New("fixture database failure")
			switch failure {
			case "query":
				expected.WillReturnError(fixtureErr)
			case "scan":
				expected.WillReturnRows(sqlmock.NewRows(dotUsageColumns).AddRow(7, "invalid-count", 0, 0, 0, 0, 0, 0, 0)).RowsWillBeClosed()
			case "rows":
				expected.WillReturnRows(sqlmock.NewRows(dotUsageColumns).
					AddRow(7, 1, 12, 3, 0.25, 1, 12, 3, 0.25).
					AddRow(8, 1, 12, 3, 0.25, 1, 12, 3, 0.25).
					RowError(1, fixtureErr)).RowsWillBeClosed()
			}
			got, err := repo.GetOpenAIDotWindowUsage(context.Background(), []int64{7, 8}, time.Now())
			require.Error(t, err)
			require.Nil(t, got)
			if failure != "scan" {
				require.ErrorIs(t, err, fixtureErr)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestOpenAIDotWindowUsageBatchLimit(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	for _, ids := range [][]int64{{0}, {-1}, make([]int64, 201)} {
		got, err := repo.GetOpenAIDotWindowUsage(context.Background(), ids, time.Now())
		require.Error(t, err)
		require.Nil(t, got)
	}
	got, err := repo.GetOpenAIDotWindowUsage(context.Background(), nil, time.Now())
	require.NoError(t, err)
	require.Empty(t, got)
	require.NotNil(t, got)
	ids := make([]int64, 200)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	mock.ExpectQuery(regexp.QuoteMeta(openAIDotWindowUsageQuery)).WillReturnRows(sqlmock.NewRows(dotUsageColumns))
	got, err = repo.GetOpenAIDotWindowUsage(context.Background(), ids, time.Now())
	require.NoError(t, err)
	require.Len(t, got, 200)
	require.NoError(t, mock.ExpectationsWereMet())
}
