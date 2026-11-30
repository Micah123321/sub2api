//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type plusUsageSchedulerSettingRepo struct {
	forwardedIPMigrationRepoStub
}

func (r *plusUsageSchedulerSettingRepo) GetAll(context.Context) (map[string]string, error) {
	values := make(map[string]string, len(r.values))
	for key, value := range r.values {
		values[key] = value
	}
	return values, nil
}

func TestSettingService_PlusUsageSchedulerDefaults(t *testing.T) {
	ctx := context.Background()
	repo := &plusUsageSchedulerSettingRepo{forwardedIPMigrationRepoStub{values: map[string]string{}}}
	svc := NewSettingService(repo, &config.Config{})
	settings, err := svc.GetAllSettings(ctx)
	require.NoError(t, err)
	require.False(t, settings.OpenAIPlusUsageSchedulerEnabled)
	require.NoError(t, svc.InitializeDefaultSettings(ctx))
	require.Equal(t, "false", repo.values[SettingKeyOpenAIPlusUsageSchedulerEnabled])

	for _, advanced := range []bool{false, true} {
		for _, raw := range []string{"", "false", "true", "invalid"} {
			repo.values[openAIAdvancedSchedulerSettingKey] = strconv.FormatBool(advanced)
			repo.values[SettingKeyOpenAIPlusUsageSchedulerEnabled] = raw
			settings, err = svc.GetAllSettings(ctx)
			require.NoError(t, err)
			require.Equal(t, raw == "true", settings.OpenAIPlusUsageSchedulerEnabled)
			require.Equal(t, advanced, settings.OpenAIAdvancedSchedulerEnabled)
		}
	}

	repo.values[SettingKeyOpenAIPlusUsageSchedulerEnabled] = "true"
	require.NoError(t, svc.InitializeDefaultSettings(ctx))
	require.Equal(t, "true", repo.values[SettingKeyOpenAIPlusUsageSchedulerEnabled])
}

func TestSettingService_PlusUsageSchedulerRoundTripAndRuntimeCache(t *testing.T) {
	previous, _ := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
	t.Cleanup(func() {
		openAIAdvancedSchedulerSettingSF.Forget(openAIAdvancedSchedulerSettingKey)
		openAIAdvancedSchedulerSettingCache.Store(previous)
	})
	ctx := context.Background()
	repo := &plusUsageSchedulerSettingRepo{forwardedIPMigrationRepoStub{values: map[string]string{}}}
	svc := NewSettingService(repo, &config.Config{})
	settings, err := svc.GetAllSettings(ctx)
	require.NoError(t, err)

	for _, enabled := range []bool{true, false, true} {
		settings.OpenAIPlusUsageSchedulerEnabled = enabled
		require.NoError(t, svc.UpdateSettings(ctx, settings))
		require.Equal(t, strconv.FormatBool(enabled), repo.values[SettingKeyOpenAIPlusUsageSchedulerEnabled])
		settings, err = svc.GetAllSettings(ctx)
		require.NoError(t, err)
		require.Equal(t, enabled, settings.OpenAIPlusUsageSchedulerEnabled)
		require.False(t, settings.OpenAIAdvancedSchedulerEnabled)
		cached, ok := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
		require.True(t, ok)
		require.NotNil(t, cached)
		require.Equal(t, enabled, cached.plusUsageSchedulerEnabled)
		require.Greater(t, cached.expiresAt, time.Now().UnixNano())

		settings.SiteName = "unrelated update"
		require.NoError(t, svc.UpdateSettings(ctx, settings))
		cached = openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
		require.Equal(t, enabled, cached.plusUsageSchedulerEnabled)

		partial := *settings
		partial.OpenAIPlusUsageSchedulerEnabled = !enabled
		require.NoError(t, svc.UpdateSettingsOmitting(ctx, &partial, OmittedSettingKeys{SettingKeyOpenAIPlusUsageSchedulerEnabled: {}}))
		require.Equal(t, strconv.FormatBool(enabled), repo.values[SettingKeyOpenAIPlusUsageSchedulerEnabled])
		cached = openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
		require.Equal(t, enabled, cached.plusUsageSchedulerEnabled)
	}

	repo.setMultipleErr = errors.New("write failed")
	settings.OpenAIPlusUsageSchedulerEnabled = false
	require.Error(t, svc.UpdateSettings(ctx, settings))
	require.Equal(t, "true", repo.values[SettingKeyOpenAIPlusUsageSchedulerEnabled])
	cached := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
	require.True(t, cached.plusUsageSchedulerEnabled)
}

func TestSettingService_PlusUsageSchedulerExcludedFromPublicSettings(t *testing.T) {
	repo := &plusUsageSchedulerSettingRepo{forwardedIPMigrationRepoStub{values: map[string]string{
		SettingKeyOpenAIPlusUsageSchedulerEnabled: "true",
	}}}
	svc := NewSettingService(repo, &config.Config{})
	public, err := svc.GetPublicSettings(context.Background())
	require.NoError(t, err)
	injected, err := svc.GetPublicSettingsForInjection(context.Background())
	require.NoError(t, err)
	for _, value := range []any{public, injected} {
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		require.NotContains(t, string(raw), SettingKeyOpenAIPlusUsageSchedulerEnabled)
		require.NotContains(t, string(raw), "OpenAIPlusUsageSchedulerEnabled")
	}
}
