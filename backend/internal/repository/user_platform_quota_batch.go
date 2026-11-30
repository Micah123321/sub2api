package repository

import (
	"context"
	"fmt"

	"github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/ent/userplatformquota"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// A narrow extension keeps existing single-user repository implementations valid.
type userPlatformQuotaBatchReader interface {
	ListByUsers(context.Context, []int64) ([]UserPlatformQuotaRecord, error)
}

func (r *userPlatformQuotaRepository) ListByUsers(ctx context.Context, userIDs []int64) ([]UserPlatformQuotaRecord, error) {
	if len(userIDs) == 0 {
		return []UserPlatformQuotaRecord{}, nil
	}
	client := clientFromContext(ctx, r.client)
	rows, err := client.UserPlatformQuota.Query().Where(
		userplatformquota.UserIDIn(userIDs...),
		userplatformquota.DeletedAtIsNil(),
		userplatformquota.HasUserWith(user.DeletedAtIsNil()),
	).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]UserPlatformQuotaRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, *entQuotaToRecord(row))
	}
	return out, nil
}

func (a *userPlatformQuotaServiceAdapter) ListByUsers(ctx context.Context, userIDs []int64) ([]service.UserPlatformQuotaRecord, error) {
	return listPlatformQuotasForUsers(ctx, a.inner, userIDs)
}

func (a *genericUserPlatformQuotaAdapter) ListByUsers(ctx context.Context, userIDs []int64) ([]service.UserPlatformQuotaRecord, error) {
	reader, ok := a.inner.(userPlatformQuotaBatchReader)
	if !ok {
		return nil, fmt.Errorf("batch platform quota reader unavailable")
	}
	return listPlatformQuotasForUsers(ctx, reader, userIDs)
}

func listPlatformQuotasForUsers(ctx context.Context, reader userPlatformQuotaBatchReader, userIDs []int64) ([]service.UserPlatformQuotaRecord, error) {
	records, err := reader.ListByUsers(ctx, userIDs)
	if err != nil {
		return nil, err
	}
	out := make([]service.UserPlatformQuotaRecord, len(records))
	for i := range records {
		out[i] = *toServiceRecord(&records[i])
	}
	return out, nil
}
