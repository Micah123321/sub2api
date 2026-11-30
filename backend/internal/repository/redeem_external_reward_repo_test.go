package repository

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func newExternalRewardRepoMock(t *testing.T) (*redeemCodeRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	repo, ok := NewRedeemCodeRepository(client).(*redeemCodeRepository)
	require.True(t, ok)
	return repo, mock
}
func externalRewardRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "code", "type", "value", "status", "expires_at", "used_at", "amount_cents"})
}
func expectExternalRewardLock(mock sqlmock.Sqlmock, ref string) {
	mock.ExpectBegin()
	mock.ExpectExec("SELECT pg_advisory_xact_lock").WithArgs(ref).WillReturnResult(sqlmock.NewResult(0, 1))
}
func expectExternalRewardRead(mock sqlmock.Sqlmock, ref string, rows *sqlmock.Rows) {
	mock.ExpectQuery(regexp.QuoteMeta(externalRewardSelect)).WithArgs(ref).WillReturnRows(rows)
}
func TestExternalRewardRepositoryReplayAndConflict(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{true: "different-amount", false: "same-amount"}[conflict], func(t *testing.T) {
			repo, mock := newExternalRewardRepoMock(t)
			expectExternalRewardLock(mock, "instance:qualification")
			expectExternalRewardRead(mock, "instance:qualification", externalRewardRows().AddRow(7, "TEST-FIXTURE", "balance", 1.23, "used", nil, nil, 123))
			cents := int64(123)
			if conflict {
				cents = 124
				mock.ExpectRollback()
			} else {
				mock.ExpectCommit()
			}
			out, err := repo.IssueExternalReward(context.Background(), "instance:qualification", cents)
			if conflict {
				require.ErrorIs(t, err, service.ErrExternalRewardConflict)
			} else {
				require.NoError(t, err)
				require.Equal(t, "TEST-FIXTURE", out.Code)
				require.Equal(t, "used", out.Status)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
func TestExternalRewardRepositoryAtomicIssuance(t *testing.T) {
	repo, mock := newExternalRewardRepoMock(t)
	expectExternalRewardLock(mock, "new:ref")
	expectExternalRewardRead(mock, "new:ref", externalRewardRows())
	mock.ExpectQuery("INSERT INTO redeem_codes").WithArgs(sqlmock.AnyArg(), "12.34").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(19))
	mock.ExpectExec("INSERT INTO redeem_external_rewards").WithArgs("new:ref", int64(1234), int64(19)).WillReturnResult(sqlmock.NewResult(0, 1))
	expectExternalRewardRead(mock, "new:ref", externalRewardRows().AddRow(19, "TEST-FIXTURE", "balance", 12.34, "unused", nil, nil, 1234))
	mock.ExpectCommit()
	out, err := repo.IssueExternalReward(context.Background(), "new:ref", 1234)
	require.NoError(t, err)
	require.Equal(t, int64(19), out.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}
func TestExternalRewardRepositoryRollbackBeforeBinding(t *testing.T) {
	repo, mock := newExternalRewardRepoMock(t)
	expectExternalRewardLock(mock, "failed:ref")
	expectExternalRewardRead(mock, "failed:ref", externalRewardRows())
	mock.ExpectQuery("INSERT INTO redeem_codes").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(20))
	mock.ExpectExec("INSERT INTO redeem_external_rewards").WillReturnError(errors.New("injected association failure"))
	mock.ExpectRollback()
	_, err := repo.IssueExternalReward(context.Background(), "failed:ref", 100)
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}
func TestExternalRewardRepositoryLostCommitResponseThenRestart(t *testing.T) {
	repo, mock := newExternalRewardRepoMock(t)
	expectExternalRewardLock(mock, "lost:ref")
	expectExternalRewardRead(mock, "lost:ref", externalRewardRows())
	mock.ExpectQuery("INSERT INTO redeem_codes").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(21))
	mock.ExpectExec("INSERT INTO redeem_external_rewards").WillReturnResult(sqlmock.NewResult(0, 1))
	expectExternalRewardRead(mock, "lost:ref", externalRewardRows().AddRow(21, "TEST-FIXTURE", "balance", 1.0, "unused", nil, nil, 100))
	mock.ExpectCommit().WillReturnError(errors.New("connection lost after server commit"))
	_, err := repo.IssueExternalReward(context.Background(), "lost:ref", 100)
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	restarted, restartedMock := newExternalRewardRepoMock(t)
	expectExternalRewardLock(restartedMock, "lost:ref")
	expectExternalRewardRead(restartedMock, "lost:ref", externalRewardRows().AddRow(21, "TEST-FIXTURE", "balance", 1.0, "unused", nil, nil, 100))
	restartedMock.ExpectCommit()
	replay, err := restarted.IssueExternalReward(context.Background(), "lost:ref", 100)
	require.NoError(t, err)
	require.Equal(t, int64(21), replay.ID)
	require.NoError(t, restartedMock.ExpectationsWereMet())
}
func TestExternalRewardRepositoryReadMissing(t *testing.T) {
	repo, mock := newExternalRewardRepoMock(t)
	expectExternalRewardRead(mock, "missing", externalRewardRows())
	_, err := repo.GetExternalReward(context.Background(), "missing")
	require.ErrorIs(t, err, service.ErrRedeemCodeNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestExternalRewardRepositoryExpiration(t *testing.T) {
	for _, status := range []string{"unused", "expired", "used", "missing", "disabled"} {
		t.Run(status, func(t *testing.T) {
			repo, mock := newExternalRewardRepoMock(t)
			mock.ExpectBegin()
			rows := externalRewardRows()
			if status != "missing" {
				rows.AddRow(7, "TEST-FIXTURE", "balance", 1.23, status, nil, nil, 123)
			}
			mock.ExpectQuery(regexp.QuoteMeta(externalRewardForUpdate)).WithArgs("instance:qualification").WillReturnRows(rows)
			switch status {
			case "unused":
				mock.ExpectExec(regexp.QuoteMeta("UPDATE redeem_codes SET status = 'expired' WHERE id = $1 AND status = 'unused'")).WithArgs(int64(7)).WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit()
			case "expired":
				mock.ExpectCommit()
			default:
				mock.ExpectRollback()
			}
			out, err := repo.ExpireExternalReward(context.Background(), "instance:qualification")
			switch status {
			case "used":
				require.ErrorIs(t, err, service.ErrRedeemCodeUsed)
			case "missing":
				require.ErrorIs(t, err, service.ErrRedeemCodeNotFound)
			case "disabled":
				require.ErrorIs(t, err, service.ErrExternalRewardNotExpirable)
			default:
				require.NoError(t, err)
				require.Equal(t, &service.ExternalReward{ExternalRef: "instance:qualification", ID: 7, Code: "TEST-FIXTURE", Type: "balance", Value: 1.23, Status: "expired", AmountCents: 123}, out)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
func TestExternalRewardRepositoryExpirationFailedUpdate(t *testing.T) {
	for _, updateErr := range []bool{false, true} {
		t.Run(map[bool]string{false: "condition-lost", true: "database-error"}[updateErr], func(t *testing.T) {
			repo, mock := newExternalRewardRepoMock(t)
			mock.ExpectBegin()
			mock.ExpectQuery(regexp.QuoteMeta(externalRewardForUpdate)).WithArgs("ref").WillReturnRows(externalRewardRows().AddRow(7, "TEST-FIXTURE", "balance", 1.23, "unused", nil, nil, 123))
			update := mock.ExpectExec("UPDATE redeem_codes SET status").WithArgs(int64(7))
			if updateErr {
				update.WillReturnError(errors.New("injected update failure"))
			} else {
				update.WillReturnResult(sqlmock.NewResult(0, 0))
			}
			mock.ExpectRollback()
			out, err := repo.ExpireExternalReward(context.Background(), "ref")
			require.Error(t, err)
			require.Nil(t, out)
			if !updateErr {
				require.ErrorIs(t, err, service.ErrRedeemCodeUsed)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
