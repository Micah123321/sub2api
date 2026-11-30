package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSettingHandler_PlusUsageSchedulerRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &settingHandlerRepoStub{values: map[string]string{}}
	svc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
	handler := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)
	request := func(t *testing.T, method, body string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(method, "/api/v1/admin/settings", bytes.NewBufferString(body))
		c.Request.Header.Set("Content-Type", "application/json")
		if method == http.MethodPut {
			handler.UpdateSettings(c)
		} else {
			handler.GetSettings(c)
		}
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp response.Response
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		data, ok := resp.Data.(map[string]any)
		require.True(t, ok)
		return data
	}

	data := request(t, http.MethodGet, "")
	require.Contains(t, data, service.SettingKeyOpenAIPlusUsageSchedulerEnabled)
	require.Equal(t, false, data[service.SettingKeyOpenAIPlusUsageSchedulerEnabled])
	for _, tc := range []struct {
		name     string
		body     string
		enabled  bool
		advanced bool
	}{
		{"enable independently", `{"openai_plus_usage_scheduler_enabled":true}`, true, false},
		{"omit while enabled", `{"site_name":"renamed"}`, true, false},
		{"enable advanced", `{"openai_advanced_scheduler_enabled":true}`, true, true},
		{"explicitly disable", `{"openai_plus_usage_scheduler_enabled":false}`, false, true},
		{"omit while disabled", `{"openai_advanced_scheduler_enabled":false}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := request(t, http.MethodPut, tc.body)
			require.Equal(t, tc.enabled, data[service.SettingKeyOpenAIPlusUsageSchedulerEnabled])
			require.Equal(t, tc.advanced, data["openai_advanced_scheduler_enabled"])
			require.Equal(t, strconv.FormatBool(tc.enabled), repo.values[service.SettingKeyOpenAIPlusUsageSchedulerEnabled])
			data = request(t, http.MethodGet, "")
			require.Equal(t, tc.enabled, data[service.SettingKeyOpenAIPlusUsageSchedulerEnabled])
			require.Equal(t, tc.advanced, data["openai_advanced_scheduler_enabled"])
		})
	}
}

func TestDiffSettings_PlusUsageScheduler(t *testing.T) {
	for _, tc := range []struct {
		before bool
		after  bool
	}{{false, true}, {true, false}, {true, true}, {false, false}} {
		changed := diffSettings(
			&service.SystemSettings{OpenAIPlusUsageSchedulerEnabled: tc.before},
			&service.SystemSettings{OpenAIPlusUsageSchedulerEnabled: tc.after},
			nil, nil, UpdateSettingsRequest{},
		)
		if tc.before != tc.after {
			require.Equal(t, []string{service.SettingKeyOpenAIPlusUsageSchedulerEnabled}, changed)
		} else {
			require.Empty(t, changed)
		}
	}
}

func TestSettingHandler_PlusUsageSchedulerExcludedFromPublicDTO(t *testing.T) {
	raw, err := json.Marshal(dto.PublicSettings{})
	require.NoError(t, err)
	require.NotContains(t, string(raw), service.SettingKeyOpenAIPlusUsageSchedulerEnabled)
}
