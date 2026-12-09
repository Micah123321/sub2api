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

func TestOpenAIDotFallbackSettingsHandlerPartialRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	preserved := map[string]string{
		service.SettingKeySiteName:                          "Dot fixture gateway",
		service.SettingKeySMTPHost:                          "smtp.fixture.invalid",
		service.SettingKeySMTPFrom:                          "noreply@fixture.invalid",
		service.SettingKeyRegistrationEnabled:               "false",
		service.SettingKeyDefaultConcurrency:                "9",
		service.SettingKeySessionBindingEnabled:             "true",
		service.SettingKeyStepUpEnabled:                     "true",
		service.SettingKeyOpenAIPlusUsageSchedulerEnabled:   "true",
		"openai_advanced_scheduler_enabled":                 "true",
		service.SettingKeyAuthSourceDefaultEmailBalance:     "9.50000000",
		service.SettingKeyAuthSourceDefaultEmailConcurrency: "8",
	}
	repo := &settingHandlerRepoStub{values: map[string]string{}}
	for key, value := range preserved {
		repo.values[key] = value
	}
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
	require.Contains(t, data, service.SettingKeyOpenAIDotFallbackEnabled)
	require.Equal(t, false, data[service.SettingKeyOpenAIDotFallbackEnabled])
	for _, tc := range []struct {
		name    string
		body    string
		enabled bool
	}{
		{"enable", `{"openai_dot_fallback_enabled":true}`, true},
		{"omit while enabled", `{"site_subtitle":"unrelated edit"}`, true},
		{"disable", `{"openai_dot_fallback_enabled":false}`, false},
		{"omit while disabled", `{"site_subtitle":"another edit"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated := request(t, http.MethodPut, tc.body)
			require.Equal(t, strconv.FormatBool(tc.enabled), repo.values[service.SettingKeyOpenAIDotFallbackEnabled])
			for key, value := range preserved {
				require.Equal(t, value, repo.values[key], key)
			}
			for _, payload := range []map[string]any{updated, request(t, http.MethodGet, "")} {
				require.Equal(t, tc.enabled, payload[service.SettingKeyOpenAIDotFallbackEnabled])
				for key, value := range map[string]any{
					"site_name":                             "Dot fixture gateway",
					"smtp_host":                             "smtp.fixture.invalid",
					"smtp_from_email":                       "noreply@fixture.invalid",
					"registration_enabled":                  false,
					"default_concurrency":                   float64(9),
					"session_binding_enabled":               true,
					"step_up_enabled":                       true,
					"openai_plus_usage_scheduler_enabled":   true,
					"openai_advanced_scheduler_enabled":     true,
					"auth_source_default_email_balance":     9.5,
					"auth_source_default_email_concurrency": float64(8),
				} {
					require.Equal(t, value, payload[key], key)
				}
			}
		})
	}
}

func TestOpenAIDotFallbackSettingsAuditChanged(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before bool
		after  bool
	}{
		{"enable", false, true},
		{"disable", true, false},
		{"keep enabled", true, true},
		{"keep disabled", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := diffSettings(
				&service.SystemSettings{OpenAIDotFallbackEnabled: tc.before},
				&service.SystemSettings{OpenAIDotFallbackEnabled: tc.after},
				nil, nil, UpdateSettingsRequest{},
			)
			if tc.before != tc.after {
				require.Equal(t, []string{service.SettingKeyOpenAIDotFallbackEnabled}, changed)
			} else {
				require.Empty(t, changed)
			}
		})
	}
}

func TestOpenAIDotFallbackSettingsExcludedFromPublicDTO(t *testing.T) {
	raw, err := json.Marshal(dto.PublicSettings{})
	require.NoError(t, err)
	require.NotContains(t, string(raw), service.SettingKeyOpenAIDotFallbackEnabled)
	require.NotContains(t, string(raw), "OpenAIDotFallbackEnabled")
}
