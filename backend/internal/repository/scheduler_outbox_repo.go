package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

type schedulerOutboxRepository struct {
	db          *sql.DB
	openLeaseDB func() (*sql.DB, error)
}

type schedulerOutboxCleanupLease struct {
	conn    *sql.Conn
	ownedDB *sql.DB
	lockKey string
}

const (
	schedulerOutboxDefaultCleanSize = 5000
	schedulerOutboxPollLockKey      = "scheduler_outbox_poll"
	schedulerOutboxCleanupLockKey   = "scheduler_outbox_cleanup"
)

// Config is optional for existing callers using externally managed test pools.
// Production injects it so session locks never reserve a business-pool connection.
func NewSchedulerOutboxRepository(db *sql.DB, configs ...*config.Config) service.SchedulerOutboxRepository {
	r := &schedulerOutboxRepository{db: db}
	if len(configs) > 0 && configs[0] != nil {
		dsn := configs[0].Database.DSNWithTimezone(configs[0].Timezone)
		r.openLeaseDB = func() (*sql.DB, error) {
			connector, err := pq.NewConnector(dsn)
			if err != nil {
				return nil, err
			}
			leaseDB := sql.OpenDB(connector)
			leaseDB.SetMaxOpenConns(1)
			leaseDB.SetMaxIdleConns(0)
			return leaseDB, nil
		}
	}
	return r
}

func (r *schedulerOutboxRepository) ListAfterAndReleaseDedup(ctx context.Context, _ int64, limit int) ([]service.SchedulerOutboxEvent, error) {
	return r.ListPending(ctx, limit)
}

func (r *schedulerOutboxRepository) FirstCreatedAtAfter(ctx context.Context, _ int64) (time.Time, bool, error) {
	return r.FirstPendingCreatedAt(ctx)
}

func (r *schedulerOutboxRepository) MaxID(ctx context.Context) (int64, error) {
	var maxID int64
	if err := r.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(id), 0) FROM scheduler_outbox").Scan(&maxID); err != nil {
		return 0, err
	}
	return maxID, nil
}

func (r *schedulerOutboxRepository) DeleteConsumedUpTo(ctx context.Context, _ int64, limit int) (int64, error) {
	return r.DeleteProcessed(ctx, limit)
}

func (r *schedulerOutboxRepository) TryAcquireCleanupLock(ctx context.Context) (service.SchedulerOutboxLease, bool, error) {
	return r.tryAcquireLock(ctx, schedulerOutboxCleanupLockKey)
}

func (l *schedulerOutboxCleanupLease) Release() {
	if l == nil || l.conn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := l.conn.ExecContext(ctx, "SELECT pg_advisory_unlock(hashtext($1))", l.lockKey); err != nil {
		// Never return a possibly locked session to an externally managed pool.
		_ = l.conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	_ = l.conn.Close()
	l.conn = nil
	if l.ownedDB != nil {
		_ = l.ownedDB.Close()
		l.ownedDB = nil
	}
}

func (r *schedulerOutboxRepository) ListPending(ctx context.Context, limit int) ([]service.SchedulerOutboxEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `
		WITH selected AS MATERIALIZED (
			SELECT id, event_type, account_id, group_id, payload, created_at
			FROM scheduler_outbox
			WHERE processed_at IS NULL
			ORDER BY id ASC
			LIMIT $1
			FOR UPDATE
		), released AS (
			UPDATE scheduler_outbox AS o
			SET dedup_key = NULL
			FROM selected AS s
			WHERE o.id = s.id AND o.dedup_key IS NOT NULL
			RETURNING o.id
		)
		SELECT s.id, s.event_type, s.account_id, s.group_id, s.payload, s.created_at
		FROM selected AS s
		CROSS JOIN (SELECT COUNT(*) FROM released) AS release_barrier
		ORDER BY s.id ASC
	`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	events := make([]service.SchedulerOutboxEvent, 0, limit)
	for rows.Next() {
		var payloadRaw []byte
		var accountID, groupID sql.NullInt64
		var event service.SchedulerOutboxEvent
		if err := rows.Scan(&event.ID, &event.EventType, &accountID, &groupID, &payloadRaw, &event.CreatedAt); err != nil {
			return nil, err
		}
		if accountID.Valid {
			v := accountID.Int64
			event.AccountID = &v
		}
		if groupID.Valid {
			v := groupID.Int64
			event.GroupID = &v
		}
		if len(payloadRaw) > 0 {
			var payload map[string]any
			if err := json.Unmarshal(payloadRaw, &payload); err != nil {
				return nil, err
			}
			event.Payload = payload
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

func (r *schedulerOutboxRepository) Ack(ctx context.Context, id int64) error {
	if id <= 0 {
		return fmt.Errorf("invalid scheduler outbox event id %d", id)
	}
	var ackedID int64
	err := r.db.QueryRowContext(ctx, `
		UPDATE scheduler_outbox
		SET processed_at = COALESCE(processed_at, NOW()), dedup_key = NULL
		WHERE id = $1
		RETURNING id
	`, id).Scan(&ackedID)
	if err != nil {
		return err
	}
	if ackedID != id {
		return fmt.Errorf("scheduler outbox ack returned unexpected id %d for %d", ackedID, id)
	}
	return nil
}

func (r *schedulerOutboxRepository) FirstPendingCreatedAt(ctx context.Context) (time.Time, bool, error) {
	var createdAt time.Time
	err := r.db.QueryRowContext(ctx, `
		SELECT created_at FROM scheduler_outbox
		WHERE processed_at IS NULL
		ORDER BY id ASC LIMIT 1
	`).Scan(&createdAt)
	if err == sql.ErrNoRows {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return createdAt, true, nil
}

func (r *schedulerOutboxRepository) DeleteProcessed(ctx context.Context, limit int) (int64, error) {
	if limit <= 0 {
		limit = schedulerOutboxDefaultCleanSize
	}
	result, err := r.db.ExecContext(ctx, `
		WITH doomed AS (
			SELECT id FROM scheduler_outbox
			WHERE processed_at IS NOT NULL
				AND created_at < NOW() - INTERVAL '10 seconds'
				AND processed_at < NOW() - INTERVAL '10 seconds'
			ORDER BY id ASC LIMIT $1
		)
		DELETE FROM scheduler_outbox o USING doomed d WHERE o.id = d.id
	`, limit)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (r *schedulerOutboxRepository) TryAcquirePollLock(ctx context.Context) (service.SchedulerOutboxLease, bool, error) {
	return r.tryAcquireLock(ctx, schedulerOutboxPollLockKey)
}

func (r *schedulerOutboxRepository) tryAcquireLock(ctx context.Context, lockKey string) (service.SchedulerOutboxLease, bool, error) {
	leaseDB := r.db
	var ownedDB *sql.DB
	if r.openLeaseDB != nil {
		var err error
		leaseDB, err = r.openLeaseDB()
		if err != nil {
			return nil, false, err
		}
		ownedDB = leaseDB
	}
	// Close a dedicated source on every unsuccessful acquisition, including
	// context cancellation. Successful leases close it on Release.
	handedOff := false
	defer func() {
		if !handedOff && ownedDB != nil {
			_ = ownedDB.Close()
		}
	}()
	conn, err := leaseDB.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	var acquired bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock(hashtext($1))", lockKey).Scan(&acquired); err != nil {
		// A failed response may follow a successful server-side acquisition.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		return nil, false, err
	}
	if !acquired {
		_ = conn.Close()
		return nil, false, nil
	}
	handedOff = true
	return &schedulerOutboxCleanupLease{conn: conn, ownedDB: ownedDB, lockKey: lockKey}, true, nil
}

func enqueueSchedulerOutbox(ctx context.Context, exec sqlExecutor, eventType string, accountID *int64, groupID *int64, payload any) error {
	if exec == nil {
		return nil
	}
	var payloadArg any
	var payloadJSON []byte
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		payloadArg = encoded
		payloadJSON = encoded
	}
	query := `
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		VALUES ($1, $2, $3, $4)
	`
	args := []any{eventType, accountID, groupID, payloadArg}
	if schedulerOutboxEventSupportsDedup(eventType) {
		dedupKey := schedulerOutboxDedupKey(eventType, accountID, groupID, payloadJSON)
		query = `
			INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload, dedup_key)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (dedup_key) WHERE dedup_key IS NOT NULL DO NOTHING
		`
		args = append(args, dedupKey)
	}
	_, err := exec.ExecContext(ctx, query, args...)
	return err
}

func schedulerOutboxDedupKey(eventType string, accountID *int64, groupID *int64, payloadJSON []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(eventType))
	_, _ = h.Write([]byte{0})
	if accountID != nil {
		_, _ = h.Write([]byte(strconv.FormatInt(*accountID, 10)))
	}
	_, _ = h.Write([]byte{0})
	if groupID != nil {
		_, _ = h.Write([]byte(strconv.FormatInt(*groupID, 10)))
	}
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(payloadJSON)
	return fmt.Sprintf("scheduler_outbox:%s", hex.EncodeToString(h.Sum(nil)))
}

func schedulerOutboxEventSupportsDedup(eventType string) bool {
	switch eventType {
	case service.SchedulerOutboxEventAccountChanged,
		service.SchedulerOutboxEventGroupChanged,
		service.SchedulerOutboxEventFullRebuild:
		return true
	default:
		return false
	}
}
