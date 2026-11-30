//go:build unit

package repository

import (
	"context"
	"database/sql"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestV0221MigrationFixture(t *testing.T) {
	if os.Getenv("V0221_PG_FIXTURE") != "1" {
		t.Skip("set V0221_PG_FIXTURE=1")
	}
	ctx := context.Background()
	admin, err := sql.Open("postgres", "host=127.0.0.1 port=55442 user=fixture dbname=postgres sslmode=disable")
	require.NoError(t, err)
	defer admin.Close()
	var dataDirectory string
	require.NoError(t, admin.QueryRowContext(ctx, "SHOW data_directory").Scan(&dataDirectory))
	require.Equal(t, "/var/tmp/sub2api-v0221-pg-20261112/data", dataDirectory)
	_, err = admin.ExecContext(ctx, "DROP DATABASE IF EXISTS v0221_migration_fixture")
	require.NoError(t, err)
	_, err = admin.ExecContext(ctx, "CREATE DATABASE v0221_migration_fixture")
	require.NoError(t, err)
	require.NoError(t, admin.Close())
	db, err := sql.Open("postgres", "host=127.0.0.1 port=55442 user=fixture dbname=v0221_migration_fixture sslmode=disable")
	require.NoError(t, err)
	defer db.Close()
	var database, version string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database(),version()").Scan(&database, &version))
	require.Equal(t, "v0221_migration_fixture", database)
	require.Contains(t, version, "PostgreSQL 18")
	t.Log(version)
	var tables int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname='public'").Scan(&tables))
	require.Zero(t, tables, "fixture requires a newly created empty database")
	baseline, added := fstest.MapFS{}, fstest.MapFS{}
	names, err := fs.Glob(migrations.FS, "*.sql")
	require.NoError(t, err)
	for _, name := range names {
		require.False(t, strings.Contains(name, "mcp_oauth"), "excluded MCP migration")
		data, err := fs.ReadFile(migrations.FS, name)
		require.NoError(t, err)
		target := baseline
		if name == usageLogsAPIKeyCostIndexMigration || name == "250_openai_cache_write_ttl.sql" {
			target = added
		}
		target[name] = &fstest.MapFile{Data: data}
	}
	require.Len(t, baseline, 299)
	require.Len(t, added, 2)
	start := time.Now()
	require.NoError(t, applyMigrationsFS(ctx, db, baseline))
	t.Logf("baseline: %d migrations in %s", len(baseline), time.Since(start))

	exec := func(query string) { _, err := db.ExecContext(ctx, query); require.NoError(t, err, query) }
	exec("INSERT INTO users (id,email,password_hash) VALUES (1,'fixture@example.invalid','synthetic')")
	exec("INSERT INTO api_keys (id,user_id,key,name) VALUES (1,1,'synthetic-fixture-key','fixture')")
	exec("INSERT INTO accounts (id,name,platform,type) VALUES (1,'fixture','openai','apikey')")
	exec("INSERT INTO usage_logs (user_id,api_key_id,account_id,request_id,model,cache_creation_tokens,total_cost,actual_cost) VALUES (1,1,1,'historical','fixture-model',123,0.125,0.0625)")
	exec("INSERT INTO channels (name) VALUES ('historical')")
	exec("INSERT INTO channel_model_pricing (channel_id,cache_write_price) VALUES (1,0.0000008125)")
	exec("INSERT INTO channel_pricing_intervals (pricing_id,cache_write_price) VALUES (1,0.0000008125)")
	exec("INSERT INTO channel_account_stats_pricing_rules (channel_id,name) VALUES (1,'historical')")
	exec("INSERT INTO channel_account_stats_model_pricing (rule_id,cache_write_price) VALUES (1,0.0000008125)")
	exec("INSERT INTO channel_account_stats_pricing_intervals (pricing_id,cache_write_price) VALUES (1,0.0000008125)")
	// Failed unique builds leave a real invalid index without catalog mutation.
	exec("CREATE TABLE fixture_invalid_index (value integer)")
	exec("INSERT INTO fixture_invalid_index VALUES (1),(1)")
	_, err = db.ExecContext(ctx, "CREATE UNIQUE INDEX CONCURRENTLY idx_usage_logs_api_key_created_cost ON fixture_invalid_index(value)")
	require.Error(t, err)
	var valid bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT indisvalid FROM pg_index WHERE indexrelid='idx_usage_logs_api_key_created_cost'::regclass").Scan(&valid))
	require.False(t, valid)
	start = time.Now()
	require.NoError(t, applyMigrationsFS(ctx, db, added))
	t.Logf("new migrations: 2 in %s; invalid index recovery exercised", time.Since(start))
	var definition, table string
	var oid int64
	require.NoError(t, db.QueryRowContext(ctx, "SELECT indisvalid,indrelid::regclass::text,pg_get_indexdef(indexrelid),indexrelid::bigint FROM pg_index WHERE indexrelid='idx_usage_logs_api_key_created_cost'::regclass").Scan(&valid, &table, &definition, &oid))
	require.True(t, valid)
	require.Equal(t, "usage_logs", table)
	require.Contains(t, definition, "(api_key_id, created_at)")
	require.Contains(t, definition, "INCLUDE (actual_cost)")
	t.Log(definition)
	require.NoError(t, applyMigrationsFS(ctx, db, baseline))
	require.NoError(t, applyMigrationsFS(ctx, db, added))
	var repeatedOID int64
	require.NoError(t, db.QueryRowContext(ctx, "SELECT 'idx_usage_logs_api_key_created_cost'::regclass::bigint").Scan(&repeatedOID))
	require.Equal(t, oid, repeatedOID)
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations").Scan(&count))
	require.Equal(t, 301, count)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename LIKE '%mcp%'").Scan(&count))
	require.Zero(t, count)
	var oldTokens, shortTokens, longTokens int
	var cost, actual string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT cache_creation_tokens,cache_creation_30m_tokens,cache_creation_12h_tokens,total_cost::text,actual_cost::text FROM usage_logs WHERE request_id='historical'").Scan(&oldTokens, &shortTokens, &longTokens, &cost, &actual))
	require.Equal(t, 123, oldTokens)
	require.Zero(t, shortTokens)
	require.Zero(t, longTokens)
	require.Equal(t, "0.1250000000", cost)
	require.Equal(t, "0.0625000000", actual)
	for _, table := range []string{"channel_model_pricing", "channel_pricing_intervals", "channel_account_stats_model_pricing", "channel_account_stats_pricing_intervals"} {
		var generic float64
		var ttl sql.NullFloat64
		require.NoError(t, db.QueryRowContext(ctx, "SELECT cache_write_price,cache_write_12h_price FROM "+table+" LIMIT 1").Scan(&generic, &ttl))
		require.InDelta(t, 0.0000008125, generic, 1e-15)
		require.False(t, ttl.Valid)
	}
	t.Log("historical usage amounts/tokens and four generic cache prices preserved; new token defaults=0 and TTL prices=NULL; replay unchanged")
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := newUsageLogRepositoryWithSQL(client, db)
	for _, mode := range []string{"single", "batch", "best_effort"} {
		t.Run(mode, func(t *testing.T) {
			log := &service.UsageLog{UserID: 1, APIKeyID: 1, AccountID: 1, RequestID: "fixture-" + mode, Model: "gpt-6-luna", CacheCreationTokens: 2399, CacheCreation30mTokens: 9, CacheCreation12hTokens: 2390, CreatedAt: time.Now().UTC()}
			switch mode {
			case "single":
				inserted, err := repo.createSingle(ctx, db, log)
				require.NoError(t, err)
				require.True(t, inserted)
			case "batch":
				inserted, err := repo.Create(ctx, log)
				require.NoError(t, err)
				require.True(t, inserted)
			case "best_effort":
				require.NoError(t, repo.CreateBestEffort(ctx, log))
				require.NoError(t, db.QueryRowContext(ctx, "SELECT id FROM usage_logs WHERE request_id=$1", log.RequestID).Scan(&log.ID))
			}
			stored, err := repo.GetByID(ctx, log.ID)
			require.NoError(t, err)
			require.Equal(t, 2399, stored.CacheCreationTokens)
			require.Equal(t, 9, stored.CacheCreation30mTokens)
			require.Equal(t, 2390, stored.CacheCreation12hTokens)
			require.Zero(t, stored.CacheCreation5mTokens)
			require.Zero(t, stored.CacheCreation1hTokens)
		})
	}
	v0221VerifyPrices(t, ctx, db)

}

func v0221VerifyPrices(t *testing.T, ctx context.Context, db *sql.DB) {
	repo := &channelRepository{db: db}
	generic, long := 0.8125e-6, 1.625e-6
	channel := &service.Channel{Name: "ttl-fixture", Status: service.StatusActive, BillingModelSource: service.BillingModelSourceRequested}
	for _, state := range []string{"nonzero", "zero", "null"} {
		t.Run("prices_"+state, func(t *testing.T) {
			var value *float64
			switch state {
			case "nonzero":
				value = &long
			case "zero":
				zero := 0.0
				value = &zero
			}
			pricing := service.ChannelModelPricing{Platform: service.PlatformOpenAI, Models: []string{"gpt-6-luna"}, BillingMode: service.BillingModeToken, CacheWritePrice: &generic, CacheWrite12hPrice: value, Intervals: []service.PricingInterval{{MinTokens: 100, CacheWritePrice: &generic, CacheWrite12hPrice: value}}}
			channel.ModelPricing = []service.ChannelModelPricing{pricing}
			channel.AccountStatsPricingRules = []service.AccountStatsPricingRule{{Name: "TTL accounting", GroupIDs: []int64{}, AccountIDs: []int64{}, Pricing: []service.ChannelModelPricing{pricing}}}
			if state == "nonzero" {
				require.NoError(t, repo.Create(ctx, channel))
			} else {
				require.NoError(t, repo.Update(ctx, channel))
			}
			check := func(prices []service.ChannelModelPricing) {
				require.Len(t, prices, 1)
				require.Len(t, prices[0].Intervals, 1)
				for _, got := range []*float64{prices[0].CacheWrite12hPrice, prices[0].Intervals[0].CacheWrite12hPrice} {
					if value == nil {
						require.Nil(t, got)
					} else {
						require.NotNil(t, got)
						require.InDelta(t, *value, *got, 1e-15)
					}
				}
				require.NotNil(t, prices[0].CacheWritePrice)
				require.InDelta(t, generic, *prices[0].CacheWritePrice, 1e-15)
			}
			loaded, err := repo.GetByID(ctx, channel.ID)
			require.NoError(t, err)
			check(loaded.ModelPricing)
			require.Len(t, loaded.AccountStatsPricingRules, 1)
			check(loaded.AccountStatsPricingRules[0].Pricing)
			batch, err := repo.batchLoadModelPricing(ctx, []int64{channel.ID})
			require.NoError(t, err)
			check(batch[channel.ID])
			stats, err := repo.batchLoadAccountStatsPricingRules(ctx, []int64{channel.ID})
			require.NoError(t, err)
			require.Len(t, stats[channel.ID], 1)
			check(stats[channel.ID][0].Pricing)
			p := loaded.ModelPricing[0]
			require.NoError(t, repo.UpdateModelPricing(ctx, &p))
			listed, err := repo.ListModelPricing(ctx, channel.ID)
			require.NoError(t, err)
			check(listed)
			require.NoError(t, repo.ReplaceModelPricing(ctx, channel.ID, []service.ChannelModelPricing{p}))
			listed, err = repo.ListModelPricing(ctx, channel.ID)
			require.NoError(t, err)
			check(listed)
		})
	}
}
