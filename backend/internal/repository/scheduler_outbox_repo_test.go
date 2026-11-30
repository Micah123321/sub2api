package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"regexp"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestSchedulerOutboxRepositoryListPendingUsesProcessedAtWithoutWatermark(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &schedulerOutboxRepository{db: db}
	query := regexp.MustCompile("(?s)WITH selected AS MATERIALIZED.*WHERE processed_at IS NULL.*ORDER BY id ASC.*LIMIT.*FOR UPDATE.*released AS.*SET dedup_key = NULL.*SELECT s.id, s.event_type.*release_barrier")
	createdAt := time.Now().UTC()
	mock.ExpectQuery(query.String()).WithArgs(50).WillReturnRows(sqlmock.NewRows([]string{"id", "event_type", "account_id", "group_id", "payload", "created_at"}).AddRow(7, "account_last_used", nil, nil, []byte("{}"), createdAt))

	events, err := repo.ListPending(context.Background(), 50)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.EqualValues(t, 7, events[0].ID)
	require.Equal(t, createdAt, events[0].CreatedAt)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSchedulerOutboxRepositoryAckProcessesSelectedIDAndReleasesDedup(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &schedulerOutboxRepository{db: db}
	query := regexp.MustCompile("(?s)UPDATE scheduler_outbox.*SET processed_at.*dedup_key = NULL.*WHERE id.*RETURNING id")
	mock.ExpectQuery(query.String()).WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(42))

	require.NoError(t, repo.Ack(context.Background(), 42))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSchedulerOutboxRepositoryTryAcquirePollLockReleasesSessionLock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &schedulerOutboxRepository{db: db}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock(hashtext($1))")).WithArgs(schedulerOutboxPollLockKey).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock(hashtext($1))")).WithArgs(schedulerOutboxPollLockKey).
		WillReturnResult(sqlmock.NewResult(0, 1))

	lease, acquired, err := repo.TryAcquirePollLock(context.Background())
	require.NoError(t, err)
	require.True(t, acquired)
	require.NotNil(t, lease)
	lease.Release()
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSchedulerOutboxRepositoryFirstPendingCreatedAtIgnoresWatermark(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &schedulerOutboxRepository{db: db}
	query := regexp.MustCompile("(?s)SELECT created_at FROM scheduler_outbox.*WHERE processed_at IS NULL.*ORDER BY id ASC.*LIMIT 1")
	createdAt := time.Now().UTC().Truncate(time.Microsecond)
	mock.ExpectQuery(query.String()).WillReturnRows(sqlmock.NewRows([]string{"created_at"}).AddRow(createdAt))

	got, ok, err := repo.FirstPendingCreatedAt(context.Background())
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, createdAt, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSchedulerOutboxRepositoryFirstPendingCreatedAtReturnsNotFound(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &schedulerOutboxRepository{db: db}
	mock.ExpectQuery("(?s)SELECT created_at FROM scheduler_outbox.*processed_at IS NULL").WillReturnRows(sqlmock.NewRows([]string{"created_at"}))

	got, ok, err := repo.FirstPendingCreatedAt(context.Background())
	require.NoError(t, err)
	require.False(t, ok)
	require.True(t, got.IsZero())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSchedulerOutboxRepositoryDeleteProcessedUsesAgeAndLimitOnly(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &schedulerOutboxRepository{db: db}
	query := regexp.MustCompile("(?s)WITH doomed AS.*WHERE processed_at IS NOT NULL.*created_at < NOW.*10 seconds.*processed_at < NOW.*10 seconds.*LIMIT.*DELETE FROM scheduler_outbox")
	mock.ExpectExec(query.String()).WithArgs(5000).WillReturnResult(sqlmock.NewResult(0, 17))

	deleted, err := repo.DeleteProcessed(context.Background(), 5000)
	require.NoError(t, err)
	require.EqualValues(t, 17, deleted)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSchedulerOutboxRepositoryTryAcquirePollLockBusyDoesNoWork(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &schedulerOutboxRepository{db: db}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock(hashtext($1))")).WithArgs(schedulerOutboxPollLockKey).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))

	lease, acquired, err := repo.TryAcquirePollLock(context.Background())
	require.NoError(t, err)
	require.False(t, acquired)
	require.Nil(t, lease)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSchedulerOutboxRepositoryTryAcquireCleanupLock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &schedulerOutboxRepository{db: db}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock(hashtext($1))")).WithArgs(schedulerOutboxCleanupLockKey).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock(hashtext($1))")).WithArgs(schedulerOutboxCleanupLockKey).
		WillReturnResult(sqlmock.NewResult(0, 1))

	lease, acquired, err := repo.TryAcquireCleanupLock(context.Background())
	require.NoError(t, err)
	require.True(t, acquired)
	lease.Release()
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSchedulerOutboxRepositoryTryAcquireCleanupLockUnavailable(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := &schedulerOutboxRepository{db: db}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock(hashtext($1))")).WithArgs(schedulerOutboxCleanupLockKey).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))

	lease, acquired, err := repo.TryAcquireCleanupLock(context.Background())
	require.NoError(t, err)
	require.False(t, acquired)
	require.Nil(t, lease)
	require.NoError(t, mock.ExpectationsWereMet())
}

// buildSchedulerGroupPayload 在 groupIDs 为空时必须返回 untyped nil（any），
// 否则 enqueueSchedulerOutbox 的 "payload != nil" 接口判空会被 typed-nil 欺骗，
// 把 payload marshal 成 "null" 写入 dedup_key 哈希，破坏与其他 nil-payload
// 调用的去重一致性。本测试用 ungrouped 账号场景验证两条路径的 dedup_key 一致。
func TestEnqueueSchedulerOutbox_UngroupedAccountDedupesWithLiteralNilPayload(t *testing.T) {
	accountID := int64(42)

	// Path A: 显式 nil payload（如 SetError、SetStatus 等调用模式）
	keyLiteralNil := schedulerOutboxDedupKey("account_changed", &accountID, nil, nil)

	// Path B: buildSchedulerGroupPayload(account.GroupIDs) 当账号没有任何分组
	emptyGroupsPayload := buildSchedulerGroupPayload(nil)
	require.Nil(t, emptyGroupsPayload,
		"buildSchedulerGroupPayload(empty) must return untyped-nil any to avoid typed-nil marshal")

	// 模拟 enqueueSchedulerOutbox 内部的判空逻辑
	var payloadJSON []byte
	if emptyGroupsPayload != nil {
		t.Fatalf("typed-nil regression: buildSchedulerGroupPayload(empty) interface should be nil")
	}
	keyEmptyGroups := schedulerOutboxDedupKey("account_changed", &accountID, nil, payloadJSON)

	require.Equal(t, keyLiteralNil, keyEmptyGroups,
		"ungrouped-account account_changed must share dedup_key with other nil-payload variants")
}

func TestSchedulerOutboxIndependentLeasesLeaveSmallBusinessPoolAvailable(t *testing.T) {
	for _, maxOpen := range []int{1, 2} {
		t.Run(fmt.Sprint(maxOpen), func(t *testing.T) {
			db, business, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			db.SetMaxOpenConns(maxOpen)
			var leaseMocks []sqlmock.Sqlmock
			repo := &schedulerOutboxRepository{db: db, openLeaseDB: func() (*sql.DB, error) {
				leaseDB, mock, err := sqlmock.New()
				if err != nil {
					return nil, err
				}
				leaseDB.SetMaxOpenConns(1)
				mock.ExpectQuery("SELECT pg_try_advisory_lock").WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(true))
				mock.ExpectExec("SELECT pg_advisory_unlock").WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectClose()
				leaseMocks = append(leaseMocks, mock)
				return leaseDB, nil
			}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			poll, acquired, err := repo.TryAcquirePollLock(ctx)
			require.NoError(t, err)
			require.True(t, acquired)
			defer poll.Release()
			business.ExpectQuery("WITH selected AS MATERIALIZED").WithArgs(200).
				WillReturnRows(sqlmock.NewRows([]string{"id", "event_type", "account_id", "group_id", "payload", "created_at"}))
			_, err = repo.ListPending(ctx, 200)
			require.NoError(t, err)
			cleanup, acquired, err := repo.TryAcquireCleanupLock(ctx)
			require.NoError(t, err)
			require.True(t, acquired)
			defer cleanup.Release()
			business.ExpectExec("WITH doomed AS").WithArgs(5000).WillReturnResult(sqlmock.NewResult(0, 1))
			deleted, err := repo.DeleteProcessed(ctx, 5000)
			require.NoError(t, err)
			require.EqualValues(t, 1, deleted)
			require.Zero(t, db.Stats().InUse, "advisory leases reserved business connections")
			cleanup.Release()
			poll.Release()
			for _, mock := range leaseMocks {
				require.NoError(t, mock.ExpectationsWereMet())
			}
			require.NoError(t, business.ExpectationsWereMet())
		})
	}
}

func TestSchedulerOutboxConfiguredLeaseSourceOpensLazily(t *testing.T) {
	cfg := &config.Config{}
	cfg.Timezone = "UTC"
	repo, ok := NewSchedulerOutboxRepository(nil, cfg).(*schedulerOutboxRepository)
	require.True(t, ok)
	require.NotNil(t, repo.openLeaseDB)
	leaseDB, err := repo.openLeaseDB()
	require.NoError(t, err)
	defer func() { _ = leaseDB.Close() }()
	require.Equal(t, 1, leaseDB.Stats().MaxOpenConnections)
	require.Zero(t, leaseDB.Stats().OpenConnections)
}

func TestSchedulerMembershipCommitHookSkipsRollbackAndCommitFailure(t *testing.T) {
	for _, outcome := range []string{"commit", "rollback", "commit_failure"} {
		t.Run(outcome, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			mock.ExpectBegin()
			tx, err := client.Tx(context.Background())
			require.NoError(t, err)
			requestCtx, cancel := context.WithCancel(context.Background())
			called := false
			afterSchedulerMembershipCommit(requestCtx, tx, func(ctx context.Context) {
				called = true
				require.NoError(t, ctx.Err(), "cache eviction must survive request cancellation after commit")
				_, bounded := ctx.Deadline()
				require.True(t, bounded)
			})
			cancel()
			switch outcome {
			case "commit":
				mock.ExpectCommit()
				require.NoError(t, tx.Commit())
				require.True(t, called)
			case "rollback":
				mock.ExpectRollback()
				require.NoError(t, tx.Rollback())
				require.False(t, called)
			case "commit_failure":
				mock.ExpectCommit().WillReturnError(errors.New("synthetic commit failure"))
				require.Error(t, tx.Commit())
				require.False(t, called)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
