package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// All transports and repositories in these tests are in-memory fixtures.
type dotHandlerRepo struct {
	service.AccountRepository
	accounts []service.Account
}

func (r *dotHandlerRepo) ListSchedulableByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	var accounts []service.Account
	for _, account := range r.accounts {
		if account.Platform == platform {
			accounts = append(accounts, account)
		}
	}
	return accounts, nil
}
func (r *dotHandlerRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, _ int64, platform string) ([]service.Account, error) {
	return r.ListSchedulableByPlatform(ctx, platform)
}
func (r *dotHandlerRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			return &r.accounts[i], nil
		}
	}
	return nil, errors.New("fixture account not found")
}

type dotHandlerUpstream struct {
	service.HTTPUpstream
	mu   sync.Mutex
	tool bool
	ids  []int64
}

func (u *dotHandlerUpstream) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.ids = append(u.ids, id)
	tool := u.tool
	u.mu.Unlock()
	if req.URL.String() != "https://codex-cloud-backend.chatgpt.com/grpc" {
		return nil, errors.New("fixture blocks every non-Dot upstream")
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	body, contentType := `{"result":{}}`, "application/json"
	switch {
	case strings.HasSuffix(gjson.GetBytes(raw, "method").String(), "/Prewarm"):
		body = `{"result":{"thread":{"id":"routing-thread"}}}`
	case strings.HasSuffix(gjson.GetBytes(raw, "method").String(), "/AddUserMessage"):
		body = `{"result":{"turn":{"id":"routing-turn"}}}`
	case strings.HasSuffix(gjson.GetBytes(raw, "method").String(), "/Attach"):
		contentType = "application/x-ndjson"
		body = `{"result":{"notification":{"threadTokenUsageUpdated":{"params":{"turnId":"routing-turn","tokenUsage":{"last":{"inputTokens":"12","outputTokens":"3","cachedInputTokens":"0"}}}}}}}` + "\n"
		if tool {
			body += `{"result":{"serverRequest":{"itemToolCall":{"id":{"string":"routing-request"},"params":{"turnId":"routing-turn","tool":"client_tool_0","arguments":{}}}}}}` + "\n"
		} else {
			body += `{"result":{"notification":{"itemAgentMessageDelta":{"params":{"turnId":"routing-turn","itemId":"routing-message","delta":"hello"}}}}}` + "\n"
			body += `{"result":{"notification":{"turnCompleted":{"params":{"turn":{"id":"routing-turn","status":"TURN_STATUS_COMPLETED"}}}}}}` + "\n"
		}
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}
func (u *dotHandlerUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}
func (u *dotHandlerUpstream) snapshot() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.ids...)
}

func newDotHTTPFixture(t *testing.T, tool bool) (*OpenAIGatewayHandler, *dotHandlerRepo, *dotHandlerUpstream) {
	t.Helper()
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.MaxAccountSwitches = 2
	cfg.Default.RateMultiplier = 1
	repo := &dotHandlerRepo{accounts: []service.Account{{
		ID: 78201, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{78200},
		Credentials: map[string]any{"access_token": "synthetic-dot-token", "chatgpt_account_id": "routing-workspace"},
		Extra:       map[string]any{"openai_dot_enabled": true},
	}}}
	upstream := &dotHandlerUpstream{tool: tool}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(gateway.CloseOpenAIWSPool)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	return h, repo, upstream
}

func dotHTTPCall(t *testing.T, h *OpenAIGatewayHandler, endpoint, body string, keyID, groupID int64) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+endpoint, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: keyID, GroupID: &groupID,
		User:  &service.User{ID: 78210, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowMessagesDispatch: true}})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 78210, Concurrency: 0})
	switch endpoint {
	case "responses":
		h.Responses(c)
	case "chat/completions":
		h.ChatCompletions(c)
	case "messages":
		h.Messages(c)
	default:
		t.Fatalf("unknown fixture endpoint: %s", endpoint)
	}
	return rec
}

func TestOpenAIDotHTTPRejectsUnknownHandles(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ endpoint, body string }{
		{"responses", `{"model":"gpt-5.1","previous_response_id":"resp_dot_unknown","input":"next"}`},
		{"responses", `{"model":"gpt-5.1","input":[{"type":"function_call_output","call_id":"call_dot_unknown","output":"ok"}]}`},
		{"responses", `{"model":"gpt-5.1","input":[{"type":"custom_tool_call_output","call_id":"call_dot_unknown","output":"ok"}]}`},
		{"chat/completions", `{"model":"gpt-5.1","messages":[{"role":"tool","tool_call_id":"call_dot_unknown","content":"ok"}]}`},
		{"chat/completions", `{"model":"gpt-5.1","previous_response_id":"resp_dot_unknown","input":"next"}`},
		{"messages", `{"model":"gpt-5.1","max_tokens":128,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_dot_unknown","content":"ok"}]}]}`},
	} {
		t.Run(tc.endpoint+tc.body, func(t *testing.T) {
			h := newOpenAIHandlerForPreviousResponseIDValidation(t, nil)
			rec := dotHTTPCall(t, h, tc.endpoint, tc.body, 78202, 78200)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Body.String(), "Dot continuation")
		})
	}
}

func TestOpenAIDotHTTPContinuationUsesOwnedOriginalAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const responsesTools = `"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
	const customTools = `"tools":[{"type":"custom","name":"lookup"}]`
	const chatTools = `"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{}}}}]`
	const messagesTools = `"tools":[{"name":"lookup","input_schema":{"type":"object","properties":{}}}]`
	for _, tc := range []struct {
		name, endpoint, first, next, handlePath, answerPath string
		tool                                                bool
	}{
		{"responses previous", "responses", `{"model":"gpt-5.1","input":"hello"}`,
			`{"model":"gpt-5.1","previous_response_id":%q,"input":"next"}`, "id", "output.0.content.0.text", false},
		{"responses tool delta", "responses", `{"model":"gpt-5.1",` + responsesTools + `,"input":"lookup"}`,
			`{"model":"gpt-5.1",` + responsesTools + `,"input":[{"type":"function_call_output","call_id":%q,"output":"ok"}]}`, "output.0.call_id", "output.0.content.0.text", true},
		{"responses custom tool delta", "responses", `{"model":"gpt-5.1",` + customTools + `,"input":"lookup"}`,
			`{"model":"gpt-5.1",` + customTools + `,"input":[{"type":"custom_tool_call_output","call_id":%q,"output":"ok"}]}`, "output.0.call_id", "output.0.content.0.text", true},
		{"chat tool delta", "chat/completions", `{"model":"gpt-5.1",` + chatTools + `,"messages":[{"role":"user","content":"lookup"}]}`,
			`{"model":"gpt-5.1",` + chatTools + `,"messages":[{"role":"tool","tool_call_id":%q,"content":"ok"}]}`, "choices.0.message.tool_calls.0.id", "choices.0.message.content", true},
		{"messages tool delta", "messages", `{"model":"gpt-5.1","max_tokens":128,` + messagesTools + `,"messages":[{"role":"user","content":"lookup"}]}`,
			`{"model":"gpt-5.1","max_tokens":128,` + messagesTools + `,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]}]}`, "content.0.id", "content.0.text", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, repo, upstream := newDotHTTPFixture(t, tc.tool)
			first := dotHTTPCall(t, h, tc.endpoint, tc.first, 78202, 78200)
			require.Equal(t, http.StatusOK, first.Code, first.Body.String())
			handle := gjson.GetBytes(first.Body.Bytes(), tc.handlePath).String()
			require.NotEmpty(t, handle, first.Body.String())
			require.True(t, strings.HasPrefix(handle, "resp_dot_") || strings.HasPrefix(handle, "call_dot_"), handle)
			body := fmt.Sprintf(tc.next, handle)
			before := upstream.snapshot()
			foreign := dotHTTPCall(t, h, tc.endpoint, body, 78203, 78200)
			require.Equal(t, http.StatusBadRequest, foreign.Code)
			require.Equal(t, before, upstream.snapshot(), "ownership failure must not reach any upstream")
			wrongGroup := dotHTTPCall(t, h, tc.endpoint, body, 78202, 78299)
			require.Equal(t, http.StatusServiceUnavailable, wrongGroup.Code)
			require.Contains(t, wrongGroup.Body.String(), "Original Dot account")
			require.Equal(t, before, upstream.snapshot())
			// The ordinary pool now strongly prefers a different account.
			repo.accounts[0].Priority = 100
			other := repo.accounts[0]
			other.ID = 78204
			other.Priority = 0
			repo.accounts = append(repo.accounts, other)
			upstream.mu.Lock()
			upstream.tool = false
			upstream.mu.Unlock()
			next := dotHTTPCall(t, h, tc.endpoint, body, 78202, 78200)
			require.Equal(t, http.StatusOK, next.Code, next.Body.String())
			require.Equal(t, "hello", gjson.GetBytes(next.Body.Bytes(), tc.answerPath).String(), next.Body.String())
			for _, id := range upstream.snapshot() {
				require.Equal(t, int64(78201), id)
			}
		})
	}
}
