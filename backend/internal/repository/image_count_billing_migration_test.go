package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestImageCountBillingMigrationAppliesWithout247(t *testing.T) {
	const added = "248_group_image_count_billing.sql"
	files, err := fs.Glob(migrations.FS, "*.sql")
	require.NoError(t, err)
	sort.Strings(files)
	require.Contains(t, files, added)
	for _, name := range files {
		require.False(t, strings.HasPrefix(name, "247_"), name)
	}

	for _, alreadyApplied := range []bool{false, true} {
		t.Run(map[bool]string{false: "upgrade", true: "restart"}[alreadyApplied], func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			prepareMigrationsBootstrapExpectations(mock)
			for _, name := range files {
				body, err := fs.ReadFile(migrations.FS, name)
				require.NoError(t, err)
				content := strings.TrimSpace(string(body))
				if content == "" {
					continue
				}
				sum := sha256.Sum256([]byte(content))
				checksum := hex.EncodeToString(sum[:])
				query := mock.ExpectQuery(regexp.QuoteMeta("SELECT checksum FROM schema_migrations WHERE filename = $1")).WithArgs(name)
				if name != added || alreadyApplied {
					query.WillReturnRows(sqlmock.NewRows([]string{"checksum"}).AddRow(checksum))
					continue
				}
				query.WillReturnError(sql.ErrNoRows)
				mock.ExpectBegin()
				mock.ExpectExec(regexp.QuoteMeta(content)).WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectExec(regexp.QuoteMeta("INSERT INTO schema_migrations (filename, checksum) VALUES ($1, $2)")).
					WithArgs(added, checksum).WillReturnResult(sqlmock.NewResult(1, 1))
				mock.ExpectCommit()
			}
			mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
				WithArgs(migrationsAdvisoryLockID).WillReturnResult(sqlmock.NewResult(0, 1))
			require.NoError(t, ApplyMigrations(context.Background(), db))
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
