package service

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestAccountGeminiSystemPromptFallbackRebuildsOriginalRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(antigravity.GeminiSystemPromptModeEnv, "native_history")
	t.Setenv(antigravity.GeminiSanitizeRulesFileEnv, "")
	for _, mode := range []string{"legacy", "native_prefix", "native_history"} {
		for _, models := range []struct{ initial, fallback string }{
			{"gemini-4-hydrogen", "claude-sonnet-4-6"},
			{"claude-sonnet-4-6", "gemini-4-hydrogen"},
			{"gemini-4-hydrogen", "gemini-2.5-flash"},
		} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s-to-%s/stream=%t", mode, models.initial, models.fallback, stream), func(t *testing.T) {
					body, err := json.Marshal(map[string]any{
						"model": "client-alias", "stream": stream, "max_tokens": 128,
						"systemInstruction": map[string]any{"parts": []map[string]any{{"text": accountGeminiSystemFixture}, {"text": accountGeminiDeveloperFixture}}},
						"contents":          []map[string]any{{"role": "user", "parts": []map[string]any{{"text": accountGeminiDeveloperFixture}}}},
					})
					require.NoError(t, err)
					original := string(body)
					upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
						{StatusCode: http.StatusNotFound, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":404,"message":"model not found"}}`))},
						antigravityCompatSuccessResponse(),
					}}
					svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
					svc.settingService = NewSettingService(&antigravitySettingRepoStub{values: map[string]string{
						SettingKeyEnableModelFallback: "true", SettingKeyFallbackModelAntigravity: models.fallback,
					}}, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}})
					account := newAntigravityCompatAccount(AccountTypeOAuth)
					account.Extra = map[string]any{accountGeminiSystemPromptModeKey: mode}
					account.Credentials["model_mapping"] = map[string]any{"client-alias": models.initial}
					c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1beta/models/client-alias:generateContent", body)
					result, err := svc.ForwardGemini(context.Background(), c, account, "client-alias", "generateContent", stream, body, false)
					require.NoError(t, err)
					require.Equal(t, http.StatusOK, recorder.Code)
					require.Equal(t, models.fallback, result.UpstreamModel)
					require.Equal(t, original, string(body))
					require.Equal(t, 2, upstream.callCount)
					require.Len(t, upstream.requestBodies, 2)
					for i, model := range []string{models.initial, models.fallback} {
						sent := upstream.requestBodies[i]
						require.Equal(t, model, gjson.GetBytes(sent, "model").String())
						native := strings.HasPrefix(model, "gemini-") && mode != "legacy"
						assertAccountGeminiInstructions(t, sent, mode, native, false)
						turns := 1
						if native && mode == "native_history" {
							turns = 3
						}
						require.Len(t, gjson.GetBytes(sent, "request.contents").Array(), turns)
						if !native {
							require.NotContains(t, accountGeminiText(gjson.GetBytes(sent, "request.systemInstruction.parts")), antigravity.GeminiNativeSystemPrefix)
						}
					}
					// A fallback must match a fresh forward to its final model, including legacy.
					direct := forwardAccountGeminiFixture(t, accountGeminiForwardFixture{
						protocol: "gemini", mode: mode, clientModel: "client-alias", mappedModel: models.fallback, stream: stream,
					})
					require.JSONEq(t, gjson.GetBytes(direct, "request").Raw, gjson.GetBytes(upstream.requestBodies[1], "request").Raw)
				})
			}
		}
	}
}

func TestAccountGeminiSystemPromptConnectionProbeUsesFinalModel(t *testing.T) {
	t.Setenv(antigravity.GeminiSystemPromptModeEnv, "native_history")
	t.Setenv(antigravity.GeminiSanitizeRulesFileEnv, "")
	for _, mode := range []string{"legacy", "native_prefix", "native_history", "inherit"} {
		for _, target := range []struct{ client, model string }{
			{"claude-client", "gemini-4-hydrogen"},
			{"claude-client", "gemini-3-pro-image"},
			{"gemini-client", "claude-sonnet-4-6"},
		} {
			t.Run(mode+"/"+target.model, func(t *testing.T) {
				upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
				svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
				account := newAntigravityCompatAccount(AccountTypeOAuth)
				account.Extra = map[string]any{accountGeminiSystemPromptModeKey: mode}
				account.Credentials["model_mapping"] = map[string]any{target.client: target.model}
				const prompt = "Draw a small blue square."
				result, err := svc.TestConnectionWithPrompt(context.Background(), account, target.client, prompt)
				require.NoError(t, err)
				require.Equal(t, target.model, result.MappedModel)
				require.Len(t, upstream.requestBodies, 1)
				sent := upstream.requestBodies[0]
				require.Equal(t, target.model, gjson.GetBytes(sent, "model").String())
				system := accountGeminiText(gjson.GetBytes(sent, "request.systemInstruction.parts"))
				if strings.HasPrefix(target.model, "gemini-") {
					if mode == "legacy" {
						require.Equal(t, antigravity.GetDefaultIdentityPatch(), system)
					} else {
						require.Equal(t, antigravity.GeminiNativeSystemPrefix, system)
					}
					// No original system instruction means history mode adds no synthetic turns.
					require.Len(t, gjson.GetBytes(sent, "request.contents").Array(), 1)
					require.Equal(t, prompt, gjson.GetBytes(sent, "request.contents.0.parts.0.text").String())
					if isImageGenerationModel(target.model) {
						require.JSONEq(t, `["TEXT","IMAGE"]`, gjson.GetBytes(sent, "request.generationConfig.responseModalities").Raw)
						require.Equal(t, "1:1", gjson.GetBytes(sent, "request.generationConfig.imageConfig.aspectRatio").String())
					} else {
						require.Equal(t, int64(antigravityTestMaxOutputTokens), gjson.GetBytes(sent, "request.generationConfig.maxOutputTokens").Int())
					}
				} else {
					expected, err := svc.buildClaudeTestRequest("project-3757", target.model, prompt)
					require.NoError(t, err)
					require.JSONEq(t, gjson.GetBytes(expected, "request").Raw, gjson.GetBytes(sent, "request").Raw)
					require.NotContains(t, system, antigravity.GeminiNativeSystemPrefix)
				}
			})
		}
	}
}
