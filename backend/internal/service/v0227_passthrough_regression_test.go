package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV0227NonStreamingFailedResponseClientSanitization(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, status := range []string{"failed", "completed"} {
			t.Run(fmt.Sprintf("passthrough_%t/%s", passthrough, status), func(t *testing.T) {
				original := fmt.Sprintf(`{"id":"resp_review","object":"response","created_at":1700000000,"status":%q,"model":"upstream-model","output":[],"error":{"code":"workspace_suspended","message":"blocked","misalignment":{"detailed_explanation":"private review"}},"usage":{"input_tokens":7,"output_tokens":3}}`, status)
				body := []byte(original)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body))}
				svc := &OpenAIGatewayService{cfg: &config.Config{}}
				account := &Account{ID: 227, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				var usage *OpenAIUsage
				var responseID string
				if passthrough {
					result, err := svc.handleNonStreamingResponsePassthrough(context.Background(), resp, c, account, "client-model", "upstream-model")
					require.NoError(t, err)
					usage, responseID = result.usage, result.responseID
				} else {
					result, err := svc.handleNonStreamingResponse(context.Background(), resp, c, account, "client-model", "upstream-model")
					require.NoError(t, err)
					usage, responseID = result.usage, result.responseID
				}
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, 7, usage.InputTokens)
				require.Equal(t, 3, usage.OutputTokens)
				require.Equal(t, "resp_review", responseID)
				require.Equal(t, "upstream-model", upstreamResponseModelObserverFromContext(c).Model())
				require.Equal(t, original, string(body), "upstream bytes must remain intact")
				out := gjson.Parse(rec.Body.String())
				require.Equal(t, "client-model", out.Get("model").String())
				require.Equal(t, status, out.Get("status").String())
				require.Equal(t, "workspace_suspended", out.Get("error.code").String())
				require.Equal(t, "blocked", out.Get("error.message").String())
				require.Equal(t, int64(7), out.Get("usage.input_tokens").Int())
				require.Equal(t, status != "failed", out.Get("error.misalignment").Exists())
				if status == "failed" {
					require.NotContains(t, rec.Body.String(), "private review")
				}
			})
		}
	}
}

func TestV0227OAuthPassthroughLocalErrorRetryAfter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name    string
		status  int
		headers http.Header
		body    string
		cap     int
		want    string
	}{
		{name: "429_capped", status: 429, headers: http.Header{"Retry-After": {"9999"}}, cap: 17, want: "17"},
		{name: "429_default_cap", status: 429, headers: http.Header{"Retry-After": {"9999"}}, want: "300"},
		{name: "429_milliseconds", status: 429, headers: http.Header{"Retry-After-Ms": {"1500"}}, want: "2"},
		{name: "429_body_hint", status: 429, body: `{"error":{"message":"rate limited","headers":{"retry-after-ms":"1500"}}}`, want: "2"},
		{name: "429_date_capped", status: 429, headers: http.Header{"Retry-After": {time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)}}, cap: 17, want: "17"},
		{name: "429_invalid_hint", status: 429, headers: http.Header{"Retry-After": {"invalid"}}},
		{name: "429_capacity_shed", status: 429, headers: http.Header{"Retry-After": {"9999"}}, body: `{"error":{"code":"server_is_overloaded","message":"server is overloaded"}}`},
		{name: "429_context_envelope", status: 429, headers: http.Header{"Retry-After": {"9999"}}, body: `{"error":{"code":"context_length_exceeded","message":"maximum context length exceeded"}}`, cap: 17, want: "17"},
		{name: "503_upstream_hint_dropped", status: 503, headers: http.Header{"Retry-After": {"9999"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := tt.body
			if body == "" {
				body = `{"error":{"message":"temporary failure"}}`
			}
			headers := tt.headers.Clone()
			if headers == nil {
				headers = make(http.Header)
			}
			resp := &http.Response{StatusCode: tt.status, Header: headers, Body: io.NopCloser(strings.NewReader(body))}
			upstream := &httpUpstreamRecorder{resp: resp}
			svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{RetryAfterMaxSeconds: tt.cap}}, httpUpstream: upstream}
			account := &Account{ID: 227, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"access_token": "test-oauth-token"}, Extra: map[string]any{"openai_passthrough": true}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Writer.Header().Set("Retry-After", "stale")
			request := []byte(`{"model":"gpt-5.1","stream":false,"input":"hi"}`)
			var err error
			if tt.status == 503 {
				_, err = svc.Forward(context.Background(), c, account, request)
			} else {
				// Ordinary 429s normally fail over; exercise the local writer as well.
				err = svc.handleErrorResponsePassthrough(context.Background(), resp, c, account, request, []byte(body))
			}
			require.Error(t, err)
			require.Equal(t, tt.status, rec.Code)
			require.Equal(t, tt.want, rec.Header().Get("Retry-After"))
			require.Equal(t, tt.headers.Get("Retry-After"), resp.Header.Get("Retry-After"), "raw upstream header is still available to observers")
			require.Equal(t, "upstream_error", gjson.Get(rec.Body.String(), "error.type").String())
		})
	}
}

func TestV0227PassthroughLocalRecoveryDeadlinePreserved(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	writeOpenAIPassthroughErrorEnvelope(c, http.StatusServiceUnavailable, http.Header{"Retry-After": {"17"}}, "local recovery pending")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.Equal(t, "17", rec.Header().Get("Retry-After"))
}

func TestV0227WSPassthroughStringInputEveryTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, oauth := range []bool{true, false} {
		t.Run(fmt.Sprintf("oauth_%t", oauth), func(t *testing.T) {
			cfg := passthroughLifecycleConfig()
			cfg.Gateway.OpenAIWS.OAuthEnabled = true
			cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 5
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
			cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 5
			upstream := newStagedPassthroughConn()
			svc := newPassthroughLifecycleService(cfg, upstream)
			account := passthroughLifecycleAccount()
			if oauth {
				account.Type = AccountTypeOAuth
				account.Credentials = map[string]any{"access_token": "test-oauth-token"}
				account.Extra = map[string]any{"openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModePassthrough}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			observedRequests := make(chan []byte, 4)
			server, serverErr := startPassthroughLifecycleServerWithHooks(t, ctx, svc, account, func(*gin.Context) *OpenAIWSIngressHooks {
				return &OpenAIWSIngressHooks{BeforeRequest: func(_ int, payload []byte, _ string) error {
					observedRequests <- append([]byte(nil), payload...)
					return nil
				}}
			})
			defer server.Close()
			requests := []string{
				`{"type":"response.create","model":"gpt-5.1","input":"warmup","generate":false}`,
				`{"type":"response.create","model":"gpt-5.1","input":"next\nturn","previous_response_id":"resp_1"}`,
				`{"type":"response.create","model":"gpt-5.1","input":"  "}`,
				`{"type":"response.create","model":"gpt-5.1","input":[{"type":"message","role":"user","content":"already a list"}]}`,
			}
			client := dialPassthroughLifecycleClientWithPayload(t, server, requests[0])
			defer func() { _ = client.CloseNow() }()
			for i, request := range requests {
				if i > 0 {
					writeCtx, cancelWrite := context.WithTimeout(ctx, 3*time.Second)
					// Later binary JSON requests use the same normalization boundary.
					err := client.Write(writeCtx, coderws.MessageBinary, []byte(request))
					cancelWrite()
					require.NoError(t, err)
				}
				forwarded := requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
				input := gjson.Get(request, "input")
				got := gjson.GetBytes(forwarded, "input")
				if oauth && input.Type == gjson.String {
					require.True(t, got.IsArray(), string(forwarded))
					if strings.TrimSpace(input.String()) == "" {
						require.Empty(t, got.Array())
					} else {
						require.Len(t, got.Array(), 1)
						require.Equal(t, "message", got.Get("0.type").String())
						require.Equal(t, "user", got.Get("0.role").String())
						require.Equal(t, input.String(), got.Get("0.content").String())
					}
				} else {
					require.Equal(t, input.Raw, got.Raw)
				}
				require.Equal(t, gjson.Get(request, "previous_response_id").String(), gjson.GetBytes(forwarded, "previous_response_id").String())
				if i == 0 {
					require.True(t, gjson.GetBytes(forwarded, "generate").Exists())
					require.False(t, gjson.GetBytes(forwarded, "generate").Bool())
				} else {
					select {
					case observed := <-observedRequests:
						require.Equal(t, input.Raw, gjson.GetBytes(observed, "input").Raw, "request hooks retain the client's input")
					case <-time.After(3 * time.Second):
						t.Fatal("request hook was not called")
					}
				}
				upstream.Send(fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`, i+1))
				frame, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
				require.NoError(t, err)
				require.Equal(t, "response.completed", gjson.GetBytes(frame, "type").String())
			}
			require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
			select {
			case err := <-serverErr:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("passthrough session did not stop")
			}
		})
	}
}

func TestV0227WSPassthroughCodexInputPreservesSource(t *testing.T) {
	upstream := newStagedPassthroughConn()
	defer upstream.Close()
	conn := &openAIWSPassthroughFirstOutputFrameConn{inner: upstream, normalizeCodexInput: true}
	original := `{"type":"response.create","input":"retain original history"}`
	payload := []byte(original)
	require.NoError(t, conn.WriteFrame(context.Background(), coderws.MessageText, payload))
	forwarded := requirePassthroughUpstreamWrite(t, upstream, time.Second)
	require.Equal(t, original, string(payload))
	require.Equal(t, "retain original history", gjson.GetBytes(forwarded, "input.0.content").String())
}
