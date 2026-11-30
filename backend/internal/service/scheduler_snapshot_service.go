package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"golang.org/x/sync/singleflight"
)

var (
	ErrSchedulerCacheNotReady           = errors.New("scheduler cache not ready")
	ErrSchedulerFallbackLimited         = errors.New("scheduler db fallback limited")
	ErrSchedulerGroupLifecycleLeaseBusy = errors.New("scheduler group lifecycle lease busy")
	ErrSchedulerBucketRebuildBusy       = errors.New("scheduler bucket rebuild busy")
)

const (
	// schedulerSharedFallbackTimeout 是合并回源在未配置 db_fallback_timeout_seconds 时的时长上限；合并回源不随单个调用方取消。
	schedulerSharedFallbackTimeout = 30 * time.Second
)

const (
	outboxEventTimeout                    = 2 * time.Minute
	schedulerOutboxCleanupBatch           = 5000
	schedulerGroupLifecycleTimeout        = 30 * time.Second
	schedulerGroupLifecycleLeaseTTL       = 60 * time.Second
	schedulerGroupLifecycleReleaseTimeout = 2 * time.Second
	outboxRebuildRetryBaseDelay           = 5 * time.Second
	outboxRebuildRetryMaxDelay            = 5 * time.Minute
	outboxMaxIDErrorLogSampleInterval     = time.Minute
)

// batchSeenKey tracks completed per-platform rebuilds and group lifecycle work
// within one pollOutbox call.
type batchSeenKey struct {
	groupID   int64
	platform  string
	mode      string
	lifecycle bool
}

type schedulerBucketWriteTask struct {
	bucket SchedulerBucket
	token  SchedulerBucketWriteToken
}

type schedulerAccountQueryKey struct {
	groupID  int64
	platform string
}

// 查询结果只在一次 rebuild batch 内，按原始 groupID+platform 复用成功的 single/forced 查询；
// mixed 与历史模式保持独立。每个 task 都用 defer 消费 remaining，最后一个消费者会立即释放结果，
// 避免把账号切片的生命周期扩大到整轮 full rebuild。
type schedulerAccountQueryCache struct {
	remaining          map[schedulerAccountQueryKey]int
	accounts           map[schedulerAccountQueryKey][]Account
	snapshotAccountIDs map[schedulerAccountQueryKey][]int64
}

// schedulerSnapshotAccountIDWriter 是 SchedulerCache 的可选批次优化能力。
// 首次完整发布成功后返回实际可编码账号 ID；同一查询结果的后续桶只需发布这些 ID，
// 避免重复序列化并覆盖全局账号缓存。未实现该接口的缓存继续走原 SetSnapshot 路径。
type schedulerSnapshotAccountIDWriter interface {
	SetSnapshotAndReturnAccountIDs(ctx context.Context, bucket SchedulerBucket, token SchedulerBucketWriteToken, accounts []Account) ([]int64, error)
	SetSnapshotByAccountIDs(ctx context.Context, bucket SchedulerBucket, token SchedulerBucketWriteToken, accountIDs []int64) error
}

func newSchedulerAccountQueryCache(taskSets ...[]schedulerBucketWriteTask) *schedulerAccountQueryCache {
	queries := &schedulerAccountQueryCache{
		remaining:          make(map[schedulerAccountQueryKey]int),
		accounts:           make(map[schedulerAccountQueryKey][]Account),
		snapshotAccountIDs: make(map[schedulerAccountQueryKey][]int64),
	}
	for _, tasks := range taskSets {
		for _, task := range tasks {
			if key, ok := schedulerAccountQueryKeyForBucket(task.bucket); ok {
				queries.remaining[key]++
			}
		}
	}
	return queries
}

func schedulerAccountQueryKeyForBucket(bucket SchedulerBucket) (schedulerAccountQueryKey, bool) {
	if bucket.Mode != SchedulerModeSingle && bucket.Mode != SchedulerModeForced {
		return schedulerAccountQueryKey{}, false
	}
	return schedulerAccountQueryKey{groupID: bucket.GroupID, platform: bucket.Platform}, true
}

func (c *schedulerAccountQueryCache) release(bucket SchedulerBucket) {
	if c == nil {
		return
	}
	key, ok := schedulerAccountQueryKeyForBucket(bucket)
	if !ok {
		return
	}
	remaining := c.remaining[key] - 1
	if remaining <= 0 {
		delete(c.remaining, key)
		delete(c.accounts, key)
		delete(c.snapshotAccountIDs, key)
		return
	}
	c.remaining[key] = remaining
}

type schedulerGroupLifecyclePlan struct {
	active bool
	tasks  []schedulerBucketWriteTask
}

type schedulerActiveGroupIDLister interface {
	ListActiveIDs(ctx context.Context) ([]int64, error)
}

type SchedulerSnapshotService struct {
	cache                        SchedulerCache
	outboxRepo                   SchedulerOutboxRepository
	accountRepo                  AccountRepository
	groupRepo                    GroupRepository
	cfg                          *config.Config
	stopCh                       chan struct{}
	stopOnce                     sync.Once
	wg                           sync.WaitGroup
	fallbackLimit                *fallbackLimiter
	lagMu                        sync.Mutex
	lagFailures                  int
	outboxRebuildLatched         bool
	outboxRebuildRunning         bool
	outboxRebuildFailures        int
	outboxRebuildRetryAt         time.Time
	outboxRebuildRetryReason     string
	outboxLagWarningActive       bool
	outboxMaxIDErrorLastLoggedAt time.Time

	fullRebuildRunMu     sync.Mutex
	fullRebuildStateMu   sync.Mutex
	fullRebuildRequested uint64
	fullRebuildCompleted uint64
	fullRebuildLastErr   error

	// fallbackLoads 合并同一 bucket 的并发数据库回源。
	fallbackLoads singleflight.Group
}

func NewSchedulerSnapshotService(
	cache SchedulerCache,
	outboxRepo SchedulerOutboxRepository,
	accountRepo AccountRepository,
	groupRepo GroupRepository,
	cfg *config.Config,
) *SchedulerSnapshotService {
	maxQPS := 0
	if cfg != nil {
		maxQPS = cfg.Gateway.Scheduling.DbFallbackMaxQPS
	}
	return &SchedulerSnapshotService{
		cache:         cache,
		outboxRepo:    outboxRepo,
		accountRepo:   accountRepo,
		groupRepo:     groupRepo,
		cfg:           cfg,
		stopCh:        make(chan struct{}),
		fallbackLimit: newFallbackLimiter(maxQPS),
	}
}

func (s *SchedulerSnapshotService) Start() {
	if s == nil || s.cache == nil {
		return
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runInitialRebuild()
	}()

	interval := s.outboxPollInterval()
	if s.outboxRepo != nil && interval > 0 {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.runOutboxWorker(interval)
		}()
	}

	fullInterval := s.fullRebuildInterval()
	if fullInterval > 0 {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.runFullRebuildWorker(fullInterval)
		}()
	}
}

func (s *SchedulerSnapshotService) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
	s.wg.Wait()
}

func (s *SchedulerSnapshotService) ListSchedulableAccounts(ctx context.Context, groupID *int64, platform string, hasForcePlatform bool) ([]Account, bool, error) {
	useMixed := (platform == PlatformAnthropic || platform == PlatformGemini) && !hasForcePlatform
	mode := s.resolveMode(platform, hasForcePlatform)
	bucket := s.bucketFor(groupID, platform, mode)
	if err := ctx.Err(); err != nil {
		return nil, useMixed, err
	}

	if s.cache != nil {
		cached, hit, err := s.readSnapshotAccounts(ctx, bucket)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, useMixed, ctxErr
		}
		if err != nil {
			logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] cache read failed: bucket=%s err=%v", bucket.String(), err)
		} else if hit {
			return cached, useMixed, nil
		}
	}

	accounts, err := s.loadFallbackAccounts(ctx, bucket, useMixed)
	if err != nil {
		return nil, useMixed, err
	}
	return accounts, useMixed, nil
}

// readSnapshotAccounts 读取 bucket 快照，只返回当前可调度的账号；缓存实现能直接返回值切片时直接使用该切片。
// 快照缓存的是配置的账号池，限流、过载、临时不可调度等限时封禁在每次读取时判定，到期无需写入或 outbox 事件。
func (s *SchedulerSnapshotService) readSnapshotAccounts(ctx context.Context, bucket SchedulerBucket) ([]Account, bool, error) {
	if reader, ok := s.cache.(schedulerSnapshotValuesReader); ok {
		accounts, hit, err := reader.GetSnapshotValues(ctx, bucket)
		if err != nil || !hit {
			return nil, false, err
		}
		// GetSnapshotValues 返回的切片由本次调用独占，可以原地压缩。
		return compactSchedulableAccounts(accounts), true, nil
	}
	cached, hit, err := s.cache.GetSnapshot(ctx, bucket)
	if err != nil || !hit {
		return nil, false, err
	}
	return derefSchedulableAccounts(cached), true, nil
}

// loadFallbackAccounts 回源数据库读取 bucket 的账号，取得发布令牌时尽力回写快照。
// Only callers observing the same valid epoch share a load. Each caller receives
// a deep copy filtered by current schedulability; shared work has a bounded lifetime.
func (s *SchedulerSnapshotService) loadFallbackAccounts(ctx context.Context, bucket SchedulerBucket, useMixed bool) ([]Account, error) {
	var token SchedulerBucketWriteToken
	if s.cache != nil {
		captured, err := s.cache.CaptureBucketWriteToken(ctx, bucket)
		if err == nil {
			token = captured
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !token.ValidFor(bucket) {
		// Without a trusted epoch, each caller owns its DB read and cancellation.
		accounts, err := s.loadAndPublishFallbackWithToken(ctx, bucket, useMixed, token)
		if err != nil {
			return nil, err
		}
		return compactSchedulableAccounts(accounts), nil
	}
	loadCtx := context.WithoutCancel(ctx)
	key := fmt.Sprintf("%s:%d", bucket.String(), token.Epoch)
	results := s.fallbackLoads.DoChan(key, func() (result any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("scheduler db fallback panicked", "bucket", bucket.String(), "panic", recovered, "stack", string(debug.Stack()))
				result, err = nil, fmt.Errorf("scheduler db fallback panicked: %v", recovered)
			}
		}()
		return s.loadAndPublishFallbackWithToken(loadCtx, bucket, useMixed, token)
	})
	select {
	case result := <-results:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if result.Err != nil {
			return nil, result.Err
		}
		shared, _ := result.Val.([]Account)
		return compactSchedulableAccounts(cloneSchedulerAccounts(shared)), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// loadAndPublishFallback 先取发布令牌再读数据库：令牌之后发生的 Retire 会拦下这次回写。
// 取令牌、读库与回写共用 withSharedFallbackTimeout 的时限。
func (s *SchedulerSnapshotService) loadAndPublishFallback(ctx context.Context, bucket SchedulerBucket, useMixed bool) ([]Account, error) {
	ctx, cancel := s.withSharedFallbackTimeout(ctx)
	defer cancel()
	var token SchedulerBucketWriteToken
	if s.cache != nil {
		token, _ = s.cache.CaptureBucketWriteToken(ctx, bucket)
	}
	return s.loadAndPublishFallbackWithToken(ctx, bucket, useMixed, token)
}

func (s *SchedulerSnapshotService) loadAndPublishFallbackWithToken(ctx context.Context, bucket SchedulerBucket, useMixed bool, writeToken SchedulerBucketWriteToken) ([]Account, error) {
	ctx, cancel := s.withSharedFallbackTimeout(ctx)
	defer cancel()

	canPublish := writeToken.ValidFor(bucket)

	if err := s.guardFallback(ctx); err != nil {
		return nil, err
	}

	accounts, err := s.loadAccountsFromDB(ctx, bucket, useMixed)
	if err != nil {
		return nil, err
	}

	if s.cache != nil && canPublish {
		if err := s.cache.SetSnapshot(ctx, bucket, writeToken, accounts); err != nil {
			if errors.Is(err, ErrSchedulerBucketRetired) || errors.Is(err, ErrSchedulerBucketWriteFenced) {
				slog.Debug("[Scheduler] cache publish fenced", "bucket", bucket.String())
			} else {
				logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] cache write failed: bucket=%s err=%v", bucket.String(), err)
			}
		}
	}

	// 回写与共享结果保留完整的配置池；限时封禁在各调用方读取时按 IsSchedulable 判定（见 loadFallbackAccounts）。
	return accounts, nil
}

// schedulerAccountCloner follows the hydrated Account/Group graph, including
// AccountGroup back-references. Runtime caches are rebuilt by each caller.
type schedulerAccountCloner struct {
	accounts map[*Account]*Account
	groups   map[*Group]*Group
	proxies  map[*Proxy]*Proxy
}

func cloneSchedulerAccounts(source []Account) []Account {
	if source == nil {
		return nil
	}
	result := make([]Account, len(source))
	c := schedulerAccountCloner{
		accounts: make(map[*Account]*Account),
		groups:   make(map[*Group]*Group),
		proxies:  make(map[*Proxy]*Proxy),
	}
	// Register all roots before following edges back into this slice.
	for i := range source {
		c.accounts[&source[i]] = &result[i]
	}
	for i := range source {
		c.copyAccount(&result[i], &source[i])
	}
	return result
}

func (c *schedulerAccountCloner) account(source *Account) *Account {
	if source == nil {
		return nil
	}
	if result, ok := c.accounts[source]; ok {
		return result
	}
	result := new(Account)
	c.accounts[source] = result
	c.copyAccount(result, source)
	return result
}

func (c *schedulerAccountCloner) copyAccount(result, source *Account) {
	// Copy persisted fields explicitly; pointer-derived hot-path caches stay zero.
	*result = Account{
		ID: source.ID, Name: source.Name, Notes: cloneGroupValuePointer(source.Notes),
		Platform: source.Platform, Type: source.Type,
		Credentials:             cloneSchedulerAccountMap(source.Credentials),
		Extra:                   cloneSchedulerAccountMap(source.Extra),
		ProxyID:                 cloneGroupValuePointer(source.ProxyID),
		ProxyFallbackOriginID:   cloneGroupValuePointer(source.ProxyFallbackOriginID),
		ProxyFallbackOriginName: cloneGroupValuePointer(source.ProxyFallbackOriginName),
		Concurrency:             source.Concurrency, Priority: source.Priority,
		RateMultiplier: cloneGroupValuePointer(source.RateMultiplier),
		LoadFactor:     cloneGroupValuePointer(source.LoadFactor),
		Status:         source.Status, ErrorMessage: source.ErrorMessage,
		LastUsedAt: cloneTimePtr(source.LastUsedAt), ExpiresAt: cloneTimePtr(source.ExpiresAt),
		AutoPauseOnExpired: source.AutoPauseOnExpired,
		CreatedAt:          source.CreatedAt, UpdatedAt: source.UpdatedAt, Schedulable: source.Schedulable,
		RateLimitedAt: cloneTimePtr(source.RateLimitedAt), RateLimitResetAt: cloneTimePtr(source.RateLimitResetAt),
		OverloadUntil:           cloneTimePtr(source.OverloadUntil),
		TempUnschedulableUntil:  cloneTimePtr(source.TempUnschedulableUntil),
		TempUnschedulableReason: source.TempUnschedulableReason,
		SessionWindowStart:      cloneTimePtr(source.SessionWindowStart), SessionWindowEnd: cloneTimePtr(source.SessionWindowEnd),
		SessionWindowStatus: source.SessionWindowStatus,
		ParentAccountID:     cloneGroupValuePointer(source.ParentAccountID), QuotaDimension: source.QuotaDimension,
		GroupIDs: slices.Clone(source.GroupIDs),
	}
	result.Proxy = c.proxy(source.Proxy)
	result.AccountGroups = c.accountGroups(source.AccountGroups)
	if source.Groups != nil {
		result.Groups = make([]*Group, len(source.Groups))
		for i, group := range source.Groups {
			result.Groups[i] = c.group(group)
		}
	}
}

func (c *schedulerAccountCloner) accountGroups(source []AccountGroup) []AccountGroup {
	result := slices.Clone(source)
	for i := range source {
		result[i].Account = c.account(source[i].Account)
		result[i].Group = c.group(source[i].Group)
	}
	return result
}

func (c *schedulerAccountCloner) proxy(source *Proxy) *Proxy {
	if source == nil {
		return nil
	}
	if result, ok := c.proxies[source]; ok {
		return result
	}
	result := *source
	result.ExpiresAt = cloneTimePtr(source.ExpiresAt)
	result.BackupProxyID = cloneGroupValuePointer(source.BackupProxyID)
	c.proxies[source] = &result
	return &result
}

func (c *schedulerAccountCloner) group(source *Group) *Group {
	if source == nil {
		return nil
	}
	if result, ok := c.groups[source]; ok {
		return result
	}
	result := *source
	c.groups[source] = &result
	result.DailyLimitUSD = cloneGroupValuePointer(source.DailyLimitUSD)
	result.WeeklyLimitUSD = cloneGroupValuePointer(source.WeeklyLimitUSD)
	result.MonthlyLimitUSD = cloneGroupValuePointer(source.MonthlyLimitUSD)
	result.ImagePrice1K = cloneGroupValuePointer(source.ImagePrice1K)
	result.ImagePrice2K = cloneGroupValuePointer(source.ImagePrice2K)
	result.ImagePrice4K = cloneGroupValuePointer(source.ImagePrice4K)
	result.VideoPrice480P = cloneGroupValuePointer(source.VideoPrice480P)
	result.VideoPrice720P = cloneGroupValuePointer(source.VideoPrice720P)
	result.VideoPrice1080P = cloneGroupValuePointer(source.VideoPrice1080P)
	result.VideoModelPrices = maps.Clone(source.VideoModelPrices)
	for model, prices := range source.VideoModelPrices {
		result.VideoModelPrices[model] = maps.Clone(prices)
	}
	result.WebSearchPricePerCall = cloneGroupValuePointer(source.WebSearchPricePerCall)
	result.SearchPricePer1k = cloneGroupValuePointer(source.SearchPricePer1k)
	result.AudioRealtimePricePerMin = cloneGroupValuePointer(source.AudioRealtimePricePerMin)
	result.AudioTTSPricePerMillionChars = cloneGroupValuePointer(source.AudioTTSPricePerMillionChars)
	result.AudioSTTPricePerHour = cloneGroupValuePointer(source.AudioSTTPricePerHour)
	result.ModelPricing = slices.Clone(source.ModelPricing)
	for i := range source.ModelPricing {
		result.ModelPricing[i] = cloneSchedulerModelPricing(source.ModelPricing[i])
	}
	result.FallbackGroupID = cloneGroupValuePointer(source.FallbackGroupID)
	result.FallbackGroupIDOnInvalidRequest = cloneGroupValuePointer(source.FallbackGroupIDOnInvalidRequest)
	result.ModelRouting = maps.Clone(source.ModelRouting)
	for model, ids := range source.ModelRouting {
		result.ModelRouting[model] = slices.Clone(ids)
	}
	result.SupportedModelScopes = slices.Clone(source.SupportedModelScopes)
	result.MessagesDispatchModelConfig = cloneGroupMessagesDispatchModelConfig(source.MessagesDispatchModelConfig)
	result.ModelAllowlist.Models = slices.Clone(source.ModelAllowlist.Models)
	result.CodexModelsManifestConfig.AccountIDs = slices.Clone(source.CodexModelsManifestConfig.AccountIDs)
	result.I18n = maps.Clone(source.I18n)
	result.ReasoningEffortMappings = slices.Clone(source.ReasoningEffortMappings)
	result.AccountGroups = c.accountGroups(source.AccountGroups)
	return &result
}

func cloneSchedulerModelPricing(source ChannelModelPricing) ChannelModelPricing {
	result := source.Clone()
	result.InputPrice = cloneGroupValuePointer(source.InputPrice)
	result.OutputPrice = cloneGroupValuePointer(source.OutputPrice)
	result.CacheWritePrice = cloneGroupValuePointer(source.CacheWritePrice)
	result.CacheWrite1hPrice = cloneGroupValuePointer(source.CacheWrite1hPrice)
	result.CacheWrite12hPrice = cloneGroupValuePointer(source.CacheWrite12hPrice)
	result.CacheReadPrice = cloneGroupValuePointer(source.CacheReadPrice)
	result.FastMultiplier = cloneGroupValuePointer(source.FastMultiplier)
	result.FlexMultiplier = cloneGroupValuePointer(source.FlexMultiplier)
	result.ImageInputPrice = cloneGroupValuePointer(source.ImageInputPrice)
	result.ImageOutputPrice = cloneGroupValuePointer(source.ImageOutputPrice)
	result.PerRequestPrice = cloneGroupValuePointer(source.PerRequestPrice)
	for i := range source.Intervals {
		interval, cloned := &source.Intervals[i], &result.Intervals[i]
		cloned.MaxTokens = cloneGroupValuePointer(interval.MaxTokens)
		cloned.InputPrice = cloneGroupValuePointer(interval.InputPrice)
		cloned.OutputPrice = cloneGroupValuePointer(interval.OutputPrice)
		cloned.CacheWritePrice = cloneGroupValuePointer(interval.CacheWritePrice)
		cloned.CacheWrite1hPrice = cloneGroupValuePointer(interval.CacheWrite1hPrice)
		cloned.CacheWrite12hPrice = cloneGroupValuePointer(interval.CacheWrite12hPrice)
		cloned.CacheReadPrice = cloneGroupValuePointer(interval.CacheReadPrice)
		cloned.InputMultiplier = cloneGroupValuePointer(interval.InputMultiplier)
		cloned.OutputMultiplier = cloneGroupValuePointer(interval.OutputMultiplier)
		cloned.CacheWriteMultiplier = cloneGroupValuePointer(interval.CacheWriteMultiplier)
		cloned.CacheReadMultiplier = cloneGroupValuePointer(interval.CacheReadMultiplier)
		cloned.PerRequestPrice = cloneGroupValuePointer(interval.PerRequestPrice)
	}
	return result
}

func cloneSchedulerAccountMap(source map[string]any) map[string]any {
	result := maps.Clone(source)
	for key, value := range source {
		result[key] = cloneSchedulerAccountValue(value)
	}
	return result
}

func cloneSchedulerAccountValue(source any) any {
	// Credentials/Extra are repository JSON trees. Also preserve the typed string
	// containers accepted by Account's mapping and capability helpers.
	switch value := source.(type) {
	case map[string]any:
		return cloneSchedulerAccountMap(value)
	case []any:
		result := slices.Clone(value)
		for i := range value {
			result[i] = cloneSchedulerAccountValue(value[i])
		}
		return result
	case map[string]string:
		return maps.Clone(value)
	case []string:
		return slices.Clone(value)
	default:
		// Scalars (including int64 and json.Number) retain their exact Go type.
		return value
	}
}

func (s *SchedulerSnapshotService) GetAccount(ctx context.Context, accountID int64) (*Account, error) {
	if accountID <= 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.cache != nil {
		account, err := s.cache.GetAccount(ctx, accountID)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err != nil {
			logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] account cache read failed: id=%d err=%v", accountID, err)
		} else if account != nil {
			return account, nil
		}
	}

	if err := s.guardFallback(ctx); err != nil {
		return nil, err
	}
	fallbackCtx, cancel := s.withFallbackTimeout(ctx)
	defer cancel()
	return s.accountRepo.GetByID(fallbackCtx, accountID)
}

// GetGroupByID 获取分组信息（供调度器使用）
func (s *SchedulerSnapshotService) GetGroupByID(ctx context.Context, groupID int64) (*Group, error) {
	if s.groupRepo == nil {
		return nil, nil
	}
	return s.groupRepo.GetByID(ctx, groupID)
}

// GetGroupByIDLite 获取分组配置但不加载账号计数聚合。
// 利润门只需要平台、倍率、利润与高峰字段，GetByID 附带的那条账号计数聚合
// 查询纯属浪费——composite / 模型路由 / fallback 每次装门都要付一次，WS 更是
// 每个 turn 一次，且发生在「是否启用利润控制」判定之前。
func (s *SchedulerSnapshotService) GetGroupByIDLite(ctx context.Context, groupID int64) (*Group, error) {
	if s.groupRepo == nil {
		return nil, nil
	}
	return s.groupRepo.GetByIDLite(ctx, groupID)
}

// UpdateAccountInCache 立即更新 Redis 中单个账号的数据（用于模型限流后立即生效）
func (s *SchedulerSnapshotService) UpdateAccountInCache(ctx context.Context, account *Account) error {
	if s.cache == nil || account == nil {
		return nil
	}
	return s.cache.SetAccount(ctx, account)
}

func (s *SchedulerSnapshotService) runInitialRebuild() {
	if s.cache == nil {
		return
	}
	_ = s.coalesceFullRebuild(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := s.rebuildFullSnapshot(ctx, "startup"); err != nil {
			logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] rebuild startup failed: %v", err)
			return err
		}
		return nil
	})
}

func (s *SchedulerSnapshotService) runOutboxWorker(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	s.pollOutbox()
	for {
		select {
		case <-ticker.C:
			s.pollOutbox()
		case <-s.stopCh:
			return
		}
	}
}

func (s *SchedulerSnapshotService) runFullRebuildWorker(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if err := s.triggerFullRebuild("interval"); err != nil {
				logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] full rebuild failed: %v", err)
			}
		case <-s.stopCh:
			return
		}
	}
}

func (s *SchedulerSnapshotService) pollOutbox() {
	if s.outboxRepo == nil || s.cache == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	lease, acquired, err := s.outboxRepo.TryAcquirePollLock(ctx)
	if err != nil {
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox poll lock failed: %v", err)
		return
	}
	if !acquired {
		return
	}
	defer lease.Release()

	watermark, err := s.cache.GetOutboxWatermark(ctx)
	if err != nil {
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox watermark read failed: %v", err)
		watermark = 0
	}
	events, err := s.outboxRepo.ListPending(ctx, 200)
	if err != nil {
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox poll failed: %v", err)
		return
	}
	if len(events) == 0 {
		s.clearOutboxDegradedEpisode()
		return
	}

	membershipBuckets, err := s.prepareMembershipEvents(ctx, events)
	if err != nil {
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox membership payload failed: %v", err)
		return
	}
	if len(membershipBuckets) > 0 {
		invalidator, ok := s.cache.(SchedulerGroupSnapshotInvalidator)
		if !ok {
			logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox membership pre-invalidation unavailable: buckets=%d", len(membershipBuckets))
			return
		}
		if err := invalidator.InvalidateGroupSnapshots(ctx, membershipBuckets); err != nil {
			logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox membership pre-invalidation failed: buckets=%d err=%v", len(membershipBuckets), err)
			return
		}
	}

	seen := make(map[batchSeenKey]struct{})
	lastID := watermark
	for _, event := range events {
		eventCtx, eventCancel := context.WithTimeout(context.Background(), outboxEventTimeout)
		handleErr := s.handleOutboxEvent(eventCtx, event, seen)
		eventCancel()
		if handleErr != nil {
			logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox handle failed: id=%d type=%s err=%v", event.ID, event.EventType, handleErr)
			return
		}

		ackCtx, ackCancel := context.WithTimeout(context.Background(), 5*time.Second)
		ackErr := s.outboxRepo.Ack(ackCtx, event.ID)
		ackCancel()
		if ackErr != nil {
			logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox ack failed: id=%d type=%s err=%v", event.ID, event.EventType, ackErr)
			return
		}
		if event.ID > lastID {
			lastID = event.ID
		}
	}
	if lastID > watermark {
		wmCtx, wmCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if wmErr := s.cache.SetOutboxWatermark(wmCtx, lastID); wmErr != nil {
			logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox watermark write failed: %v", wmErr)
		}
		wmCancel()
	}

	s.cleanupConsumedOutbox()
	lagCtx, lagCancel := context.WithTimeout(context.Background(), 5*time.Second)
	s.checkOutboxLag(lagCtx, lastID)
	lagCancel()
}

func (s *SchedulerSnapshotService) cleanupConsumedOutbox() {
	if s == nil || s.outboxRepo == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	lease, acquired, err := s.outboxRepo.TryAcquireCleanupLock(ctx)
	if err != nil {
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox cleanup lock failed: %v", err)
		return
	}
	if !acquired {
		return
	}
	defer lease.Release()

	for {
		deleted, err := s.outboxRepo.DeleteProcessed(ctx, schedulerOutboxCleanupBatch)
		if err != nil {
			logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox cleanup failed: err=%v", err)
			return
		}
		if deleted == 0 || deleted < schedulerOutboxCleanupBatch {
			return
		}
	}
}

func (s *SchedulerSnapshotService) handleOutboxEvent(ctx context.Context, event SchedulerOutboxEvent, seen map[batchSeenKey]struct{}) error {
	switch event.EventType {
	case SchedulerOutboxEventAccountLastUsed:
		return s.handleLastUsedEvent(ctx, event.Payload)
	case SchedulerOutboxEventAccountBulkChanged:
		return s.handleBulkAccountEvent(ctx, event.Payload, seen)
	case SchedulerOutboxEventAccountGroupsChanged:
		if _, present := event.Payload["scheduler_buckets"]; present {
			return s.handleSchedulerMembershipEvent(ctx, event, seen)
		}
		return s.handleAccountEvent(ctx, event.AccountID, event.Payload, seen)
	case SchedulerOutboxEventAccountChanged:
		if event.Payload != nil {
			if _, present := event.Payload["scheduler_buckets"]; present {
				return s.handleSchedulerMembershipEvent(ctx, event, seen)
			}
		}
		return s.handleAccountEvent(ctx, event.AccountID, event.Payload, seen)
	case SchedulerOutboxEventGroupChanged:
		return s.handleGroupEvent(ctx, event.GroupID, seen)
	case SchedulerOutboxEventFullRebuild:
		return s.triggerFullRebuild("outbox")
	default:
		return nil
	}
}

func (s *SchedulerSnapshotService) handleLastUsedEvent(ctx context.Context, payload map[string]any) error {
	if s.cache == nil || payload == nil {
		return nil
	}
	raw, ok := payload["last_used"].(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	updates := make(map[int64]time.Time, len(raw))
	for key, value := range raw {
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		sec, ok := toInt64(value)
		if !ok || sec <= 0 {
			continue
		}
		updates[id] = time.Unix(sec, 0)
	}
	if len(updates) == 0 {
		return nil
	}
	return s.cache.UpdateLastUsed(ctx, updates)
}

func (s *SchedulerSnapshotService) handleBulkAccountEvent(ctx context.Context, payload map[string]any, seen map[batchSeenKey]struct{}) error {
	if payload == nil {
		return nil
	}
	if s.accountRepo == nil {
		return nil
	}

	rawIDs := parseInt64Slice(payload["account_ids"])
	if len(rawIDs) == 0 {
		return nil
	}

	ids := make([]int64, 0, len(rawIDs))
	seenIDs := make(map[int64]struct{}, len(rawIDs))
	for _, id := range rawIDs {
		if id <= 0 {
			continue
		}
		if _, exists := seenIDs[id]; exists {
			continue
		}
		seenIDs[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}

	preloadGroupIDs := parseGroupIDSlice(payload["group_ids"])
	accounts, err := s.accountRepo.GetByIDs(ctx, ids)
	if err != nil {
		return err
	}

	found := make(map[int64]struct{}, len(accounts))
	rebuildGroupSet := make(map[int64]struct{}, len(preloadGroupIDs))
	for _, gid := range preloadGroupIDs {
		if gid > 0 {
			rebuildGroupSet[gid] = struct{}{}
		}
	}

	for _, account := range accounts {
		if account == nil || account.ID <= 0 {
			continue
		}
		found[account.ID] = struct{}{}
		if s.cache != nil {
			if err := s.cache.SetAccount(ctx, account); err != nil {
				return err
			}
		}
		for _, gid := range account.GroupIDs {
			if gid > 0 {
				rebuildGroupSet[gid] = struct{}{}
			}
		}
	}

	allAccountsFound := true
	for _, id := range ids {
		if _, ok := found[id]; ok {
			continue
		}
		allAccountsFound = false
		if s.cache != nil {
			if err := s.cache.DeleteAccount(ctx, id); err != nil {
				return err
			}
		}
	}

	rebuildGroupIDs := make([]int64, 0, len(rebuildGroupSet))
	for gid := range rebuildGroupSet {
		rebuildGroupIDs = append(rebuildGroupIDs, gid)
	}

	// 缺失账户无法确定原平台，保留全平台重建以避免遗留旧快照。
	if !allAccountsFound {
		return s.rebuildByGroupIDsStrict(ctx, rebuildGroupIDs, "account_bulk_change", seen)
	}

	platformGroupSets := make(map[string]map[int64]struct{}, len(accounts))
	addPlatformGroups := func(platform string, groupIDs []int64) {
		groupSet := platformGroupSets[platform]
		if groupSet == nil {
			groupSet = make(map[int64]struct{}, len(groupIDs))
			platformGroupSets[platform] = groupSet
		}
		for _, groupID := range groupIDs {
			groupSet[groupID] = struct{}{}
		}
	}
	for _, account := range accounts {
		if account == nil || account.ID <= 0 {
			continue
		}
		accountGroupIDs := s.normalizeGroupIDs(account.GroupIDs)
		switch {
		case account.Platform != PlatformAntigravity && isConcreteRequestPlatform(account.Platform):
			addPlatformGroups(account.Platform, accountGroupIDs)
		case account.Platform == PlatformAntigravity:
			// 批量更新可能刚关闭 mixed_scheduling，仍需清理两个兼容平台的旧快照。
			addPlatformGroups(PlatformAntigravity, accountGroupIDs)
			addPlatformGroups(PlatformAnthropic, accountGroupIDs)
			addPlatformGroups(PlatformGemini, accountGroupIDs)
		default:
			return s.rebuildByGroupIDsStrict(ctx, rebuildGroupIDs, "account_bulk_change", seen)
		}
	}

	// payload 携带更新前的组；只扩散到本事件实际涉及的平台，避免平台间交叉重建。
	if len(preloadGroupIDs) > 0 {
		preloadGroupIDs = s.normalizeGroupIDs(preloadGroupIDs)
		for platform := range platformGroupSets {
			addPlatformGroups(platform, preloadGroupIDs)
		}
	}

	bucketCapacity := 0
	for _, groupSet := range platformGroupSets {
		bucketCapacity += len(groupSet) * 3
	}
	buckets := make([]SchedulerBucket, 0, bucketCapacity)
	for _, platform := range schedulerSnapshotPlatforms() {
		groupSet, ok := platformGroupSets[platform]
		if !ok {
			continue
		}
		platformGroupIDs := make([]int64, 0, len(groupSet))
		for groupID := range groupSet {
			platformGroupIDs = append(platformGroupIDs, groupID)
		}
		sort.Slice(platformGroupIDs, func(i, j int) bool { return platformGroupIDs[i] < platformGroupIDs[j] })
		buckets = append(buckets, s.bucketsForPlatform(platform, platformGroupIDs, seen)...)
	}
	return s.rebuildBucketsStrict(ctx, buckets, "account_bulk_change")
}

func (s *SchedulerSnapshotService) handleAccountEvent(ctx context.Context, accountID *int64, payload map[string]any, seen map[batchSeenKey]struct{}) error {
	if accountID == nil || *accountID <= 0 {
		return nil
	}
	if s.accountRepo == nil {
		return nil
	}

	var groupIDs []int64
	if payload != nil {
		groupIDs = parseGroupIDSlice(payload["group_ids"])
	}

	account, err := s.accountRepo.GetByID(ctx, *accountID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			if s.cache != nil {
				if err := s.cache.DeleteAccount(ctx, *accountID); err != nil {
					return err
				}
			}
			return s.rebuildByGroupIDsStrict(ctx, groupIDs, "account_miss", seen)
		}
		return err
	}
	if s.cache != nil {
		if err := s.cache.SetAccount(ctx, account); err != nil {
			return err
		}
	}
	if len(groupIDs) == 0 {
		groupIDs = account.GroupIDs
	}
	return s.rebuildByAccountStrict(ctx, account, groupIDs, "account_change", seen)
}

func (s *SchedulerSnapshotService) handleGroupEvent(ctx context.Context, groupID *int64, seen map[batchSeenKey]struct{}) error {
	if groupID == nil || *groupID <= 0 || s.isRunModeSimple() {
		return nil
	}
	if seen != nil {
		if _, ok := seen[batchSeenKey{groupID: *groupID, lifecycle: true}]; ok {
			return nil
		}
	}
	return s.reconcileGroupLifecycle(ctx, *groupID, seen)
}

func (s *SchedulerSnapshotService) reconcileGroupLifecycle(ctx context.Context, groupID int64, seen map[batchSeenKey]struct{}) error {
	plan, err := s.prepareGroupLifecycle(ctx, groupID, nil)
	if err != nil {
		return err
	}
	if plan.active {
		queries := newSchedulerAccountQueryCache(plan.tasks)
		for _, task := range plan.tasks {
			if err := s.rebuildBucketWithTokenPolicyAndQueryCache(ctx, task, "group_change", true, queries); err != nil {
				return err
			}
		}
	}
	markGroupLifecycleSeen(seen, groupID)
	return nil
}

// 生命周期决策必须在所有者安全的租约内读取 fresh 且完整的分组权威状态。
// active 仅 Reopen canonical bucket；missing/inactive 同时 Retire canonical 与已登记历史 bucket；
// group event 路径只有在权威决策和后续重建全部成功后才会标记 seen。
func (s *SchedulerSnapshotService) prepareGroupLifecycle(ctx context.Context, groupID int64, knownHistorical []SchedulerBucket) (plan schedulerGroupLifecyclePlan, retErr error) {
	if groupID <= 0 || s.isRunModeSimple() {
		return schedulerGroupLifecyclePlan{}, nil
	}
	if s.cache == nil || s.groupRepo == nil {
		return schedulerGroupLifecyclePlan{}, ErrSchedulerCacheNotReady
	}

	lifecycleCtx, cancel := context.WithTimeout(ctx, schedulerGroupLifecycleTimeout)
	defer cancel()
	lease, acquired, err := s.cache.TryAcquireGroupLifecycleLease(lifecycleCtx, groupID, schedulerGroupLifecycleLeaseTTL)
	if err != nil {
		return schedulerGroupLifecyclePlan{}, err
	}
	if !acquired {
		return schedulerGroupLifecyclePlan{}, fmt.Errorf("%w: group=%d", ErrSchedulerGroupLifecycleLeaseBusy, groupID)
	}
	leaseHeld := true
	defer func() {
		if leaseHeld {
			retErr = errors.Join(retErr, s.releaseGroupLifecycleLease(lease))
		}
	}()

	group, err := s.groupRepo.GetByIDLite(lifecycleCtx, groupID)
	missing := errors.Is(err, ErrGroupNotFound)
	if err != nil && !missing {
		return schedulerGroupLifecyclePlan{}, err
	}
	if err == nil && (group == nil || group.ID != groupID || !group.Hydrated) {
		return schedulerGroupLifecyclePlan{}, fmt.Errorf("untrusted scheduler group lifecycle state: group=%d", groupID)
	}

	plan = schedulerGroupLifecyclePlan{active: !missing && group.IsActive()}
	if plan.active {
		buckets := schedulerBucketsForGroup(groupID)
		plan.tasks = make([]schedulerBucketWriteTask, 0, len(buckets))
		for _, bucket := range buckets {
			token, err := s.cache.ReopenBucket(lifecycleCtx, bucket)
			if err != nil {
				return schedulerGroupLifecyclePlan{}, err
			}
			plan.tasks = append(plan.tasks, schedulerBucketWriteTask{bucket: bucket, token: token})
		}
	} else {
		registered := knownHistorical
		if registered == nil {
			registered, err = s.cache.ListBuckets(lifecycleCtx)
			if err != nil {
				return schedulerGroupLifecyclePlan{}, err
			}
		}
		buckets := schedulerBucketsForGroup(groupID)
		for _, bucket := range registered {
			if bucket.GroupID == groupID {
				buckets = append(buckets, bucket)
			}
		}
		for _, bucket := range dedupeBuckets(buckets) {
			if err := s.cache.RetireBucket(lifecycleCtx, bucket); err != nil {
				return schedulerGroupLifecyclePlan{}, err
			}
		}
	}

	releaseErr := s.releaseGroupLifecycleLease(lease)
	leaseHeld = false
	if releaseErr != nil {
		return schedulerGroupLifecyclePlan{}, releaseErr
	}
	return plan, nil
}

func (s *SchedulerSnapshotService) releaseGroupLifecycleLease(lease SchedulerGroupLifecycleLease) error {
	// 请求取消后仍需尝试释放自己的租约，因此使用独立且有界的后台上下文。
	releaseCtx, cancel := context.WithTimeout(context.Background(), schedulerGroupLifecycleReleaseTimeout)
	defer cancel()
	return s.cache.ReleaseGroupLifecycleLease(releaseCtx, lease)
}

func markGroupLifecycleSeen(seen map[batchSeenKey]struct{}, groupID int64) {
	if seen == nil {
		return
	}
	seen[batchSeenKey{groupID: groupID, lifecycle: true}] = struct{}{}
	for _, bucket := range schedulerBucketsForGroup(groupID) {
		seen[batchSeenKey{groupID: bucket.GroupID, platform: bucket.Platform, mode: bucket.Mode}] = struct{}{}
	}
}

func (s *SchedulerSnapshotService) rebuildByAccount(ctx context.Context, account *Account, groupIDs []int64, reason string, seen map[batchSeenKey]struct{}) error {
	return s.rebuildByAccountWithPolicy(ctx, account, groupIDs, reason, seen, false)
}

// schedulerSnapshotPlatforms 返回需要维护调度快照的全部具体平台（平台清单）。
func schedulerSnapshotPlatforms() []string {
	return domain.CompositePrecedencePlatformIDs()
}

// 生命周期辅助函数有意排除 group0；full rebuild 构造 group0 canonical 集时必须显式调用 canonical helper。
func schedulerBucketsForGroup(groupID int64) []SchedulerBucket {
	if groupID <= 0 {
		return nil
	}
	return schedulerCanonicalBuckets(groupID)
}

func schedulerCanonicalBucketCount() int {
	count := 0
	for _, platform := range schedulerSnapshotPlatforms() {
		count += 2
		if platform == PlatformAnthropic || platform == PlatformGemini {
			count++
		}
	}
	return count
}

func schedulerCanonicalBuckets(groupID int64) []SchedulerBucket {
	platforms := schedulerSnapshotPlatforms()
	buckets := make([]SchedulerBucket, 0, len(platforms)*2+2)
	for _, platform := range platforms {
		buckets = append(buckets,
			SchedulerBucket{GroupID: groupID, Platform: platform, Mode: SchedulerModeSingle},
			SchedulerBucket{GroupID: groupID, Platform: platform, Mode: SchedulerModeForced},
		)
		if platform == PlatformAnthropic || platform == PlatformGemini {
			buckets = append(buckets, SchedulerBucket{GroupID: groupID, Platform: platform, Mode: SchedulerModeMixed})
		}
	}
	return buckets
}

func (s *SchedulerSnapshotService) rebuildByGroupIDs(ctx context.Context, groupIDs []int64, reason string, seen map[batchSeenKey]struct{}) error {
	return s.rebuildByGroupIDsWithPolicy(ctx, groupIDs, reason, seen, false)
}

func (s *SchedulerSnapshotService) bucketsForPlatform(platform string, groupIDs []int64, seen map[batchSeenKey]struct{}) []SchedulerBucket {
	if platform == "" {
		return nil
	}
	buckets := make([]SchedulerBucket, 0, len(groupIDs)*3)
	for _, gid := range groupIDs {
		modes := []string{SchedulerModeSingle, SchedulerModeForced}
		if platform == PlatformAnthropic || platform == PlatformGemini {
			modes = append(modes, SchedulerModeMixed)
		}
		for _, mode := range modes {
			key := batchSeenKey{groupID: gid, platform: platform, mode: mode}
			if seen != nil {
				if _, exists := seen[key]; exists {
					continue
				}
				seen[key] = struct{}{}
			}
			buckets = append(buckets, SchedulerBucket{GroupID: gid, Platform: platform, Mode: mode})
		}
	}
	return buckets
}

func (s *SchedulerSnapshotService) rebuildBuckets(ctx context.Context, buckets []SchedulerBucket, reason string) error {
	tasks, firstErr := s.prepareBucketWriteTasks(ctx, buckets)
	queries := newSchedulerAccountQueryCache(tasks)
	if err := s.rebuildPreparedBucketTasks(ctx, tasks, reason, false, queries); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (s *SchedulerSnapshotService) prepareBucketWriteTasks(ctx context.Context, buckets []SchedulerBucket) ([]schedulerBucketWriteTask, error) {
	if s.cache == nil {
		return nil, ErrSchedulerCacheNotReady
	}
	tasks := make([]schedulerBucketWriteTask, 0, len(buckets))
	var firstErr error
	for _, bucket := range buckets {
		token, err := s.cache.CaptureBucketWriteToken(ctx, bucket)
		if err != nil {
			if errors.Is(err, ErrSchedulerBucketRetired) || errors.Is(err, ErrSchedulerBucketWriteFenced) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		tasks = append(tasks, schedulerBucketWriteTask{bucket: bucket, token: token})
	}
	return tasks, firstErr
}

func (s *SchedulerSnapshotService) rebuildPreparedBucketTasks(
	ctx context.Context,
	tasks []schedulerBucketWriteTask,
	reason string,
	strict bool,
	queries *schedulerAccountQueryCache,
) error {
	var firstErr error
	for _, task := range tasks {
		if err := s.rebuildBucketWithTokenPolicyAndQueryCache(ctx, task, reason, strict, queries); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *SchedulerSnapshotService) rebuildBucketWithTokenPolicyAndQueryCache(
	ctx context.Context,
	task schedulerBucketWriteTask,
	reason string,
	strict bool,
	queries *schedulerAccountQueryCache,
) error {
	if queries != nil {
		defer queries.release(task.bucket)
	}
	if s.cache == nil {
		return ErrSchedulerCacheNotReady
	}
	bucket := task.bucket
	ok, err := s.cache.TryLockBucket(ctx, bucket, 30*time.Second)
	if err != nil {
		return err
	}
	if !ok {
		if strict {
			return fmt.Errorf("%w: bucket=%s", ErrSchedulerBucketRebuildBusy, bucket.String())
		}
		return nil
	}
	defer func() {
		_ = s.cache.UnlockBucket(ctx, bucket)
	}()

	rebuildCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	accounts, err := s.loadAccountsForRebuild(rebuildCtx, bucket, queries)
	if err != nil {
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] rebuild failed: bucket=%s reason=%s err=%v", bucket.String(), reason, err)
		return err
	}
	if err := s.setRebuildSnapshot(rebuildCtx, task, accounts, queries); err != nil {
		if errors.Is(err, ErrSchedulerBucketRetired) || errors.Is(err, ErrSchedulerBucketWriteFenced) {
			slog.Debug("[Scheduler] rebuild fenced", "bucket", bucket.String(), "reason", reason)
			if strict {
				return err
			}
			return nil
		}
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] rebuild cache failed: bucket=%s reason=%s err=%v", bucket.String(), reason, err)
		return err
	}
	slog.Debug("[Scheduler] rebuild ok", "bucket", bucket.String(), "reason", reason, "size", len(accounts))
	return nil
}

func (s *SchedulerSnapshotService) setRebuildSnapshot(
	ctx context.Context,
	task schedulerBucketWriteTask,
	accounts []Account,
	queries *schedulerAccountQueryCache,
) error {
	writer, ok := s.cache.(schedulerSnapshotAccountIDWriter)
	key, reusable := schedulerAccountQueryKeyForBucket(task.bucket)
	if !ok || queries == nil || !reusable {
		return s.cache.SetSnapshot(ctx, task.bucket, task.token, accounts)
	}

	if accountIDs, exists := queries.snapshotAccountIDs[key]; exists {
		return writer.SetSnapshotByAccountIDs(ctx, task.bucket, task.token, accountIDs)
	}
	if queries.remaining[key] <= 1 {
		return s.cache.SetSnapshot(ctx, task.bucket, task.token, accounts)
	}

	accountIDs, err := writer.SetSnapshotAndReturnAccountIDs(ctx, task.bucket, task.token, accounts)
	if err != nil {
		return err
	}
	if queries.remaining[key] > 1 {
		// 必须保存实际成功编码并写入的有序 ID，不能从原账号切片重新推导；
		// 否则不可编码账号会只出现在后续桶中，破坏两个快照的成员一致性。
		// 返回切片由当前批次独占，直接接管可避免 10k 账号场景再次复制。
		queries.snapshotAccountIDs[key] = accountIDs
	}
	return nil
}

func (s *SchedulerSnapshotService) triggerFullRebuild(reason string) error {
	if s.cache == nil {
		return ErrSchedulerCacheNotReady
	}
	return s.coalesceFullRebuild(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return s.rebuildFullSnapshot(ctx, reason)
	})
}

func (s *SchedulerSnapshotService) rebuildFullSnapshot(ctx context.Context, reason string) error {
	if s.cache == nil {
		return ErrSchedulerCacheNotReady
	}

	// 当前模式所需的全局读取必须先成功：桶注册表始终必需，standard 还需活跃分组 ID；
	// 失败时不执行 Capture/Retire/Reopen 或 DB 查询。
	// simple 模式不获取分组生命周期权威；standard 的 stale candidate 仍须在租约内 fresh 确认后才能退休。
	registered, err := s.cache.ListBuckets(ctx)
	if err != nil {
		return err
	}
	registered = dedupeBuckets(registered)

	if s.isRunModeSimple() {
		canonical := schedulerCanonicalBuckets(0)
		captured, err := s.captureFullRebuildCanonicalTasks(ctx, canonical)
		if err != nil {
			return err
		}
		ordinary := appendBucketsExcept(nil, registered, canonical)
		return s.prepareAndRebuildFullSnapshot(ctx, captured, nil, ordinary, reason)
	}

	activeGroupIDs, err := s.listActiveSchedulerGroupIDs(ctx)
	if err != nil {
		return err
	}
	activeGroups := make(map[int64]struct{}, len(activeGroupIDs))
	for _, groupID := range activeGroupIDs {
		activeGroups[groupID] = struct{}{}
	}

	registeredByGroup := make(map[int64][]SchedulerBucket)
	for _, bucket := range registered {
		registeredByGroup[bucket.GroupID] = append(registeredByGroup[bucket.GroupID], bucket)
	}

	groupZeroCanonical := schedulerCanonicalBuckets(0)
	capturedTasks, err := s.captureFullRebuildCanonicalTasks(ctx, groupZeroCanonical)
	if err != nil {
		return err
	}
	ordinaryBuckets := appendBucketsExcept(nil, registeredByGroup[0], groupZeroCanonical)
	for groupID, buckets := range registeredByGroup {
		if groupID < 0 {
			ordinaryBuckets = append(ordinaryBuckets, buckets...)
		}
	}

	reopenedTasks := make([]schedulerBucketWriteTask, 0)
	for _, groupID := range activeGroupIDs {
		canonical := schedulerBucketsForGroup(groupID)
		canonicalTasks, captureErr := s.captureFullRebuildCanonicalTasks(ctx, canonical)
		if captureErr == nil {
			capturedTasks = append(capturedTasks, canonicalTasks...)
			ordinaryBuckets = appendBucketsExcept(ordinaryBuckets, registeredByGroup[groupID], canonical)
			continue
		}
		if !errors.Is(captureErr, ErrSchedulerBucketRetired) && !errors.Is(captureErr, ErrSchedulerBucketWriteFenced) {
			return captureErr
		}

		// A prior full_rebuild event can observe the active state committed for a
		// later group_changed event. Recover here under fresh authority so the
		// earlier event cannot block the outbox watermark before that event runs.
		knownHistorical := registeredByGroup[groupID]
		if knownHistorical == nil {
			knownHistorical = []SchedulerBucket{}
		}
		plan, err := s.prepareGroupLifecycle(ctx, groupID, knownHistorical)
		if err != nil {
			return err
		}
		if plan.active {
			reopenedTasks = append(reopenedTasks, plan.tasks...)
			ordinaryBuckets = appendBucketsExcept(ordinaryBuckets, registeredByGroup[groupID], canonical)
		}
	}

	staleGroupIDs := make([]int64, 0)
	for groupID := range registeredByGroup {
		if groupID <= 0 {
			continue
		}
		if _, active := activeGroups[groupID]; !active {
			staleGroupIDs = append(staleGroupIDs, groupID)
		}
	}
	sort.Slice(staleGroupIDs, func(i, j int) bool { return staleGroupIDs[i] < staleGroupIDs[j] })

	for _, groupID := range staleGroupIDs {
		plan, err := s.prepareGroupLifecycle(ctx, groupID, registeredByGroup[groupID])
		if err != nil {
			return err
		}
		if plan.active {
			reopenedTasks = append(reopenedTasks, plan.tasks...)
			ordinaryBuckets = appendBucketsExcept(ordinaryBuckets, registeredByGroup[groupID], schedulerBucketsForGroup(groupID))
		}
	}

	return s.prepareAndRebuildFullSnapshot(ctx, capturedTasks, reopenedTasks, ordinaryBuckets, reason)
}

func (s *SchedulerSnapshotService) listActiveSchedulerGroupIDs(ctx context.Context) ([]int64, error) {
	if s.groupRepo == nil {
		return nil, ErrSchedulerCacheNotReady
	}

	// 轻量接口一旦实现，其错误直接失败；只有仓储不支持该接口时才回退完整 ListActive。
	var groupIDs []int64
	if lister, ok := s.groupRepo.(schedulerActiveGroupIDLister); ok {
		ids, err := lister.ListActiveIDs(ctx)
		if err != nil {
			return nil, err
		}
		groupIDs = ids
	} else {
		groups, err := s.groupRepo.ListActive(ctx)
		if err != nil {
			return nil, err
		}
		groupIDs = make([]int64, 0, len(groups))
		for _, group := range groups {
			groupIDs = append(groupIDs, group.ID)
		}
	}

	seen := make(map[int64]struct{}, len(groupIDs))
	normalized := make([]int64, 0, len(groupIDs))
	for _, groupID := range groupIDs {
		if groupID <= 0 {
			continue
		}
		if _, ok := seen[groupID]; ok {
			continue
		}
		seen[groupID] = struct{}{}
		normalized = append(normalized, groupID)
	}
	sort.Slice(normalized, func(i, j int) bool { return normalized[i] < normalized[j] })
	return normalized, nil
}

func (s *SchedulerSnapshotService) prepareAndRebuildFullSnapshot(
	ctx context.Context,
	captured []schedulerBucketWriteTask,
	reopened []schedulerBucketWriteTask,
	ordinaryBuckets []SchedulerBucket,
	reason string,
) error {
	// 首个 DB 查询前必须完成全部普通 bucket 的 token 预备；任何预备错误都不会留下部分发布。
	// fresh Reopen task 保持严格锁与 fencing 语义，普通 captured task 继续沿用 lock busy/fence 跳过语义。
	preparedBuckets := make(map[SchedulerBucket]struct{}, len(captured)+len(reopened))
	for _, task := range captured {
		preparedBuckets[task.bucket] = struct{}{}
	}
	for _, task := range reopened {
		preparedBuckets[task.bucket] = struct{}{}
	}

	ordinaryBuckets = dedupeBuckets(ordinaryBuckets)
	toCapture := make([]SchedulerBucket, 0, len(ordinaryBuckets))
	for _, bucket := range ordinaryBuckets {
		if _, ok := preparedBuckets[bucket]; !ok {
			toCapture = append(toCapture, bucket)
		}
	}
	ordinary, firstErr := s.prepareBucketWriteTasks(ctx, toCapture)
	if firstErr != nil {
		return firstErr
	}
	captured = append(captured, ordinary...)
	queries := newSchedulerAccountQueryCache(reopened, captured)
	if err := s.rebuildPreparedBucketTasks(ctx, reopened, reason, true, queries); err != nil {
		firstErr = err
	}
	if err := s.rebuildPreparedBucketTasks(ctx, captured, reason, false, queries); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (s *SchedulerSnapshotService) captureFullRebuildCanonicalTasks(ctx context.Context, buckets []SchedulerBucket) ([]schedulerBucketWriteTask, error) {
	if s.cache == nil {
		return nil, ErrSchedulerCacheNotReady
	}
	tasks := make([]schedulerBucketWriteTask, 0, len(buckets))
	for _, bucket := range buckets {
		token, err := s.cache.CaptureBucketWriteToken(ctx, bucket)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, schedulerBucketWriteTask{bucket: bucket, token: token})
	}
	return tasks, nil
}

func appendBucketsExcept(dst, buckets, excluded []SchedulerBucket) []SchedulerBucket {
	excludedKeys := make(map[SchedulerBucket]struct{}, len(excluded))
	for _, bucket := range excluded {
		excludedKeys[bucket] = struct{}{}
	}
	for _, bucket := range buckets {
		if _, ok := excludedKeys[bucket]; !ok {
			dst = append(dst, bucket)
		}
	}
	return dst
}

func (s *SchedulerSnapshotService) coalesceFullRebuild(run func() error) error {
	s.fullRebuildStateMu.Lock()
	s.fullRebuildRequested++
	requestID := s.fullRebuildRequested
	s.fullRebuildStateMu.Unlock()

	s.fullRebuildRunMu.Lock()
	defer s.fullRebuildRunMu.Unlock()

	s.fullRebuildStateMu.Lock()
	if s.fullRebuildCompleted >= requestID {
		err := s.fullRebuildLastErr
		s.fullRebuildStateMu.Unlock()
		return err
	}
	// 当前轮重建可能早于新 outbox 事件对应事务的提交，不能让后到请求直接复用当前轮。
	// 每轮开始前记录可覆盖的请求代次，执行期间登记的请求统一合并到下一轮。
	coveredThrough := s.fullRebuildRequested
	s.fullRebuildStateMu.Unlock()

	err := run()

	s.fullRebuildStateMu.Lock()
	s.fullRebuildCompleted = coveredThrough
	s.fullRebuildLastErr = err
	s.fullRebuildStateMu.Unlock()
	return err
}

func (s *SchedulerSnapshotService) checkOutboxLag(ctx context.Context, watermark int64) {
	if s.cfg == nil || s.outboxRepo == nil {
		return
	}
	now := time.Now()
	oldestCreatedAt, ok, err := s.outboxRepo.FirstPendingCreatedAt(ctx)
	if err != nil {
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox pending event read failed: %v", err)
		return
	}
	var lag time.Duration
	if ok && !oldestCreatedAt.IsZero() {
		lag = now.Sub(oldestCreatedAt)
	}
	lagSeconds := int(lag.Seconds())
	lagWarning := ok && !oldestCreatedAt.IsZero() &&
		s.cfg.Gateway.Scheduling.OutboxLagWarnSeconds > 0 &&
		lagSeconds >= s.cfg.Gateway.Scheduling.OutboxLagWarnSeconds

	lagDegraded := ok && !oldestCreatedAt.IsZero() &&
		s.cfg.Gateway.Scheduling.OutboxLagRebuildSeconds > 0 &&
		lagSeconds >= s.cfg.Gateway.Scheduling.OutboxLagRebuildSeconds

	backlogThreshold := s.cfg.Gateway.Scheduling.OutboxBacklogRebuildRows
	backlogKnown := true
	var backlog int64
	if backlogThreshold > 0 {
		maxID, maxErr := s.outboxRepo.MaxID(ctx)
		if maxErr != nil {
			backlogKnown = false
			if s.shouldLogOutboxMaxIDError(now) {
				logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox max id read failed: %v", maxErr)
			}
		} else {
			backlog = maxID - watermark
		}
	}
	backlogDegraded := backlogKnown && backlogThreshold > 0 && backlog >= int64(backlogThreshold)

	// A successful rebuild latches the degraded episode until recovery. A failed
	// rebuild remains retryable, but only after an exponentially backed-off
	// cooldown so a one-second poll cannot create a rebuild storm.
	logLagWarning := s.shouldLogOutboxLagWarning(lagWarning)
	s.lagMu.Lock()
	fullyRecovered := !lagDegraded && backlogKnown && !backlogDegraded
	if fullyRecovered {
		s.lagFailures = 0
		s.outboxRebuildLatched = false
		s.outboxRebuildFailures = 0
		s.outboxRebuildRetryAt = time.Time{}
		s.outboxRebuildRetryReason = ""
	}

	if s.outboxRebuildRetryReason != "" {
		retryReasonActive := (s.outboxRebuildRetryReason == "outbox_lag" && lagDegraded) ||
			(s.outboxRebuildRetryReason == "outbox_backlog" && (!backlogKnown || backlogDegraded))
		if !retryReasonActive {
			s.outboxRebuildFailures = 0
			s.outboxRebuildRetryAt = time.Time{}
			s.outboxRebuildRetryReason = ""
		}
	}

	lagRetryPending := s.outboxRebuildRetryReason == "outbox_lag" && !s.outboxRebuildRetryAt.IsZero()
	if lagDegraded {
		if !s.outboxRebuildLatched && !s.outboxRebuildRunning && !lagRetryPending {
			s.lagFailures++
		}
	} else {
		s.lagFailures = 0
	}
	failures := s.lagFailures
	lagReady := lagDegraded && failures >= s.cfg.Gateway.Scheduling.OutboxLagRebuildFailures
	retryDue := s.outboxRebuildRetryReason != "" &&
		!s.outboxRebuildRetryAt.IsZero() && !now.Before(s.outboxRebuildRetryAt)

	reason := ""
	lagCanPreemptRetry := lagReady && s.outboxRebuildRetryReason != "outbox_lag"
	if !s.outboxRebuildLatched && !s.outboxRebuildRunning &&
		(s.outboxRebuildRetryAt.IsZero() || retryDue || lagCanPreemptRetry) {
		switch {
		case lagReady || (retryDue && s.outboxRebuildRetryReason == "outbox_lag" && lagDegraded):
			if s.outboxRebuildRetryReason != "" && s.outboxRebuildRetryReason != "outbox_lag" {
				s.outboxRebuildFailures = 0
				s.outboxRebuildRetryAt = time.Time{}
				s.outboxRebuildRetryReason = ""
			}
			reason = "outbox_lag"
			s.lagFailures = 0
		case backlogDegraded && (s.outboxRebuildRetryReason == "" ||
			(retryDue && s.outboxRebuildRetryReason == "outbox_backlog")):
			reason = "outbox_backlog"
		}
		if reason != "" {
			s.outboxRebuildRunning = true
		}
	}
	s.lagMu.Unlock()

	if logLagWarning {
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox lag warning: %ds", lagSeconds)
	}

	if reason == "" {
		return
	}

	var rebuildErr error
	switch reason {
	case "outbox_lag":
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox lag rebuild triggered: lag=%s failures=%d", lag, failures)
		rebuildErr = s.triggerFullRebuild(reason)
	case "outbox_backlog":
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] outbox backlog rebuild triggered: backlog=%d", backlog)
		rebuildErr = s.triggerFullRebuild(reason)
	}

	s.lagMu.Lock()
	s.outboxRebuildRunning = false
	if rebuildErr == nil {
		s.outboxRebuildLatched = true
		s.outboxRebuildFailures = 0
		s.outboxRebuildRetryAt = time.Time{}
		s.outboxRebuildRetryReason = ""
	} else {
		s.outboxRebuildLatched = false
		s.outboxRebuildFailures++
		s.outboxRebuildRetryAt = time.Now().Add(outboxRebuildRetryDelay(s.outboxRebuildFailures))
		s.outboxRebuildRetryReason = reason
	}
	s.lagMu.Unlock()

	if rebuildErr != nil {
		logger.LegacyPrintf("service.scheduler_snapshot", "[Scheduler] %s rebuild failed: %v", reason, rebuildErr)
	}
}

func outboxRebuildRetryDelay(failures int) time.Duration {
	delay := outboxRebuildRetryBaseDelay
	for i := 1; i < failures && delay < outboxRebuildRetryMaxDelay; i++ {
		delay *= 2
		if delay >= outboxRebuildRetryMaxDelay {
			return outboxRebuildRetryMaxDelay
		}
	}
	return delay
}

func (s *SchedulerSnapshotService) clearOutboxDegradedEpisode() {
	if s == nil {
		return
	}
	s.lagMu.Lock()
	if s.lagFailures != 0 || s.outboxRebuildLatched || s.outboxRebuildRunning ||
		s.outboxRebuildFailures != 0 || !s.outboxRebuildRetryAt.IsZero() ||
		s.outboxRebuildRetryReason != "" || s.outboxLagWarningActive {
		s.lagFailures = 0
		s.outboxRebuildLatched = false
		s.outboxRebuildFailures = 0
		s.outboxRebuildRetryAt = time.Time{}
		s.outboxRebuildRetryReason = ""
		s.outboxLagWarningActive = false
	}
	s.lagMu.Unlock()
}

func (s *SchedulerSnapshotService) shouldLogOutboxMaxIDError(now time.Time) bool {
	s.lagMu.Lock()
	defer s.lagMu.Unlock()
	if !s.outboxMaxIDErrorLastLoggedAt.IsZero() && now.Sub(s.outboxMaxIDErrorLastLoggedAt) < outboxMaxIDErrorLogSampleInterval {
		return false
	}
	s.outboxMaxIDErrorLastLoggedAt = now
	return true
}

func (s *SchedulerSnapshotService) shouldLogOutboxLagWarning(active bool) bool {
	s.lagMu.Lock()
	defer s.lagMu.Unlock()
	shouldLog := active && !s.outboxLagWarningActive
	s.outboxLagWarningActive = active
	return shouldLog
}

func (s *SchedulerSnapshotService) loadAccountsFromDB(ctx context.Context, bucket SchedulerBucket, useMixed bool) ([]Account, error) {
	if s.accountRepo == nil {
		return nil, ErrSchedulerCacheNotReady
	}
	var groupID *int64
	if !s.isRunModeSimple() && bucket.GroupID > 0 {
		groupID = &bucket.GroupID
	}
	platforms := []string{bucket.Platform}
	if useMixed {
		platforms = append(platforms, PlatformAntigravity)
	}
	// Cache the configured pool, as model availability does. Time-based blocks
	// must be checked on each read so expiry needs no write or outbox event.
	accounts, err := s.accountRepo.ListModelAvailabilityCandidates(ctx, groupID, platforms, s.isRunModeSimple())
	if err != nil || !useMixed {
		return accounts, err
	}
	filtered := make([]Account, 0, len(accounts))
	for _, acc := range accounts {
		if acc.Platform == PlatformAntigravity && !acc.IsMixedSchedulingEnabled() {
			continue
		}
		filtered = append(filtered, acc)
	}
	return filtered, nil
}

func (s *SchedulerSnapshotService) loadAccountsForRebuild(
	ctx context.Context,
	bucket SchedulerBucket,
	queries *schedulerAccountQueryCache,
) ([]Account, error) {
	key, cacheable := schedulerAccountQueryKeyForBucket(bucket)
	if queries == nil || !cacheable {
		return s.loadAccountsFromDB(ctx, bucket, bucket.Mode == SchedulerModeMixed)
	}

	if accounts, ok := queries.accounts[key]; ok {
		return accounts, nil
	}
	if queries.remaining[key] <= 1 {
		return s.loadAccountsFromDB(ctx, bucket, false)
	}
	accounts, err := s.loadAccountsFromDB(ctx, bucket, false)
	if err != nil {
		return nil, err
	}
	queries.accounts[key] = accounts
	return accounts, nil
}

func (s *SchedulerSnapshotService) bucketFor(groupID *int64, platform string, mode string) SchedulerBucket {
	return SchedulerBucket{
		GroupID:  s.normalizeGroupID(groupID),
		Platform: platform,
		Mode:     mode,
	}
}

func (s *SchedulerSnapshotService) normalizeGroupID(groupID *int64) int64 {
	if s.isRunModeSimple() {
		return 0
	}
	if groupID == nil || *groupID <= 0 {
		return 0
	}
	return *groupID
}

func (s *SchedulerSnapshotService) normalizeGroupIDs(groupIDs []int64) []int64 {
	if s.isRunModeSimple() {
		return []int64{0}
	}
	if len(groupIDs) == 0 {
		return []int64{0}
	}
	seen := make(map[int64]struct{}, len(groupIDs))
	out := make([]int64, 0, len(groupIDs))
	for _, id := range groupIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return []int64{0}
	}
	return out
}

func (s *SchedulerSnapshotService) resolveMode(platform string, hasForcePlatform bool) string {
	if hasForcePlatform {
		return SchedulerModeForced
	}
	if platform == PlatformAnthropic || platform == PlatformGemini {
		return SchedulerModeMixed
	}
	return SchedulerModeSingle
}

func (s *SchedulerSnapshotService) guardFallback(ctx context.Context) error {
	if s.cfg == nil || s.cfg.Gateway.Scheduling.DbFallbackEnabled {
		if s.fallbackLimit == nil || s.fallbackLimit.Allow() {
			return nil
		}
		return ErrSchedulerFallbackLimited
	}
	return ErrSchedulerCacheNotReady
}

func (s *SchedulerSnapshotService) withFallbackTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.cfg == nil || s.cfg.Gateway.Scheduling.DbFallbackTimeoutSeconds <= 0 {
		return context.WithCancel(ctx)
	}
	timeout := time.Duration(s.cfg.Gateway.Scheduling.DbFallbackTimeoutSeconds) * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return context.WithCancel(ctx)
		}
		if remaining < timeout {
			timeout = remaining
		}
	}
	return context.WithTimeout(ctx, timeout)
}

// withSharedFallbackTimeout 为合并回源设置时长上限：db_fallback_timeout_seconds 为正时取该值，否则取 schedulerSharedFallbackTimeout。
func (s *SchedulerSnapshotService) withSharedFallbackTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := schedulerSharedFallbackTimeout
	if s.cfg != nil && s.cfg.Gateway.Scheduling.DbFallbackTimeoutSeconds > 0 {
		timeout = time.Duration(s.cfg.Gateway.Scheduling.DbFallbackTimeoutSeconds) * time.Second
	}
	return context.WithTimeout(ctx, timeout)
}

func (s *SchedulerSnapshotService) isRunModeSimple() bool {
	return s.cfg != nil && s.cfg.RunMode == config.RunModeSimple
}

func (s *SchedulerSnapshotService) outboxPollInterval() time.Duration {
	if s.cfg == nil {
		return time.Second
	}
	sec := s.cfg.Gateway.Scheduling.OutboxPollIntervalSeconds
	if sec <= 0 {
		return time.Second
	}
	return time.Duration(sec) * time.Second
}

func (s *SchedulerSnapshotService) fullRebuildInterval() time.Duration {
	if s.cfg == nil {
		return 0
	}
	sec := s.cfg.Gateway.Scheduling.FullRebuildIntervalSeconds
	if sec <= 0 {
		return 0
	}
	return time.Duration(sec) * time.Second
}

func dedupeBuckets(in []SchedulerBucket) []SchedulerBucket {
	seen := make(map[string]struct{}, len(in))
	out := make([]SchedulerBucket, 0, len(in))
	for _, bucket := range in {
		key := bucket.String()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, bucket)
	}
	return out
}

// compactSchedulableAccounts 原地保留当前可调度的账号；accounts 必须由调用方独占。
func compactSchedulableAccounts(accounts []Account) []Account {
	out := accounts[:0]
	for i := range accounts {
		if accounts[i].IsSchedulable() {
			out = append(out, accounts[i])
		}
	}
	clear(accounts[len(out):])
	return out
}

func derefSchedulableAccounts(accounts []*Account) []Account {
	if len(accounts) == 0 {
		return []Account{}
	}
	out := make([]Account, 0, len(accounts))
	for _, account := range accounts {
		if account == nil || !account.IsSchedulable() {
			continue
		}
		out = append(out, *account)
	}
	return out
}

func parseInt64Slice(value any) []int64 {
	raw, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]int64, 0, len(raw))
	for _, item := range raw {
		if v, ok := toInt64(item); ok && v > 0 {
			out = append(out, v)
		}
	}
	return out
}

func (s *SchedulerSnapshotService) GetAccounts(ctx context.Context, ids []int64) (map[int64]*Account, error) {
	result := make(map[int64]*Account, len(ids))
	unique := make([]int64, 0, len(ids))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if len(unique) == 0 {
		return result, nil
	}
	if cache, ok := s.cache.(SchedulerAccountBatchReader); ok {
		cached, _ := cache.GetAccounts(ctx, unique)
		for _, id := range unique {
			if cached[id] != nil {
				result[id] = cached[id]
			}
		}
	}
	missing := make([]int64, 0, len(unique))
	for _, id := range unique {
		if result[id] == nil {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	// Parent credential checks already fall back to the repository independently
	// of the pool snapshot fallback switch; batching preserves that behavior.
	if s.accountRepo == nil {
		return result, ErrSchedulerCacheNotReady
	}
	fallbackCtx, cancel := s.withFallbackTimeout(ctx)
	defer cancel()
	accounts, err := s.accountRepo.GetByIDs(fallbackCtx, missing)
	for _, account := range accounts {
		if account != nil {
			result[account.ID] = account
		}
	}
	return result, err
}

func (s *SchedulerSnapshotService) prepareMembershipEvents(ctx context.Context, events []SchedulerOutboxEvent) ([]SchedulerBucket, error) {
	// Resolve legacy account metadata in one query before invalidating any bucket.
	// Serial GetByID calls can exhaust the poll deadline before the first Ack.
	ids := make([]int64, 0, len(events))
	seenIDs := make(map[int64]bool)
	for _, event := range events {
		if event.EventType != SchedulerOutboxEventAccountChanged && event.EventType != SchedulerOutboxEventAccountGroupsChanged {
			continue
		}
		_, present, err := schedulerBucketsFromPayload(event.Payload)
		if err != nil {
			return nil, fmt.Errorf("event %d: %w", event.ID, err)
		}
		if !present && event.AccountID != nil && *event.AccountID > 0 && !seenIDs[*event.AccountID] {
			seenIDs[*event.AccountID] = true
			ids = append(ids, *event.AccountID)
		}
	}
	accounts := make(map[int64]*Account, len(ids))
	if len(ids) > 0 && s.accountRepo != nil {
		loaded, err := s.accountRepo.GetByIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, account := range loaded {
			if account != nil {
				accounts[account.ID] = account
			}
		}
	}
	var buckets []SchedulerBucket
	for i, event := range events {
		if event.EventType != SchedulerOutboxEventAccountChanged && event.EventType != SchedulerOutboxEventAccountGroupsChanged {
			continue
		}
		parsed, present, _ := schedulerBucketsFromPayload(event.Payload)
		if present {
			buckets = append(buckets, parsed...)
			continue
		}
		groupIDs := parseGroupIDSlice(event.Payload["group_ids"])
		var account *Account
		if event.AccountID != nil {
			account = accounts[*event.AccountID]
		}
		if account != nil {
			groupIDs = append(groupIDs, account.GroupIDs...)
		}
		groupIDs = uniqueNonNegativeGroupIDs(append(groupIDs, 0))
		var legacyBuckets []SchedulerBucket
		if event.EventType == SchedulerOutboxEventAccountChanged && account != nil {
			legacyBuckets = schedulerAccountChangeBuckets(account, groupIDs)
		} else {
			// Old membership events and deleted accounts lack their former platform.
			// Only this compatibility path needs every platform in the affected groups.
			for _, groupID := range groupIDs {
				legacyBuckets = append(legacyBuckets, schedulerCanonicalBuckets(groupID)...)
			}
		}
		payload := make(map[string]any, len(event.Payload)+1)
		maps.Copy(payload, event.Payload)
		keys := make([]string, 0, len(legacyBuckets))
		for _, bucket := range legacyBuckets {
			keys = append(keys, bucket.String())
		}
		payload["scheduler_buckets"] = keys
		events[i].Payload = payload
		buckets = append(buckets, legacyBuckets...)
	}
	return dedupeBuckets(buckets), nil
}

func schedulerAccountChangeBuckets(account *Account, groupIDs []int64) []SchedulerBucket {
	var buckets []SchedulerBucket
	for _, groupID := range groupIDs {
		buckets = append(buckets,
			SchedulerBucket{GroupID: groupID, Platform: account.Platform, Mode: SchedulerModeSingle},
			SchedulerBucket{GroupID: groupID, Platform: account.Platform, Mode: SchedulerModeForced})
		if account.Platform == PlatformAnthropic || account.Platform == PlatformGemini {
			buckets = append(buckets, SchedulerBucket{GroupID: groupID, Platform: account.Platform, Mode: SchedulerModeMixed})
		}
		if account.IsMixedSchedulingEnabled() {
			buckets = append(buckets,
				SchedulerBucket{GroupID: groupID, Platform: PlatformAnthropic, Mode: SchedulerModeMixed},
				SchedulerBucket{GroupID: groupID, Platform: PlatformGemini, Mode: SchedulerModeMixed})
		}
	}
	return dedupeBuckets(buckets)
}

func schedulerBucketsFromPayload(payload map[string]any) ([]SchedulerBucket, bool, error) {
	if payload == nil {
		return nil, false, nil
	}
	raw, present := payload["scheduler_buckets"]
	if !present {
		return nil, false, nil
	}
	var values []string
	switch items := raw.(type) {
	case []string:
		values = items
	case []any:
		values = make([]string, 0, len(items))
		for _, item := range items {
			value, ok := item.(string)
			if !ok {
				return nil, true, fmt.Errorf("scheduler_buckets contains %T", item)
			}
			values = append(values, value)
		}
	default:
		return nil, true, fmt.Errorf("scheduler_buckets has type %T", raw)
	}
	buckets := make([]SchedulerBucket, 0, len(values))
	for _, value := range values {
		bucket, ok := ParseSchedulerBucket(value)
		if !ok || bucket.GroupID < 0 || !validSchedulerMembershipBucket(bucket) {
			return nil, true, fmt.Errorf("invalid scheduler bucket %q", value)
		}
		buckets = append(buckets, bucket)
	}
	return dedupeBuckets(buckets), true, nil
}

func validSchedulerMembershipBucket(bucket SchedulerBucket) bool {
	platformOK := false
	for _, platform := range schedulerSnapshotPlatforms() {
		if platform == bucket.Platform {
			platformOK = true
			break
		}
	}
	if !platformOK {
		return false
	}
	if bucket.Mode == SchedulerModeSingle || bucket.Mode == SchedulerModeForced {
		return true
	}
	return bucket.Mode == SchedulerModeMixed && (bucket.Platform == PlatformAnthropic || bucket.Platform == PlatformGemini)
}

func (s *SchedulerSnapshotService) handleSchedulerMembershipEvent(ctx context.Context, event SchedulerOutboxEvent, seen map[batchSeenKey]struct{}) error {
	buckets, present, err := schedulerBucketsFromPayload(event.Payload)
	if err != nil {
		return err
	}
	if !present {
		return s.handleAccountEvent(ctx, event.AccountID, event.Payload, seen)
	}
	if event.AccountID != nil && *event.AccountID > 0 && s.accountRepo != nil {
		account, getErr := s.accountRepo.GetByID(ctx, *event.AccountID)
		if errors.Is(getErr, ErrAccountNotFound) {
			if s.cache != nil {
				if err := s.cache.DeleteAccount(ctx, *event.AccountID); err != nil {
					return err
				}
			}
		} else if getErr != nil {
			return getErr
		} else if s.cache != nil {
			if err := s.cache.SetAccount(ctx, account); err != nil {
				return err
			}
		}
	}
	pending := make([]SchedulerBucket, 0, len(buckets))
	for _, bucket := range buckets {
		key := batchSeenKey{groupID: bucket.GroupID, platform: bucket.Platform, mode: bucket.Mode}
		if _, alreadyRebuilt := seen[key]; alreadyRebuilt {
			continue
		}
		pending = append(pending, bucket)
	}
	if err := s.rebuildBucketsStrict(ctx, pending, "account_membership_change"); err != nil {
		return err
	}
	for _, bucket := range pending {
		seen[batchSeenKey{groupID: bucket.GroupID, platform: bucket.Platform, mode: bucket.Mode}] = struct{}{}
	}
	return nil
}

func (s *SchedulerSnapshotService) rebuildByAccountStrict(ctx context.Context, account *Account, groupIDs []int64, reason string, seen map[batchSeenKey]struct{}) error {
	return s.rebuildByAccountWithPolicy(ctx, account, groupIDs, reason, seen, true)
}

func (s *SchedulerSnapshotService) rebuildByAccountWithPolicy(ctx context.Context, account *Account, groupIDs []int64, reason string, seen map[batchSeenKey]struct{}, strict bool) error {
	if account == nil {
		return nil
	}
	groupIDs = s.normalizeGroupIDs(groupIDs)
	if len(groupIDs) == 0 {
		return nil
	}
	buckets := s.bucketsForPlatform(account.Platform, groupIDs, seen)
	if account.Platform == PlatformAntigravity && account.IsMixedSchedulingEnabled() {
		buckets = append(buckets, s.bucketsForPlatform(PlatformAnthropic, groupIDs, seen)...)
		buckets = append(buckets, s.bucketsForPlatform(PlatformGemini, groupIDs, seen)...)
	}
	if strict {
		return s.rebuildBucketsStrict(ctx, buckets, reason)
	}
	return s.rebuildBuckets(ctx, buckets, reason)
}

func (s *SchedulerSnapshotService) rebuildByGroupIDsStrict(ctx context.Context, groupIDs []int64, reason string, seen map[batchSeenKey]struct{}) error {
	return s.rebuildByGroupIDsWithPolicy(ctx, groupIDs, reason, seen, true)
}

func (s *SchedulerSnapshotService) rebuildByGroupIDsWithPolicy(ctx context.Context, groupIDs []int64, reason string, seen map[batchSeenKey]struct{}, strict bool) error {
	groupIDs = s.normalizeGroupIDs(groupIDs)
	if len(groupIDs) == 0 {
		return nil
	}
	buckets := make([]SchedulerBucket, 0, len(groupIDs)*schedulerCanonicalBucketCount())
	for _, platform := range schedulerSnapshotPlatforms() {
		buckets = append(buckets, s.bucketsForPlatform(platform, groupIDs, seen)...)
	}
	if strict {
		return s.rebuildBucketsStrict(ctx, buckets, reason)
	}
	return s.rebuildBuckets(ctx, buckets, reason)
}

func (s *SchedulerSnapshotService) rebuildBucketsStrict(ctx context.Context, buckets []SchedulerBucket, reason string) error {
	tasks, err := s.prepareStrictBucketWriteTasks(ctx, buckets)
	if err != nil {
		return err
	}
	queries := newSchedulerAccountQueryCache(tasks)
	return s.rebuildPreparedBucketTasks(ctx, tasks, reason, true, queries)
}

func (s *SchedulerSnapshotService) prepareStrictBucketWriteTasks(ctx context.Context, buckets []SchedulerBucket) ([]schedulerBucketWriteTask, error) {
	if s.cache == nil {
		return nil, ErrSchedulerCacheNotReady
	}
	tasks := make([]schedulerBucketWriteTask, 0, len(buckets))
	for _, bucket := range dedupeBuckets(buckets) {
		token, err := s.cache.CaptureBucketWriteToken(ctx, bucket)
		if errors.Is(err, ErrSchedulerBucketRetired) {
			// Capture confirmed this exact bucket is retired; replay must not reopen it.
			continue
		}
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, schedulerBucketWriteTask{bucket: bucket, token: token})
	}
	return tasks, nil
}

func parseGroupIDSlice(value any) []int64 {
	var items []any
	switch raw := value.(type) {
	case []any:
		items = raw
	case []int64:
		items = make([]any, len(raw))
		for i := range raw {
			items[i] = raw[i]
		}
	default:
		return nil
	}
	groupIDs := make([]int64, 0, len(items))
	for _, item := range items {
		if groupID, ok := toInt64(item); ok && groupID >= 0 {
			groupIDs = append(groupIDs, groupID)
		}
	}
	return uniqueNonNegativeGroupIDs(groupIDs)
}

func uniqueNonNegativeGroupIDs(groupIDs []int64) []int64 {
	seen := make(map[int64]struct{}, len(groupIDs))
	out := make([]int64, 0, len(groupIDs))
	for _, groupID := range groupIDs {
		if groupID < 0 {
			continue
		}
		if _, exists := seen[groupID]; exists {
			continue
		}
		seen[groupID] = struct{}{}
		out = append(out, groupID)
	}
	return out
}

func toInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	case json.Number:
		parsed, err := strconv.ParseInt(v.String(), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

type fallbackLimiter struct {
	maxQPS int
	mu     sync.Mutex
	window time.Time
	count  int
}

func newFallbackLimiter(maxQPS int) *fallbackLimiter {
	if maxQPS <= 0 {
		return nil
	}
	return &fallbackLimiter{
		maxQPS: maxQPS,
		window: time.Now(),
	}
}

func (l *fallbackLimiter) Allow() bool {
	if l == nil || l.maxQPS <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	if now.Sub(l.window) >= time.Second {
		l.window = now
		l.count = 0
	}
	if l.count >= l.maxQPS {
		return false
	}
	l.count++
	return true
}
