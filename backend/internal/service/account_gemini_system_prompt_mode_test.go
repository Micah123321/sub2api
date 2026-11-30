package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResolveAccountGeminiSystemPromptMode(t *testing.T) {
	for _, env := range []string{"", "invalid", "legacy", "native_prefix", "native_history"} {
		t.Run("env="+env, func(t *testing.T) {
			t.Setenv(antigravity.GeminiSystemPromptModeEnv, env)
			inherited := antigravity.NormalizeGeminiSystemPromptMode(env)
			for _, tc := range []struct {
				name  string
				value any
				want  string
			}{
				{"missing", nil, inherited}, {"empty", "", inherited},
				{"inherit", "inherit", inherited}, {"invalid", "typo", inherited},
				{"number", 1, inherited}, {"boolean", true, inherited},
				{"legacy", "legacy", "legacy"}, {"prefix", "native_prefix", "native_prefix"},
				{"history", "native_history", "native_history"}, {"normalized", " NATIVE_PREFIX ", "native_prefix"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					account := &Account{Platform: PlatformAntigravity, Extra: map[string]any{accountGeminiSystemPromptModeKey: tc.value}}
					require.Equal(t, tc.want, resolveAccountGeminiSystemPromptMode(account))
					account.Platform = PlatformOpenAI
					require.Equal(t, inherited, resolveAccountGeminiSystemPromptMode(account))
				})
			}
			require.Equal(t, inherited, resolveAccountGeminiSystemPromptMode(nil))
			require.Equal(t, inherited, resolveAccountGeminiSystemPromptMode(&Account{Platform: PlatformAntigravity}))
		})
	}
}

const accountGeminiSystemFixture = "x-anthropic-billing-header: cc_version=fixture;\nYou are Claude Code, Anthropic's official CLI for Claude.\nKeep system constraints."
const accountGeminiDeveloperFixture = "You are Codex, an agent based on GPT-6.\nKeep developer constraints."
const accountGeminiTopFixture = " \nYou are GPT-6 running in the Codex CLI.\nKeep top-level constraints. \n"

type accountGeminiForwardFixture struct {
	protocol    string
	mode        string
	clientModel string
	mappedModel string
	stream      bool
	search      bool
	mixed       bool
}

// Every dependency is an in-memory stub; no server, database or real token is used.
func forwardAccountGeminiFixture(t *testing.T, fixture accountGeminiForwardFixture) []byte {
	t.Helper()
	request := map[string]any{"model": fixture.clientModel, "stream": fixture.stream, "max_tokens": 128}
	systemBlocks := []map[string]any{{"type": "text", "text": accountGeminiSystemFixture}, {"type": "text", "text": accountGeminiDeveloperFixture}}
	switch fixture.protocol {
	case "gemini":
		request["systemInstruction"] = map[string]any{"parts": []map[string]any{{"text": accountGeminiSystemFixture}, {"text": accountGeminiDeveloperFixture}}}
		request["contents"] = []map[string]any{{"role": "user", "parts": []map[string]any{{"text": accountGeminiDeveloperFixture}}}}
	case "messages":
		request["system"] = systemBlocks
		request["messages"] = []map[string]any{{"role": "user", "content": accountGeminiDeveloperFixture}}
		if fixture.search {
			tools := []map[string]any{{"type": "web_search_20250305", "name": "web_search"}}
			if fixture.mixed {
				tools = append(tools, map[string]any{"name": "lookup", "input_schema": map[string]any{"type": "object"}})
			}
			request["tools"] = tools
		}
	case "responses":
		request["instructions"] = accountGeminiTopFixture
		request["input"] = []map[string]any{
			{"role": "system", "content": accountGeminiSystemFixture},
			{"role": "developer", "content": []map[string]any{{"type": "input_text", "text": accountGeminiDeveloperFixture}}},
			{"role": "user", "content": accountGeminiDeveloperFixture},
		}
		if fixture.search {
			tools := []map[string]any{{"type": "web_search"}}
			if fixture.mixed {
				tools = append(tools, map[string]any{"type": "function", "name": "lookup", "parameters": map[string]any{"type": "object"}})
			}
			request["tools"] = tools
		}
	case "chat":
		request["messages"] = []map[string]any{
			{"role": "system", "content": systemBlocks[:1]},
			{"role": "developer", "content": accountGeminiDeveloperFixture},
			{"role": "user", "content": accountGeminiDeveloperFixture},
		}
		if fixture.search {
			tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "web_search", "parameters": map[string]any{"type": "object"}}}}
			if fixture.mixed {
				tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}}})
			}
			request["tools"] = tools
		}
	default:
		t.Fatalf("unknown protocol %s", fixture.protocol)
	}
	body, err := json.Marshal(request)
	require.NoError(t, err)
	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
	account := newAntigravityCompatAccount(AccountTypeOAuth)
	account.Extra = map[string]any{accountGeminiSystemPromptModeKey: fixture.mode}
	account.Credentials["model_mapping"] = map[string]any{fixture.clientModel: fixture.mappedModel}
	c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/"+fixture.protocol, body)
	switch fixture.protocol {
	case "gemini":
		_, err = svc.ForwardGemini(context.Background(), c, account, fixture.clientModel, "generateContent", fixture.stream, body, false)
	case "messages":
		_, err = svc.Forward(context.Background(), c, account, body, false)
	case "responses":
		_, err = svc.ForwardAsResponses(context.Background(), c, account, body, nil)
	case "chat":
		_, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
	}
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Len(t, upstream.requestBodies, 1)
	return upstream.requestBodies[0]
}

func accountGeminiText(parts gjson.Result) string {
	var texts []string
	for _, part := range parts.Array() {
		texts = append(texts, part.Get("text").String())
	}
	return strings.Join(texts, "\n\n")
}

func assertAccountGeminiInstructions(t *testing.T, body []byte, mode string, native bool, topLevel bool) {
	t.Helper()
	system := accountGeminiText(gjson.GetBytes(body, "request.systemInstruction.parts"))
	if !native {
		require.False(t, strings.HasPrefix(system, antigravity.GeminiNativeSystemPrefix))
		require.NotContains(t, system, accountGeminiSystemFixture)
		require.NotContains(t, system, accountGeminiDeveloperFixture)
		require.Contains(t, system, "Keep system constraints.")
		require.Contains(t, system, "Keep developer constraints.")
		return
	}
	require.True(t, strings.HasPrefix(system, antigravity.GeminiNativeSystemPrefix))
	text := system
	if mode == "native_history" {
		text = accountGeminiText(gjson.GetBytes(body, "request.contents.0.parts"))
		require.Equal(t, "user", gjson.GetBytes(body, "request.contents.0.role").String())
		require.Equal(t, "model", gjson.GetBytes(body, "request.contents.1.role").String())
		require.NotContains(t, system, accountGeminiSystemFixture)
	}
	require.Contains(t, text, accountGeminiSystemFixture)
	require.Contains(t, text, accountGeminiDeveloperFixture)
	require.Less(t, strings.Index(text, accountGeminiSystemFixture), strings.Index(text, accountGeminiDeveloperFixture))
	if topLevel {
		require.Contains(t, text, accountGeminiTopFixture)
		require.Less(t, strings.Index(text, accountGeminiTopFixture), strings.Index(text, accountGeminiSystemFixture))
	}
	require.NotContains(t, text, "SYSTEM_PROMPT_END")
	contents := gjson.GetBytes(body, "request.contents").Array()
	require.Equal(t, accountGeminiDeveloperFixture, contents[len(contents)-1].Get("parts.0.text").String())
}

func TestAccountGeminiSystemPromptModesAcrossEntrypoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(antigravity.GeminiSystemPromptModeEnv, "native_history")
	t.Setenv(antigravity.GeminiSanitizeRulesFileEnv, "")
	for _, protocol := range []string{"gemini", "messages", "responses", "chat"} {
		for _, mode := range []string{"legacy", "native_prefix", "native_history", "inherit", ""} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", protocol, mode, stream), func(t *testing.T) {
					body := forwardAccountGeminiFixture(t, accountGeminiForwardFixture{protocol: protocol, mode: mode, clientModel: "client-alias", mappedModel: "gemini-4-hydrogen", stream: stream})
					effective := mode
					if effective == "inherit" || effective == "" {
						effective = "native_history"
					}
					require.Equal(t, "gemini-4-hydrogen", gjson.GetBytes(body, "model").String())
					assertAccountGeminiInstructions(t, body, effective, effective != "legacy", protocol == "responses")
				})
			}
		}
	}
}

func TestAccountGeminiModeUsesMappedAndSearchFallbackModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(antigravity.GeminiSystemPromptModeEnv, "legacy")
	t.Setenv(antigravity.GeminiSanitizeRulesFileEnv, "")
	for _, protocol := range []string{"gemini", "messages", "responses", "chat"} {
		for _, mode := range []string{"legacy", "native_prefix", "native_history"} {
			for _, tc := range []struct {
				name   string
				client string
				mapped string
				search bool
				mixed  bool
				want   string
			}{
				{"alias-to-gemini", "claude-client", "gemini-4-hydrogen", false, false, "gemini-4-hydrogen"},
				{"gemini-to-claude", "gemini-client", "claude-sonnet-4-6", false, false, "claude-sonnet-4-6"},
				{"search-fallback", "client-alias", "claude-sonnet-4-6", true, false, "gemini-2.5-flash"},
				{"mixed-tools-stay-claude", "client-alias", "claude-sonnet-4-6", true, true, "claude-sonnet-4-6"},
			} {
				if protocol == "gemini" && tc.search {
					continue
				}
				t.Run(protocol+"/"+mode+"/"+tc.name, func(t *testing.T) {
					body := forwardAccountGeminiFixture(t, accountGeminiForwardFixture{protocol: protocol, mode: mode, clientModel: tc.client, mappedModel: tc.mapped, search: tc.search, mixed: tc.mixed})
					require.Equal(t, tc.want, gjson.GetBytes(body, "model").String())
					assertAccountGeminiInstructions(t, body, mode, isAntigravityGeminiModel(tc.want) && mode != "legacy", protocol == "responses")
					if mode != "legacy" && !isAntigravityGeminiModel(tc.want) {
						baseline := forwardAccountGeminiFixture(t, accountGeminiForwardFixture{protocol: protocol, mode: "legacy", clientModel: tc.client, mappedModel: tc.mapped, search: tc.search, mixed: tc.mixed})
						require.JSONEq(t, gjson.GetBytes(baseline, "request").Raw, gjson.GetBytes(body, "request").Raw)
					}
				})
			}
		}
	}
}

func TestAccountGeminiModeConcurrentIsolation(t *testing.T) {
	t.Setenv(antigravity.GeminiSystemPromptModeEnv, "native_history")
	t.Setenv(antigravity.GeminiSanitizeRulesFileEnv, "")
	type result struct {
		mode string
		body []byte
		err  error
	}
	results := make(chan result, 48)
	var workers sync.WaitGroup
	for i := 0; i < 48; i++ {
		mode := []string{"legacy", "native_prefix", "native_history"}[i%3]
		workers.Add(1)
		go func(mode string) {
			defer workers.Done()
			account := &Account{Platform: PlatformAntigravity, Extra: map[string]any{accountGeminiSystemPromptModeKey: mode}}
			system, _ := json.Marshal(accountGeminiSystemFixture)
			user, _ := json.Marshal("hello")
			req := &antigravity.ClaudeRequest{Model: "client-alias", MaxTokens: 128, System: system, Messages: []antigravity.ClaudeMessage{{Role: "user", Content: user}}}
			body, err := transformGeminiScopedClaudeRequest(req, "fixture-project", "gemini-4-hydrogen", antigravity.DefaultTransformOptions(), accountGeminiRequestOptions(account))
			results <- result{mode, body, err}
		}(mode)
	}
	workers.Wait()
	close(results)
	require.Equal(t, "native_history", resolveAccountGeminiSystemPromptMode(nil))
	for got := range results {
		require.NoError(t, got.err)
		system := accountGeminiText(gjson.GetBytes(got.body, "request.systemInstruction.parts"))
		switch got.mode {
		case "legacy":
			require.False(t, strings.HasPrefix(system, antigravity.GeminiNativeSystemPrefix))
			require.NotContains(t, system, accountGeminiSystemFixture)
		case "native_prefix":
			require.True(t, strings.HasPrefix(system, antigravity.GeminiNativeSystemPrefix))
			require.Equal(t, accountGeminiSystemFixture, gjson.GetBytes(got.body, "request.systemInstruction.parts.1.text").String())
			require.Equal(t, "hello", gjson.GetBytes(got.body, "request.contents.0.parts.0.text").String())
		case "native_history":
			require.Equal(t, accountGeminiSystemFixture, gjson.GetBytes(got.body, "request.contents.0.parts.0.text").String())
			require.Equal(t, "hello", gjson.GetBytes(got.body, "request.contents.2.parts.0.text").String())
		}
	}
}

func TestAccountGeminiCompatSystemConversionDoesNotMutateInput(t *testing.T) {
	request := &apicompat.ResponsesRequest{Model: "client-alias", Instructions: accountGeminiTopFixture, Input: mustFixtureJSON(t, []map[string]any{{"role": "developer", "content": accountGeminiDeveloperFixture}, {"role": "user", "content": "hello"}})}
	original := append([]byte(nil), request.Input...)
	preserved, err := convertAntigravityCompatResponsesToAnthropic(request, true)
	require.NoError(t, err)
	var system string
	require.NoError(t, json.Unmarshal(preserved.System, &system))
	require.Contains(t, system, accountGeminiTopFixture)
	legacy, err := convertAntigravityCompatResponsesToAnthropic(request)
	require.NoError(t, err)
	require.NotEqual(t, string(legacy.System), string(preserved.System))
	require.Equal(t, accountGeminiTopFixture, request.Instructions)
	require.Equal(t, original, []byte(request.Input))
}
