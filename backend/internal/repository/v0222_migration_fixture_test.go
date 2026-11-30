//go:build unit || integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// This helper accepts only the disposable cluster created by run-fixture.sh.
// It checks the live data directory before creating a new, fixed-name database.
func v0222CreateDatabase(ctx context.Context, name string) (*sql.DB, string, error) {
	if os.Getenv("V0222_PG_FIXTURE") != "1" {
		return nil, "", fmt.Errorf("set V0222_PG_FIXTURE=1")
	}
	root := filepath.ToSlash(os.Getenv("V0222_PG_ROOT"))
	prefix := "/var/tmp/sub2api-v0222-pg-20261117."
	if runtime.GOOS == "windows" {
		prefix = strings.TrimRight(filepath.ToSlash(os.TempDir()), "/") + "/sub2api-v0222-pg-20261117."
	}
	if !strings.HasPrefix(root, prefix) || filepath.ToSlash(filepath.Clean(root)) != root {
		return nil, "", fmt.Errorf("unexpected disposable cluster root: %q", root)
	}
	port, err := strconv.Atoi(os.Getenv("V0222_PG_PORT"))
	if err != nil || port < 1024 || port > 65535 {
		return nil, "", fmt.Errorf("invalid fixture port")
	}
	if name != "v0222_migration_fixture" && name != "v0222_repository_fixture" {
		return nil, "", fmt.Errorf("unexpected fixture database")
	}
	dsn := fmt.Sprintf("postgres://fixture@127.0.0.1:%d/", port)
	admin, err := sql.Open("postgres", dsn+"postgres?sslmode=disable&TimeZone=UTC&connect_timeout=5")
	if err != nil {
		return nil, "", err
	}
	defer admin.Close()
	var directory, user string
	var version int
	if err := admin.QueryRowContext(ctx, "SELECT current_setting('data_directory'),current_setting('server_version_num')::int,current_user").Scan(&directory, &version, &user); err != nil {
		return nil, "", err
	}
	if filepath.ToSlash(directory) != root+"/data" || version != 180006 || user != "fixture" {
		return nil, "", fmt.Errorf("fixture identity mismatch: directory=%q version=%d user=%q", directory, version, user)
	}
	// No DROP: an existing database is an isolation failure, rather than data to reset.
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+pq.QuoteIdentifier(name)); err != nil {
		return nil, "", err
	}
	dsn += name + "?sslmode=disable&TimeZone=UTC&connect_timeout=5"
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, "", err
	}
	db.SetMaxOpenConns(40)
	return db, dsn, nil
}

func TestV0222MigrationFixture(t *testing.T) {
	if os.Getenv("V0222_PG_FIXTURE") != "1" {
		t.Skip("set V0222_PG_FIXTURE=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	require.NoError(t, timezone.Init("UTC"))
	baselinePath := os.Getenv("V0222_BASELINE_DIR")
	require.NotEmpty(t, baselinePath)
	baseline := os.DirFS(baselinePath)
	names, err := fs.Glob(baseline, "*.sql")
	require.NoError(t, err)
	require.Len(t, names, 301)
	for _, name := range names {
		require.False(t, strings.HasPrefix(name, "247") || strings.Contains(name, "mcp_oauth"), name)
		before, err := fs.ReadFile(baseline, name)
		require.NoError(t, err)
		after, err := fs.ReadFile(migrations.FS, name)
		require.NoError(t, err)
		require.Equal(t, before, after, "deployed baseline changed: %s", name)
	}
	added := fstest.MapFS{}
	for _, name := range []string{"251_group_force_openai_ultrafast.sql", "251_group_usage_rollup_nonblocking_build.sql"} {
		data, err := fs.ReadFile(migrations.FS, name)
		require.NoError(t, err)
		added[name] = &fstest.MapFile{Data: data}
	}
	all, err := fs.Glob(migrations.FS, "*.sql")
	require.NoError(t, err)
	require.Len(t, all, 303)
	db, _, err := v0222CreateDatabase(ctx, "v0222_migration_fixture")
	require.NoError(t, err)
	defer db.Close()
	var tables int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname='public'").Scan(&tables))
	require.Zero(t, tables)
	start := time.Now()
	require.NoError(t, applyMigrationsFS(ctx, db, baseline))
	t.Logf("empty database -> complete deployed baseline: 301 migrations in %s", time.Since(start))
	exec := func(query string) { _, err := db.ExecContext(ctx, query); require.NoError(t, err, query) }
	exec("INSERT INTO users (email,password_hash,balance) VALUES ('historical@example.invalid','synthetic',10)")
	exec("INSERT INTO groups (name,platform) VALUES ('historical','openai')")
	exec("INSERT INTO api_keys (user_id,key,name,group_id) VALUES (1,'synthetic-fixture-key','fixture',1)")
	exec("INSERT INTO accounts (name,platform,type) VALUES ('fixture','openai','apikey')")
	exec("INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,request_id,model,cache_creation_tokens,total_cost,actual_cost,created_at) VALUES (1,1,1,1,'historical','fixture-model',123,0.125,0.0625,'2026-11-14 08:00:00+00')")
	exec("UPDATE usage_group_rollup_state SET closed_before='2026-11-15',retained_from='2026-11-14 00:00:00+00',timezone_name='UTC' WHERE id=1")
	exec("INSERT INTO usage_group_daily_rollups (bucket_date,group_id,actual_cost) VALUES ('2026-11-14',1,0.0625)")
	exec("INSERT INTO channels (name) VALUES ('historical')")
	exec("INSERT INTO channel_model_pricing (channel_id,cache_write_price) VALUES (1,0.0000008125)")
	exec("INSERT INTO channel_pricing_intervals (pricing_id,cache_write_price) VALUES (1,0.0000008125)")
	exec("INSERT INTO channel_account_stats_pricing_rules (channel_id,name) VALUES (1,'historical')")
	exec("INSERT INTO channel_account_stats_model_pricing (rule_id,cache_write_price) VALUES (1,0.0000008125)")
	exec("INSERT INTO channel_account_stats_pricing_intervals (pricing_id,cache_write_price) VALUES (1,0.0000008125)")
	var stateBefore, stateAfter string
	stateQuery := "SELECT json_build_array(closed_before,retained_from,timezone_name,updated_at)::text FROM usage_group_rollup_state WHERE id=1"
	require.NoError(t, db.QueryRowContext(ctx, stateQuery).Scan(&stateBefore))
	start = time.Now()
	require.NoError(t, applyMigrationsFS(ctx, db, added))
	t.Logf("incremental upgrade: 2 migrations in %s", time.Since(start))
	require.NoError(t, db.QueryRowContext(ctx, stateQuery).Scan(&stateAfter))
	require.Equal(t, stateBefore, stateAfter, "existing rollup state changed during migration")

	t.Run("historical_defaults_and_ultrafast_roundtrip", func(t *testing.T) {
		var enabled, floor, nullable bool
		require.NoError(t, db.QueryRowContext(ctx, "SELECT force_openai_ultrafast FROM groups WHERE id=1").Scan(&enabled))
		require.False(t, enabled)
		require.NoError(t, db.QueryRowContext(ctx, "SELECT expired_before=TIMESTAMPTZ '1970-01-01 00:00:00+00',building_until IS NULL AND build_dirty_from IS NULL FROM usage_group_rollup_state WHERE id=1").Scan(&floor, &nullable))
		require.True(t, floor)
		require.True(t, nullable)
		var tokens, short, long int
		var total, actual string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT cache_creation_tokens,cache_creation_30m_tokens,cache_creation_12h_tokens,total_cost::text,actual_cost::text FROM usage_logs WHERE request_id='historical'").Scan(&tokens, &short, &long, &total, &actual))
		require.Equal(t, 123, tokens)
		require.Zero(t, short)
		require.Zero(t, long)
		require.Equal(t, "0.1250000000", total)
		require.Equal(t, "0.0625000000", actual)
		for _, table := range []string{"channel_model_pricing", "channel_pricing_intervals", "channel_account_stats_model_pricing", "channel_account_stats_pricing_intervals"} {
			var generic float64
			var ttl sql.NullFloat64
			require.NoError(t, db.QueryRowContext(ctx, "SELECT cache_write_price,cache_write_12h_price FROM "+table+" LIMIT 1").Scan(&generic, &ttl))
			require.InDelta(t, 0.0000008125, generic, 1e-15)
			require.False(t, ttl.Valid)
		}
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := newGroupRepositoryWithSQL(client, db)
		group, err := repo.GetByID(ctx, 1)
		require.NoError(t, err)
		require.False(t, group.ForceOpenAIUltrafast)
		for _, value := range []bool{true, false} {
			group.ForceOpenAIUltrafast = value
			require.NoError(t, repo.Update(ctx, group))
			stored, err := repo.GetByID(ctx, group.ID)
			require.NoError(t, err)
			require.Equal(t, value, stored.ForceOpenAIUltrafast)
		}
		fresh, err := client.Group.Create().SetName("default-ultrafast").Save(ctx)
		require.NoError(t, err)
		require.False(t, fresh.ForceOpenaiUltrafast)
		t.Log("historical usage, costs, four generic prices and rollup state preserved; 30m/12h=0, TTL=NULL, epoch floor, build fields=NULL; UltraFast false/default/true/false verified")
	})

	t.Run("runner_and_raw_sql_replay", func(t *testing.T) {
		require.NoError(t, applyMigrationsFS(ctx, db, migrations.FS))
		require.NoError(t, applyMigrationsFS(ctx, db, migrations.FS))
		// Runner replay skips recorded SQL; replay DDL in a transaction as a separate assertion.
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		for range 2 {
			for _, name := range []string{"251_group_force_openai_ultrafast.sql", "251_group_usage_rollup_nonblocking_build.sql"} {
				_, err := tx.ExecContext(ctx, string(added[name].Data))
				require.NoError(t, err)
			}
		}
		require.NoError(t, tx.Commit())
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations").Scan(&count))
		require.Equal(t, 303, count)
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename LIKE '%mcp%'").Scan(&count))
		require.Zero(t, count)
		t.Log("303 migration records stable after two complete runner replays and two raw 251 DDL replays; no MCP tables")
	})

	t.Run("legacy_migration_and_sql_compatibility", func(t *testing.T) {
		// The deployed runner is byte-identical (recorded by prepare-evidence.py).
		// Running its original 301-file FS on an upgraded DB must tolerate the two extra records.
		require.NoError(t, applyMigrationsFS(ctx, db, baseline))
		data, err := os.ReadFile(filepath.Join(filepath.Dir(baselinePath), "legacy-columns.json"))
		require.NoError(t, err)
		var projections map[string][]string
		require.NoError(t, json.Unmarshal(data, &projections))
		for _, table := range []string{"groups", "usage_logs"} {
			columns := projections[table]
			require.NotEmpty(t, columns)
			quoted := make([]string, len(columns))
			values := make([]any, len(columns))
			for i, name := range columns {
				quoted[i] = pq.QuoteIdentifier(name)
				values[i] = new(any)
			}
			require.NoError(t, db.QueryRowContext(ctx, "SELECT "+strings.Join(quoted, ",")+" FROM "+pq.QuoteIdentifier(table)+" WHERE id=1").Scan(values...))
			t.Logf("deployed %s projection: all %d old columns readable", table, len(columns))
		}
		exec("INSERT INTO groups (name,platform,force_openai_fast) VALUES ('old-writer','openai',true)")
		exec("UPDATE groups SET description='old shape write' WHERE name='old-writer'")
		var ultrafast, fast bool
		require.NoError(t, db.QueryRowContext(ctx, "SELECT force_openai_ultrafast,force_openai_fast FROM groups WHERE name='old-writer'").Scan(&ultrafast, &fast))
		require.False(t, ultrafast)
		require.True(t, fast)
		exec("INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,request_id,model,actual_cost,created_at) VALUES (1,1,1,1,'legacy-after-upgrade','fixture-model',0.25,'2026-11-16 08:00:00+00')")
		exec("UPDATE usage_logs SET actual_cost=0.5 WHERE request_id='legacy-after-upgrade'")
		exec("DELETE FROM usage_logs WHERE request_id='legacy-after-upgrade'")
		exec("UPDATE usage_group_rollup_state SET closed_before='2026-11-15',retained_from='2026-11-14 00:00:00+00',timezone_name='UTC' WHERE id=1")
		t.Log("legacy 301-file migration replay, group INSERT/UPDATE and usage INSERT/UPDATE/DELETE work on upgraded schema; old executable/startup/jobs not exercised")
	})

	t.Run("full_schema_rebuild_does_not_block_repository_writes", func(t *testing.T) {
		v0222FullSchemaBuild(t, ctx, db)
	})
}

func v0222FullSchemaBuild(t *testing.T, ctx context.Context, db *sql.DB) {
	blocker, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer blocker.Rollback()
	_, err = blocker.ExecContext(ctx, "LOCK TABLE usage_group_daily_rollups IN SHARE MODE")
	require.NoError(t, err)
	today := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	dashboard := newDashboardAggregationRepositoryWithSQL(db)
	done := make(chan error, 1)
	go func() { done <- dashboard.SyncGroupUsageRollups(ctx, today) }()
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		require.NoError(t, db.QueryRowContext(waitCtx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND position('DELETE FROM usage_group_daily_rollups' in query)>0)").Scan(&waiting))
		if waiting {
			break
		}
		select {
		case <-ticker.C:
		case <-waitCtx.Done():
			t.Fatal("rollup did not reach blocked computation")
		}
	}
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	usage := newUsageLogRepositoryWithSQL(client, db)
	writeCtx, writeCancel := context.WithTimeout(ctx, 3*time.Second)
	defer writeCancel()
	start := time.Now()
	for _, mode := range []string{"single", "batch", "best_effort"} {
		log := &service.UsageLog{UserID: 1, APIKeyID: 1, AccountID: 1, GroupID: func() *int64 { v := int64(1); return &v }(), RequestID: "build-" + mode, Model: "fixture-model", ActualCost: 1, CacheCreationTokens: 7, CacheCreation30mTokens: 2, CacheCreation12hTokens: 5, CreatedAt: today.Add(-12 * time.Hour)}
		switch mode {
		case "single":
			inserted, err := usage.createSingle(writeCtx, db, log)
			require.NoError(t, err)
			require.True(t, inserted)
		case "batch":
			inserted, err := usage.Create(writeCtx, log)
			require.NoError(t, err)
			require.True(t, inserted)
		case "best_effort":
			require.NoError(t, usage.CreateBestEffort(writeCtx, log))
		}
		require.NoError(t, db.QueryRowContext(writeCtx, "SELECT id FROM usage_logs WHERE request_id=$1", log.RequestID).Scan(&log.ID))
		stored, err := usage.GetByID(writeCtx, log.ID)
		require.NoError(t, err)
		require.Equal(t, 2, stored.CacheCreation30mTokens)
		require.Equal(t, 5, stored.CacheCreation12hTokens)
	}
	_, err = db.ExecContext(writeCtx, "INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,request_id,model,actual_cost,created_at) VALUES (1,1,1,1,'today-write','fixture-model',4,'2026-11-17 08:00:00+00'); DELETE FROM usage_logs WHERE request_id='historical'")
	require.NoError(t, err)
	var dirty string
	require.NoError(t, db.QueryRowContext(writeCtx, "SELECT build_dirty_from::text FROM usage_group_rollup_state WHERE id=1").Scan(&dirty))
	require.Equal(t, "2026-11-14", dirty)
	t.Logf("full 303-migration schema: single/batch/best-effort late writes, today's INSERT, historical DELETE completed in %s while rebuild computation remained blocked", time.Since(start))
	require.NoError(t, blocker.Rollback())
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	v0222AssertBuckets(t, ctx, db)
	dashboard.clock = func() time.Time { return today.Add(12 * time.Hour) }
	v0222CleanupWhileWriting(t, ctx, db, usage, dashboard, today)
	require.NoError(t, dashboard.SyncGroupUsageRollups(ctx, today))
	v0222AssertBuckets(t, ctx, db)
	var published, expired string
	var idle bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT closed_before::text,expired_before::date::text,building_until IS NULL AND build_dirty_from IS NULL FROM usage_group_rollup_state WHERE id=1").Scan(&published, &expired, &idle))
	require.Equal(t, "2026-11-17", published)
	require.Equal(t, "2026-11-16", expired)
	require.True(t, idle)
	summary, err := usage.GetAllGroupUsageSummary(ctx, today)
	require.NoError(t, err)
	found := false
	for _, row := range summary {
		if row.GroupID == 1 {
			found = true
			require.InDelta(t, 9, row.TotalCost, 1e-9)
			require.InDelta(t, 6, row.TodayCost, 1e-9)
			require.InDelta(t, 3, row.YesterdayCost, 1e-9)
		}
	}
	require.True(t, found)
	t.Log("dirty range rebuilt, retained floor advanced and readable daily buckets equal retained source totals; actual summary total=9/today=6/yesterday=3 excludes expired buckets")
}

func v0222CleanupWhileWriting(t *testing.T, ctx context.Context, db *sql.DB, usage *usageLogRepository, dashboard *dashboardAggregationRepository, today time.Time) {
	_, err := db.ExecContext(ctx, "INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,request_id,model,actual_cost,created_at) VALUES (1,1,1,1,'cleanup-victim','fixture-model',8,'2026-11-15 08:00:00+00')")
	require.NoError(t, err)
	require.NoError(t, dashboard.SyncGroupUsageRollups(ctx, today))
	blocker, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer blocker.Rollback()
	var id int64
	require.NoError(t, blocker.QueryRowContext(ctx, "SELECT id FROM usage_logs WHERE request_id='cleanup-victim' FOR UPDATE").Scan(&id))
	done := make(chan error, 1)
	go func() { done <- dashboard.CleanupUsageLogs(ctx, today.Add(-24*time.Hour)) }()
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		require.NoError(t, db.QueryRowContext(waitCtx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND position('WITH victims AS (' in query)>0)").Scan(&waiting))
		if waiting {
			break
		}
		select {
		case <-ticker.C:
		case <-waitCtx.Done():
			t.Fatal("cleanup did not reach blocked DELETE")
		}
	}
	writeCtx, writeCancel := context.WithTimeout(ctx, 3*time.Second)
	defer writeCancel()
	groupID := int64(1)
	log := &service.UsageLog{UserID: 1, APIKeyID: 1, AccountID: 1, GroupID: &groupID, RequestID: "cleanup-concurrent-write", Model: "fixture-model", ActualCost: 2, CreatedAt: today.Add(12 * time.Hour)}
	start := time.Now()
	inserted, err := usage.Create(writeCtx, log)
	require.NoError(t, err)
	require.True(t, inserted)
	var stored float64
	require.NoError(t, db.QueryRowContext(writeCtx, "SELECT actual_cost FROM usage_logs WHERE request_id=$1", log.RequestID).Scan(&stored))
	require.Equal(t, 2.0, stored)
	t.Logf("new usage repository batch write completed in %s while retention DELETE remained blocked", time.Since(start))
	require.NoError(t, blocker.Rollback())
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var remaining int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs WHERE request_id='cleanup-victim'").Scan(&remaining))
	require.Zero(t, remaining)
}

func v0222AssertBuckets(t *testing.T, ctx context.Context, db *sql.DB) {
	var mismatch int
	// Only the published retained window is readable; expired physical buckets may remain.
	query := "WITH expected AS (SELECT (created_at AT TIME ZONE 'UTC')::date bucket_date,group_id,sum(actual_cost) actual_cost FROM usage_logs,usage_group_rollup_state s WHERE group_id IS NOT NULL AND created_at>=s.expired_before AND created_at>=date_trunc('day',s.retained_from) AND created_at<s.closed_before::timestamptz GROUP BY 1,2), actual AS (SELECT r.bucket_date,r.group_id,r.actual_cost FROM usage_group_daily_rollups r CROSS JOIN usage_group_rollup_state s WHERE r.bucket_date>=GREATEST(s.retained_from,s.expired_before)::date AND r.bucket_date<s.closed_before) SELECT count(*) FROM expected FULL JOIN actual USING(bucket_date,group_id) WHERE expected.actual_cost IS DISTINCT FROM actual.actual_cost"
	require.NoError(t, db.QueryRowContext(ctx, query).Scan(&mismatch))
	require.Zero(t, mismatch)
}
