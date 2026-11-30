package service

import (
	"context"
	"encoding/json"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"strings"
	"testing"
)

func TestGeminiRequestSanitizerScope(t *testing.T) {
	sanitize := func(text string) string { return strings.ReplaceAll(text, "marker", "clean") }
	body := []byte(`{"systemInstruction":{"parts":[{"text":"marker"},{"inlineData":{"data":"marker"}}]},"contents":[{"role":"user","parts":[{"text":"marker"}]}],"tools":[{"functionDeclarations":[{"name":"marker"}]}]}`)
	unchanged, err := prepareAntigravityGeminiRequestWithSanitizer(body, "claude-sonnet-4-5", "", sanitize)
	require.NoError(t, err)
	require.Equal(t, body, unchanged)
	prepared, err := prepareAntigravityGeminiRequestWithSanitizer(body, "gemini-4-neon", "xhigh", sanitize)
	require.NoError(t, err)
	require.Equal(t, "clean", gjson.GetBytes(prepared, "systemInstruction.parts.0.text").String())
	require.Equal(t, "marker", gjson.GetBytes(prepared, "systemInstruction.parts.1.inlineData.data").String())
	require.Equal(t, "clean", gjson.GetBytes(prepared, "contents.0.parts.0.text").String())
	require.Equal(t, "marker", gjson.GetBytes(prepared, "tools.0.functionDeclarations.0.name").String())
	require.Equal(t, "xhigh", gjson.GetBytes(prepared, "generationConfig.thinkingConfig.thinkingLevel").String())
}

func TestGeminiRequestCompatEffortAndBudget(t *testing.T) {
	svc := &AntigravityGatewayService{}
	body := []byte(`{"model":"gemini-4-neon","max_tokens":7,"messages":[{"role":"user","content":"hello"}]}`)
	var req antigravity.ClaudeRequest
	require.NoError(t, json.Unmarshal(body, &req))
	req.OutputConfig = &antigravity.ClaudeOutputConfig{Effort: "xhigh"}
	result, err := svc.buildAntigravityCompatGeminiBody(context.Background(), body, &req, "fixture-project", "gemini-4-neon")
	require.NoError(t, err)
	require.Equal(t, "xhigh", gjson.GetBytes(result, "request.generationConfig.thinkingConfig.thinkingLevel").String())
	require.Equal(t, int64(7), gjson.GetBytes(result, "request.generationConfig.maxOutputTokens").Int())
}

func TestGeminiRequestUsesActualSearchFallbackModel(t *testing.T) {
	req := &antigravity.ClaudeRequest{Model: "claude-sonnet-4-5", MaxTokens: 16, Messages: []antigravity.ClaudeMessage{{Role: "user", Content: json.RawMessage(`"search"`)}}, Tools: []antigravity.ClaudeTool{{Type: "web_search_20250305", Name: "web_search"}}}
	body, err := transformGeminiScopedClaudeRequest(req, "fixture", "claude-sonnet-4-5", antigravity.DefaultTransformOptions())
	require.NoError(t, err)
	model := actualAntigravityModel(body, "")
	require.True(t, isAntigravityGeminiModel(model))
	ctx := withGeminiActualModel(context.Background(), body)
	require.Equal(t, model, geminiActualModel(ctx))
	account := &Account{ID: 8, Platform: PlatformAntigravity, Credentials: map[string]any{"plan_type": "Pro"}}
	t.Setenv(antigravityForwardBaseURLEnv, "")
	require.Equal(t, resolveAntigravityGeminiBaseURLs(account)[0], resolveAntigravityForwardBaseURLForModel(ctx, account, "claude-sonnet-4-5"))
	repo := &stubAntigravityAccountRepo{}
	svc := &AntigravityGatewayService{accountRepo: repo}
	svc.handleUpstreamError(ctx, "fixture", account, 429, nil, []byte(`{"error":{"code":429}}`), "claude-sonnet-4-5", 0, "", false)
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, model, repo.modelRateLimitCalls[0].modelKey)
}

func TestGeminiSingleAccountMarkerDoesNotEnableLegacyRetry(t *testing.T) {
	ctx := WithGeminiSingleAccountGroup(context.Background(), true)
	require.True(t, isGeminiSingleAccountGroup(ctx))
	require.False(t, isSingleAccountRetry(ctx))
	repo := &stubAntigravityAccountRepo{}
	svc := &AntigravityGatewayService{accountRepo: repo}
	account := &Account{ID: 1, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: map[string]any{}}
	svc.handleUpstreamError(ctx, "test", account, 429, nil, []byte(`{"error":{"code":429}}`), "gemini-2.5-pro", 0, "", false)
	require.Empty(t, repo.modelRateLimitCalls)
	require.Empty(t, repo.rateCalls)
}
