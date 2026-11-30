package service

import (
	"context"
	"time"
)

type SchedulerOutboxEvent struct {
	ID        int64
	EventType string
	AccountID *int64
	GroupID   *int64
	Payload   map[string]any
	CreatedAt time.Time
}

// SchedulerOutboxRepository 提供调度 outbox 的读取接口。
type SchedulerOutboxRepository interface {
	ListPending(ctx context.Context, limit int) ([]SchedulerOutboxEvent, error)
	Ack(ctx context.Context, id int64) error
	FirstPendingCreatedAt(ctx context.Context) (time.Time, bool, error)
	DeleteProcessed(ctx context.Context, limit int) (int64, error)
	TryAcquirePollLock(ctx context.Context) (SchedulerOutboxLease, bool, error)
	ListAfterAndReleaseDedup(ctx context.Context, afterID int64, limit int) ([]SchedulerOutboxEvent, error)
	// FirstCreatedAtAfter 保留旧调用兼容；忽略水位，按 processed_at 查询待处理事件。
	FirstCreatedAtAfter(ctx context.Context, afterID int64) (time.Time, bool, error)
	MaxID(ctx context.Context) (int64, error)
	DeleteConsumedUpTo(ctx context.Context, watermark int64, limit int) (int64, error)
	TryAcquireCleanupLock(ctx context.Context) (SchedulerOutboxCleanupLease, bool, error)
}

// SchedulerOutboxCleanupLease holds the PostgreSQL advisory lock used by
// scheduler outbox cleanup.
type SchedulerOutboxLease interface {
	Release()
}

type SchedulerOutboxCleanupLease = SchedulerOutboxLease
