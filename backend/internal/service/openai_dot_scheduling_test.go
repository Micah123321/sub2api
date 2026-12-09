package service

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestOpenAIDotIgnoresCodexQuotaSnapshots(t *testing.T) {
	a := dotFixtureAccount()
	a.Credentials["plan_type"] = "plus"
	now := time.Now()
	for _, window := range []string{"5h", "7d"} {
		a.Extra["codex_"+window+"_used_percent"] = 100.0
		a.Extra["codex_"+window+"_reset_at"] = now.Add(time.Hour).Format(time.RFC3339)
	}
	a.Extra["codex_usage_updated_at"] = now.Format(time.RFC3339)
	a.Extra["auto_pause_5h_threshold"] = 90
	require.Empty(t, openAIThresholdCandidates(a, now))
	paused, _ := shouldAutoPauseOpenAIAccountByQuota(context.Background(), a)
	require.False(t, paused)
	require.False(t, openAIPlusUsageExhausted(a, now))
	require.Equal(t, openAIQuotaHeadroomNeutralFactor, openAIQuotaHeadroomFactor(a, now))
	a.Extra["openai_dot_enabled"] = false
	require.True(t, openAIPlusUsageExhausted(a, now))
	require.NotEmpty(t, openAIThresholdCandidates(a, now))
}
