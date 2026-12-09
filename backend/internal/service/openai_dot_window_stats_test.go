package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
	"math"
	"testing"
	"time"
)

type dotWindowStatsRepo struct {
	UsageLogRepository
	starts []time.Time
	ids    []int64
	stats  *usagestats.AccountStats
	err    error
}

func (r *dotWindowStatsRepo) GetAccountWindowStats(_ context.Context, id int64, start time.Time) (*usagestats.AccountStats, error) {
	r.starts = append(r.starts, start)
	r.ids = append(r.ids, id)
	return r.stats, r.err
}
func TestOpenAIDotWindowStatsFollowActualWindows(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(time.Hour)
	repo := &dotWindowStatsRepo{stats: &usagestats.AccountStats{Requests: 12, Tokens: 34000, Cost: 1.25, StandardCost: 2.5, UserCost: 3.75}}
	svc := &AccountUsageService{usageLogRepo: repo}
	source := &OpenAIDotUsageInfo{Source: "dot", QuotaScope: "shared", Limits: []OpenAIDotLimit{{ID: "codex", PrimaryWindowMinutes: 300, SecondaryWindowMinutes: 10080, Primary: &UsageProgress{Utilization: 0, ResetsAt: &reset}, Secondary: &UsageProgress{Utilization: 100, ResetsAt: &reset}}}}
	source.Limits = append(source.Limits, source.Limits[0])
	got := svc.dotUsageWithWindowStats(context.Background(), 5329, source, now)
	require.Equal(t, []time.Time{reset.Add(-5 * time.Hour), reset.Add(-7 * 24 * time.Hour)}, repo.starts)
	require.Equal(t, []int64{5329, 5329}, repo.ids)
	for _, limit := range got.Limits {
		require.Equal(t, &WindowStats{Requests: 12, Tokens: 34000, Cost: 1.25, StandardCost: 2.5, UserCost: 3.75}, limit.Primary.WindowStats)
		require.Equal(t, limit.Primary.WindowStats, limit.Secondary.WindowStats)
	}
	require.Nil(t, source.Limits[0].Primary.WindowStats)
	require.Nil(t, source.Limits[0].Secondary.WindowStats)
	require.Equal(t, 100.0, got.Limits[0].Secondary.Utilization)
	require.Equal(t, "shared", got.QuotaScope)
}
func TestOpenAIDotWindowStatsFreshWithCachedQuota(t *testing.T) {
	account := dotFixtureAccount()
	now := time.Now()
	info := &OpenAIDotUsageInfo{Source: "dot", Limits: []OpenAIDotLimit{{ID: "codex", PrimaryWindowMinutes: 300, Primary: &UsageProgress{Utilization: 20}}}}
	repo := &dotWindowStatsRepo{stats: &usagestats.AccountStats{Requests: 1}}
	svc := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
	svc.cache.dotCache.Store(fmt.Sprintf("%d:%s", account.ID, account.GetChatGPTAccountID()), dotUsageCacheEntry{Info: info, At: now})
	first := svc.getOpenAIDotUsage(context.Background(), account, false)
	repo.stats = &usagestats.AccountStats{Requests: 2}
	second := svc.getOpenAIDotUsage(context.Background(), account, false)
	require.Equal(t, int64(1), first.Dot.Limits[0].Primary.WindowStats.Requests)
	require.Equal(t, int64(2), second.Dot.Limits[0].Primary.WindowStats.Requests)
	require.Nil(t, info.Limits[0].Primary.WindowStats)
	require.WithinDuration(t, now.Add(-5*time.Hour), repo.starts[0], time.Second)
}
func TestOpenAIDotWindowStatsUnknownAndFailedReads(t *testing.T) {
	now := time.Now()
	expired := now.Add(-time.Hour)
	repo := &dotWindowStatsRepo{err: errors.New("fixture stats unavailable")}
	svc := &AccountUsageService{usageLogRepo: repo}
	info := &OpenAIDotUsageInfo{Source: "dot", Limits: []OpenAIDotLimit{{PrimaryWindowMinutes: 300, Primary: &UsageProgress{Utilization: 75, ResetsAt: &expired}}, {PrimaryWindowMinutes: math.MaxInt64, Primary: &UsageProgress{Utilization: 50}}, {PrimaryWindowMinutes: 0, Primary: &UsageProgress{Utilization: 25}}}}
	got := svc.dotUsageWithWindowStats(context.Background(), 1, info, now)
	require.Equal(t, []time.Time{now.Add(-5 * time.Hour)}, repo.starts)
	for _, limit := range got.Limits {
		require.Nil(t, limit.Primary.WindowStats)
	}
	require.Equal(t, 75.0, got.Limits[0].Primary.Utilization)
	require.Empty(t, got.Error)
}
