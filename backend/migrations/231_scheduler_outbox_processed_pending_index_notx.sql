CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_scheduler_outbox_pending_processed_at
    ON scheduler_outbox (id)
    WHERE processed_at IS NULL;
