package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Caller-owned transactions keep ownership of both commit and rollback. Mutation.Tx
// recovers the shared commit-hook driver even without an ent context wrapper.
func beginSchedulerMembership(ctx context.Context, client *dbent.Client) (*dbent.Tx, *dbent.Client, bool, error) {
	if tx := dbent.TxFromContext(ctx); tx != nil {
		return tx, tx.Client(), false, nil
	}
	tx, err := client.Tx(ctx)
	if errors.Is(err, dbent.ErrTxStarted) {
		tx, err = client.AccountGroup.Create().Mutation().Tx()
		return tx, client, false, err
	}
	if err != nil {
		return nil, nil, false, err
	}
	return tx, tx.Client(), true, nil
}

// Only routing metadata is read; credentials are never needed for invalidation.
func schedulerMembershipAccounts(ctx context.Context, exec sqlExecutor, query string, args ...any) ([]service.Account, error) {
	rows, err := exec.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var accounts []service.Account
	for rows.Next() {
		var account service.Account
		var extra []byte
		if err := rows.Scan(&account.ID, &account.Platform, &extra); err != nil {
			return nil, err
		}
		if len(extra) > 0 {
			if err := json.Unmarshal(extra, &account.Extra); err != nil {
				return nil, err
			}
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return accounts, nil
}

func schedulerMembershipAccount(ctx context.Context, client *dbent.Client, accountID int64) ([]service.Account, error) {
	return schedulerMembershipAccounts(ctx, client,
		"SELECT id, platform, extra FROM accounts WHERE id = $1 FOR UPDATE", accountID)
}

func schedulerMembershipBuckets(accounts []service.Account, groupIDs []int64) []service.SchedulerBucket {
	var buckets []service.SchedulerBucket
	seen := make(map[service.SchedulerBucket]bool)
	add := func(groupID int64, platform, mode string) {
		bucket := service.SchedulerBucket{GroupID: groupID, Platform: platform, Mode: mode}
		if !seen[bucket] {
			seen[bucket] = true
			buckets = append(buckets, bucket)
		}
	}
	for _, account := range accounts {
		if account.Platform == "" {
			continue
		}
		for _, groupID := range groupIDs {
			if groupID < 0 {
				continue
			}
			add(groupID, account.Platform, service.SchedulerModeSingle)
			add(groupID, account.Platform, service.SchedulerModeForced)
			if account.Platform == service.PlatformAnthropic || account.Platform == service.PlatformGemini {
				add(groupID, account.Platform, service.SchedulerModeMixed)
			}
			// Antigravity participates only in these platforms' mixed queries. Their
			// single/forced snapshots are unrelated and must remain available.
			if account.IsMixedSchedulingEnabled() {
				add(groupID, service.PlatformAnthropic, service.SchedulerModeMixed)
				add(groupID, service.PlatformGemini, service.SchedulerModeMixed)
			}
		}
	}
	return buckets
}

// Delete must evict the direct account lookup before Commit returns. The outbox
// remains responsible for rebuilding membership buckets and retrying cache work.
func afterSchedulerMembershipCommit(ctx context.Context, tx *dbent.Tx, callback func(context.Context)) {
	tx.OnCommit(func(next dbent.Committer) dbent.Committer {
		return dbent.CommitFunc(func(commitCtx context.Context, committedTx *dbent.Tx) error {
			if err := next.Commit(commitCtx, committedTx); err != nil {
				return err
			}
			cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			callback(cacheCtx)
			return nil
		})
	})
}

func publishSchedulerMembership(ctx context.Context, _ *dbent.Tx, client *dbent.Client, _ service.SchedulerCache, accounts []service.Account, groupIDs []int64, eventType string) error {
	groups := mergeGroupIDs(nil, groupIDs)
	for _, account := range accounts {
		if len(groups) > 0 {
			payload := schedulerMembershipPayload([]service.Account{account}, groups)
			if err := enqueueSchedulerOutbox(ctx, client, eventType, &account.ID, nil, payload); err != nil {
				return err
			}
		}
		payload := schedulerMembershipPayload([]service.Account{account}, []int64{0})
		if err := enqueueSchedulerOutbox(ctx, client, eventType, &account.ID, nil, payload); err != nil {
			return err
		}
	}
	return nil
}

func schedulerMembershipPayload(accounts []service.Account, groupIDs []int64) map[string]any {
	buckets := schedulerMembershipBuckets(accounts, groupIDs)
	bucketStrings := make([]string, 0, len(buckets))
	for _, bucket := range buckets {
		bucketStrings = append(bucketStrings, bucket.String())
	}
	groups := make([]int64, 0, len(groupIDs))
	seen := make(map[int64]struct{}, len(groupIDs))
	for _, groupID := range groupIDs {
		if groupID < 0 {
			continue
		}
		if _, ok := seen[groupID]; ok {
			continue
		}
		seen[groupID] = struct{}{}
		groups = append(groups, groupID)
	}
	return map[string]any{"group_ids": groups, "scheduler_buckets": bucketStrings}
}

func schedulerRoutingChangePayload(ctx context.Context, client *dbent.Client, previous []service.Account, current service.Account) (any, error) {
	if len(previous) == 0 || (previous[0].Platform == current.Platform && previous[0].IsMixedSchedulingEnabled() == current.IsMixedSchedulingEnabled()) {
		return nil, nil
	}
	rows, err := client.QueryContext(ctx, "SELECT group_id FROM account_groups WHERE account_id = $1", current.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	groups := []int64{0}
	for rows.Next() {
		var groupID int64
		if err := rows.Scan(&groupID); err != nil {
			return nil, err
		}
		groups = append(groups, groupID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return schedulerMembershipPayload(append(previous, current), groups), nil
}
