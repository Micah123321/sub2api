package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

type outboxCleanupCache struct {
	watermark       int64
	setWatermarks   []int64
	updateErr       error
	invalidateErr   error
	listBucketErr   error
	listBuckets     []SchedulerBucket
	listBucketCalls int
	invalidated     [][]SchedulerBucket
	operations      []string
	captureErr      map[SchedulerBucket]error
	setErr          map[SchedulerBucket]error
	lockBusy        bool
	lockErr         error
	reopenCalls     int
}

func (c *outboxCleanupCache) InvalidateGroupSnapshots(_ context.Context, buckets []SchedulerBucket) error {
	c.invalidated = append(c.invalidated, append([]SchedulerBucket(nil), buckets...))
	c.operations = append(c.operations, "invalidate")
	return c.invalidateErr
}

func (r *outboxCleanupAccountRepo) GetByIDs(ctx context.Context, ids []int64) ([]*Account, error) {
	r.batchReads++
	r.batchIDs = append([]int64(nil), ids...)
	if r.batchErr != nil {
		return nil, r.batchErr
	}
	accounts := make([]*Account, 0, len(ids))
	for _, id := range ids {
		accounts = append(accounts, &Account{ID: id, Platform: PlatformOpenAI, Status: StatusActive, GroupIDs: r.groupIDs})
	}
	return accounts, ctx.Err()
}

func (r *outboxCleanupAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	r.singleReads++
	if r.singleReadHook != nil {
		r.singleReadHook(ctx)
	}
	return &Account{ID: id, Platform: PlatformOpenAI, Status: StatusActive, GroupIDs: r.groupIDs}, nil
}

func (r *outboxCleanupAccountRepo) ListSchedulableUngroupedByPlatform(context.Context, string) ([]Account, error) {
	return nil, nil
}

func (r *outboxCleanupAccountRepo) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]Account, error) {
	return nil, nil
}

func (r *outboxCleanupAccountRepo) ListSchedulableUngroupedByPlatforms(context.Context, []string) ([]Account, error) {
	return nil, nil
}

func (r *outboxCleanupAccountRepo) ListSchedulableByGroupIDAndPlatforms(context.Context, int64, []string) ([]Account, error) {
	return nil, nil
}

func (r *outboxCleanupAccountRepo) ListSchedulableByPlatforms(context.Context, []string) ([]Account, error) {
	return nil, nil
}

func (r *outboxCleanupRepo) ListPending(_ context.Context, limit int) ([]SchedulerOutboxEvent, error) {
	r.pendingReads++
	if r.pendingErr != nil {
		return nil, r.pendingErr
	}
	events := make([]SchedulerOutboxEvent, 0, len(r.events))
	for _, event := range r.events {
		if r.processed[event.ID] {
			continue
		}
		events = append(events, event)
	}
	sort.Slice(events, func(i, j int) bool { return events[i].ID < events[j].ID })
	if limit > 0 && len(events) > limit {
		events = events[:limit]
	}
	return events, nil
}

func (r *outboxCleanupRepo) Ack(_ context.Context, id int64) error {
	r.ackCalls = append(r.ackCalls, id)
	if r.ackErrByID != nil && r.ackErrByID[id] != nil {
		return r.ackErrByID[id]
	}
	if r.ackErr != nil {
		return r.ackErr
	}
	if r.processed == nil {
		r.processed = make(map[int64]bool)
	}
	if r.processedAt == nil {
		r.processedAt = make(map[int64]time.Time)
	}
	r.processed[id] = true
	r.processedAt[id] = time.Now()
	return nil
}

func (r *outboxCleanupRepo) FirstPendingCreatedAt(_ context.Context) (time.Time, bool, error) {
	r.firstPendingCalls++
	r.firstCreatedAfterID = append(r.firstCreatedAfterID, 0)
	events, err := r.ListPending(context.Background(), 0)
	if err != nil {
		return time.Time{}, false, err
	}
	if len(events) == 0 {
		return time.Time{}, false, nil
	}
	return events[0].CreatedAt, true, nil
}

func (r *outboxCleanupRepo) DeleteProcessed(_ context.Context, limit int) (int64, error) {
	r.deleteCalls = append(r.deleteCalls, outboxCleanupDeleteCall{limit: limit})
	if limit <= 0 {
		return 0, nil
	}
	deleted := int64(0)
	kept := make([]int64, 0, len(r.rows))
	now := time.Now()
	for _, id := range r.rows {
		processedAt := r.processedAt[id]
		if r.processed[id] && !processedAt.IsZero() && now.Sub(processedAt) >= 10*time.Second && deleted < int64(limit) {
			deleted++
			delete(r.processedAt, id)
			delete(r.processed, id)
			continue
		}
		kept = append(kept, id)
	}
	r.rows = kept
	return deleted, nil
}

func (r *outboxCleanupRepo) TryAcquirePollLock(context.Context) (SchedulerOutboxLease, bool, error) {
	r.pollLockAttempts++
	if r.pollLockBusy {
		return nil, false, nil
	}
	return outboxCleanupLease{release: func() { r.pollReleaseCount++ }}, true, nil
}

func TestSchedulerSnapshotServiceConsumesLowerIDCommittedLate(t *testing.T) {
	cache := &outboxCleanupCache{}
	repo := &outboxCleanupRepo{events: []SchedulerOutboxEvent{{ID: 90, EventType: SchedulerOutboxEventAccountLastUsed}}}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, nil)
	svc.pollOutbox()
	repo.events = append(repo.events, SchedulerOutboxEvent{ID: 12, EventType: SchedulerOutboxEventAccountLastUsed})
	svc.pollOutbox()

	if !reflect.DeepEqual(repo.ackCalls, []int64{90, 12}) {
		t.Fatalf("late lower ID must still be acknowledged, got %#v", repo.ackCalls)
	}
	if !repo.processed[12] || cache.watermark != 90 {
		t.Fatalf("pending state must drive consumption while watermark stays diagnostic: processed=%v watermark=%d", repo.processed[12], cache.watermark)
	}
}

func TestSchedulerSnapshotServiceRetriesHandleAndAckFailures(t *testing.T) {
	t.Run("handle failure", func(t *testing.T) {
		cache := &outboxCleanupCache{updateErr: errors.New("synthetic cache failure")}
		repo := &outboxCleanupRepo{events: []SchedulerOutboxEvent{{ID: 4, EventType: SchedulerOutboxEventAccountLastUsed, Payload: map[string]any{"last_used": map[string]any{"5": float64(10)}}}}}
		svc := NewSchedulerSnapshotService(cache, repo, nil, nil, nil)
		svc.pollOutbox()
		if len(repo.ackCalls) != 0 || repo.processed[4] {
			t.Fatal("failed event was acknowledged")
		}
		cache.updateErr = nil
		svc.pollOutbox()
		if !reflect.DeepEqual(repo.ackCalls, []int64{4}) || !repo.processed[4] {
			t.Fatalf("event did not retry successfully: ack=%v", repo.ackCalls)
		}
	})
	t.Run("ack failure", func(t *testing.T) {
		repo := &outboxCleanupRepo{events: []SchedulerOutboxEvent{{ID: 8, EventType: SchedulerOutboxEventAccountLastUsed}}, ackErr: errors.New("synthetic ack failure")}
		svc := NewSchedulerSnapshotService(&outboxCleanupCache{}, repo, nil, nil, nil)
		svc.pollOutbox()
		if repo.processed[8] {
			t.Fatal("failed ack marked event processed")
		}
		repo.ackErr = nil
		svc.pollOutbox()
		if !reflect.DeepEqual(repo.ackCalls, []int64{8, 8}) || !repo.processed[8] {
			t.Fatalf("ack failure did not retry: ack=%v", repo.ackCalls)
		}
	})
}

func TestSchedulerSnapshotServicePollLeaseBusyDoesNoWork(t *testing.T) {
	repo := &outboxCleanupRepo{events: []SchedulerOutboxEvent{{ID: 2, EventType: SchedulerOutboxEventAccountLastUsed}}, pollLockBusy: true}
	svc := NewSchedulerSnapshotService(&outboxCleanupCache{}, repo, nil, nil, nil)
	svc.pollOutbox()
	if repo.pollLockAttempts != 1 || repo.pendingReads != 0 || len(repo.ackCalls) != 0 {
		t.Fatalf("busy lease must avoid reads and acknowledgements: lock=%d reads=%d ack=%v", repo.pollLockAttempts, repo.pendingReads, repo.ackCalls)
	}
}

func TestSchedulerSnapshotServicePreInvalidatesAllMembershipBucketsBeforeRebuild(t *testing.T) {
	zeroBucket := SchedulerBucket{GroupID: 0, Platform: PlatformOpenAI, Mode: SchedulerModeSingle}
	groupBucket := SchedulerBucket{GroupID: 7, Platform: PlatformOpenAI, Mode: SchedulerModeSingle}
	groupBucketForced := SchedulerBucket{GroupID: 7, Platform: PlatformOpenAI, Mode: SchedulerModeForced}
	accountID := int64(50)
	repo := &outboxCleanupRepo{events: []SchedulerOutboxEvent{
		{ID: 1, EventType: SchedulerOutboxEventAccountGroupsChanged, AccountID: &accountID, Payload: map[string]any{"group_ids": []any{float64(0)}, "scheduler_buckets": []any{zeroBucket.String()}}},
		{ID: 2, EventType: SchedulerOutboxEventAccountGroupsChanged, AccountID: &accountID, Payload: map[string]any{"group_ids": []any{float64(7)}, "scheduler_buckets": []any{groupBucket.String(), groupBucketForced.String()}}},
	}}
	cache := &outboxCleanupCache{}
	svc := NewSchedulerSnapshotService(cache, repo, &outboxCleanupAccountRepo{}, nil, nil)
	svc.pollOutbox()

	if len(cache.invalidated) != 1 || len(cache.invalidated[0]) != 3 {
		t.Fatalf("expected one batch invalidation for both events, got %#v", cache.invalidated)
	}
	wantOperations := []string{"invalidate", "rebuild:" + zeroBucket.String(), "rebuild:" + groupBucket.String(), "rebuild:" + groupBucketForced.String()}
	if !reflect.DeepEqual(cache.operations, wantOperations) {
		t.Fatalf("expected every mode rebuilt after invalidation: got %v, want %v", cache.operations, wantOperations)
	}
	if !reflect.DeepEqual(repo.ackCalls, []int64{1, 2}) {
		t.Fatalf("membership events were not processed in order: %v", repo.ackCalls)
	}
}

func TestLegacyMembershipRebuildsEveryInvalidatedBucketBeforeAck(t *testing.T) {
	for _, eventType := range []string{SchedulerOutboxEventAccountChanged, SchedulerOutboxEventAccountGroupsChanged} {
		for _, hasPayload := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/payload=%t", eventType, hasPayload), func(t *testing.T) {
				var payload map[string]any
				if hasPayload {
					payload = map[string]any{"group_ids": []any{float64(7)}}
				}
				accountID := int64(50)
				repo := &outboxCleanupRepo{events: []SchedulerOutboxEvent{{ID: 1, EventType: eventType, AccountID: &accountID, Payload: payload}}}
				cache := &outboxCleanupCache{}
				svc := NewSchedulerSnapshotService(cache, repo, &outboxCleanupAccountRepo{groupIDs: []int64{9}}, nil, nil)
				svc.pollOutbox()
				if !reflect.DeepEqual(repo.ackCalls, []int64{1}) || len(cache.invalidated) != 1 {
					t.Fatalf("legacy event not processed: acks=%v invalidations=%v", repo.ackCalls, cache.invalidated)
				}
				wantBuckets := append(schedulerCanonicalBuckets(0), schedulerCanonicalBuckets(9)...)
				if hasPayload {
					wantBuckets = append(wantBuckets, schedulerCanonicalBuckets(7)...)
				}
				if eventType == SchedulerOutboxEventAccountChanged {
					wantBuckets = nil
					groups := []int64{0, 9}
					if hasPayload {
						groups = append(groups, 7)
					}
					for _, groupID := range groups {
						wantBuckets = append(wantBuckets,
							SchedulerBucket{GroupID: groupID, Platform: PlatformOpenAI, Mode: SchedulerModeSingle},
							SchedulerBucket{GroupID: groupID, Platform: PlatformOpenAI, Mode: SchedulerModeForced})
					}
				}
				gotKeys, wantKeys := make([]string, 0), make([]string, 0)
				for _, bucket := range cache.invalidated[0] {
					gotKeys = append(gotKeys, bucket.String())
				}
				for _, bucket := range wantBuckets {
					wantKeys = append(wantKeys, bucket.String())
				}
				sort.Strings(gotKeys)
				sort.Strings(wantKeys)
				if !reflect.DeepEqual(gotKeys, wantKeys) {
					t.Fatalf("legacy invalidation omitted old/current/default groups: got %v, want %v", gotKeys, wantKeys)
				}
				want := []string{"invalidate"}
				for _, bucket := range cache.invalidated[0] {
					want = append(want, "rebuild:"+bucket.String())
				}
				if !reflect.DeepEqual(cache.operations, want) {
					t.Fatalf("legacy event left invalidated buckets cold: got %v, want %v", cache.operations, want)
				}
				if _, mutated := payload["scheduler_buckets"]; mutated {
					t.Fatal("normalization mutated the stored payload")
				}
			})
		}
	}
}

func TestLegacyMembershipFailureRemainsPendingUntilEveryModeRebuilds(t *testing.T) {
	accountID := int64(50)
	failedBucket := SchedulerBucket{GroupID: 7, Platform: PlatformAnthropic, Mode: SchedulerModeMixed}
	repo := &outboxCleanupRepo{events: []SchedulerOutboxEvent{{ID: 1, EventType: SchedulerOutboxEventAccountGroupsChanged, AccountID: &accountID, Payload: map[string]any{"group_ids": []any{float64(7)}}}}}
	cache := &outboxCleanupCache{setErr: map[SchedulerBucket]error{failedBucket: ErrSchedulerBucketWriteFenced}}
	svc := NewSchedulerSnapshotService(cache, repo, &outboxCleanupAccountRepo{}, nil, nil)
	svc.pollOutbox()
	if len(repo.ackCalls) != 0 || repo.processed[1] {
		t.Fatalf("failed mixed-mode rebuild was acknowledged: %v", repo.ackCalls)
	}
	attempted := false
	for _, operation := range cache.operations {
		attempted = attempted || operation == "rebuild:"+failedBucket.String()
	}
	if !attempted {
		t.Fatal("non-account-platform mixed bucket was never attempted")
	}
	if _, mutated := repo.events[0].Payload["scheduler_buckets"]; mutated {
		t.Fatal("failed attempt mutated the stored payload")
	}
	delete(cache.setErr, failedBucket)
	cache.operations = nil
	svc.pollOutbox()
	if !reflect.DeepEqual(repo.ackCalls, []int64{1}) || !repo.processed[1] {
		t.Fatalf("legacy retry did not finish: %v", repo.ackCalls)
	}
	want := []string{"invalidate"}
	for _, bucket := range cache.invalidated[1] {
		want = append(want, "rebuild:"+bucket.String())
	}
	if !reflect.DeepEqual(cache.operations, want) {
		t.Fatalf("retry did not rebuild every bucket: got %v, want %v", cache.operations, want)
	}
}

func TestMembershipEventSkipsBucketAlreadyRebuiltByEarlierGroupChanged(t *testing.T) {
	bucket := SchedulerBucket{GroupID: 77, Platform: PlatformOpenAI, Mode: SchedulerModeSingle}
	accountID := int64(50)
	cache := &outboxCleanupCache{}
	svc := NewSchedulerSnapshotService(cache, nil, &outboxCleanupAccountRepo{}, nil, nil)
	seen := make(map[batchSeenKey]struct{})
	markGroupLifecycleSeen(seen, bucket.GroupID)
	event := SchedulerOutboxEvent{ID: 9, EventType: SchedulerOutboxEventAccountGroupsChanged, AccountID: &accountID, Payload: map[string]any{"scheduler_buckets": []any{bucket.String()}}}

	if err := svc.handleSchedulerMembershipEvent(context.Background(), event, seen); err != nil {
		t.Fatalf("membership replay after group rebuild failed: %v", err)
	}
	if len(cache.operations) != 0 {
		t.Fatalf("membership event redundantly rebuilt a group/platform already refreshed: %#v", cache.operations)
	}
}

func TestSchedulerSnapshotServicePreInvalidationFailureLeavesBatchPending(t *testing.T) {
	bucket := SchedulerBucket{GroupID: 0, Platform: PlatformOpenAI, Mode: SchedulerModeSingle}
	accountID := int64(50)
	repo := &outboxCleanupRepo{events: []SchedulerOutboxEvent{{ID: 1, EventType: SchedulerOutboxEventAccountGroupsChanged, AccountID: &accountID, Payload: map[string]any{"scheduler_buckets": []any{bucket.String()}}}}}
	cache := &outboxCleanupCache{invalidateErr: errors.New("synthetic invalidation failure")}
	svc := NewSchedulerSnapshotService(cache, repo, &outboxCleanupAccountRepo{}, nil, nil)
	svc.pollOutbox()
	if len(repo.ackCalls) != 0 || repo.processed[1] || len(cache.operations) != 1 || cache.operations[0] != "invalidate" {
		t.Fatalf("pre-invalidation failure must block all handlers and acks: ack=%v ops=%v", repo.ackCalls, cache.operations)
	}
}

func TestSchedulerSnapshotServiceMembershipFencedAndBusyStayPending(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*outboxCleanupCache, SchedulerBucket)
		wantAck   bool
	}{
		{name: "busy", configure: func(c *outboxCleanupCache, _ SchedulerBucket) { c.lockBusy = true }},
		{name: "fenced", configure: func(c *outboxCleanupCache, b SchedulerBucket) {
			c.setErr = map[SchedulerBucket]error{b: ErrSchedulerBucketWriteFenced}
		}},
		{name: "confirmed retired", wantAck: true, configure: func(c *outboxCleanupCache, b SchedulerBucket) {
			c.captureErr = map[SchedulerBucket]error{b: ErrSchedulerBucketRetired}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bucket := SchedulerBucket{GroupID: 0, Platform: PlatformOpenAI, Mode: SchedulerModeSingle}
			accountID := int64(50)
			repo := &outboxCleanupRepo{events: []SchedulerOutboxEvent{{ID: 1, EventType: SchedulerOutboxEventAccountGroupsChanged, AccountID: &accountID, Payload: map[string]any{"scheduler_buckets": []any{bucket.String()}}}}}
			cache := &outboxCleanupCache{}
			tc.configure(cache, bucket)
			svc := NewSchedulerSnapshotService(cache, repo, &outboxCleanupAccountRepo{}, nil, nil)
			svc.pollOutbox()
			if tc.wantAck {
				if !reflect.DeepEqual(repo.ackCalls, []int64{1}) || cache.reopenCalls != 0 {
					t.Fatalf("confirmed retired bucket must be skipped without Reopen: ack=%v reopen=%d", repo.ackCalls, cache.reopenCalls)
				}
			} else if len(repo.ackCalls) != 0 || repo.processed[1] {
				t.Fatalf("fenced/busy membership must remain pending, ack=%v", repo.ackCalls)
			}
		})
	}
}

func (c *outboxCleanupCache) GetSnapshot(ctx context.Context, bucket SchedulerBucket) ([]*Account, bool, error) {
	return nil, false, nil
}

func (c *outboxCleanupCache) CaptureBucketWriteToken(ctx context.Context, bucket SchedulerBucket) (SchedulerBucketWriteToken, error) {
	if err := c.captureErr[bucket]; err != nil {
		return SchedulerBucketWriteToken{}, err
	}
	return SchedulerBucketWriteToken{Bucket: bucket, Epoch: 1}, nil
}

func (c *outboxCleanupCache) SetSnapshot(ctx context.Context, bucket SchedulerBucket, token SchedulerBucketWriteToken, accounts []Account) error {
	c.operations = append(c.operations, "rebuild:"+bucket.String())
	return c.setErr[bucket]
}

func (c *outboxCleanupCache) RetireBucket(ctx context.Context, bucket SchedulerBucket) error {
	return nil
}

func (c *outboxCleanupCache) ReopenBucket(ctx context.Context, bucket SchedulerBucket) (SchedulerBucketWriteToken, error) {
	c.reopenCalls++
	return SchedulerBucketWriteToken{Bucket: bucket, Epoch: 1}, nil
}

func (c *outboxCleanupCache) TryAcquireGroupLifecycleLease(context.Context, int64, time.Duration) (SchedulerGroupLifecycleLease, bool, error) {
	return SchedulerGroupLifecycleLease{}, false, nil
}

func (c *outboxCleanupCache) ReleaseGroupLifecycleLease(context.Context, SchedulerGroupLifecycleLease) error {
	return nil
}

func (c *outboxCleanupCache) GetAccount(ctx context.Context, accountID int64) (*Account, error) {
	return nil, nil
}

func (c *outboxCleanupCache) SetAccount(ctx context.Context, account *Account) error {
	return nil
}

func (c *outboxCleanupCache) DeleteAccount(ctx context.Context, accountID int64) error {
	return nil
}

func (c *outboxCleanupCache) UpdateLastUsed(ctx context.Context, updates map[int64]time.Time) error {
	return c.updateErr
}

func (c *outboxCleanupCache) TryLockBucket(ctx context.Context, bucket SchedulerBucket, ttl time.Duration) (bool, error) {
	return !c.lockBusy, c.lockErr
}

func (c *outboxCleanupCache) UnlockBucket(ctx context.Context, bucket SchedulerBucket) error {
	return nil
}

func (c *outboxCleanupCache) ListBuckets(ctx context.Context) ([]SchedulerBucket, error) {
	c.listBucketCalls++
	return c.listBuckets, c.listBucketErr
}

func (c *outboxCleanupCache) GetOutboxWatermark(ctx context.Context) (int64, error) {
	return c.watermark, nil
}

func (c *outboxCleanupCache) SetOutboxWatermark(ctx context.Context, id int64) error {
	c.watermark = id
	c.setWatermarks = append(c.setWatermarks, id)
	return nil
}

type outboxCleanupDeleteCall struct {
	watermark int64
	limit     int
}

type outboxCleanupRepo struct {
	events              []SchedulerOutboxEvent
	rows                []int64
	processed           map[int64]bool
	processedAt         map[int64]time.Time
	ackErr              error
	ackErrByID          map[int64]error
	pendingErr          error
	pollLockBusy        bool
	pollLockAttempts    int
	pollReleaseCount    int
	pendingReads        int
	ackCalls            []int64
	maxIDCalls          int
	maxIDErr            error
	lockAcquired        bool
	lockAttempts        int
	releaseCount        int
	deleteCalls         []outboxCleanupDeleteCall
	firstCreatedAfterID []int64
	firstPendingCalls   int
}

type outboxCleanupAccountRepo struct {
	AccountRepository
	groupIDs       []int64
	batchReads     int
	batchIDs       []int64
	batchErr       error
	singleReads    int
	singleReadHook func(context.Context)
}

func (r *outboxCleanupAccountRepo) ListModelAvailabilityCandidates(context.Context, *int64, []string, bool) ([]Account, error) {
	return nil, nil
}

type blockingOutboxCleanupCache struct {
	*outboxCleanupCache
	mu      sync.Mutex
	calls   int
	started chan struct{}
	release chan struct{}
}

func (c *blockingOutboxCleanupCache) ListBuckets(context.Context) ([]SchedulerBucket, error) {
	c.mu.Lock()
	c.calls++
	call := c.calls
	c.mu.Unlock()
	if call == 1 {
		close(c.started)
		<-c.release
	}
	return c.listBuckets, c.listBucketErr
}

func (c *blockingOutboxCleanupCache) listCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (r *outboxCleanupRepo) ListAfterAndReleaseDedup(ctx context.Context, _ int64, limit int) ([]SchedulerOutboxEvent, error) {
	return r.ListPending(ctx, limit)
}

func (r *outboxCleanupRepo) FirstCreatedAtAfter(ctx context.Context, _ int64) (time.Time, bool, error) {
	return r.FirstPendingCreatedAt(ctx)
}

func (r *outboxCleanupRepo) MaxID(ctx context.Context) (int64, error) {
	r.maxIDCalls++
	if r.maxIDErr != nil {
		return 0, r.maxIDErr
	}
	var maxID int64
	for _, id := range r.rows {
		if id > maxID {
			maxID = id
		}
	}
	return maxID, nil
}

func (r *outboxCleanupRepo) DeleteConsumedUpTo(ctx context.Context, _ int64, limit int) (int64, error) {
	return r.DeleteProcessed(ctx, limit)
}

func (r *outboxCleanupRepo) TryAcquireCleanupLock(context.Context) (SchedulerOutboxLease, bool, error) {
	r.lockAttempts++
	if !r.lockAcquired {
		return nil, false, nil
	}
	return outboxCleanupLease{release: func() { r.releaseCount++ }}, true, nil
}

type outboxCleanupLease struct {
	release func()
}

func (l outboxCleanupLease) Release() {
	if l.release != nil {
		l.release()
	}
}

func TestSchedulerSnapshotServicePollOutboxCleansOnlyOldProcessedRows(t *testing.T) {
	cache := &outboxCleanupCache{}
	processed := make(map[int64]bool, 9999)
	processedAt := make(map[int64]time.Time, 9999)
	old := time.Now().Add(-time.Hour)
	for id := int64(1); id < 10000; id++ {
		processed[id] = true
		processedAt[id] = old
	}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{{ID: 10000, EventType: SchedulerOutboxEventAccountLastUsed}},
		rows:   int64Range(1, 10003), processed: processed, processedAt: processedAt, lockAcquired: true,
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, nil)

	svc.pollOutbox()

	if cache.watermark != 10000 || !reflect.DeepEqual(cache.setWatermarks, []int64{10000}) {
		t.Fatalf("expected diagnostic watermark 10000, got value=%d writes=%#v", cache.watermark, cache.setWatermarks)
	}
	if !reflect.DeepEqual(repo.rows, []int64{10000, 10001, 10002, 10003}) {
		t.Fatalf("expected recent processed and unprocessed rows to remain, got %#v", repo.rows)
	}
	if repo.lockAttempts != 1 || repo.releaseCount != 1 {
		t.Fatalf("expected one cleanup lock acquire/release, got acquire=%d release=%d", repo.lockAttempts, repo.releaseCount)
	}
	if len(repo.deleteCalls) != 2 {
		t.Fatalf("expected bounded processed cleanup, got %d calls", len(repo.deleteCalls))
	}
	for _, call := range repo.deleteCalls {
		if call.watermark != 0 || call.limit != schedulerOutboxCleanupBatch {
			t.Fatalf("cleanup must not use a watermark: %#v", call)
		}
	}
}

func TestSchedulerSnapshotServicePollOutboxSkipsCleanupWhenLockUnavailable(t *testing.T) {
	cache := &outboxCleanupCache{}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{
			{ID: 3, EventType: SchedulerOutboxEventAccountLastUsed},
		},
		rows:         []int64{1, 2, 3, 4},
		lockAcquired: false,
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, nil)

	svc.pollOutbox()

	if cache.watermark != 3 {
		t.Fatalf("expected watermark 3, got %d", cache.watermark)
	}
	if !reflect.DeepEqual(repo.rows, []int64{1, 2, 3, 4}) {
		t.Fatalf("expected cleanup to skip all rows, got %#v", repo.rows)
	}
	if repo.lockAttempts != 1 {
		t.Fatalf("expected one lock attempt, got %d", repo.lockAttempts)
	}
	if len(repo.deleteCalls) != 0 {
		t.Fatalf("expected no delete calls, got %#v", repo.deleteCalls)
	}
	if repo.releaseCount != 0 {
		t.Fatalf("expected no release without lock, got %d", repo.releaseCount)
	}
}

func TestSchedulerSnapshotServicePollOutboxDoesNotCleanupOnHandleFailure(t *testing.T) {
	cache := &outboxCleanupCache{
		updateErr: errors.New("cache update failed"),
	}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{
			{
				ID:        5,
				EventType: SchedulerOutboxEventAccountLastUsed,
				Payload: map[string]any{
					"last_used": map[string]any{"101": float64(123)},
				},
			},
		},
		rows:         []int64{1, 2, 3, 4, 5, 6},
		lockAcquired: true,
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, nil)

	svc.pollOutbox()

	if len(cache.setWatermarks) != 0 {
		t.Fatalf("expected no watermark write on handle failure, got %#v", cache.setWatermarks)
	}
	if repo.lockAttempts != 0 {
		t.Fatalf("expected cleanup lock not to be attempted, got %d", repo.lockAttempts)
	}
	if len(repo.deleteCalls) != 0 {
		t.Fatalf("expected no delete calls, got %#v", repo.deleteCalls)
	}
	if !reflect.DeepEqual(repo.rows, []int64{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("expected rows unchanged, got %#v", repo.rows)
	}
}

func TestSchedulerSnapshotServicePollOutboxDoesNotUseConsumedEventForLag(t *testing.T) {
	cache := &outboxCleanupCache{}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{
			{
				ID:        7,
				EventType: SchedulerOutboxEventAccountLastUsed,
				CreatedAt: time.Now().Add(-time.Hour),
			},
		},
	}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxLagWarnSeconds:     1,
				OutboxLagRebuildSeconds:  1,
				OutboxLagRebuildFailures: 1,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, cfg)

	svc.pollOutbox()

	if cache.watermark != 7 {
		t.Fatalf("expected watermark 7, got %d", cache.watermark)
	}
	if !reflect.DeepEqual(repo.firstCreatedAfterID, []int64{0}) {
		t.Fatalf("expected lag lookup to ignore the consumed watermark, got %#v", repo.firstCreatedAfterID)
	}
	if cache.listBucketCalls != 0 {
		t.Fatalf("expected consumed event not to trigger full rebuild, got %d attempts", cache.listBucketCalls)
	}
	if svc.lagFailures != 0 {
		t.Fatalf("expected lag failures to remain reset, got %d", svc.lagFailures)
	}
}

func TestSchedulerSnapshotServiceCheckOutboxLagLatchesPersistentDegradation(t *testing.T) {
	tests := []struct {
		name             string
		createdAt        time.Time
		rows             []int64
		lagSeconds       int
		backlogThreshold int
	}{
		{
			name:       "lag",
			createdAt:  time.Now().Add(-time.Hour),
			rows:       []int64{1},
			lagSeconds: 1,
		},
		{
			name:             "backlog",
			createdAt:        time.Now(),
			rows:             []int64{100},
			backlogThreshold: 50,
		},
		{
			name:             "lag_and_backlog",
			createdAt:        time.Now().Add(-time.Hour),
			rows:             []int64{100},
			lagSeconds:       1,
			backlogThreshold: 50,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := &outboxCleanupCache{listBuckets: []SchedulerBucket{{Platform: PlatformOpenAI, Mode: SchedulerModeSingle}}}
			repo := &outboxCleanupRepo{
				events: []SchedulerOutboxEvent{{ID: 1, CreatedAt: tt.createdAt}},
				rows:   tt.rows,
			}
			cfg := &config.Config{
				Gateway: config.GatewayConfig{
					Scheduling: config.GatewaySchedulingConfig{
						OutboxLagRebuildSeconds:  tt.lagSeconds,
						OutboxLagRebuildFailures: 1,
						OutboxBacklogRebuildRows: tt.backlogThreshold,
					},
				},
			}
			svc := NewSchedulerSnapshotService(cache, repo, &outboxCleanupAccountRepo{}, nil, cfg)

			for range 3 {
				svc.checkOutboxLag(context.Background(), 0)
			}

			if cache.listBucketCalls != 1 {
				t.Fatalf("expected one rebuild attempt during a persistent degraded episode, got %d", cache.listBucketCalls)
			}
		})
	}
}

func TestSchedulerSnapshotServiceCheckOutboxLagFailedRebuildRearmsAfterRecovery(t *testing.T) {
	cache := &outboxCleanupCache{listBucketErr: errors.New("list buckets failed")}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{{ID: 1, CreatedAt: time.Now().Add(-time.Hour)}},
		rows:   []int64{1},
	}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxLagRebuildSeconds:  1,
				OutboxLagRebuildFailures: 1,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, cfg)

	svc.checkOutboxLag(context.Background(), 0)
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 1 {
		t.Fatalf("expected a failed rebuild to stay bounded within the episode, got %d attempts", cache.listBucketCalls)
	}

	repo.processed = map[int64]bool{1: true}
	svc.checkOutboxLag(context.Background(), 1)
	repo.events = append(repo.events, SchedulerOutboxEvent{ID: 2, CreatedAt: time.Now().Add(-time.Hour)})
	repo.rows = []int64{2}
	svc.checkOutboxLag(context.Background(), 1)

	if cache.listBucketCalls != 2 {
		t.Fatalf("expected recovery to rearm a failed rebuild for the next episode, got %d attempts", cache.listBucketCalls)
	}
}

func TestSchedulerSnapshotServiceCheckOutboxLagFailedRebuildRetriesAfterCooldownWithoutRecovery(t *testing.T) {
	cache := &outboxCleanupCache{
		listBucketErr: errors.New("list buckets failed"),
		listBuckets:   []SchedulerBucket{{Platform: PlatformOpenAI, Mode: SchedulerModeSingle}},
	}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{{ID: 1, CreatedAt: time.Now().Add(-time.Hour)}},
		rows:   []int64{1},
	}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxLagRebuildSeconds:    1,
				OutboxLagRebuildFailures:   1,
				FullRebuildIntervalSeconds: 0,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, &outboxCleanupAccountRepo{}, nil, cfg)

	svc.checkOutboxLag(context.Background(), 0)
	for range 3 {
		svc.checkOutboxLag(context.Background(), 0)
	}
	if cache.listBucketCalls != 1 {
		t.Fatalf("expected failed rebuild polls to be rate limited, got %d attempts", cache.listBucketCalls)
	}

	svc.lagMu.Lock()
	if !svc.outboxRebuildRetryAt.After(time.Now()) {
		t.Fatal("expected failed rebuild to schedule a future retry")
	}
	svc.outboxRebuildRetryAt = time.Now().Add(-time.Second)
	svc.lagMu.Unlock()
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 2 {
		t.Fatalf("expected persistent degradation to retry after cooldown, got %d attempts", cache.listBucketCalls)
	}

	for range 3 {
		svc.checkOutboxLag(context.Background(), 0)
	}
	if cache.listBucketCalls != 2 {
		t.Fatalf("expected repeated rebuild failures to stay rate limited, got %d attempts", cache.listBucketCalls)
	}

	svc.lagMu.Lock()
	svc.outboxRebuildRetryAt = time.Now().Add(-time.Second)
	svc.lagMu.Unlock()
	cache.listBucketErr = nil
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 3 {
		t.Fatalf("expected degraded episode to retry after cooldown, got %d attempts", cache.listBucketCalls)
	}

	for range 3 {
		svc.checkOutboxLag(context.Background(), 0)
	}
	if cache.listBucketCalls != 3 {
		t.Fatalf("expected successful retry to latch the degraded episode, got %d attempts", cache.listBucketCalls)
	}
}

func TestSchedulerSnapshotServiceCheckOutboxLagBacklogRetryDoesNotBypassNewLagThreshold(t *testing.T) {
	cache := &outboxCleanupCache{listBucketErr: errors.New("list buckets failed")}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{{ID: 1, CreatedAt: time.Now()}},
		rows:   []int64{100},
	}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxLagRebuildSeconds:  1,
				OutboxLagRebuildFailures: 3,
				OutboxBacklogRebuildRows: 50,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, cfg)

	// Start with backlog-only degradation and leave its failed rebuild retry due.
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 1 {
		t.Fatalf("expected the backlog degradation to attempt one rebuild, got %d", cache.listBucketCalls)
	}
	svc.lagMu.Lock()
	svc.outboxRebuildRetryAt = time.Now().Add(-time.Second)
	svc.lagMu.Unlock()

	// The backlog recovers while lag becomes newly degraded. The stale backlog
	// retry must not make the first lag observation bypass its failure threshold.
	repo.rows = []int64{1}
	repo.events[0].CreatedAt = time.Now().Add(-time.Hour)
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 1 {
		t.Fatalf("expected the new lag episode to start at its own threshold, got %d rebuild attempts", cache.listBucketCalls)
	}

	svc.checkOutboxLag(context.Background(), 0)
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 2 {
		t.Fatalf("expected lag rebuild only after three lag observations, got %d attempts", cache.listBucketCalls)
	}
}

func TestSchedulerSnapshotServiceCheckOutboxLagLagRetryDoesNotDelayOrEscalateNewBacklog(t *testing.T) {
	cache := &outboxCleanupCache{listBucketErr: errors.New("list buckets failed")}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{{ID: 1, CreatedAt: time.Now().Add(-time.Hour)}},
		rows:   []int64{1},
	}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxLagRebuildSeconds:  1,
				OutboxLagRebuildFailures: 1,
				OutboxBacklogRebuildRows: 50,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, cfg)

	// Start with lag-only degradation and a failed rebuild in cooldown.
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 1 {
		t.Fatalf("expected the lag degradation to attempt one rebuild, got %d", cache.listBucketCalls)
	}

	// Lag recovers while backlog becomes newly degraded. It must start immediately
	// and its first failure must use the base retry generation, not lag's count.
	repo.events[0].CreatedAt = time.Now()
	repo.rows = []int64{100}
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 2 {
		t.Fatalf("expected the new backlog degradation not to inherit lag cooldown, got %d rebuild attempts", cache.listBucketCalls)
	}
	svc.lagMu.Lock()
	failures := svc.outboxRebuildFailures
	svc.lagMu.Unlock()
	if failures != 1 {
		t.Fatalf("expected backlog retry failures to restart at one, got %d", failures)
	}
}

func TestSchedulerSnapshotServiceCheckOutboxLagBacklogRetrySurvivesUnknownBacklog(t *testing.T) {
	cache := &outboxCleanupCache{listBucketErr: errors.New("list buckets failed")}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{{ID: 1, CreatedAt: time.Now()}},
		rows:   []int64{100},
	}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxBacklogRebuildRows: 50,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, cfg)

	// A failed backlog rebuild starts a reason-scoped cooldown.
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 1 {
		t.Fatalf("expected one initial backlog rebuild, got %d", cache.listBucketCalls)
	}
	svc.lagMu.Lock()
	retryAt := svc.outboxRebuildRetryAt
	svc.lagMu.Unlock()
	if !retryAt.After(time.Now()) {
		t.Fatalf("expected a future backlog retry, got %s", retryAt)
	}

	// A temporary MaxID failure makes backlog health unknown, not recovered.
	repo.maxIDErr = errors.New("max id unavailable")
	svc.checkOutboxLag(context.Background(), 0)
	svc.lagMu.Lock()
	retryReason := svc.outboxRebuildRetryReason
	failures := svc.outboxRebuildFailures
	retryAtAfterUnknown := svc.outboxRebuildRetryAt
	svc.lagMu.Unlock()
	if retryReason != "outbox_backlog" || failures != 1 || !retryAtAfterUnknown.Equal(retryAt) {
		t.Fatalf("expected unknown backlog to preserve retry state, got reason=%q failures=%d retry_at=%s", retryReason, failures, retryAtAfterUnknown)
	}

	// When MaxID recovers and backlog remains degraded, the original cooldown
	// still applies; only an expired cooldown may trigger the retry.
	repo.maxIDErr = nil
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 1 {
		t.Fatalf("expected backlog recovery before cooldown to stay rate limited, got %d attempts", cache.listBucketCalls)
	}
	svc.lagMu.Lock()
	svc.outboxRebuildRetryAt = time.Now().Add(-time.Second)
	svc.lagMu.Unlock()
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 2 {
		t.Fatalf("expected backlog retry after cooldown expiry, got %d attempts", cache.listBucketCalls)
	}
}

func TestSchedulerSnapshotServiceCheckOutboxLagPreemptsUnknownBacklogRetryAtThreshold(t *testing.T) {
	cache := &outboxCleanupCache{listBucketErr: errors.New("list buckets failed")}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{{ID: 1, CreatedAt: time.Now()}},
		rows:   []int64{100},
	}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxLagRebuildSeconds:  1,
				OutboxLagRebuildFailures: 3,
				OutboxBacklogRebuildRows: 50,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, cfg)

	// Backlog starts the first failed rebuild generation and remains unknown.
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 1 {
		t.Fatalf("expected one initial backlog rebuild, got %d", cache.listBucketCalls)
	}
	repo.maxIDErr = errors.New("max id unavailable")
	repo.events[0].CreatedAt = time.Now().Add(-time.Hour)

	// A known lag degradation must keep accumulating independently of the active
	// backlog cooldown and preempt it only after reaching its own threshold.
	for observation := 1; observation <= 2; observation++ {
		svc.checkOutboxLag(context.Background(), 0)
		if cache.listBucketCalls != 1 {
			t.Fatalf("expected lag observation %d to stay below threshold, got %d rebuild attempts", observation, cache.listBucketCalls)
		}
	}
	svc.checkOutboxLag(context.Background(), 0)
	if cache.listBucketCalls != 2 {
		t.Fatalf("expected lag to preempt backlog cooldown at its threshold, got %d attempts", cache.listBucketCalls)
	}

	svc.lagMu.Lock()
	retryReason := svc.outboxRebuildRetryReason
	failures := svc.outboxRebuildFailures
	retryAt := svc.outboxRebuildRetryAt
	svc.lagMu.Unlock()
	if retryReason != "outbox_lag" || failures != 1 || !retryAt.After(time.Now()) {
		t.Fatalf("expected a fresh lag retry generation, got reason=%q failures=%d retry_at=%s", retryReason, failures, retryAt)
	}
}

func TestOutboxRebuildRetryDelayIsExponentiallyBounded(t *testing.T) {
	previous := time.Duration(0)
	for failures := 1; failures <= 20; failures++ {
		delay := outboxRebuildRetryDelay(failures)
		if delay < previous {
			t.Fatalf("expected retry delay to be monotonic, failure %d produced %s after %s", failures, delay, previous)
		}
		if delay > outboxRebuildRetryMaxDelay {
			t.Fatalf("expected retry delay to stay bounded, got %s", delay)
		}
		previous = delay
	}
	if previous != outboxRebuildRetryMaxDelay {
		t.Fatalf("expected repeated failures to reach max delay %s, got %s", outboxRebuildRetryMaxDelay, previous)
	}
}

func TestSchedulerSnapshotServicePollOutboxEmptyBatchClearsDegradedEpisode(t *testing.T) {
	cache := &outboxCleanupCache{listBuckets: []SchedulerBucket{{Platform: PlatformOpenAI, Mode: SchedulerModeSingle}}}
	repo := &outboxCleanupRepo{
		events: []SchedulerOutboxEvent{{ID: 1, CreatedAt: time.Now().Add(-time.Hour)}},
		rows:   []int64{1},
	}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxLagRebuildSeconds:  1,
				OutboxLagRebuildFailures: 1,
				OutboxBacklogRebuildRows: 1,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, &outboxCleanupAccountRepo{}, nil, cfg)

	svc.checkOutboxLag(context.Background(), 0)
	cache.watermark = 1
	svc.pollOutbox()

	if !reflect.DeepEqual(repo.firstCreatedAfterID, []int64{0, 0}) {
		t.Fatalf("expected both lag queries to ignore the watermark, got %#v", repo.firstCreatedAfterID)
	}
	if repo.maxIDCalls != 2 {
		t.Fatalf("expected the processed batch to run backlog diagnosis, got %d health checks", repo.maxIDCalls)
	}

	repo.events = append(repo.events, SchedulerOutboxEvent{ID: 2, CreatedAt: time.Now().Add(-time.Hour)})
	repo.rows = []int64{2}
	svc.checkOutboxLag(context.Background(), 1)
	if cache.listBucketCalls != 2 {
		t.Fatalf("expected empty-poll recovery to rearm the next degraded episode, got %d attempts", cache.listBucketCalls)
	}
}

func TestSchedulerSnapshotServiceOutboxLagWarningIsTransitionLimited(t *testing.T) {
	svc := NewSchedulerSnapshotService(nil, nil, nil, nil, nil)

	if !svc.shouldLogOutboxLagWarning(true) {
		t.Fatal("expected the initial degraded transition to log")
	}
	if svc.shouldLogOutboxLagWarning(true) {
		t.Fatal("expected persistent degradation to suppress repeated warnings")
	}
	if svc.shouldLogOutboxLagWarning(true) {
		t.Fatal("expected persistent degradation to suppress repeated warnings")
	}
	if svc.shouldLogOutboxLagWarning(false) {
		t.Fatal("expected recovery not to emit a lag warning")
	}
	if !svc.shouldLogOutboxLagWarning(true) {
		t.Fatal("expected renewed degradation to log after recovery")
	}
}

func TestSchedulerSnapshotServiceCheckOutboxLagSamplesMaxIDErrors(t *testing.T) {
	svc := NewSchedulerSnapshotService(nil, nil, nil, nil, nil)
	now := time.Now()

	if !svc.shouldLogOutboxMaxIDError(now) {
		t.Fatal("expected the first MaxID error to log")
	}
	if svc.shouldLogOutboxMaxIDError(now.Add(outboxMaxIDErrorLogSampleInterval / 2)) {
		t.Fatal("expected MaxID errors inside the sample interval to be suppressed")
	}
	if !svc.shouldLogOutboxMaxIDError(now.Add(outboxMaxIDErrorLogSampleInterval)) {
		t.Fatal("expected MaxID error logging to rearm after the sample interval")
	}
}

func TestSchedulerSnapshotServicePollOutboxHealthyEmptyBatchSkipsLagHealthQueries(t *testing.T) {
	cache := &outboxCleanupCache{}
	repo := &outboxCleanupRepo{}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxLagRebuildSeconds:  1,
				OutboxLagRebuildFailures: 1,
				OutboxBacklogRebuildRows: 1,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, nil, nil, cfg)

	svc.pollOutbox()

	if len(repo.firstCreatedAfterID) != 0 {
		t.Fatalf("expected healthy empty poll to skip lag query, got watermarks %#v", repo.firstCreatedAfterID)
	}
	if repo.maxIDCalls != 0 {
		t.Fatalf("expected healthy empty poll to skip backlog query, got %d calls", repo.maxIDCalls)
	}
}

func TestSchedulerSnapshotServiceEmptyPollDoesNotReleaseRunningRebuild(t *testing.T) {
	baseCache := &outboxCleanupCache{
		watermark:   1,
		listBuckets: []SchedulerBucket{{Platform: PlatformOpenAI, Mode: SchedulerModeSingle}},
	}
	cache := &blockingOutboxCleanupCache{
		outboxCleanupCache: baseCache,
		started:            make(chan struct{}),
		release:            make(chan struct{}),
	}
	repo := &outboxCleanupRepo{
		events:    []SchedulerOutboxEvent{{ID: 1, CreatedAt: time.Now().Add(-time.Hour)}},
		rows:      []int64{1},
		processed: map[int64]bool{1: false},
	}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			Scheduling: config.GatewaySchedulingConfig{
				OutboxLagRebuildSeconds:  1,
				OutboxLagRebuildFailures: 1,
			},
		},
	}
	svc := NewSchedulerSnapshotService(cache, repo, &outboxCleanupAccountRepo{}, nil, cfg)

	firstDone := make(chan struct{})
	go func() {
		svc.checkOutboxLag(context.Background(), 0)
		close(firstDone)
	}()
	select {
	case <-cache.started:
	case <-time.After(time.Second):
		t.Fatal("first rebuild did not start")
	}

	// The empty batch proves recovery for episode/retry state, but it must not
	// release ownership of the still-running rebuild.
	repo.processed[1] = true
	svc.pollOutbox()
	// Reintroduce lag so the running-owner check, rather than no backlog, prevents a second rebuild.
	repo.processed[1] = false

	secondDone := make(chan struct{})
	go func() {
		svc.checkOutboxLag(context.Background(), 0)
		close(secondDone)
	}()
	select {
	case <-secondDone:
	case <-time.After(200 * time.Millisecond):
		close(cache.release)
		<-firstDone
		<-secondDone
		t.Fatal("second lag check queued another rebuild while the first was running")
	}

	close(cache.release)
	<-firstDone
	if calls := cache.listCalls(); calls != 1 {
		t.Fatalf("expected one rebuild generation, got %d", calls)
	}
}

func TestSchedulerSnapshotServiceCleanupRequiresProcessedAgeNotWatermark(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	repo := &outboxCleanupRepo{
		rows: []int64{1, 2, 3}, lockAcquired: true,
		processed:   map[int64]bool{1: true, 2: true},
		processedAt: map[int64]time.Time{1: old, 2: time.Now()},
	}
	svc := NewSchedulerSnapshotService(&outboxCleanupCache{}, repo, nil, nil, nil)

	svc.cleanupConsumedOutbox()

	if repo.lockAttempts != 1 || repo.releaseCount != 1 {
		t.Fatalf("expected cleanup lock acquire/release, got %d/%d", repo.lockAttempts, repo.releaseCount)
	}
	if !reflect.DeepEqual(repo.rows, []int64{2, 3}) {
		t.Fatalf("cleanup must retain recent processed and pending rows, got %#v", repo.rows)
	}
}

func int64Range(start, end int64) []int64 {
	values := make([]int64, 0, end-start+1)
	for id := start; id <= end; id++ {
		values = append(values, id)
	}
	return values
}

func TestPollOutboxPrefetches200AccountsBeforeAnyEventRead(t *testing.T) {
	cache := &outboxCleanupCache{}
	outbox := &outboxCleanupRepo{}
	accounts := &outboxCleanupAccountRepo{groupIDs: []int64{7}}
	for id := int64(1); id <= 200; id++ {
		accountID := id
		outbox.events = append(outbox.events, SchedulerOutboxEvent{ID: id, EventType: SchedulerOutboxEventAccountChanged, AccountID: &accountID})
	}
	accounts.singleReadHook = func(ctx context.Context) {
		if accounts.batchReads != 1 || len(cache.invalidated) != 1 {
			t.Fatal("serial account read occurred before batch prefetch and complete invalidation")
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("event inherited an exhausted preparation deadline: %v", err)
		}
	}
	NewSchedulerSnapshotService(cache, outbox, accounts, nil, nil).pollOutbox()
	if accounts.batchReads != 1 || len(accounts.batchIDs) != 200 || len(outbox.ackCalls) != 200 {
		t.Fatalf("batch made no complete progress: batch=%d ids=%d acks=%d", accounts.batchReads, len(accounts.batchIDs), len(outbox.ackCalls))
	}
	if len(cache.invalidated) != 1 || len(cache.invalidated[0]) != 4 {
		t.Fatalf("ordinary status change invalidated unrelated platforms: %v", cache.invalidated)
	}
}

func TestPollOutboxPrefetchFailureDoesNotInvalidateOrAck(t *testing.T) {
	id := int64(1)
	cache := &outboxCleanupCache{}
	outbox := &outboxCleanupRepo{events: []SchedulerOutboxEvent{{ID: 1, EventType: SchedulerOutboxEventAccountChanged, AccountID: &id}}}
	accounts := &outboxCleanupAccountRepo{batchErr: errors.New("synthetic prefetch failure")}
	NewSchedulerSnapshotService(cache, outbox, accounts, nil, nil).pollOutbox()
	if len(cache.invalidated) != 0 || len(outbox.ackCalls) != 0 || accounts.singleReads != 0 {
		t.Fatalf("prefetch failure caused partial work: invalidations=%v acks=%v reads=%d", cache.invalidated, outbox.ackCalls, accounts.singleReads)
	}
	accounts.batchErr = nil
	NewSchedulerSnapshotService(cache, outbox, accounts, nil, nil).pollOutbox()
	if !reflect.DeepEqual(outbox.ackCalls, []int64{1}) {
		t.Fatalf("prefetch retry failed to progress: %v", outbox.ackCalls)
	}
}

func TestAccountChangeBucketsOnlyIncludeParticipatingPlatforms(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account Account
		want    []SchedulerBucket
	}{
		{"gemini", Account{Platform: PlatformGemini}, []SchedulerBucket{
			{GroupID: 7, Platform: PlatformGemini, Mode: SchedulerModeSingle},
			{GroupID: 7, Platform: PlatformGemini, Mode: SchedulerModeForced},
			{GroupID: 7, Platform: PlatformGemini, Mode: SchedulerModeMixed},
		}},
		{"antigravity_mixed", Account{Platform: PlatformAntigravity, Extra: map[string]any{"mixed_scheduling": true}}, []SchedulerBucket{
			{GroupID: 7, Platform: PlatformAntigravity, Mode: SchedulerModeSingle},
			{GroupID: 7, Platform: PlatformAntigravity, Mode: SchedulerModeForced},
			{GroupID: 7, Platform: PlatformAnthropic, Mode: SchedulerModeMixed},
			{GroupID: 7, Platform: PlatformGemini, Mode: SchedulerModeMixed},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := schedulerAccountChangeBuckets(&tc.account, []int64{7}); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("wrong participation buckets: got %v want %v", got, tc.want)
			}
		})
	}
}
