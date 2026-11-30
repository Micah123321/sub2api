package service

import (
	"context"
	"encoding/json"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"testing"
)

func TestGeminiIntegrationModelsAndBudget(t *testing.T) {
	for _, model := range []string{"gemini-4-neon", "gemini-4-hydrogen", "gemini-4-carbon", "gemini-4-argon"} {
		t.Run(model, func(t *testing.T) {
			req := &antigravity.ClaudeRequest{Model: model, MaxTokens: 7, OutputConfig: &antigravity.ClaudeOutputConfig{Effort: "low"}, Messages: []antigravity.ClaudeMessage{{Role: "user", Content: json.RawMessage(`"one"`)}, {Role: "user", Content: json.RawMessage(`"two"`)}}, Tools: []antigravity.ClaudeTool{{Name: "web_search", InputSchema: map[string]any{"type": "object"}}}}
			body, err := transformGeminiScopedClaudeRequest(req, "fixture", model, antigravity.DefaultTransformOptions())
			require.NoError(t, err)
			require.Equal(t, model, actualAntigravityModel(body, ""))
			require.Equal(t, "low", gjson.GetBytes(body, "request.generationConfig.thinkingConfig.thinkingLevel").String())
			require.False(t, gjson.GetBytes(body, "request.generationConfig.thinkingConfig.thinkingBudget").Exists())
			require.Equal(t, int64(7), gjson.GetBytes(body, "request.generationConfig.maxOutputTokens").Int())
			require.Len(t, gjson.GetBytes(body, "request.contents").Array(), 1)
			require.Equal(t, "web_search", gjson.GetBytes(body, "request.tools.0.functionDeclarations.0.name").String())
		})
	}
}

func TestGeminiIntegrationClaudeByteParity(t *testing.T) {
	req := &antigravity.ClaudeRequest{Model: "claude-sonnet-4-5", MaxTokens: 2048, Messages: []antigravity.ClaudeMessage{{Role: "user", Content: json.RawMessage(`"hello"`)}}}
	opts := antigravity.DefaultTransformOptions()
	want, err := antigravity.TransformClaudeToGeminiWithOptions(req, "fixture", req.Model, opts)
	require.NoError(t, err)
	got, err := transformGeminiScopedClaudeRequest(req, "fixture", req.Model, opts)
	require.NoError(t, err)
	// Request IDs are generated per call; compare the actual request object.
	require.JSONEq(t, gjson.GetBytes(want, "request").Raw, gjson.GetBytes(got, "request").Raw)
	svc := &AntigravityGatewayService{}
	require.NotEmpty(t, svc.getMappedModel(&Account{Platform: PlatformAntigravity, Credentials: map[string]any{}}, "gemini-4-neon"))
	require.False(t, isGeminiSingleAccountGroup(context.Background()))
}
func TestGeminiIntegrationNativeFields(t *testing.T) {
	body := []byte(`{"generationConfig":{"temperature":0,"topP":0.4,"maxOutputTokens":7,"thinkingConfig":{"includeThoughts":false,"thinkingLevel":"xhigh","thinkingBudget":1000,"future":true}},"contents":[{"role":"user","parts":[{"text":"a"}],"metadata":{"id":1}},{"role":"user","parts":[{"text":"b"}]}]}`)
	got, err := AdaptAntigravityGeminiRequest(body, "gemini-4-neon", "")
	require.NoError(t, err)
	require.Equal(t, "xhigh", gjson.GetBytes(got, "generationConfig.thinkingConfig.thinkingLevel").String())
	require.True(t, gjson.GetBytes(got, "generationConfig.thinkingConfig.future").Bool())
	require.False(t, gjson.GetBytes(got, "generationConfig.thinkingConfig.includeThoughts").Bool())
	require.False(t, gjson.GetBytes(got, "generationConfig.thinkingConfig.thinkingBudget").Exists())
	require.Equal(t, int64(7), gjson.GetBytes(got, "generationConfig.maxOutputTokens").Int())
	require.Len(t, gjson.GetBytes(got, "contents").Array(), 2)
	got, err = AdaptAntigravityGeminiRequest(body, "gemini-4-neon-high", "")
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(got, "generationConfig.thinkingConfig.thinkingLevel").Exists())
}
