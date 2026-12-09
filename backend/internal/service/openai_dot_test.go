package service

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type dotMockUpstream struct {
	mu       sync.Mutex
	requests []string
	stream   string
	fail     string
	rpcBody  string
}

func (m *dotMockUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	raw, _ := io.ReadAll(req.Body)
	method := gjson.GetBytes(raw, "method").String()
	m.mu.Lock()
	m.requests = append(m.requests, string(raw))
	stream := m.stream
	fail := m.fail
	rpcBody := m.rpcBody
	m.mu.Unlock()
	if req.URL.String() != openAIDotURL {
		panic("unexpected external target in fixture")
	}
	result := "{}"
	status := 200
	ctype := "application/json"
	if method == fail {
		status = 429
		result = `{"error":{"message":"fixture quota"}}`
	} else {
		switch method {
		case dotThreadService + "Prewarm":
			result = `{"result":{"thread":{"id":"fixture-thread"}}}`
		case dotThreadService + "AddUserMessage":
			result = `{"result":{"turn":{"id":"fixture-turn"}}}`
		case dotThreadService + "Attach":
			result = stream
			ctype = "application/x-ndjson"
		}
	}
	if rpcBody != "" && method != dotThreadService+"Attach" {
		result = rpcBody
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{ctype}}, Body: io.NopCloser(strings.NewReader(result))}, nil
}
func (m *dotMockUpstream) DoWithTLS(r *http.Request, p string, id int64, c int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return m.Do(r, p, id, c)
}
func dotFixtureAccount() *Account {
	return &Account{ID: 871, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"chatgpt_account_id": "fixture-workspace"}, Extra: map[string]any{"openai_dot_enabled": true}}
}
func dotEvent(name string, payload any) string {
	b, _ := json.Marshal(map[string]any{"result": map[string]any{"notification": map[string]any{name: map[string]any{"params": payload}}}})
	return string(b) + "\n"
}
func dotTextStream() string {
	return dotEvent("itemAgentMessageDelta", map[string]any{"turnId": "fixture-turn", "itemId": "fixture-message", "delta": "Hello"}) + dotEvent("threadTokenUsageUpdated", map[string]any{"turnId": "fixture-turn", "tokenUsage": map[string]any{"last": map[string]any{"inputTokens": "12", "outputTokens": "3", "cachedInputTokens": "4"}}}) + dotEvent("turnCompleted", map[string]any{"turn": map[string]any{"id": "fixture-turn", "status": "TURN_STATUS_COMPLETED"}})
}
func dotCompleted(raw string) gjson.Result {
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "data: ") {
			data := strings.TrimPrefix(line, "data: ")
			if gjson.Get(data, "type").String() == "response.completed" {
				return gjson.Get(data, "response")
			}
		}
	}
	return gjson.Result{}
}
func dotRead(t *testing.T, resp *http.Response) string {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return string(raw)
}

type dotCancellationUpstream struct {
	dotMockUpstream
	seen context.Context
}

func (m *dotCancellationUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	m.seen = req.Context()
	return nil, context.Canceled
}
func TestOpenAIDotPreservesUpstreamCancellation(t *testing.T) {
	for _, cancelClient := range []bool{false, true} {
		mock := &dotCancellationUpstream{}
		service := &OpenAIGatewayService{httpUpstream: mock}
		upstream, cancelUpstream := context.WithCancel(context.Background())
		client, cancelClientRequest := context.WithCancel(context.Background())
		if cancelClient {
			cancelClientRequest()
		} else {
			cancelUpstream()
		}
		req, err := http.NewRequestWithContext(upstream, "POST", "https://fixture.invalid/v1/responses", strings.NewReader(`{"model":"fixture","input":"hello"}`))
		require.NoError(t, err)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(client)
		resp, err := service.doOpenAIUpstreamRequest(req, "", dotFixtureAccount(), c)
		require.NoError(t, err)
		require.NotNil(t, mock.seen)
		require.ErrorIs(t, mock.seen.Err(), context.Canceled)
		require.NotEqual(t, http.StatusOK, resp.StatusCode)
		require.NoError(t, resp.Body.Close())
		cancelUpstream()
		cancelClientRequest()
	}
}

func TestOpenAIDotTextAndWorkspaceIsolation(t *testing.T) {
	account := dotFixtureAccount()
	mock := &dotMockUpstream{stream: dotTextStream()}
	client := dotRPCClient{upstream: mock, account: account, token: "synthetic-token"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := client.responses(ctx, []byte(`{"model":"fixture-model","input":"Hello"}`), "owner-a")
	require.NoError(t, err)
	raw := dotRead(t, resp)
	require.Contains(t, raw, "response.output_text.delta")
	result := dotCompleted(raw)
	require.Equal(t, "Hello", result.Get("output.0.content.0.text").String())
	require.Equal(t, int64(12), result.Get("usage.input_tokens").Int())
	require.Equal(t, int64(4), result.Get("usage.input_tokens_details.cached_tokens").Int())
	previous := result.Get("id").String()
	require.NotEmpty(t, previous)
	payload, _ := json.Marshal(map[string]any{"model": "fixture-model", "input": "next", "previous_response_id": previous})
	_, err = client.responses(ctx, payload, "owner-b")
	require.ErrorContains(t, err, "unknown or expired")
	require.Len(t, mock.requests, 3)
	resp, err = client.responses(ctx, payload, "owner-a")
	require.NoError(t, err)
	require.True(t, dotCompleted(dotRead(t, resp)).Exists())
	require.Len(t, mock.requests, 5)
	require.Equal(t, "aeon_child", gjson.Get(mock.requests[0], "request.threadSource").String())
}

func TestOpenAIDotToolRoundTrip(t *testing.T) {
	tc := map[string]any{"result": map[string]any{"serverRequest": map[string]any{"itemToolCall": map[string]any{"id": map[string]any{"string": "request-fixture"}, "params": map[string]any{"turnId": "fixture-turn", "tool": "client_tool_0", "arguments": map[string]any{"path": "README.md"}}}}}}
	raw, _ := json.Marshal(tc)
	mock := &dotMockUpstream{stream: string(raw) + "\n"}
	account := dotFixtureAccount()
	client := dotRPCClient{upstream: mock, account: account, token: "synthetic"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tools := []any{map[string]any{"type": "function", "name": "read_file", "parameters": map[string]any{"type": "object"}}}
	payload, _ := json.Marshal(map[string]any{"model": "fixture-model", "input": "Read the file", "tools": tools})
	resp, err := client.responses(ctx, payload, "tool-owner")
	require.NoError(t, err)
	result := dotCompleted(dotRead(t, resp))
	require.Equal(t, "read_file", result.Get("output.0.name").String())
	callID := result.Get("output.0.call_id").String()
	require.NotEmpty(t, callID)
	require.True(t, result.Get("usage").Type == gjson.Null)
	mock.mu.Lock()
	mock.stream = dotTextStream()
	mock.mu.Unlock()
	payload, _ = json.Marshal(map[string]any{"model": "fixture-model", "tools": tools, "input": []any{map[string]any{"type": "function_call_output", "call_id": callID, "output": "fixture content"}}})
	_, err = client.responses(ctx, payload, "other-owner")
	require.ErrorContains(t, err, "does not belong")
	resp, err = client.responses(ctx, payload, "tool-owner")
	require.NoError(t, err)
	require.True(t, dotCompleted(dotRead(t, resp)).Exists())
	require.Len(t, mock.requests, 5)
	require.Equal(t, dotThreadService+"RespondServerRequest", gjson.Get(mock.requests[4], "method").String())
	require.Equal(t, "fixture content", gjson.Get(mock.requests[4], "request.result.dynamicToolCallResponse.contentItems.values.0.inputText.text").String())
	_, err = client.responses(ctx, payload, "tool-owner")
	require.ErrorContains(t, err, "does not belong")
}
func TestOpenAIDotErrorsAndUnsupportedInputs(t *testing.T) {
	for _, body := range []string{`{"model":"m","input":"hello","tools":[{"type":"web_search"}]}`, `{"model":"m","input":[{"type":"message","content":[{"type":"input_file","file_id":"x"}]}]}`, `{"model":"m","input":"hello","background":true}`} {
		_, err := parseDotInput([]byte(body))
		require.Error(t, err)
	}
	mock := &dotMockUpstream{fail: dotThreadService + "Prewarm"}
	client := dotRPCClient{upstream: mock, account: dotFixtureAccount(), token: "synthetic"}
	_, err := client.responses(context.Background(), []byte(`{"model":"fixture-model","input":"hi"}`), "errors")
	require.Error(t, err)
	resp := dotFailureResponse(err)
	require.Equal(t, 429, resp.StatusCode)
	resp.Body.Close()
	require.Len(t, mock.requests, 1)
	mock = &dotMockUpstream{stream: dotEvent("itemAgentMessageDelta", map[string]any{"itemId": "x", "delta": "partial"})}
	client.upstream = mock
	resp, err = client.responses(context.Background(), []byte(`{"model":"fixture-model","input":"hi"}`), "errors")
	require.NoError(t, err)
	raw := dotRead(t, resp)
	require.Contains(t, raw, "response.failed")
	require.NotContains(t, raw, "response.completed")
}

func TestOpenAIDotGatewayProtocols(t *testing.T) {
	for _, protocol := range []string{"responses", "chat", "messages"} {
		for _, stream := range []bool{false, true} {
			t.Run(protocol+fmt.Sprint(stream), func(t *testing.T) {
				mock := &dotMockUpstream{stream: dotTextStream()}
				account := dotFixtureAccount()
				account.Credentials["access_token"] = "fixture-access"
				cfg := &config.Config{}
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: mock}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, nil)
				SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
				var result *OpenAIForwardResult
				var err error
				if protocol == "responses" {
					body, _ := json.Marshal(map[string]any{"model": "fixture-model", "input": "Hi", "stream": stream})
					result, err = svc.Forward(context.Background(), c, account, body)
				} else {
					body, _ := json.Marshal(map[string]any{"model": "fixture-model", "messages": []any{map[string]any{"role": "user", "content": "Hi"}}, "stream": stream, "max_tokens": 100})
					if protocol == "chat" {
						result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
					} else {
						result, err = svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
					}
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, 200, rec.Code)
				require.Contains(t, rec.Body.String(), "Hello")
				require.Equal(t, 12, result.Usage.InputTokens)
				require.Len(t, mock.requests, 3)
			})
		}
	}
}
func TestOpenAIDotFullHistoryAndParallelTools(t *testing.T) {
	input := `{"model":"fixture-model","input":[{"role":"user","content":"first"},{"type":"function_call","name":"tool","call_id":"old","arguments":"{}"},{"type":"function_call_output","call_id":"old","output":"old result"},{"role":"assistant","content":"done"},{"role":"user","content":"second"},{"type":"function_call","call_id":"new-a","arguments":"{}"},{"type":"function_call","call_id":"new-b","arguments":"{}"},{"type":"function_call_output","call_id":"new-a","output":"a"},{"type":"function_call_output","call_id":"new-b","output":"b"}]}`
	parsed, err := parseDotInput([]byte(input))
	require.NoError(t, err)
	require.Len(t, parsed.Outputs, 2)
	require.NotContains(t, parsed.Outputs, "old")
	require.Nil(t, parsed.Items)
}

func TestOpenAIDotRPCEnvelope(t *testing.T) {
	for _, body := range []string{`{"code":8,"message":"quota"}`, `{"error":{"code":"RESOURCE_EXHAUSTED"}}`} {
		client := dotRPCClient{upstream: &dotMockUpstream{rpcBody: body}, account: dotFixtureAccount(), token: "fixture"}
		_, err := client.unary(context.Background(), dotThreadService+"Prewarm", map[string]any{})
		require.Error(t, err)
		require.Equal(t, 429, dotFailureResponse(err).StatusCode)
		_, err = parseDotUsage([]byte(body), time.Now())
		require.Error(t, err)
	}
	client := dotRPCClient{upstream: &dotMockUpstream{rpcBody: `{"error":null,"result":{}}`}, account: dotFixtureAccount(), token: "fixture"}
	_, err := client.unary(context.Background(), dotThreadService+"Prewarm", map[string]any{})
	require.NoError(t, err)
}
func TestOpenAIDotToolImageAndSupplementalText(t *testing.T) {
	original := []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_dot_image","is_error":true,"content":[{"type":"text","text":"screenshot"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGVsbG8="}}]},{"type":"text","text":"check it"}]}]}`)
	converted := []byte(`{"model":"fixture-model","input":[{"role":"developer","content":"system instructions"},{"type":"function_call_output","call_id":"call_dot_image","output":"screenshot"},{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,aGVsbG8="},{"type":"input_text","text":"check it"}]}]}`)
	restored, err := dotRestoreAnthropicToolResults(converted, original)
	require.NoError(t, err)
	parsed, err := parseDotInput(restored)
	require.NoError(t, err)
	require.Len(t, parsed.Outputs, 1)
	require.True(t, parsed.ToolErrors["call_dot_image"])
	require.Contains(t, parsed.Instructions, "system instructions")
	parts, err := dotToolOutputItems(parsed.Outputs["call_dot_image"])
	require.NoError(t, err)
	require.Len(t, parts, 3)
	raw, _ := json.Marshal(parts)
	require.Equal(t, "data:image/png;base64,aGVsbG8=", gjson.GetBytes(raw, "1.inputImage.imageUrl").String())
	require.Equal(t, "check it", gjson.GetBytes(raw, "2.inputText.text").String())
}
