package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Each mode starts with a fresh process-wide sanitizer, without sleeps or shared state.
func TestGeminiResponsesSanitizeEndToEnd(t *testing.T) {
	mode := os.Getenv("SUB2API_SANITIZER_TEST_CHILD")
	if mode == "" {
		executable, err := os.Executable()
		require.NoError(t, err)
		for _, mode := range []string{"off", "audit", "merge", "replace"} {
			t.Run(mode, func(t *testing.T) {
				root := t.TempDir()
				rules := filepath.Join(root, "rules.json")
				data, err := json.Marshal(map[string]any{"mode": mode, "presets": []string{"dsh-identity", "claude-code-identity", "codex-identity"}})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(rules, data, 0600))
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, executable, "-test.run=^TestGeminiResponsesSanitizeEndToEnd$", "-test.v")
				cmd.Dir = root
				for _, entry := range os.Environ() {
					key, _, _ := strings.Cut(entry, "=")
					switch strings.ToUpper(key) {
					case "PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP":
						cmd.Env = append(cmd.Env, entry)
					}
				}
				cmd.Env = append(cmd.Env, "SUB2API_SANITIZER_TEST_CHILD="+mode, antigravity.GeminiSanitizeRulesFileEnv+"="+rules, "GEMINI_SANITIZE_DIAGNOSTICS=1")
				output, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", output)
				require.Contains(t, string(output), "gemini_sanitize mode="+mode)
				require.Contains(t, string(output), "fields_checked=")
				if mode == "audit" {
					require.Contains(t, string(output), "would_change=true changed=false")
				}
				for _, private := range []string{"private-fixture-content", "Preserve developer constraint.", "Preserve system constraint.", "You are an AI agent powered by DeepSeek Harness.", "fresh-oauth-token", "stale-account-token"} {
					require.NotContains(t, string(output), private)
				}
			})
		}
		return
	}
	require.Contains(t, []string{"off", "audit", "merge", "replace"}, mode)
	gin.SetMode(gin.TestMode)
	dsh := "You are an AI agent powered by DeepSeek Harness."
	claude := "You are Claude Code, Anthropic's official CLI for Claude, running within the Claude Agent SDK."
	sdk := "You are a Claude agent, built on Anthropic's Claude Agent SDK."
	codex := "You are Codex, an agent based on GPT-6."
	userText := "private-fixture-content: " + dsh
	runtime := "Current runtime context. This snapshot supersedes earlier runtime-context snapshots.\n" + dsh
	enabled := mode == "merge" || mode == "replace"
	expectedDSH, expectedClaude, expectedSDK, expectedRuntime := dsh, claude, sdk, runtime
	if enabled {
		expectedDSH = "You are an AI coding assistant."
		expectedClaude, expectedSDK = "You are a coding assistant.", "You are a coding assistant."
		expectedRuntime = "Current runtime context. This snapshot supersedes earlier runtime-context snapshots.\n" + expectedDSH
	}
	for _, clientStream := range []bool{false, true} {
		body, err := json.Marshal(map[string]any{
			"model": "gemini-4-hydrogen", "instructions": sdk, "max_output_tokens": 128, "stream": clientStream,
			"input": []any{
				map[string]any{"role": "developer", "content": dsh + "\n" + codex + " Preserve developer constraint."},
				map[string]any{"role": "system", "content": []any{map[string]any{"type": "input_text", "text": claude}, map[string]any{"type": "input_text", "text": "Preserve system constraint."}}},
				map[string]any{"role": "user", "content": userText},
				map[string]any{"role": "assistant", "content": dsh},
				map[string]any{"type": "function_call", "call_id": "call_fixture", "name": "fixture_lookup", "arguments": string(mustFixtureJSON(t, map[string]string{"query": dsh}))},
				map[string]any{"type": "function_call_output", "call_id": "call_fixture", "output": sdk},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": runtime}}},
			},
			"tools": []any{map[string]any{"type": "function", "name": "fixture_lookup", "description": claude, "parameters": map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string", "description": dsh}}, "required": []string{"query"}}}},
		})
		require.NoError(t, err)
		var captured []byte
		upstream := &queuedHTTPUpstreamStub{
			responses: []*http.Response{antigravityCompatSuccessResponse()},
			onCall: func(req *http.Request, _ *queuedHTTPUpstreamStub) {
				captured, err = io.ReadAll(req.Body)
				require.NoError(t, err)
			},
		}
		svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.Credentials["model_mapping"] = map[string]any{"gemini-4-hydrogen": "gemini-4-hydrogen"}
		c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/responses", body)
		result, err := svc.ForwardAsResponses(context.Background(), c, account, body, nil)
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, http.StatusOK, recorder.Code)
		require.Contains(t, recorder.Body.String(), "ok")
		require.Equal(t, "gemini-4-hydrogen", gjson.GetBytes(captured, "model").String())
		system := gjson.GetBytes(captured, "request.systemInstruction.parts").Raw
		require.Contains(t, system, "You are Antigravity")
		require.Contains(t, system, "Preserve developer constraint.")
		require.Contains(t, system, "Preserve system constraint.")
		for _, original := range []string{dsh, claude, sdk, codex} {
			if enabled {
				require.NotContains(t, system, original)
			} else if original == dsh {
				// Production may already normalize Claude/Codex identities before this hook.
				require.Contains(t, system, original)
			}
		}
		if enabled {
			require.NotContains(t, system, "Claude Agent SDK")
		}
		require.Equal(t, expectedClaude, gjson.GetBytes(captured, "request.tools.0.functionDeclarations.0.description").String())
		require.Equal(t, expectedDSH, gjson.GetBytes(captured, "request.tools.0.functionDeclarations.0.parameters.properties.query.description").String())
		require.Equal(t, "query", gjson.GetBytes(captured, "request.tools.0.functionDeclarations.0.parameters.required.0").String())
		seenUser, seenRuntime, seenAssistant, seenCall, seenResult := false, false, false, false, false
		for _, content := range gjson.GetBytes(captured, "request.contents").Array() {
			for _, part := range content.Get("parts").Array() {
				seenUser = seenUser || part.Get("text").String() == userText
				seenRuntime = seenRuntime || part.Get("text").String() == expectedRuntime
				seenAssistant = seenAssistant || (content.Get("role").String() == "model" && part.Get("text").String() == expectedDSH)
				if part.Get("functionCall").Exists() {
					seenCall = true
					require.Equal(t, "fixture_lookup", part.Get("functionCall.name").String())
					require.Equal(t, dsh, part.Get("functionCall.args.query").String())
				}
				if part.Get("functionResponse").Exists() {
					seenResult = true
					require.Equal(t, "fixture_lookup", part.Get("functionResponse.name").String())
					require.Equal(t, expectedSDK, part.Get("functionResponse.response.content").String())
				}
			}
		}
		require.True(t, seenUser && seenRuntime && seenAssistant && seenCall && seenResult, "lost conversation/tool data")
		require.Equal(t, int64(128), gjson.GetBytes(captured, "request.generationConfig.maxOutputTokens").Int())
		require.Equal(t, clientStream, result.Stream)
	}

	// The shared hook also covers native Gemini and Messages, and gates non-Gemini models.
	native := mustFixtureJSON(t, map[string]any{"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": dsh}}}, "contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": runtime}}}}})
	prepared, err := prepareAntigravityGeminiRequest(native, "gemini-4-hydrogen", "")
	require.NoError(t, err)
	if enabled {
		require.Equal(t, "You are an AI coding assistant.", gjson.GetBytes(prepared, "systemInstruction.parts.0.text").String())
	} else {
		require.Equal(t, dsh, gjson.GetBytes(prepared, "systemInstruction.parts.0.text").String())
	}
	require.Equal(t, expectedRuntime, gjson.GetBytes(prepared, "contents.0.parts.0.text").String())
	untouched, err := prepareAntigravityGeminiRequest(native, "claude-sonnet-4-5", "")
	require.NoError(t, err)
	require.Equal(t, []byte(native), untouched)
	request := &antigravity.ClaudeRequest{Model: "gemini-4-hydrogen", MaxTokens: 128, System: mustFixtureJSON(t, dsh), Messages: []antigravity.ClaudeMessage{{Role: "user", Content: mustFixtureJSON(t, userText)}}}
	wrapped, err := transformGeminiScopedClaudeRequest(request, "fixture-project", request.Model, antigravity.DefaultTransformOptions())
	require.NoError(t, err)
	if enabled {
		require.NotContains(t, gjson.GetBytes(wrapped, "request.systemInstruction").Raw, dsh)
	} else {
		require.Contains(t, gjson.GetBytes(wrapped, "request.systemInstruction").Raw, dsh)
	}
}

func mustFixtureJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}
