package service

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestOpenAIDotMonitorQuota(t *testing.T) {
	info := &UsageInfo{Dot: &OpenAIDotUsageInfo{Source: "dot", Limits: []OpenAIDotLimit{{ID: "codex", Primary: &UsageProgress{Utilization: 0}, Secondary: &UsageProgress{Utilization: 100}}}}}
	tiers := usageQuotaTiers(info)
	require.Len(t, tiers, 2)
	require.Equal(t, "dot-primary", tiers[0].Window)
	require.Equal(t, float64(0), tiers[0].UsedPercent)
	failed, _, _ := usageFailureInfo(info)
	require.False(t, failed)
	info.Dot.Error = "Dot quota unavailable"
	failed, invalid, msg := usageFailureInfo(info)
	require.True(t, failed)
	require.False(t, invalid)
	require.Equal(t, info.Dot.Error, msg)
}
