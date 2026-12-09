package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIDotGatewayEffort(t *testing.T) {
	cases := []struct{ name, field, effort, want string }{
		{"default", "", "", "medium"},
		{"low", "nested", "low", "low"},
		{"high", "nested", "high", "high"},
		{"xhigh", "nested", "xhigh", "xhigh"},
		{"max", "nested", "max", "max"},
		{"top-level", "alias", "xhigh", "xhigh"},
		{"disabled", "nested", "none", "low"},
	}
	for _, protocol := range []string{"responses", "chat", "messages"} {
		for _, stream := range []bool{false, true} {
			for _, tc := range cases {
				if protocol != "responses" && tc.field == "alias" {
					continue
				}
				t.Run(fmt.Sprintf("%s/%v/%s", protocol, stream, tc.name), func(t *testing.T) {
					mock := &dotMockUpstream{stream: dotTextStream()}
					account := dotFixtureAccount()
					account.Credentials["access_token"] = "fixture-access"
					svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: mock}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, nil)
					SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
					payload := map[string]any{"model": "gpt-6-astra", "stream": stream}
					if protocol == "responses" {
						payload["input"] = "Hi"
					} else {
						payload["messages"] = []any{map[string]any{"role": "user", "content": "Hi"}}
						payload["max_tokens"] = 100
					}
					if tc.field != "" {
						switch protocol {
						case "responses":
							if tc.field == "alias" {
								payload["reasoning_effort"] = tc.effort
							} else {
								payload["reasoning"] = map[string]any{"effort": tc.effort}
							}
						case "chat":
							payload["reasoning_effort"] = tc.effort
						case "messages":
							payload["output_config"] = map[string]any{"effort": tc.effort}
						}
					}
					body, err := json.Marshal(payload)
					require.NoError(t, err)
					var result *OpenAIForwardResult
					switch protocol {
					case "responses":
						result, err = svc.Forward(context.Background(), c, account, body)
					case "chat":
						result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
					case "messages":
						result, err = svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
					}
					require.NoError(t, err)
					require.NotNil(t, result)
					mock.mu.Lock()
					requests := append([]string(nil), mock.requests...)
					mock.mu.Unlock()
					var sent string
					for _, request := range requests {
						if gjson.Get(request, "method").String() == dotThreadService+"AddUserMessage" {
							sent = gjson.Get(request, "request.effort").String()
						}
					}
					require.Equal(t, tc.want, sent, "actual Cloud effort")
					require.NotNil(t, result.ReasoningEffort, "usage log must record the effective Cloud effort")
					require.Equal(t, tc.want, *result.ReasoningEffort)
				})
			}
		}
	}
}

func TestOpenAIDotEffortResolution(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"precedence", `{"model":"gpt-6-astra","reasoning":{"effort":"high"},"reasoning_effort":"low"}`, "high"},
		{"normalized", `{"model":"gpt-6-astra","reasoning":{"effort":" XHIGH "}}`, "xhigh"},
		{"suffix", `{"model":"gpt-6-astra-high"}`, "high"},
		{"invalid", `{"model":"gpt-6-astra","reasoning":{"effort":"typo"},"reasoning_effort":"low"}`, ""},
		{"wrong type", `{"model":"gpt-6-astra","reasoning":{"effort":5}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, err := parseDotInput([]byte(strings.Replace(tc.body, `"model":`, `"input":"Hi","model":`, 1)))
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, input.Effort)
		})
	}
}
