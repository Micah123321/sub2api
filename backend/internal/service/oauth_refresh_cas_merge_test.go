//go:build unit

package service

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestRefreshIfNeeded_OpenAICASPreservesConcurrentProxyAndSettings(t *testing.T) {
	account := openAIRefreshTestAccount()
	account.Credentials["model_mapping"] = map[string]any{"fixture": "old"}
	oldProxy := int64(1)
	account.ProxyID = &oldProxy
	repo := &refreshAPIAccountRepo{account: account}
	repo.beforeSuccessCAS = func(repo *refreshAPIAccountRepo) {
		repo.beforeSuccessCAS = nil
		current := snapshotOAuthRefreshAccount(repo.account)
		newProxy := int64(2)
		current.ProxyID = &newProxy
		current.Credentials["model_mapping"] = map[string]any{"fixture": "new"}
		current.Credentials["custom_setting"] = "retained"
		current.Schedulable = false
		repo.account = current
	}
	refreshed := shallowCopyMap(account.Credentials)
	refreshed["access_token"] = "rotated-access"
	refreshed["refresh_token"] = "rotated-refresh"
	executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: refreshed}
	result, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, executor, time.Hour)
	require.NoError(t, err)
	require.True(t, result.Refreshed)
	require.Equal(t, 2, repo.openAISuccessCASCalls)
	require.Equal(t, "rotated-refresh", result.Account.GetOpenAIRefreshToken())
	require.Equal(t, int64(2), *result.Account.ProxyID)
	require.Equal(t, map[string]any{"fixture": "new"}, result.Account.Credentials["model_mapping"])
	require.Equal(t, "retained", result.Account.Credentials["custom_setting"])
	require.False(t, result.Account.Schedulable)
}
