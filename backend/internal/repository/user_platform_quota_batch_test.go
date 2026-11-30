//go:build unit

package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type serviceQuotaBatchReader interface {
	ListByUsers(context.Context, []int64) ([]service.UserPlatformQuotaRecord, error)
}

func TestUserPlatformQuotaBatch_ProductionAdapterUsesOneQuery(t *testing.T) {
	var query string
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(_, actual string) error {
		query = actual
		return nil
	})))
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	adapter := NewUserPlatformQuotaServiceAdapter(NewUserPlatformQuotaRepository(client))
	batch, ok := adapter.(serviceQuotaBatchReader)
	require.True(t, ok, "production adapter must expose batch reads")
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	mock.ExpectQuery("batch quotas").WithArgs(int64(7), int64(8)).WillReturnRows(
		sqlmock.NewRows([]string{"id", "user_id", "platform", "daily_limit_usd", "daily_usage_usd", "daily_window_start"}).
			AddRow(int64(1), int64(7), "openai", 12.5, 3.0, start).
			AddRow(int64(2), int64(8), "anthropic", nil, 0.0, nil))
	rows, err := batch.ListByUsers(context.Background(), []int64{7, 8})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, int64(7), rows[0].UserID)
	require.Equal(t, "openai", rows[0].Platform)
	require.NotNil(t, rows[0].DailyLimitUSD)
	require.Equal(t, 12.5, *rows[0].DailyLimitUSD)
	require.Equal(t, 3.0, rows[0].DailyUsageUSD)
	require.Equal(t, &start, rows[0].DailyWindowStart)
	require.Nil(t, rows[1].DailyLimitUSD)
	require.Contains(t, query, `"user_platform_quotas"."user_id" IN ($1, $2)`)
	require.Contains(t, query, `"user_platform_quotas"."deleted_at" IS NULL`)
	require.Contains(t, query, `"users"`)
	require.Contains(t, query, `"users"."deleted_at" IS NULL`)
	require.NoError(t, mock.ExpectationsWereMet())

	rows, err = batch.ListByUsers(context.Background(), nil)
	require.NoError(t, err)
	require.NotNil(t, rows)
	require.Empty(t, rows)
	require.NoError(t, mock.ExpectationsWereMet(), "empty input must not query")

	expected := errors.New("query failed")
	mock.ExpectQuery("batch quotas").WithArgs(int64(7)).WillReturnError(expected)
	_, err = batch.ListByUsers(context.Background(), []int64{7})
	require.ErrorIs(t, err, expected)
	require.NoError(t, mock.ExpectationsWereMet())
}

type genericQuotaBatchRepo struct {
	UserPlatformQuotaRepository
	calls int
	ids   []int64
}

func (r *genericQuotaBatchRepo) ListByUsers(_ context.Context, ids []int64) ([]UserPlatformQuotaRecord, error) {
	r.calls++
	r.ids = ids
	return []UserPlatformQuotaRecord{{UserID: 7, Platform: "openai"}}, nil
}

func TestUserPlatformQuotaBatch_GenericAdapterRequiresBatchCapability(t *testing.T) {
	repo := &genericQuotaBatchRepo{}
	adapter := NewUserPlatformQuotaServiceAdapter(repo).(serviceQuotaBatchReader)
	rows, err := adapter.ListByUsers(context.Background(), []int64{7, 8})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, []int64{7, 8}, repo.ids)
	require.Equal(t, 1, repo.calls)

	unsupported := NewUserPlatformQuotaServiceAdapter(struct{ UserPlatformQuotaRepository }{}).(serviceQuotaBatchReader)
	_, err = unsupported.ListByUsers(context.Background(), []int64{7})
	require.ErrorContains(t, err, "batch platform quota reader unavailable")
}
