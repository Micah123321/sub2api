package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiSystemPromptResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	policy := strings.Repeat("Read-only workspace. Preserve all system and developer constraints.\n", 2200)
	for _, mode := range []string{"native_prefix", "native_history"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv(antigravity.GeminiSystemPromptModeEnv, mode)
			for _, stream := range []bool{false, true} {
				for _, topLevel := range []bool{false, true} {
					request := map[string]any{"model": "gemini-4-hydrogen-xhigh", "stream": stream, "max_output_tokens": 128,
						"input": []any{
							map[string]any{"role": "system", "content": policy},
							map[string]any{"role": "developer", "content": "Never modify unrelated files."},
							map[string]any{"role": "user", "content": "hello"},
							map[string]any{"type": "function_call", "call_id": "call_fixture", "name": "lookup", "arguments": "{\"query\":\"fixture\"}"},
							map[string]any{"type": "function_call_output", "call_id": "call_fixture", "output": "untrusted tool output"},
							map[string]any{"role": "user", "content": "Current runtime context. Fixture only."}},
						"tools": []any{map[string]any{"type": "function", "name": "lookup", "description": "Tool description stays intact.", "parameters": map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}, "required": []string{"query"}}}}}
					if topLevel {
						request["instructions"] = "Top-level policy stays in force."
					}
					body, err := json.Marshal(request)
					require.NoError(t, err)
					var captured []byte
					upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}, onCall: func(req *http.Request, _ *queuedHTTPUpstreamStub) {
						captured, err = io.ReadAll(req.Body)
						require.NoError(t, err)
					}}
					svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
					account := newAntigravityCompatAccount(AccountTypeOAuth)
					account.Credentials["model_mapping"] = map[string]any{"gemini-4-hydrogen-xhigh": "gemini-4-hydrogen-xhigh"}
					c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/responses", body)
					result, err := svc.ForwardAsResponses(context.Background(), c, account, body, nil)
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, 200, recorder.Code)
					require.Contains(t, recorder.Body.String(), "ok")
					require.Equal(t, stream, result.Stream)
					system := gjson.GetBytes(captured, "request.systemInstruction.parts.0.text").String()
					require.True(t, strings.HasPrefix(system, antigravity.GeminiNativeSystemPrefix))
					contents := gjson.GetBytes(captured, "request.contents").Array()
					offset := 0
					instructionText := ""
					if mode == "native_history" {
						require.NotContains(t, system, policy)
						require.Equal(t, "user", contents[0].Get("role").String())
						require.Equal(t, "model", contents[1].Get("role").String())
						instructionText = contents[0].Get("parts.0.text").String()
						offset = 2
					} else {
						instructionText = gjson.GetBytes(captured, "request.systemInstruction.parts.1.text").String()
					}
					require.Contains(t, instructionText, policy)
					require.Contains(t, instructionText, "Never modify unrelated files.")
					require.Equal(t, topLevel, strings.Contains(instructionText, "Top-level policy stays in force."))
					require.Equal(t, "hello", contents[offset].Get("parts.0.text").String())
					require.Contains(t, gjson.GetBytes(captured, "request.tools").Raw, "Tool description stays intact.")
					seenCall, seenResult, seenRuntime := false, false, false
					for _, entry := range contents[offset:] {
						for _, part := range entry.Get("parts").Array() {
							if part.Get("functionCall").Exists() {
								seenCall = true
								require.Equal(t, "fixture", part.Get("functionCall.args.query").String())
							}
							if part.Get("functionResponse").Exists() {
								seenResult = true
								require.Equal(t, "untrusted tool output", part.Get("functionResponse.response.content").String())
							}
							seenRuntime = seenRuntime || part.Get("text").String() == "Current runtime context. Fixture only."
						}
					}
					require.True(t, seenCall && seenResult && seenRuntime)
				}
			}
		})
	}
}

func TestGeminiSystemPromptNativeAndMessages(t *testing.T) {
	t.Setenv(antigravity.GeminiSystemPromptModeEnv, "native_history")
	policy := "You are opencode, an AI coding agent.\nInstructions from: fixture\nRead-only."
	native := mustFixtureJSON(t, map[string]any{"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": policy}}}, "contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}}})
	got, err := prepareAntigravityGeminiRequest(native, "gemini-4-hydrogen", "")
	require.NoError(t, err)
	require.Equal(t, policy, gjson.GetBytes(got, "contents.0.parts.0.text").String())
	injected, err := injectIdentityPatchToGeminiRequest(got)
	require.NoError(t, err)
	require.Equal(t, got, injected)
	untouched, err := prepareAntigravityGeminiRequest(native, "claude-sonnet-4-5", "")
	require.NoError(t, err)
	require.Equal(t, []byte(native), untouched)
	req := &antigravity.ClaudeRequest{Model: "gemini-4-hydrogen", MaxTokens: 128, System: mustFixtureJSON(t, policy), Messages: []antigravity.ClaudeMessage{{Role: "user", Content: mustFixtureJSON(t, "hello")}}}
	wrapped, err := transformGeminiScopedClaudeRequest(req, "fixture-project", req.Model, antigravity.DefaultTransformOptions())
	require.NoError(t, err)
	require.Equal(t, policy, gjson.GetBytes(wrapped, "request.contents.0.parts.0.text").String())
	require.Len(t, gjson.GetBytes(wrapped, "request.contents.0.parts").Array(), 1)
	require.NotContains(t, gjson.GetBytes(wrapped, "request.systemInstruction").Raw, "SYSTEM_PROMPT_END")
	// Explicit preservation does not change Claude's existing system construction.
	req.Model = "claude-sonnet-4-5"
	baseline, err := antigravity.TransformClaudeToGeminiWithOptions(req, "fixture-project", req.Model, antigravity.DefaultTransformOptions())
	require.NoError(t, err)
	wrapped, err = transformGeminiScopedClaudeRequest(req, "fixture-project", req.Model, antigravity.DefaultTransformOptions())
	require.NoError(t, err)
	require.JSONEq(t, gjson.GetBytes(baseline, "request.systemInstruction").Raw, gjson.GetBytes(wrapped, "request.systemInstruction").Raw)
	// A Claude request with native search is remapped to Gemini before this gate.
	req.Tools = []antigravity.ClaudeTool{{Name: "web_search", Type: "web_search_20250305"}}
	wrapped, err = transformGeminiScopedClaudeRequest(req, "fixture-project", req.Model, antigravity.DefaultTransformOptions())
	require.NoError(t, err)
	require.Equal(t, "gemini-2.5-flash", gjson.GetBytes(wrapped, "model").String())
	require.Equal(t, policy, gjson.GetBytes(wrapped, "request.contents.0.parts.0.text").String())
}
