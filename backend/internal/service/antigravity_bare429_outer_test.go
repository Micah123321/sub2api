//go:build unit

package service

import (
	"context"
	"github.com/stretchr/testify/require"
	"net/http"
	"testing"
)

func TestBare429OuterHandlerRespectsRequestScope(t *testing.T) {
	setupBare429Test(t)
	c := newBare429TestContext()
	repo := &stubAntigravityAccountRepo{}
	svc := &AntigravityGatewayService{accountRepo: repo}
	a, b := bare429Account(13), bare429Account(6)
	require.True(t, runBare429Loop(t, c, a, bareAntigravity429Body))
	require.False(t, runBare429Loop(t, c, b, bareAntigravity429Body))
	svc.handleUpstreamErrorAfterRetryLoop(context.Background(), c, "fixture", b, http.StatusTooManyRequests, http.Header{}, []byte(bareAntigravity429Body), "gemini-4-argon-high", 0, "", false)
	require.Empty(t, repo.rateCalls)
	require.Empty(t, repo.modelRateLimitCalls)
	svc.handleUpstreamErrorAfterRetryLoop(context.Background(), c, "fixture", a, http.StatusTooManyRequests, http.Header{}, []byte(bareAntigravity429Body), "gemini-4-argon-high", 0, "", false)
	require.NotEmpty(t, repo.modelRateLimitCalls)
	for _, call := range repo.modelRateLimitCalls {
		require.Equal(t, a.ID, call.accountID)
	}
	repo.modelRateLimitCalls = nil
	svc.handleUpstreamErrorAfterRetryLoop(context.Background(), newBare429TestContext(), "fixture", b, http.StatusTooManyRequests, http.Header{}, []byte(bareAntigravity429Body), "gemini-4-argon-high", 0, "", false)
	require.NotEmpty(t, repo.modelRateLimitCalls)
	for _, call := range repo.modelRateLimitCalls {
		require.Equal(t, b.ID, call.accountID)
	}
}
