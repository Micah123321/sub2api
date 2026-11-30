//go:build unit

package repository

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestV0222SchedulerSnapshotKeepsSubscriptionExpiryOnColdAndMemoReads(t *testing.T) {
	cache, _, _ := newSchedulerCacheMemoUnit(t, 4)
	bucket := service.SchedulerBucket{GroupID: 3, Platform: service.PlatformOpenAI, Mode: service.SchedulerModeSingle}
	account := memoTestAccountOn(service.PlatformOpenAI, 17, "fixture 2026-11-01 plus")
	account.Credentials["plan_type"] = "plus"
	account.Credentials["subscription_expires_at"] = "2026-12-20T08:00:00Z"
	account.Extra["codex_7d_used_percent"] = 0.0
	memoPublish(t, cache, bucket, account)
	for i := 0; i < 3; i++ {
		accounts := memoRead(t, cache, bucket)
		require.Len(t, accounts, 1)
		require.Equal(t, "2026-12-20T08:00:00Z", accounts[0].GetCredential("subscription_expires_at"))
		require.Equal(t, "plus", accounts[0].GetCredential("plan_type"))
		require.NotContains(t, accounts[0].Credentials, "access_token")
	}
	account.Credentials["subscription_expires_at"] = "2026-12-22T08:00:00Z"
	require.NoError(t, cache.SetAccount(context.Background(), &account))
	accounts := memoRead(t, cache, bucket)
	require.Equal(t, "2026-12-22T08:00:00Z", accounts[0].GetCredential("subscription_expires_at"))
}
