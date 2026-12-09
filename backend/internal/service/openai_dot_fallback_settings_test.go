//go:build unit

package service

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAIDotFallbackSettingsDefaultsAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	repo := &plusUsageSchedulerSettingRepo{forwardedIPMigrationRepoStub{values: map[string]string{}}}
	svc := NewSettingService(repo, &config.Config{})

	settings, err := svc.GetAllSettings(ctx)
	require.NoError(t, err)
	require.False(t, settings.OpenAIDotFallbackEnabled)
	require.NoError(t, svc.InitializeDefaultSettings(ctx))
	require.Equal(t, "false", repo.values[SettingKeyOpenAIDotFallbackEnabled])

	for _, enabled := range []bool{true, false} {
		settings, err = svc.GetAllSettings(ctx)
		require.NoError(t, err)
		settings.OpenAIDotFallbackEnabled = enabled
		require.NoError(t, svc.UpdateSettings(ctx, settings))
		require.Equal(t, strconv.FormatBool(enabled), repo.values[SettingKeyOpenAIDotFallbackEnabled])
		settings, err = svc.GetAllSettings(ctx)
		require.NoError(t, err)
		require.Equal(t, enabled, settings.OpenAIDotFallbackEnabled)
		require.False(t, settings.OpenAIPlusUsageSchedulerEnabled)
		require.False(t, settings.OpenAIAdvancedSchedulerEnabled)
		require.NoError(t, svc.InitializeDefaultSettings(ctx))
		require.Equal(t, strconv.FormatBool(enabled), repo.values[SettingKeyOpenAIDotFallbackEnabled])
	}
}

func TestOpenAIDotFallbackSettingsOmittingPreservesStoredValues(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(strconv.FormatBool(enabled), func(t *testing.T) {
			ctx := context.Background()
			preserved := map[string]string{
				SettingKeyOpenAIDotFallbackEnabled:        strconv.FormatBool(enabled),
				SettingKeySMTPHost:                        "smtp.fixture.invalid",
				SettingKeyDefaultConcurrency:              "9",
				SettingKeyOpenAIPlusUsageSchedulerEnabled: "true",
				openAIAdvancedSchedulerSettingKey:         "true",
			}
			repo := &plusUsageSchedulerSettingRepo{forwardedIPMigrationRepoStub{values: map[string]string{}}}
			omitted := make(OmittedSettingKeys, len(preserved))
			for key, value := range preserved {
				repo.values[key] = value
				omitted[key] = struct{}{}
			}
			svc := NewSettingService(repo, &config.Config{})
			settings, err := svc.GetAllSettings(ctx)
			require.NoError(t, err)
			settings.OpenAIDotFallbackEnabled = !enabled
			settings.SMTPHost = ""
			settings.DefaultConcurrency = 0
			settings.OpenAIPlusUsageSchedulerEnabled = false
			settings.OpenAIAdvancedSchedulerEnabled = false
			settings.SiteName = "updated fixture"

			require.NoError(t, svc.UpdateSettingsOmitting(ctx, settings, omitted))
			for key, value := range preserved {
				require.Equal(t, value, repo.values[key], key)
				require.NotContains(t, repo.updates, key)
			}
			require.Equal(t, "updated fixture", repo.values[SettingKeySiteName])
			stored, err := svc.GetAllSettings(ctx)
			require.NoError(t, err)
			require.Equal(t, enabled, stored.OpenAIDotFallbackEnabled)
		})
	}
}

func TestOpenAIDotFallbackSettingsExcludedFromPublicSettings(t *testing.T) {
	repo := &plusUsageSchedulerSettingRepo{forwardedIPMigrationRepoStub{values: map[string]string{
		SettingKeyOpenAIDotFallbackEnabled: "true",
	}}}
	svc := NewSettingService(repo, &config.Config{})
	public, err := svc.GetPublicSettings(context.Background())
	require.NoError(t, err)
	injected, err := svc.GetPublicSettingsForInjection(context.Background())
	require.NoError(t, err)
	for name, value := range map[string]any{"public": public, "injection": injected} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(value)
			require.NoError(t, err)
			require.NotContains(t, string(raw), SettingKeyOpenAIDotFallbackEnabled)
			require.NotContains(t, string(raw), "OpenAIDotFallbackEnabled")
		})
	}
}
