package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIDotQuotaPreservesWindowsAndZero(t *testing.T) {
	now := time.Unix(1000, 0)
	info, err := parseDotUsage([]byte(`{"result":{"rateLimitsByLimitId":{"values":{"codex":{"limitName":"Codex","primary":{"usedPercent":"0","windowDurationMins":"300","resetsAt":"1100"},"secondary":{"usedPercent":"100","windowDurationMins":"10080","resetsAt":"1200"}}}}}}`), now)
	require.NoError(t, err)
	require.Equal(t, "shared", info.QuotaScope)
	require.Len(t, info.Limits, 1)
	require.NotNil(t, info.Limits[0].Primary)
	require.Zero(t, info.Limits[0].Primary.Utilization)
	require.Equal(t, 100, info.Limits[0].Primary.RemainingSeconds)
	require.Equal(t, float64(100), info.Limits[0].Secondary.Utilization)
	require.Equal(t, int64(300), info.Limits[0].PrimaryWindowMinutes)
}
func TestOpenAIDotQuotaUnknownDoesNotInventEmptyWindows(t *testing.T) {
	for _, raw := range []string{`{"result":{}}`, `{"result":{"rateLimits":{"primary":null,"secondary":null}}}`, `{"result":{"rateLimitsByLimitId":{"values":{"dot":{"primary":{"resetsAt":1100}}}}}}`} {
		info, err := parseDotUsage([]byte(raw), time.Now())
		require.NoError(t, err)
		require.Equal(t, "unknown", info.QuotaScope)
		for _, limit := range info.Limits {
			require.Nil(t, limit.Primary)
			require.Nil(t, limit.Secondary)
		}
	}
	_, err := parseDotUsage([]byte(`{"error":{"code":16}}`), time.Now())
	require.Error(t, err)
}
func TestOpenAIDotUsageDoesNotRunCodexProbe(t *testing.T) {
	s := &AccountUsageService{cache: NewUsageCache()}
	info, err := s.getOpenAIUsage(context.Background(), dotFixtureAccount(), true)
	require.NoError(t, err)
	require.NotNil(t, info.Dot)
	require.Contains(t, info.Dot.Error, "unavailable")
	require.Nil(t, info.FiveHour)
	require.Nil(t, info.SevenDay)
	again, err := s.getOpenAIUsage(context.Background(), dotFixtureAccount(), false)
	require.NoError(t, err)
	require.Same(t, info.Dot, again.Dot)
}

func TestOpenAIDotGatewayUsageEndpoint(t *testing.T) {
	for _, protocol := range []string{"responses", "chat/completions", "messages"} {
		for _, stream := range []bool{false, true} {
			for _, upstreamFailure := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%v/failure=%v", protocol, stream, upstreamFailure), func(t *testing.T) {
					mock := &dotMockUpstream{stream: dotTextStream()}
					if upstreamFailure {
						mock.fail = dotThreadService + "Prewarm"
					}
					account := dotFixtureAccount()
					account.Credentials["access_token"] = "fixture-access"
					svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: mock}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, nil)
					SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
					SetActualOpenAIUpstreamEndpoint(c, "/previous-attempt")
					payload := map[string]any{"model": "fixture-model", "stream": stream}
					if protocol == "responses" {
						payload["input"] = "Hi"
					} else {
						payload["messages"] = []any{map[string]any{"role": "user", "content": "Hi"}}
						payload["max_tokens"] = 100
					}
					body, err := json.Marshal(payload)
					require.NoError(t, err)
					var result *OpenAIForwardResult
					switch protocol {
					case "responses":
						result, err = svc.Forward(context.Background(), c, account, body)
					case "chat/completions":
						result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
					case "messages":
						result, err = svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
					}
					require.Equal(t, "/grpc", GetActualOpenAIUpstreamEndpoint(c))
					if upstreamFailure {
						require.Error(t, err)
						require.Nil(t, result)
						require.Len(t, mock.requests, 1)
					} else {
						require.NoError(t, err)
						require.NotNil(t, result)
						require.Equal(t, "/grpc", result.UpstreamEndpoint)
						require.Equal(t, 12, result.Usage.InputTokens)
						require.Equal(t, 3, result.Usage.OutputTokens)
						require.Len(t, mock.requests, 3)
					}
				})
			}
		}
	}
}

func TestOpenAIDotUsageMessagesValidationClearsPreviousAttempt(t *testing.T) {
	mock := &dotMockUpstream{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: mock}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	SetActualOpenAIUpstreamEndpoint(c, "/grpc")
	body := []byte(`{"tools":[{"parameters":{"type":null}}]} trailing`)
	result, err := svc.ForwardAsAnthropic(context.Background(), c, dotFixtureAccount(), body, "", "")
	require.Error(t, err)
	require.Nil(t, result)
	require.Empty(t, GetActualOpenAIUpstreamEndpoint(c))
	require.Empty(t, mock.requests)
}

func TestOpenAIDotUsageEndpointStampAndFailover(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	SetActualOpenAIUpstreamEndpoint(c, "/grpc")
	stampOpenAIResponsesUpstreamEndpoint(c, nil)
	require.Equal(t, "/grpc", GetActualOpenAIUpstreamEndpoint(c))
	result := &OpenAIForwardResult{UpstreamEndpoint: "/v1/responses"}
	stampOpenAIResponsesUpstreamEndpoint(c, result)
	require.Equal(t, "/grpc", result.UpstreamEndpoint)
	ClearActualOpenAIUpstreamEndpoint(c)
	result = &OpenAIForwardResult{}
	stampOpenAIResponsesUpstreamEndpoint(c, result)
	require.Equal(t, "/v1/responses", GetActualOpenAIUpstreamEndpoint(c))
	require.Equal(t, "/v1/responses", result.UpstreamEndpoint)
	result = &OpenAIForwardResult{UpstreamEndpoint: "/grpc"}
	stampOpenAIResponsesUpstreamEndpoint(nil, result)
	require.Equal(t, "/grpc", result.UpstreamEndpoint)
}

type dotWindowUsageRepoStub struct {
	UsageLogRepository
	ids   []int64
	now   time.Time
	calls int
	usage map[int64]OpenAIDotAccountUsage
	err   error
}

func (r *dotWindowUsageRepoStub) GetOpenAIDotWindowUsage(_ context.Context, ids []int64, now time.Time) (map[int64]OpenAIDotAccountUsage, error) {
	r.calls++
	r.ids = append([]int64(nil), ids...)
	r.now = now
	return r.usage, r.err
}

func TestOpenAIDotUsageBatchSideInterface(t *testing.T) {
	want := OpenAIDotAccountUsage{FiveHour: OpenAIDotWindowUsage{Requests: 2, InputTokens: 12, OutputTokens: 3, CostUSD: 0.75}}
	repo := &dotWindowUsageRepoStub{usage: map[int64]OpenAIDotAccountUsage{7: want, 99: want}}
	svc := &AccountUsageService{usageLogRepo: repo}
	before := time.Now()
	got, err := svc.GetOpenAIDotUsageBatch(context.Background(), []int64{7, 8, 7})
	require.NoError(t, err)
	require.Equal(t, []int64{7, 8}, repo.ids)
	require.Equal(t, 1, repo.calls)
	require.False(t, repo.now.Before(before))
	require.False(t, repo.now.After(time.Now()))
	require.Equal(t, map[int64]OpenAIDotAccountUsage{7: want, 8: {}}, got)
	repo.err = errors.New("fixture query failure")
	got, err = svc.GetOpenAIDotUsageBatch(context.Background(), []int64{7})
	require.ErrorIs(t, err, repo.err)
	require.Nil(t, got)
}

func TestOpenAIDotUsageBatchValidationAndUnavailableRepository(t *testing.T) {
	repo := &dotWindowUsageRepoStub{}
	svc := &AccountUsageService{usageLogRepo: repo}
	for _, ids := range [][]int64{{0}, {-1}, make([]int64, 201)} {
		got, err := svc.GetOpenAIDotUsageBatch(context.Background(), ids)
		require.Error(t, err)
		require.Nil(t, got)
	}
	require.Zero(t, repo.calls)
	got, err := svc.GetOpenAIDotUsageBatch(context.Background(), nil)
	require.NoError(t, err)
	require.Empty(t, got)
	require.NotNil(t, got)
	require.Zero(t, repo.calls)
	got, err = (&AccountUsageService{}).GetOpenAIDotUsageBatch(context.Background(), []int64{7})
	require.Error(t, err)
	require.Nil(t, got)
}
