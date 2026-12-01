//go:build integration

package repository

import (
	"context"
	"database/sql"
	"net"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestSchedulerOutboxLegacySchemaUpgradeRecoversInterruptedIndex(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	const (
		processedMigration = "230_scheduler_outbox_processed_at.sql"
		pendingMigration   = "231_scheduler_outbox_processed_pending_index_notx.sql"
		pendingIndex       = "idx_scheduler_outbox_pending_processed_at"
	)
	const schema = "public"
	databaseName := "scheduleroutboxupgrade" + strings.ReplaceAll(uuid.NewString(), "-", "")
	require.Regexp(t, `^scheduleroutboxupgrade[a-f0-9]{32}$`, databaseName)
	// TestMain obtains this DSN exclusively from its disposable PostgreSQL container.
	containerDSN, err := url.Parse(integrationDSN)
	require.NoError(t, err)
	require.Contains(t, []string{"postgres", "postgresql"}, containerDSN.Scheme)
	host := containerDSN.Hostname()
	ip := net.ParseIP(host)
	require.True(t, host == "localhost" || (ip != nil && ip.IsLoopback()), "expected a local container endpoint")
	port, err := strconv.Atoi(containerDSN.Port())
	require.NoError(t, err, "container endpoint must have an explicit mapped port")
	require.True(t, port > 0 && port <= 65535, "invalid container port")
	require.Equal(t, "/sub2api_test", containerDSN.Path)
	// Reject connection overrides: the URL authority and path must select the target.
	for key := range containerDSN.Query() {
		require.Contains(t, []string{"sslmode", "TimeZone"}, key)
	}
	require.NotEqual(t, strings.TrimPrefix(containerDSN.Path, "/"), databaseName)
	adminDB, err := sql.Open("postgres", containerDSN.String())
	require.NoError(t, err)
	adminDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, adminDB.Close()) })
	var sourceDatabase string
	require.NoError(t, adminDB.QueryRowContext(ctx, "SELECT current_database()").Scan(&sourceDatabase))
	require.Equal(t, "sub2api_test", sourceDatabase)
	// CREATE DATABASE must run outside a transaction; never reuse integrationDB.
	_, err = adminDB.ExecContext(ctx, "CREATE DATABASE "+pq.QuoteIdentifier(databaseName)+" TEMPLATE template0")
	require.NoError(t, err)
	var databasePools []*sql.DB
	// Register only after CREATE succeeds, and close every target pool before DROP.
	t.Cleanup(func() {
		for _, pool := range databasePools {
			if err := pool.Close(); err != nil {
				t.Errorf("close isolated database connection pool: %v", err)
			}
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, err := adminDB.ExecContext(cleanupCtx, "DROP DATABASE "+pq.QuoteIdentifier(databaseName))
		require.NoError(t, err)
	})
	openIsolatedDB := func(lockTimeout string) *sql.DB {
		t.Helper()
		dsn := *containerDSN
		dsn.Path = "/" + databaseName
		dsn.RawPath = ""
		query := dsn.Query()
		query.Set("search_path", schema)
		query.Set("lock_timeout", lockTimeout)
		query.Set("statement_timeout", "15s")
		dsn.RawQuery = query.Encode()
		db, err := sql.Open("postgres", dsn.String())
		require.NoError(t, err)
		databasePools = append(databasePools, db)
		db.SetMaxOpenConns(2)
		var currentDatabase, currentSchema string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database(), current_schema()").Scan(&currentDatabase, &currentSchema))
		require.Equal(t, databaseName, currentDatabase)
		require.Equal(t, schema, currentSchema)
		return db
	}
	db := openIsolatedDB("0")
	var hasAtlas bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT to_regclass('public.atlas_schema_revisions') IS NOT NULL").Scan(&hasAtlas))
	require.False(t, hasAtlas, "exercise the real public-schema Atlas bootstrap")

	for _, name := range []string{
		"036_scheduler_outbox.sql",
		"152_scheduler_outbox_dedup_key.sql",
		"153_scheduler_outbox_pending_dedup_key_index_notx.sql",
	} {
		content, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, string(content))
		require.NoError(t, err, "create legacy fixture from %s", name)
	}
	var hasProcessedAt bool
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = 'scheduler_outbox' AND column_name = 'processed_at'
		)
	`, schema).Scan(&hasProcessedAt))
	require.False(t, hasProcessedAt, "the backlog must predate migration 230")
	_, err = db.ExecContext(ctx, `
		INSERT INTO scheduler_outbox (id, event_type, account_id, group_id, payload, created_at, dedup_key) VALUES
			(11, 'account_changed', 101, NULL, '{"source":"legacy-account"}', '2020-01-01 00:00:00+00', 'legacy-account'),
			(42, 'account_last_used', 102, 201, '{"source":"legacy-last-used"}', '2020-01-02 00:00:00+00', 'legacy-last-used'),
			(73, 'group_changed', NULL, 202, '{"source":"legacy-group"}', '2020-01-03 00:00:00+00', NULL)
	`)
	require.NoError(t, err)
	var legacyRows string
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT jsonb_agg(to_jsonb(o) ORDER BY id)::text FROM scheduler_outbox o
	`).Scan(&legacyRows))
	assertLegacyPending := func() {
		t.Helper()
		var total, pending int
		var rows string
		require.NoError(t, db.QueryRowContext(ctx, `
			SELECT COUNT(*), COUNT(*) FILTER (WHERE processed_at IS NULL),
				jsonb_agg(to_jsonb(o) - 'processed_at' ORDER BY id)::text
			FROM scheduler_outbox o
		`).Scan(&total, &pending, &rows))
		require.Equal(t, 3, total)
		require.Equal(t, total, pending, "legacy events must remain pending")
		require.Equal(t, legacyRows, rows, "preserve every legacy column, including payload and dedup_key")
	}
	readLedger := func() string {
		t.Helper()
		var ledger string
		require.NoError(t, db.QueryRowContext(ctx, `
			SELECT jsonb_agg(to_jsonb(m) ORDER BY filename)::text FROM schema_migrations m
		`).Scan(&ledger))
		return ledger
	}
	readIndex := func() (int64, bool, bool) {
		t.Helper()
		var oid int64
		var valid, ready bool
		require.NoError(t, db.QueryRowContext(ctx, `
			SELECT i.indexrelid::bigint, i.indisvalid, i.indisready
			FROM pg_index i
			JOIN pg_class idx ON idx.oid = i.indexrelid
			JOIN pg_namespace ns ON ns.oid = idx.relnamespace
			WHERE ns.nspname = $1 AND idx.relname = $2
				AND i.indrelid = 'scheduler_outbox'::regclass
		`, schema, pendingIndex).Scan(&oid, &valid, &ready))
		return oid, valid, ready
	}

	fsys := fstest.MapFS{}
	for _, name := range []string{processedMigration, pendingMigration} {
		content, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		fsys[name] = &fstest.MapFile{Data: content}
	}
	require.NoError(t, applyMigrationsFS(ctx, db, fstest.MapFS{processedMigration: fsys[processedMigration]}))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT to_regclass('public.atlas_schema_revisions') IS NOT NULL").Scan(&hasAtlas))
	require.True(t, hasAtlas, "the real runner must bootstrap Atlas in public")
	assertLegacyPending()
	columnLedger := readLedger()

	// The writer precedes CREATE INDEX CONCURRENTLY, which commits an invalid catalog
	// entry before waiting for this transaction at its first scan. No timing race or sleep.
	writer, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = writer.Rollback() }()
	_, err = writer.ExecContext(ctx, "UPDATE scheduler_outbox SET payload = payload WHERE id = 11")
	require.NoError(t, err)
	interruptedDB := openIsolatedDB("1s")
	err = applyMigrationsFS(ctx, interruptedDB, fsys)
	require.ErrorContains(t, err, pendingMigration)
	var pgErr *pq.Error
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, pq.ErrorCode("55P03"), pgErr.Code, "interrupt at the writer lock using PostgreSQL lock_timeout")
	invalidOID, valid, ready := readIndex()
	require.False(t, valid, "the interrupted build must leave an actual invalid index")
	require.False(t, ready, "the writer must prevent even the first index scan")
	require.Equal(t, columnLedger, readLedger(), "failed 231 must not be recorded; completed 230 must survive")
	assertLegacyPending()
	require.NoError(t, writer.Rollback())

	require.NoError(t, applyMigrationsFS(ctx, db, fsys), "retry through the real migration runner")
	recoveredOID, valid, ready := readIndex()
	require.True(t, valid, "runner must rebuild the invalid index in the selected schema")
	require.True(t, ready, "recovered index must accept writes")
	require.NotEqual(t, invalidOID, recoveredOID, "recovery must replace the failed index")
	assertLegacyPending()
	var applied int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&applied))
	require.Equal(t, 2, applied, "record both 230 and 231 after recovery")
	recoveredLedger := readLedger()

	require.NoError(t, applyMigrationsFS(ctx, db, fsys), "completed upgrade must be idempotent")
	replayedOID, valid, ready := readIndex()
	require.Equal(t, recoveredOID, replayedOID, "rerunning must retain the valid index")
	require.True(t, valid)
	require.True(t, ready)
	require.Equal(t, recoveredLedger, readLedger(), "rerunning must preserve checksums and applied_at")
	assertLegacyPending()

	events, err := NewSchedulerOutboxRepository(db).ListPending(ctx, 10)
	require.NoError(t, err)
	require.Len(t, events, 3, "upgraded backlog must be readable by the current repository")
	for i, id := range []int64{11, 42, 73} {
		require.Equal(t, id, events[i].ID)
	}
}
