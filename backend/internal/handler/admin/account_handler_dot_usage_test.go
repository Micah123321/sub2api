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

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type dotUsageHandlerRepoStub struct {
	service.UsageLogRepository
	ids   []int64
	calls int
	err   error
}

func (r *dotUsageHandlerRepoStub) GetOpenAIDotWindowUsage(_ context.Context, ids []int64, _ time.Time) (map[int64]service.OpenAIDotAccountUsage, error) {
	r.calls++
	r.ids = append([]int64(nil), ids...)
	return map[int64]service.OpenAIDotAccountUsage{
		7: {FiveHour: service.OpenAIDotWindowUsage{Requests: 2, InputTokens: 24, OutputTokens: 6, CostUSD: 0.75}, SevenDay: service.OpenAIDotWindowUsage{Requests: 3, InputTokens: 36, OutputTokens: 9, CostUSD: 1.25}},
	}, r.err
}

func callDotUsageHandler(t *testing.T, repo *dotUsageHandlerRepoStub, body string) *httptest.ResponseRecorder {
	t.Helper()
	svc := service.NewAccountUsageService(nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := &AccountHandler{accountUsageService: svc}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/admin/accounts/dot-usage", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h.GetDotUsageBatch(c)
	return rec
}

func TestAccountHandlerGetDotUsageBatch(t *testing.T) {
	repo := &dotUsageHandlerRepoStub{}
	rec := callDotUsageHandler(t, repo, `{"account_ids":[7,8,7]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []int64{7, 8}, repo.ids)
	require.Equal(t, 1, repo.calls)
	require.JSONEq(t, `{"code":0,"message":"success","data":{"accounts":{"7":{"five_hour":{"requests":2,"input_tokens":24,"output_tokens":6,"total_tokens":0,"unclassified_requests":0,"cost_usd":0.75},"seven_day":{"requests":3,"input_tokens":36,"output_tokens":9,"total_tokens":0,"unclassified_requests":0,"cost_usd":1.25}},"8":{"five_hour":{"requests":0,"input_tokens":0,"output_tokens":0,"total_tokens":0,"unclassified_requests":0,"cost_usd":0},"seven_day":{"requests":0,"input_tokens":0,"output_tokens":0,"total_tokens":0,"unclassified_requests":0,"cost_usd":0}}},"history_complete":false}}`, rec.Body.String())
}

func TestAccountHandlerGetDotUsageBatchValidation(t *testing.T) {
	tooMany, err := json.Marshal(map[string]any{"account_ids": make([]int64, 201)})
	require.NoError(t, err)
	for _, body := range []string{
		`{}`, `null`, `{"account_ids":null}`, `{"account_ids":[0]}`,
		`{"account_ids":[7,-1]}`, `{"account_ids":[1.5]}`,
		`{"account_ids":["7"]}`, `{"account_ids":[9223372036854775808]}`,
		`{"account_ids":`, string(tooMany),
	} {
		t.Run(body, func(t *testing.T) {
			repo := &dotUsageHandlerRepoStub{}
			rec := callDotUsageHandler(t, repo, body)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Zero(t, repo.calls)
		})
	}
}

func TestAccountHandlerGetDotUsageBatchBoundary(t *testing.T) {
	repo := &dotUsageHandlerRepoStub{}
	rec := callDotUsageHandler(t, repo, `{"account_ids":[]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Zero(t, repo.calls)
	require.JSONEq(t, `{"code":0,"message":"success","data":{"accounts":{},"history_complete":false}}`, rec.Body.String())
	ids := make([]int64, 200)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	body, err := json.Marshal(map[string]any{"account_ids": ids})
	require.NoError(t, err)
	rec = callDotUsageHandler(t, repo, string(body))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, repo.ids, 200)
	ids = append(ids, ids[0])
	body, err = json.Marshal(map[string]any{"account_ids": ids})
	require.NoError(t, err)
	rec = callDotUsageHandler(t, repo, string(body))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, 1, repo.calls)
}

func TestAccountHandlerGetDotUsageBatchDoesNotReturnZeroOnFailure(t *testing.T) {
	repo := &dotUsageHandlerRepoStub{err: errors.New("fixture database failure")}
	rec := callDotUsageHandler(t, repo, `{"account_ids":[7,8]}`)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.NotContains(t, rec.Body.String(), "five_hour")
	require.NotContains(t, rec.Body.String(), "accounts")
}
