//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type openAIQuotaAtomicRefreshStub struct {
	*openAIQuotaWorkflowStub
	result *service.OpenAIQuotaRefreshResult
	err    error
	calls  int
}

func (s *openAIQuotaAtomicRefreshStub) RefreshQuota(context.Context, int64) (*service.OpenAIQuotaRefreshResult, error) {
	s.calls++
	return s.result, s.err
}

func TestOpenAIRefreshQuotaAtomicContract(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result *service.OpenAIQuotaRefreshResult
		err    error
		status int
	}{
		{name: "complete", result: &service.OpenAIQuotaRefreshResult{OpenAIQuotaUsage: service.OpenAIQuotaUsage{FetchedAt: 123}, CachePersisted: true, CreditsCachePersisted: true, UsageSnapshotPersisted: true, RateLimitCleared: true}, status: http.StatusOK},
		{name: "stale", result: &service.OpenAIQuotaRefreshResult{OpenAIQuotaUsage: service.OpenAIQuotaUsage{FetchedAt: 123}, WarningCode: "OPENAI_QUOTA_REFRESH_STALE"}, status: http.StatusOK},
		{name: "partial", result: &service.OpenAIQuotaRefreshResult{OpenAIQuotaUsage: service.OpenAIQuotaUsage{FetchedAt: 123}, CreditsCachePersisted: true, WarningCode: "OPENAI_QUOTA_REFRESH_USAGE_INCOMPLETE"}, status: http.StatusOK},
		{name: "upstream failure", err: errors.New("fixture upstream failed"), status: http.StatusInternalServerError},
		{name: "empty result", status: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quota := &openAIQuotaAtomicRefreshStub{openAIQuotaWorkflowStub: &openAIQuotaWorkflowStub{}, result: tc.result, err: tc.err}
			recoverer := &openAIAccountStateRecovererStub{}
			handler := &OpenAIOAuthHandler{quotaService: quota, rateLimitService: recoverer}
			gin.SetMode(gin.TestMode)
			router := gin.New()
			router.POST("/api/v1/admin/openai/accounts/:id/quota/refresh", handler.RefreshQuota)
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/admin/openai/accounts/42/quota/refresh", nil))
			require.Equal(t, tc.status, recorder.Code)
			require.Equal(t, 1, quota.calls)
			require.Zero(t, quota.queryCalls)
			require.Zero(t, quota.cacheCalls)
			require.Zero(t, quota.creditsCacheCalls)
			require.Zero(t, quota.resetCalls)
			require.Zero(t, recoverer.calls, "manual refresh must not invoke broad state recovery")
			if tc.status != http.StatusOK {
				return
			}
			var response struct {
				Data map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
			require.Equal(t, float64(123), response.Data["fetched_at"])
			require.Equal(t, tc.result.CachePersisted, response.Data["cache_persisted"])
			require.Equal(t, tc.result.CreditsCachePersisted, response.Data["credits_cache_persisted"])
			require.Equal(t, tc.result.UsageSnapshotPersisted, response.Data["usage_snapshot_persisted"])
			require.Equal(t, tc.result.RateLimitCleared, response.Data["rate_limit_cleared"])
			if tc.result.WarningCode != "" {
				require.Equal(t, tc.result.WarningCode, response.Data["warning_code"])
			}
		})
	}
}
