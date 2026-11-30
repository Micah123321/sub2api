//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpsRepositoryBatchInsertErrorLogs(t *testing.T) {
	ctx := context.Background()
	_, _ = integrationDB.ExecContext(ctx, "TRUNCATE ops_error_logs RESTART IDENTITY")

	repo := NewOpsRepository(integrationDB).(*opsRepository)
	now := time.Now().UTC()
	inserted, err := repo.BatchInsertErrorLogs(ctx, []*service.OpsInsertErrorLogInput{
		{
			RequestID:    "batch-ops-1",
			ErrorPhase:   "upstream",
			ErrorType:    "upstream_error",
			Severity:     "error",
			StatusCode:   429,
			ErrorMessage: "rate limited",
			CreatedAt:    now,
		},
		{
			RequestID:    "batch-ops-2",
			ErrorPhase:   "internal",
			ErrorType:    "api_error",
			Severity:     "error",
			StatusCode:   500,
			ErrorMessage: "internal error",
			CreatedAt:    now.Add(time.Millisecond),
		},
	})
	require.NoError(t, err)
	require.EqualValues(t, 2, inserted)

	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM ops_error_logs WHERE request_id IN ('batch-ops-1', 'batch-ops-2')").Scan(&count))
	require.Equal(t, 2, count)
}

func TestEnqueueSchedulerOutbox_DeduplicatesIdempotentEvents(t *testing.T) {
	ctx := context.Background()
	_, _ = integrationDB.ExecContext(ctx, "TRUNCATE scheduler_outbox RESTART IDENTITY")

	accountID := int64(12345)
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil))
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil))

	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1", service.SchedulerOutboxEventAccountChanged).Scan(&count))
	require.Equal(t, 1, count)

	var firstID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT id FROM scheduler_outbox WHERE event_type = $1", service.SchedulerOutboxEventAccountChanged).Scan(&firstID))
	events, err := NewSchedulerOutboxRepository(integrationDB).ListAfterAndReleaseDedup(ctx, 0, 100)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Equal(t, firstID, events[0].ID)
	require.NoError(t, NewSchedulerOutboxRepository(integrationDB).Ack(ctx, firstID))

	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil))
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1", service.SchedulerOutboxEventAccountChanged).Scan(&count))
	require.Equal(t, 2, count)
}

func TestSchedulerOutbox_ListPendingReleasesDedupAndPreservesConcurrentUpdate(t *testing.T) {
	ctx := context.Background()
	_, _ = integrationDB.ExecContext(ctx, "TRUNCATE scheduler_outbox RESTART IDENTITY")

	accountID := int64(17345)
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil))
	repo := NewSchedulerOutboxRepository(integrationDB)
	first, err := repo.ListPending(ctx, 100)
	require.NoError(t, err)
	require.Len(t, first, 1)

	// The first event is in flight, so a later state change needs a separate pending row.
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil))
	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1", service.SchedulerOutboxEventAccountChanged).Scan(&count))
	require.Equal(t, 2, count)
	require.NoError(t, repo.Ack(ctx, first[0].ID))

	second, err := repo.ListPending(ctx, 100)
	require.NoError(t, err)
	require.Len(t, second, 1)
	require.Greater(t, second[0].ID, first[0].ID)
	require.NoError(t, repo.Ack(ctx, second[0].ID))

	var pending int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE processed_at IS NULL").Scan(&pending))
	require.Zero(t, pending)
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil))
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1", service.SchedulerOutboxEventAccountChanged).Scan(&count))
	require.Equal(t, 3, count)
}

func TestEnqueueSchedulerOutbox_CoalescesAccountStateBurst(t *testing.T) {
	ctx := context.Background()
	_, _ = integrationDB.ExecContext(ctx, "TRUNCATE scheduler_outbox RESTART IDENTITY")

	accountID := int64(22345)
	for range 50 {
		require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil))
	}

	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1", service.SchedulerOutboxEventAccountChanged).Scan(&count))
	t.Logf("same-account account_changed burst: calls=50 inserted=%d", count)
	require.Equal(t, 1, count)
}

func TestEnqueueSchedulerOutbox_DoesNotDeduplicateDifferentPayload(t *testing.T) {
	ctx := context.Background()
	_, _ = integrationDB.ExecContext(ctx, "TRUNCATE scheduler_outbox RESTART IDENTITY")

	accountID := int64(32345)
	payload1 := map[string]any{"group_ids": []int64{1}}
	payload2 := map[string]any{"group_ids": []int64{2}}
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountChanged, &accountID, nil, payload1))
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountChanged, &accountID, nil, payload2))

	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1", service.SchedulerOutboxEventAccountChanged).Scan(&count))
	require.Equal(t, 2, count)
}

func TestEnqueueSchedulerOutbox_DoesNotDeduplicateLastUsed(t *testing.T) {
	ctx := context.Background()
	_, _ = integrationDB.ExecContext(ctx, "TRUNCATE scheduler_outbox RESTART IDENTITY")

	accountID := int64(67890)
	payload1 := map[string]any{"last_used": map[string]int64{"67890": 100}}
	payload2 := map[string]any{"last_used": map[string]int64{"67890": 200}}
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountLastUsed, &accountID, nil, payload1))
	require.NoError(t, enqueueSchedulerOutbox(ctx, integrationDB, service.SchedulerOutboxEventAccountLastUsed, &accountID, nil, payload2))

	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = $1", service.SchedulerOutboxEventAccountLastUsed).Scan(&count))
	require.Equal(t, 2, count)
}

func TestSchedulerOutboxSmallPoolRetainsDistributedExclusion(t *testing.T) {
	// integrationDSN is created by the disposable PostgreSQL container harness.
	for _, maxOpen := range []int{1, 2} {
		t.Run(fmt.Sprint(maxOpen), func(t *testing.T) {
			business, err := sql.Open("postgres", integrationDSN)
			require.NoError(t, err)
			defer func() { _ = business.Close() }()
			business.SetMaxOpenConns(maxOpen)
			openLeaseDB := func() (*sql.DB, error) {
				db, err := sql.Open("postgres", integrationDSN)
				if err == nil {
					db.SetMaxOpenConns(1)
					db.SetMaxIdleConns(0)
				}
				return db, err
			}
			repo := &schedulerOutboxRepository{db: business, openLeaseDB: openLeaseDB}
			competitor := &schedulerOutboxRepository{db: business, openLeaseDB: openLeaseDB}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			poll, acquired, err := repo.TryAcquirePollLock(ctx)
			require.NoError(t, err)
			require.True(t, acquired)
			defer poll.Release()
			other, acquired, err := competitor.TryAcquirePollLock(ctx)
			require.NoError(t, err)
			require.False(t, acquired, "separate connections must still contend on the same distributed lock")
			require.Nil(t, other)
			var eventID int64
			require.NoError(t, business.QueryRowContext(ctx,
				"INSERT INTO scheduler_outbox (event_type, created_at) VALUES ($1, NOW() - INTERVAL '1 minute') RETURNING id",
				service.SchedulerOutboxEventAccountLastUsed).Scan(&eventID))
			t.Cleanup(func() {
				_, _ = integrationDB.ExecContext(context.Background(), "DELETE FROM scheduler_outbox WHERE id = $1", eventID)
			})
			_, err = repo.ListPending(ctx, 200)
			require.NoError(t, err)
			require.NoError(t, repo.Ack(ctx, eventID))
			_, err = business.ExecContext(ctx, "UPDATE scheduler_outbox SET processed_at = NOW() - INTERVAL '1 minute' WHERE id = $1", eventID)
			require.NoError(t, err)
			cleanup, acquired, err := repo.TryAcquireCleanupLock(ctx)
			require.NoError(t, err)
			require.True(t, acquired)
			defer cleanup.Release()
			other, acquired, err = competitor.TryAcquireCleanupLock(ctx)
			require.NoError(t, err)
			require.False(t, acquired)
			require.Nil(t, other)
			deleted, err := repo.DeleteProcessed(ctx, 5000)
			require.NoError(t, err)
			require.GreaterOrEqual(t, deleted, int64(1))
			require.Zero(t, business.Stats().InUse)
			cleanup.Release()
			poll.Release()
			other, acquired, err = competitor.TryAcquirePollLock(ctx)
			require.NoError(t, err)
			require.True(t, acquired, "release must end the previous session's ownership")
			other.Release()
		})
	}
}
