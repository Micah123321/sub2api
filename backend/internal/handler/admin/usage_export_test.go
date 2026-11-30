package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type adminUsageExportRepo struct {
	service.UsageLogRepository
	calls   int
	query   service.UsageExportQuery
	filters usagestats.UsageLogFilters
}

func (r *adminUsageExportRepo) ExportUsageLogs(ctx context.Context, query service.UsageExportQuery, filters usagestats.UsageLogFilters) (*service.UsageExportBatch, error) {
	r.calls++
	r.query = query
	r.filters = filters
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	timestamp := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if query.After != nil {
		return &service.UsageExportBatch{Items: []service.UsageLog{}, HighWaterID: query.HighWaterID}, nil
	}
	total := int64(2)
	return &service.UsageExportBatch{Items: []service.UsageLog{{ID: 8, Model: "model", CreatedAt: timestamp}}, HighWaterID: 9, Total: &total, HasMore: true, Last: service.UsageExportPosition{ID: 8, CreatedAt: timestamp, Model: "model"}}, nil
}

func newAdminUsageExportRouter(repo service.UsageLogRepository) *gin.Engine {
	gin.SetMode(gin.TestMode)
	handler := NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	router := gin.New()
	router.GET("/admin/usage/export", handler.Export)
	return router
}

func exportRequest(router *gin.Engine, query string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/usage/export"+query, nil))
	return rec
}

func usageExportNextCursor(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Data struct {
			NextCursor string `json:"next_cursor"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.NotEmpty(t, body.Data.NextCursor)
	return body.Data.NextCursor
}

func TestAdminUsageExportReusesFiltersAndContinuesWithoutTotal(t *testing.T) {
	repo := &adminUsageExportRepo{}
	router := newAdminUsageExportRouter(repo)
	query := "?user_id=7&api_key_id=8&account_id=9&group_id=10&model=requested&request_id=req&request_type=ws_v2&stream=bad&native_compaction_v2=false&billing_type=1&billing_mode=image&upstream_model_mismatch=false&start_date=2026-11-01&end_date=2026-11-02&timezone=UTC&sort_by=model&sort_order=ASC&page_size=2"
	first := exportRequest(router, query)
	require.Equal(t, http.StatusOK, first.Code)
	require.EqualValues(t, 7, repo.filters.UserID)
	require.EqualValues(t, 8, repo.filters.APIKeyID)
	require.EqualValues(t, 9, repo.filters.AccountID)
	require.EqualValues(t, 10, repo.filters.GroupID)
	require.Equal(t, "req", repo.filters.RequestID)
	require.Equal(t, "requested", repo.filters.Model)
	require.Equal(t, usagestats.ModelSourceRequested, repo.filters.ModelFilterSource)
	require.EqualValues(t, service.RequestTypeWSV2, *repo.filters.RequestType)
	require.Nil(t, repo.filters.Stream)
	require.NotNil(t, repo.filters.NativeCompactionV2)
	require.False(t, *repo.filters.NativeCompactionV2)
	require.EqualValues(t, 1, *repo.filters.BillingType)
	require.Equal(t, "image", repo.filters.BillingMode)
	require.False(t, *repo.filters.UpstreamModelMismatch)
	require.Equal(t, "2026-11-03", repo.filters.EndTime.Format("2006-01-02"))
	require.Equal(t, "model", repo.query.SortBy)
	require.Equal(t, "asc", repo.query.SortOrder)
	require.Contains(t, first.Body.String(), `"total":2`)
	cursor := usageExportNextCursor(t, first)
	second := exportRequest(router, query+"&cursor="+url.QueryEscape(cursor))
	require.Equal(t, http.StatusOK, second.Code)
	require.NotContains(t, second.Body.String(), `"total"`)
	require.Contains(t, second.Body.String(), `"next_cursor":""`)
	require.EqualValues(t, 9, repo.query.HighWaterID)
	require.EqualValues(t, 8, repo.query.After.ID)
	require.Equal(t, "model", repo.query.After.Model)
	require.Equal(t, 2, repo.calls)
}

func TestAdminUsageExportRejectsChangedFiltersSortAndMalformedCursors(t *testing.T) {
	repo := &adminUsageExportRepo{}
	router := newAdminUsageExportRouter(repo)
	cursor := usageExportNextCursor(t, exportRequest(router, "?model=alpha&sort_by=created_at&sort_order=desc"))
	for _, query := range []string{
		"?model=beta&sort_by=created_at&sort_order=desc&cursor=" + cursor,
		"?model=alpha&sort_by=model&sort_order=desc&cursor=" + cursor,
		"?model=alpha&sort_by=created_at&sort_order=asc&cursor=" + cursor,
		"?cursor=invalid!",
		"?cursor=" + base64.RawURLEncoding.EncodeToString([]byte(`{"v":1}`)),
	} {
		rec := exportRequest(router, query)
		require.Equal(t, http.StatusBadRequest, rec.Code, query)
	}
	require.Equal(t, 1, repo.calls)
}

func TestAdminUsageExportRequiresPresentModelKeyInCursor(t *testing.T) {
	for _, order := range []string{"asc", "desc"} {
		t.Run(order, func(t *testing.T) {
			repo := &adminUsageExportRepo{}
			router := newAdminUsageExportRouter(repo)
			query := "?sort_by=model&sort_order=" + order
			cursor := usageExportNextCursor(t, exportRequest(router, query))
			raw, err := base64.RawURLEncoding.DecodeString(cursor)
			require.NoError(t, err)
			var payload map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw, &payload))
			var after map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(payload["after"], &after))
			for _, model := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`123`)} {
				if model == nil {
					delete(after, "model")
				} else {
					after["model"] = model
				}
				payload["after"], err = json.Marshal(after)
				require.NoError(t, err)
				encoded, err := json.Marshal(payload)
				require.NoError(t, err)
				rec := exportRequest(router, query+"&cursor="+base64.RawURLEncoding.EncodeToString(encoded))
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Equal(t, 1, repo.calls, "invalid cursor must not reach the repository")
			}
			after["model"] = json.RawMessage(`""`)
			payload["after"], err = json.Marshal(after)
			require.NoError(t, err)
			encoded, err := json.Marshal(payload)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, exportRequest(router, query+"&cursor="+base64.RawURLEncoding.EncodeToString(encoded)).Code)
			require.Equal(t, 2, repo.calls)
			require.Empty(t, repo.query.After.Model)
		})
	}
}

func TestAdminUsageExportValidatesParametersBeforeRepository(t *testing.T) {
	for _, query := range []string{"?page_size=0", "?page_size=1001", "?page_size=bad", "?user_id=bad", "?api_key_id=bad", "?account_id=bad", "?group_id=bad", "?request_type=bad", "?stream=bad", "?native_compaction_v2=bad", "?billing_type=bad", "?upstream_model_mismatch=bad", "?start_date=bad", "?end_date=bad"} {
		repo := &adminUsageExportRepo{}
		rec := exportRequest(newAdminUsageExportRouter(repo), query)
		require.Equal(t, http.StatusBadRequest, rec.Code, query)
		require.Zero(t, repo.calls)
	}
}

func TestAdminUsageExportNormalizesUnknownSortLikeList(t *testing.T) {
	repo := &adminUsageExportRepo{}
	rec := exportRequest(newAdminUsageExportRouter(repo), "?sort_by="+url.QueryEscape("model; DROP TABLE usage_logs")+"&sort_order=invalid")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "id", repo.query.SortBy)
	require.Equal(t, "desc", repo.query.SortOrder)
}

func TestUsageExportPropagatesRequestCancellation(t *testing.T) {
	repo := &adminUsageExportRepo{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := service.NewUsageService(repo, nil, nil, nil).ExportWithFilters(ctx, service.UsageExportParams{}, usagestats.UsageLogFilters{})
	require.ErrorIs(t, err, context.Canceled)
}

func TestUsageExportNarrowInterfaceDoesNotRequireExistingMocksToChange(t *testing.T) {
	router := newAdminUsageExportRouter(&adminUsageRepoCapture{})
	rec := exportRequest(router, "")
	require.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestAdminUsageExportBindsNativeCompactionV2ToCursor(t *testing.T) {
	for _, value := range []string{"true", "false"} {
		t.Run(value, func(t *testing.T) {
			repo := &adminUsageExportRepo{}
			router := newAdminUsageExportRouter(repo)
			query := "?native_compaction_v2=" + value
			cursor := usageExportNextCursor(t, exportRequest(router, query))
			require.NotNil(t, repo.filters.NativeCompactionV2)
			require.Equal(t, value == "true", *repo.filters.NativeCompactionV2)
			require.Equal(t, http.StatusOK, exportRequest(router, query+"&cursor="+cursor).Code)
			other := "true"
			if value == "true" {
				other = "false"
			}
			require.Equal(t, http.StatusBadRequest, exportRequest(router, "?native_compaction_v2="+other+"&cursor="+cursor).Code)
			require.Equal(t, http.StatusBadRequest, exportRequest(router, "?cursor="+cursor).Code)
			require.Equal(t, 2, repo.calls)
		})
	}
}
