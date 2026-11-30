//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestAntigravityGeminiBare429Scope(t *testing.T) {
	bare := []byte(`{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`)
	reset := []byte(`{"error":{"code":429,"details":[{"metadata":{"quotaResetDelay":"60s"}}]}}`)
	for _, tc := range []struct {
		name, requested, mapped string
		flag                    any
		body                    []byte
		wantKeys                []string
		wantAccount             bool
	}{
		{"gemini-multi", "gemini-2.5-pro", "", nil, bare, []string{"gemini-2.5-pro"}, false},
		{"gemini-false", "gemini-2.5-pro", "", false, bare, []string{"gemini-2.5-pro"}, false},
		{"gemini-string-true", "gemini-2.5-pro", "", "true", bare, []string{"gemini-2.5-pro"}, false},
		{"gemini-single", "gemini-2.5-pro", "", true, bare, nil, false},
		{"mapped-gemini", "alias", "gemini-2.5-pro", false, bare, []string{"gemini-2.5-pro"}, false},
		{"mapped-gemini-single", "alias", "gemini-2.5-pro", true, bare, nil, false},
		{"gemini-explicit-reset", "gemini-2.5-pro", "", true, reset, []string{"gemini-2.5-pro", antigravityGeminiModelRateLimitKey}, false},
		{"claude-single-unchanged", "claude-sonnet-4-5", "", true, bare, []string{"claude-sonnet-4-5"}, false},
		{"mapped-claude-unchanged", "gemini-alias", "claude-sonnet-4-5", true, bare, []string{"claude-sonnet-4-5"}, false},
		{"unknown-model-unchanged", "", "", true, bare, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.flag != nil {
				ctx = context.WithValue(ctx, ctxkey.SingleAccountRetry, tc.flag)
			}
			repo := &stubAntigravityAccountRepo{}
			cache := &stubSchedulerCache{}
			svc := &AntigravityGatewayService{accountRepo: repo, schedulerSnapshot: &SchedulerSnapshotService{cache: cache}}
			account := &Account{ID: 7, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: map[string]any{}}
			if tc.mapped != "" {
				account.Credentials["model_mapping"] = map[string]any{tc.requested: tc.mapped}
			}
			started := time.Now()
			svc.handleUpstreamError(ctx, "test", account, http.StatusTooManyRequests, nil, tc.body, tc.requested, 0, "", false)
			var keys []string
			for _, call := range repo.modelRateLimitCalls {
				keys = append(keys, call.modelKey)
				require.True(t, call.resetAt.After(started))
				require.NotNil(t, account.modelRateLimitResetAt(call.modelKey), "cache must track persisted model keys")
			}
			require.Equal(t, tc.wantKeys, keys)
			if tc.wantAccount {
				require.Len(t, repo.rateCalls, 1)
			} else {
				require.Empty(t, repo.rateCalls)
			}
			if len(tc.wantKeys) == 1 && isAntigravityGeminiModel(tc.wantKeys[0]) {
				require.Nil(t, account.modelRateLimitResetAt(antigravityGeminiModelRateLimitKey))
				require.Zero(t, account.GetRateLimitRemainingTime("gemini-2.5-flash"))
			}
		})
	}
}
