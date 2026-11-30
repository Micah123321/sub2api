//go:build unit

package admin

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type listWindowCostReader struct {
	mu    sync.Mutex
	calls map[time.Time][]int64
	fail  time.Time
}

func (r *listWindowCostReader) GetAccountWindowStatsBatch(_ context.Context, ids []int64, start time.Time) (map[int64]*usagestats.AccountStats, error) {
	r.mu.Lock()
	r.calls[start] = append([]int64(nil), ids...)
	r.mu.Unlock()
	if start.Equal(r.fail) {
		return nil, errors.New("window failed")
	}
	return map[int64]*usagestats.AccountStats{1: {StandardCost: 8, Cost: 99}, 2: {}}, nil
}
func TestListAccountWindowCostsGroupsStartsAndKeepsPartialResults(t *testing.T) {
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	other := start.Add(-time.Hour)
	sameInstant := start.In(time.FixedZone("fixture", 8*60*60))
	end := time.Now().Add(time.Hour)
	accounts := []service.Account{
		{ID: 1, Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth, Extra: map[string]any{"window_cost_limit": 10}, SessionWindowStart: &start, SessionWindowEnd: &end},
		{ID: 2, Platform: service.PlatformAnthropic, Type: service.AccountTypeSetupToken, Extra: map[string]any{"window_cost_limit": 10}, SessionWindowStart: &sameInstant, SessionWindowEnd: &end},
		{ID: 3, Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth, Extra: map[string]any{"window_cost_limit": 10}, SessionWindowStart: &other, SessionWindowEnd: &end},
		{ID: 4, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Extra: map[string]any{"window_cost_limit": 10}},
		{ID: 5, Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth},
	}
	reader := &listWindowCostReader{calls: make(map[time.Time][]int64), fail: other}
	costs := listAccountWindowCosts(context.Background(), accounts, reader)
	require.Len(t, reader.calls, 2)
	require.Equal(t, []int64{1, 2}, reader.calls[start])
	require.Equal(t, []int64{3}, reader.calls[other])
	require.Equal(t, map[int64]float64{1: 8, 2: 0}, costs)
}
