//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type batchQuotaHandlerRepo struct {
	service.UserPlatformQuotaRepository
	ids     []int64
	calls   int
	records []service.UserPlatformQuotaRecord
	err     error
}

func (r *batchQuotaHandlerRepo) ListByUsers(_ context.Context, ids []int64) ([]service.UserPlatformQuotaRecord, error) {
	r.calls++
	r.ids = append([]int64(nil), ids...)
	return r.records, r.err
}

func callBatchQuotaHandler(repo service.UserPlatformQuotaRepository, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/platform-quotas/batch", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	(&UserHandler{userPlatformQuotaRepo: repo}).GetUsersPlatformQuotasBatch(c)
	return w
}

func TestGetUsersPlatformQuotasBatch_DeduplicatesAndLazyZeros(t *testing.T) {
	expired := time.Now().UTC().Add(-60 * 24 * time.Hour)
	limit := 12.5
	repo := &batchQuotaHandlerRepo{records: []service.UserPlatformQuotaRecord{
		{UserID: 7, Platform: "openai", DailyLimitUSD: &limit, DailyUsageUSD: 4, WeeklyUsageUSD: 5, MonthlyUsageUSD: 6,
			DailyWindowStart: &expired, WeeklyWindowStart: &expired, MonthlyWindowStart: &expired},
		{UserID: 7, Platform: "anthropic"},
		{UserID: 999, Platform: "gemini"},
	}}
	w := callBatchQuotaHandler(repo, `{"user_ids":[7,8,7]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, repo.calls)
	require.Equal(t, []int64{7, 8}, repo.ids)
	var body struct {
		Data struct {
			Quotas map[string][]map[string]any `json:"platform_quotas_by_user_id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Data.Quotas, 2)
	require.NotNil(t, body.Data.Quotas["8"])
	require.Empty(t, body.Data.Quotas["8"])
	require.Len(t, body.Data.Quotas["7"], 2)
	quota := body.Data.Quotas["7"][0]
	require.Equal(t, limit, quota["daily_limit_usd"])
	for _, window := range []string{"daily", "weekly", "monthly"} {
		require.Equal(t, float64(0), quota[window+"_usage_usd"])
		require.Nil(t, quota[window+"_window_resets_at"])
		require.Equal(t, expired.Format(time.RFC3339), quota[window+"_window_start"])
	}
	require.Equal(t, float64(4), repo.records[0].DailyUsageUSD)
}

func TestGetUsersPlatformQuotasBatch_RejectsInvalidIDs(t *testing.T) {
	for _, body := range []string{
		`{}`, `{"user_ids":null}`, `{"user_ids":[0]}`, `{"user_ids":[-1]}`,
		`{"user_ids":[1.5]}`, `{"user_ids":["1"]}`, `{"user_ids":[null]}`,
		`{"user_ids":[9223372036854775808]}`, `{"user_ids":1}`, `{`,
	} {
		t.Run(body, func(t *testing.T) {
			repo := &batchQuotaHandlerRepo{}
			w := callBatchQuotaHandler(repo, body)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Zero(t, repo.calls)
		})
	}
}

func TestGetUsersPlatformQuotasBatch_OriginalLengthLimitMatchesPagination(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/?page_size=1000", nil)
	_, maxPageSize := response.ParsePagination(c)
	require.Equal(t, maxPageSize, maxPlatformQuotaBatchUserIDs)
	for _, count := range []int{maxPageSize, maxPageSize + 1} {
		ids := make([]int64, count)
		for i := range ids {
			ids[i] = 7
		}
		payload, err := json.Marshal(map[string]any{"user_ids": ids})
		require.NoError(t, err)
		repo := &batchQuotaHandlerRepo{}
		w := callBatchQuotaHandler(repo, string(payload))
		if count == maxPageSize {
			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, []int64{7}, repo.ids)
			require.Equal(t, 1, repo.calls)
		} else {
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Zero(t, repo.calls)
		}
	}
}

func TestGetUsersPlatformQuotasBatch_EmptyAndFailures(t *testing.T) {
	repo := &batchQuotaHandlerRepo{}
	w := callBatchQuotaHandler(repo, `{"user_ids":[]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"platform_quotas_by_user_id":{}`)
	require.Zero(t, repo.calls)

	repo.err = errors.New("query failed")
	w = callBatchQuotaHandler(repo, `{"user_ids":[7]}`)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.Equal(t, 1, repo.calls)
	// A missing batch capability must fail instead of issuing per-user queries.
	for _, unsupported := range []service.UserPlatformQuotaRepository{nil, &fakeQuotaRepoForAdmin{}} {
		w = callBatchQuotaHandler(unsupported, `{"user_ids":[7]}`)
		require.Equal(t, http.StatusInternalServerError, w.Code)
	}
}
