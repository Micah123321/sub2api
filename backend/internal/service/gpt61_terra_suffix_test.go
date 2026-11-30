//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGPT61TerraUnknownSuffixPreservesIdentity(t *testing.T) {
	for _, model := range []string{
		"gpt-6.1-terra-pro", "gpt-6.1-terra-ultra", "gpt-6.1-terra-preview",
		"gpt-6.1-terra-codex", "gpt-6.1-terra-codex-spark", "gpt-6.1-terra-gpt-5.5",
		"openai/GPT_6.1_TERRA-codex",
	} {
		t.Run(model, func(t *testing.T) {
			require.False(t, openai.IsGPT61TerraModelSpelling(model))
			require.Empty(t, normalizeKnownOpenAICodexModel(model))
			require.Equal(t, model, normalizeCodexModel(model))
			require.Equal(t, model, NormalizeOpenAICompatRequestedModel(model))
			require.Nil(t, newTestBillingService().getFallbackPricing(model))
		})
	}
}

func TestGPT61TerraMappedSamplingAndTools(t *testing.T) {
	for _, messages := range []bool{false, true} {
		t.Run(map[bool]string{false: "chat", true: "messages"}[messages], func(t *testing.T) {
			body := []byte(`{"model":"public","reasoning_effort":"none","temperature":0.7,"top_p":0.9,"messages":[{"role":"user","content":"hello"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`)
			if messages {
				body = []byte(`{"model":"public","max_tokens":1000,"thinking":{"type":"disabled"},"temperature":0.7,"top_p":0.9,"messages":[{"role":"user","content":"hello"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`)
			}
			response := `data: {"type":"response.completed","response":{"id":"resp_terra","model":"gpt-6.1-terra","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n"
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response))}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://models.example", "model_mapping": map[string]any{"public": "gpt-6.1-terra"}}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
			var result *OpenAIForwardResult
			var err error
			if messages {
				result, err = svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
			} else {
				result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, "/v1/responses", upstream.lastReq.URL.Path)
			require.Equal(t, "gpt-6.1-terra", gjson.GetBytes(upstream.lastBody, "model").String())
			require.Equal(t, "none", gjson.GetBytes(upstream.lastBody, "reasoning.effort").String())
			require.Equal(t, 0.7, gjson.GetBytes(upstream.lastBody, "temperature").Float())
			require.Equal(t, 0.9, gjson.GetBytes(upstream.lastBody, "top_p").Float())
			require.Len(t, gjson.GetBytes(upstream.lastBody, "tools").Array(), 1)
		})
	}
}

func TestGPT61TerraResponsesSamplingAndCodexUltra(t *testing.T) {
	for _, effort := range []string{"none", "low", "medium", "high", "xhigh", "max"} {
		body := []byte(`{"model":"public","reasoning":{"mode":"pro","effort":"` + effort + `"},"temperature":0.7,"top_p":0.9}`)
		out, changed, err := normalizeOpenAIResponsesReasoningMode(body, "gpt-6.1-terra")
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, body, out)
	}
	body := map[string]any{"model": "gpt-6.1-terra", "input": "hello", "reasoning": map[string]any{"effort": "ultra"}}
	applyCodexOAuthTransform(body, true, false)
	require.Equal(t, "gpt-6.1-terra", body["model"])
	require.Equal(t, "ultra", body["reasoning"].(map[string]any)["effort"])
}
