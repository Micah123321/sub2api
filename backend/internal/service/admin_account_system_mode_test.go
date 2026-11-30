package service

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAdminAccountGeminiSystemModeValidation(t *testing.T) {
	for _, mode := range []string{"inherit", "legacy", "native_prefix", "native_history"} {
		require.NoError(t, validateGeminiSystemPromptModeExtra(PlatformAntigravity, map[string]any{"gemini_system_prompt_mode": mode}))
	}
	for _, bad := range []any{"", "NATIVE_HISTORY", "unknown", nil, true, float64(1)} {
		require.Error(t, validateGeminiSystemPromptModeExtra(PlatformAntigravity, map[string]any{"gemini_system_prompt_mode": bad}))
	}
	require.NoError(t, validateGeminiSystemPromptModeExtra(PlatformOpenAI, nil))
	require.Error(t, validateGeminiSystemPromptModeExtra(PlatformOpenAI, map[string]any{"gemini_system_prompt_mode": "native_prefix"}))
}

func TestAdminAccountGeminiSystemModeSaveAndInherit(t *testing.T) {
	const id = int64(901)
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{id: {ID: id, Name: "fixture", Platform: PlatformAntigravity, Type: AccountTypeOAuth, Status: StatusActive, Credentials: map[string]any{"access_token": "synthetic"}, Extra: map[string]any{"retained": "value", "gemini_system_prompt_mode": "legacy"}}}}
	svc := &adminServiceImpl{accountRepo: repo}
	for _, mode := range []string{"native_prefix", "native_history", "inherit"} {
		// The edit API replaces user-managed extra; the form submits the retained keys.
		updated, err := svc.UpdateAccount(context.Background(), id, &UpdateAccountInput{Extra: map[string]any{"gemini_system_prompt_mode": mode, "retained": "value"}})
		require.NoError(t, err)
		require.Equal(t, mode, updated.Extra["gemini_system_prompt_mode"])
		require.Equal(t, "value", updated.Extra["retained"])
		reloaded, err := repo.GetByID(context.Background(), id)
		require.NoError(t, err)
		require.Equal(t, mode, reloaded.Extra["gemini_system_prompt_mode"])
	}
	_, err := svc.UpdateAccount(context.Background(), id, &UpdateAccountInput{Extra: map[string]any{"gemini_system_prompt_mode": "bad"}})
	require.Error(t, err)
	stored, err := repo.GetByID(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "inherit", stored.Extra["gemini_system_prompt_mode"])
	require.Error(t, svc.UpdateAccountExtra(context.Background(), id, map[string]any{"gemini_system_prompt_mode": false}))
}

func TestAdminAccountGeminiSystemModeCreateRejectsInvalid(t *testing.T) {
	repo := &upstreamBillingProbeAccountRepo{}
	_, err := (&adminServiceImpl{accountRepo: repo}).CreateAccount(context.Background(), &CreateAccountInput{Name: "fixture", Platform: PlatformAntigravity, Type: AccountTypeOAuth, Extra: map[string]any{"gemini_system_prompt_mode": "bad"}, SkipDefaultGroupBind: true})
	require.Error(t, err)
}

func TestAdminAccountGeminiSystemModeBulkValidationBeforeWrite(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		platforms  []string
		wantErr    bool
	}{
		{"valid", "native_prefix", []string{PlatformAntigravity, PlatformAntigravity}, false},
		{"invalid", "invalid", []string{PlatformAntigravity}, true},
		{"mixed", "native_history", []string{PlatformAntigravity, PlatformOpenAI}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{}}
			ids := []int64{}
			for i, platform := range tc.platforms {
				id := int64(i + 1)
				ids = append(ids, id)
				repo.accounts[id] = &Account{ID: id, Platform: platform, Type: AccountTypeOAuth, Status: StatusActive, Extra: map[string]any{"retained": "value"}}
			}
			_, err := (&adminServiceImpl{accountRepo: repo}).BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{AccountIDs: ids, Extra: map[string]any{"gemini_system_prompt_mode": tc.mode}})
			if tc.wantErr {
				require.Empty(t, repo.bulkUpdates)
				require.Error(t, err)
				for _, a := range repo.accounts {
					require.NotContains(t, a.Extra, "gemini_system_prompt_mode")
				}
			} else {
				require.NoError(t, err)
				require.Len(t, repo.bulkUpdates, 1)
				require.Equal(t, tc.mode, repo.bulkUpdates[0].Extra["gemini_system_prompt_mode"])
			}
		})
	}
}
