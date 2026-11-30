package repository

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestEmailBlacklistBatchDisableWithoutOptionalTables(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "commit", true: "rollback"}[fail], func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			repo, ok := NewUserRepository(client, db).(service.UserEmailBlacklistRepository)
			require.True(t, ok)
			require.NotNil(t, repo)
			mock.ExpectBegin()
			query := mock.ExpectQuery(`(?s)UPDATE users SET status = .*role <> .*RETURNING id`).WithArgs(service.StatusDisabled, "{9,3}", service.RoleAdmin)
			if fail {
				query.WillReturnError(errors.New("fixture failure"))
				mock.ExpectRollback()
			} else {
				query.WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(9).AddRow(3))
				mock.ExpectCommit()
			}
			ids, err := repo.BatchDisableUsers(context.Background(), []int64{9, 3})
			if fail {
				require.Error(t, err)
				require.Empty(t, ids)
			} else {
				require.NoError(t, err)
				require.Equal(t, []int64{3, 9}, ids)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Uses a disposable local database only; no deployment configuration is read.
func TestEmailBlacklistPostgresWithoutOptionalTables(t *testing.T) {
	dsn := os.Getenv("BLACKLIST_FIXTURE_DSN")
	if dsn == "" {
		t.Skip("BLACKLIST_FIXTURE_DSN is not set")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	var database string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&database))
	require.Equal(t, "selected_update_fixture", database)
	_, err = db.ExecContext(ctx, `CREATE TEMP TABLE users (id BIGINT PRIMARY KEY, email TEXT, username TEXT DEFAULT 'fixture', status TEXT DEFAULT 'active', role TEXT DEFAULT 'user', deleted_at TIMESTAMPTZ, updated_at TIMESTAMPTZ DEFAULT NOW())`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO users (id,email,status,role) VALUES (1,'A.B+test@googlemail.com','active','user'),(2,'ab@gmail.com','active','admin'),(3,'ab@gmail.com','disabled','user'),(4,'other@example.test','active','user')`)
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo, ok := NewUserRepository(client, db).(service.UserEmailBlacklistRepository)
	require.True(t, ok)
	require.NotNil(t, repo)
	matches, err := repo.ListActiveUsersByEmailAliasProbeKeys(ctx, []string{"ab@gmailcom", "ab@googlemailcom"})
	require.NoError(t, err)
	require.Len(t, matches, 1)
	require.Equal(t, int64(1), matches[0].ID)
	ids, err := repo.BatchDisableUsers(ctx, []int64{1, 2, 3, 999})
	require.NoError(t, err)
	require.Equal(t, []int64{1}, ids)
	var adminStatus string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT status FROM users WHERE id=2").Scan(&adminStatus))
	require.Equal(t, service.StatusActive, adminStatus)
}
