package service

import (
	"context"
	"encoding/json"
	"github.com/stretchr/testify/require"
	"net/http"
	"testing"
	"time"
)

func TestOpenAIDotIgnoresCodexQuotaSnapshots(t *testing.T) {
	a := dotFixtureAccount()
	a.Credentials["plan_type"] = "plus"
	plusUsageTestSettings(t, true)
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
	require.False(t, (&OpenAIGatewayService{}).isOpenAIPlusUsageBlocked(context.Background(), a))
	require.Equal(t, openAIQuotaHeadroomNeutralFactor, openAIQuotaHeadroomFactor(a, now))
	a.Extra["openai_dot_enabled"] = false
	require.True(t, openAIPlusUsageExhausted(a, now))
	require.NotEmpty(t, openAIThresholdCandidates(a, now))
}

func TestOpenAIDotOwnQuotaAndTransientCooldown(t *testing.T) {
	a := dotFixtureAccount()
	svc := &OpenAIGatewayService{}
	model := "gpt-6-astra"
	for _, status := range []int{400, 404, 409} {
		require.False(t, svc.handleOpenAIDotSchedulingError(a, status, nil, nil, model))
	}
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(a))
	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(a, model))
	for i := 0; i < 2; i++ {
		svc.handleOpenAIAccountUpstreamError(context.Background(), a, 503, nil, nil, model)
		require.Equal(t, i == 1, svc.isOpenAIAccountModelRuntimeBlocked(a, model))
	}
	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(a, "gpt-6.2-astra"))
	svc.clearOpenAIAccountModelTransientState(a.ID, model)
	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(a, model))
	headers := http.Header{"Retry-After": []string{"120"}}
	before := time.Now()
	svc.handleOpenAIAccountUpstreamError(context.Background(), a, 429, headers, nil, model)
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(a))
	until, ok := svc.openaiDotQuotaBlockUntil.Load(a.ID)
	require.True(t, ok)
	require.WithinDuration(t, before.Add(120*time.Second), until.(time.Time), time.Second)
	require.Empty(t, a.Extra["codex_usage_updated_at"])
}

func TestOpenAIDotStreamErrorRetainsSchedulingStatus(t *testing.T) {
	a := dotFixtureAccount()
	svc := &OpenAIGatewayService{}
	model := "gpt-6-astra"
	for i := 0; i < 2; i++ {
		payload, _ := json.Marshal(map[string]any{"response": map[string]any{"error": map[string]any{"code": "dot_upstream_error", "status_code": 503, "message": "Dot stream ended"}}})
		status, _ := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, a, payload, "Dot stream ended", nil, model)
		require.Equal(t, 503, status)
	}
	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(a, model))
	payload := []byte(`{"response":{"error":{"code":"dot_upstream_error","status_code":429,"message":"Dot RPC failed"}}}`)
	status, _ := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, a, payload, "Dot RPC failed", nil, model)
	require.Equal(t, 429, status)
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(a))
}
