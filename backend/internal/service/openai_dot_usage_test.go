package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAIDotQuotaPreservesWindowsAndZero(t *testing.T) {
	now := time.Unix(1000, 0)
	info, err := parseDotUsage([]byte(`{"result":{"rateLimitsByLimitId":{"values":{"codex":{"limitName":"Codex","primary":{"usedPercent":"0","windowDurationMins":"300","resetsAt":"1100"},"secondary":{"usedPercent":"100","windowDurationMins":"10080","resetsAt":"1200"}}}}}}`), now)
	require.NoError(t, err)
	require.Equal(t, "shared", info.QuotaScope)
	require.Len(t, info.Limits, 1)
	require.NotNil(t, info.Limits[0].Primary)
	require.Zero(t, info.Limits[0].Primary.Utilization)
	require.Equal(t, 100, info.Limits[0].Primary.RemainingSeconds)
	require.Equal(t, float64(100), info.Limits[0].Secondary.Utilization)
	require.Equal(t, int64(300), info.Limits[0].PrimaryWindowMinutes)
}
func TestOpenAIDotQuotaUnknownDoesNotInventEmptyWindows(t *testing.T) {
	for _, raw := range []string{`{"result":{}}`, `{"result":{"rateLimits":{"primary":null,"secondary":null}}}`, `{"result":{"rateLimitsByLimitId":{"values":{"dot":{"primary":{"resetsAt":1100}}}}}}`} {
		info, err := parseDotUsage([]byte(raw), time.Now())
		require.NoError(t, err)
		require.Equal(t, "unknown", info.QuotaScope)
		for _, limit := range info.Limits {
			require.Nil(t, limit.Primary)
			require.Nil(t, limit.Secondary)
		}
	}
	_, err := parseDotUsage([]byte(`{"error":{"code":16}}`), time.Now())
	require.Error(t, err)
}
func TestOpenAIDotUsageDoesNotRunCodexProbe(t *testing.T) {
	s := &AccountUsageService{cache: NewUsageCache()}
	info, err := s.getOpenAIUsage(context.Background(), dotFixtureAccount(), true)
	require.NoError(t, err)
	require.NotNil(t, info.Dot)
	require.Contains(t, info.Dot.Error, "unavailable")
	require.Nil(t, info.FiveHour)
	require.Nil(t, info.SevenDay)
	again, err := s.getOpenAIUsage(context.Background(), dotFixtureAccount(), false)
	require.NoError(t, err)
	require.Same(t, info.Dot, again.Dot)
}
