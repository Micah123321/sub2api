package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

const externalRewardSelect = `SELECT r.id, r.code, r.type, r.value,
 CASE WHEN r.status = 'disabled' OR (r.status = 'unused' AND r.expires_at <= NOW()) THEN 'expired' ELSE r.status END,
 r.expires_at, r.used_at, e.amount_cents
 FROM redeem_external_rewards e JOIN redeem_codes r ON r.id = e.redeem_code_id
 WHERE e.external_ref = $1`

const externalRewardForUpdate = `SELECT r.id, r.code, r.type, r.value, r.status,
 r.expires_at, r.used_at, e.amount_cents
 FROM redeem_external_rewards e JOIN redeem_codes r ON r.id = e.redeem_code_id
 WHERE e.external_ref = $1 FOR UPDATE OF r`

func readExternalReward(ctx context.Context, client *dbent.Client, ref string) (*service.ExternalReward, error) {
	return queryExternalReward(ctx, client, externalRewardSelect, ref)
}

func queryExternalReward(ctx context.Context, client *dbent.Client, query, ref string) (*service.ExternalReward, error) {
	rows, err := client.QueryContext(ctx, query, ref)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, service.ErrRedeemCodeNotFound
	}
	out := &service.ExternalReward{ExternalRef: ref}
	if err := rows.Scan(&out.ID, &out.Code, &out.Type, &out.Value, &out.Status, &out.ExpiresAt, &out.UsedAt, &out.AmountCents); err != nil {
		return nil, err
	}
	return out, rows.Err()
}

func (r *redeemCodeRepository) GetExternalReward(ctx context.Context, ref string) (*service.ExternalReward, error) {
	return readExternalReward(ctx, r.client, ref)
}

func (r *redeemCodeRepository) ExpireExternalReward(ctx context.Context, ref string) (*service.ExternalReward, error) {
	if err := service.ValidateExternalRewardRef(ref); err != nil {
		return nil, err
	}
	tx, err := r.client.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	// Lock the same row updated by Use; a committed redemption must win over expiration.
	// Read raw status so time-derived expiry also becomes non-redeemable in the database.
	out, err := queryExternalReward(ctx, client, externalRewardForUpdate, ref)
	if err != nil {
		return nil, err
	}
	switch out.Status {
	case service.StatusUsed:
		return nil, service.ErrRedeemCodeUsed
	case service.StatusExpired:
	case service.StatusUnused:
		result, err := client.ExecContext(ctx, `UPDATE redeem_codes SET status = 'expired' WHERE id = $1 AND status = 'unused'`, out.ID)
		if err != nil {
			return nil, err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if affected != 1 {
			return nil, service.ErrRedeemCodeUsed
		}
		out.Status = service.StatusExpired
	default:
		return nil, service.ErrExternalRewardNotExpirable
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *redeemCodeRepository) IssueExternalReward(ctx context.Context, ref string, cents int64) (*service.ExternalReward, error) {
	if err := service.ValidateExternalRewardRef(ref); err != nil {
		return nil, err
	}
	if cents <= 0 || cents > service.ExternalRewardMaxCents {
		return nil, fmt.Errorf("invalid external reward cents")
	}
	tx, err := r.client.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	// Transaction-scoped PostgreSQL locking serializes this business key across processes.
	// A hash collision only serializes unrelated keys; the permanent primary key remains authoritative.
	if _, err := client.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('xboard-rewards:' || $1, 0))`, ref); err != nil {
		return nil, err
	}
	existing, err := readExternalReward(ctx, client, ref)
	if err == nil {
		if existing.AmountCents != cents {
			return nil, service.ErrExternalRewardConflict
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return existing, nil
	}
	if !errors.Is(err, service.ErrRedeemCodeNotFound) {
		return nil, err
	}
	code, err := service.GenerateRedeemCode()
	if err != nil {
		return nil, err
	}
	amount := fmt.Sprintf("%d.%02d", cents/100, cents%100)
	rows, err := client.QueryContext(ctx, `INSERT INTO redeem_codes (code, type, value, status) VALUES ($1, 'balance', $2, 'unused') RETURNING id`, code, amount)
	if err != nil {
		return nil, err
	}
	var id int64
	if !rows.Next() {
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("missing issued reward id")
	}
	err = rows.Scan(&id)
	closeErr := rows.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if _, err := client.ExecContext(ctx, `INSERT INTO redeem_external_rewards (external_ref, amount_cents, redeem_code_id) VALUES ($1, $2, $3)`, ref, cents, id); err != nil {
		return nil, err
	}
	out, err := readExternalReward(ctx, client, ref)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}
