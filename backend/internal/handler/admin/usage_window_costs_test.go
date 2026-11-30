package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type windowCostRepoStub struct {
	service.UsageLogRepository
	windows []service.UsageCostWindow
	calls   int
	costs   []service.UsageWindowCost
	err     error
}

func (r *windowCostRepoStub) GetWindowCosts(_ context.Context, windows []service.UsageCostWindow) ([]service.UsageWindowCost, error) {
	r.calls++
	r.windows = windows
	return r.costs, r.err
}

func windowCostRequest(t *testing.T, repo service.UsageLogRepository, role string, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if role != "" {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 7})
			c.Set(string(middleware.ContextKeyUserRole), role)
		}
	})
	handler := NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	router.POST("/api/v1/admin/usage/window-costs", handler.WindowCosts)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/admin/usage/window-costs", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

const validWindowCostBody = `{"windows":[{"key":"weekly","account_id":7,"start_at":"2026-11-01T08:00:00.123456+08:00","end_at":"2026-11-01T01:00:00.654321Z"}]}`

func TestUsageWindowCostsExactTimestamps(t *testing.T) {
	repo := &windowCostRepoStub{costs: []service.UsageWindowCost{{Key: "weekly", TotalCost: 12.5}}}
	result := windowCostRequest(t, repo, service.RoleAdmin, validWindowCostBody)
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.JSONEq(t, `{"code":0,"message":"success","data":{"costs":[{"key":"weekly","total_cost":12.5}]}}`, result.Body.String())
	require.Equal(t, 1, repo.calls)
	require.Equal(t, int64(7), repo.windows[0].AccountID)
	require.Equal(t, "2026-11-01T00:00:00.123456Z", repo.windows[0].StartAt.UTC().Format(time.RFC3339Nano))
	require.Equal(t, "2026-11-01T01:00:00.654321Z", repo.windows[0].EndAt.Format(time.RFC3339Nano))
}

func TestUsageWindowCostsRequiresAdmin(t *testing.T) {
	for _, tc := range []struct {
		role   string
		status int
	}{{"", 401}, {"user", 403}, {"admin", 200}} {
		t.Run(tc.role, func(t *testing.T) {
			repo := &windowCostRepoStub{costs: []service.UsageWindowCost{{Key: "weekly"}}}
			result := windowCostRequest(t, repo, tc.role, validWindowCostBody)
			require.Equal(t, tc.status, result.Code)
			if tc.status != 200 {
				require.Zero(t, repo.calls)
			}
		})
	}
}

func TestUsageWindowCostsRejectsInvalidRequests(t *testing.T) {
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(validWindowCostBody), &body))
	windows, ok := body["windows"].([]any)
	require.True(t, ok)
	require.Len(t, windows, 1)
	window, ok := windows[0].(map[string]any)
	require.True(t, ok)
	requests := []string{
		"{}", `{"windows":[]}`, "null", "[]", validWindowCostBody + "{}",
		strings.Replace(validWindowCostBody, `"account_id":7`, `"account_id":0`, 1),
		strings.Replace(validWindowCostBody, `"account_id":7`, `"account_id":-1`, 1),
		strings.Replace(validWindowCostBody, `"account_id":7`, `"account_id":1.5`, 1),
		strings.Replace(validWindowCostBody, `"account_id":7`, `"account_id":9223372036854775808`, 1),
		strings.Replace(validWindowCostBody, `"weekly"`, `""`, 1),
		strings.Replace(validWindowCostBody, `"weekly"`, `" weekly "`, 1),
		strings.Replace(validWindowCostBody, `"weekly"`, `"`+strings.Repeat("a", 129)+`"`, 1),
		strings.Replace(validWindowCostBody, `"account_id":7`, `"account_id":7,"extra":1`, 1),
	}
	for _, value := range []string{"2026-11-01", "2026-11-01T01:00:00", "2026-11-01T1:00:00Z", "2026-11-01T01:00:00,1Z", "2026-11-01T01:00:00+24:00", "2026-11-01T01:00:00+00:60", "2026-02-30T01:00:00Z", "2026-11-01T01:00:00.1234567891Z", "2026-12-05T01:00:00Z", "2026-10-31T01:00:00Z"} {
		requests = append(requests, strings.Replace(validWindowCostBody, "2026-11-01T01:00:00.654321Z", value, 1))
	}
	for _, count := range []int{2, 201} {
		windows := make([]any, count)
		for i := range windows {
			windows[i] = window
		}
		raw, err := json.Marshal(map[string]any{"windows": windows})
		require.NoError(t, err)
		requests = append(requests, string(raw))
	}
	requests = append(requests, string(bytes.Repeat([]byte(" "), 128*1024))+validWindowCostBody)
	for _, request := range requests {
		repo := &windowCostRepoStub{}
		result := windowCostRequest(t, repo, service.RoleAdmin, request)
		require.Equal(t, http.StatusBadRequest, result.Code)
		require.Zero(t, repo.calls)
	}
}

func TestUsageWindowCostsFailsAtomically(t *testing.T) {
	for _, costs := range [][]service.UsageWindowCost{nil, {{Key: "wrong", TotalCost: 1}}, {{Key: "weekly", TotalCost: -1}}, {{Key: "weekly", TotalCost: math.NaN()}}, {{Key: "weekly", TotalCost: math.Inf(1)}}} {
		repo := &windowCostRepoStub{costs: costs}
		result := windowCostRequest(t, repo, service.RoleAdmin, validWindowCostBody)
		require.Equal(t, http.StatusInternalServerError, result.Code)
		require.NotContains(t, result.Body.String(), "total_cost")
	}
	repo := &windowCostRepoStub{costs: []service.UsageWindowCost{{Key: "weekly", TotalCost: 1}}, err: errors.New("synthetic database failure")}
	result := windowCostRequest(t, repo, service.RoleAdmin, validWindowCostBody)
	require.Equal(t, http.StatusInternalServerError, result.Code)
	require.NotContains(t, result.Body.String(), "synthetic")
	require.NotContains(t, result.Body.String(), "total_cost")
	result = windowCostRequest(t, &adminUsageRepoCapture{}, service.RoleAdmin, validWindowCostBody)
	require.Equal(t, http.StatusNotImplemented, result.Code)
}

func TestUsageWindowCostsAcceptsMaximumBatchAndPointWindow(t *testing.T) {
	windows := make([]map[string]any, service.MaxUsageCostWindows)
	costs := make([]service.UsageWindowCost, len(windows))
	for i := range windows {
		key := fmt.Sprintf("window-%d", i)
		windows[i] = map[string]any{"key": key, "account_id": i + 1, "start_at": "2026-11-01T00:00:00.123456789Z", "end_at": "2026-11-01T00:00:00.123456789Z"}
		costs[i] = service.UsageWindowCost{Key: key}
	}
	body, err := json.Marshal(map[string]any{"windows": windows})
	require.NoError(t, err)
	repo := &windowCostRepoStub{costs: costs}
	result := windowCostRequest(t, repo, service.RoleAdmin, string(body))
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.Equal(t, 1, repo.calls)
	require.Len(t, repo.windows, 200)
	require.Equal(t, 123456789, repo.windows[0].StartAt.Nanosecond())
}
