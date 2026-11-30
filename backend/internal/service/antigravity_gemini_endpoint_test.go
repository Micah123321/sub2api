//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

func TestAccountHasAntigravityPaidTier(t *testing.T) {
	require.False(t, accountHasAntigravityPaidTier(nil))
	require.False(t, accountHasAntigravityPaidTier(&Account{}))
	for _, tc := range []struct {
		plan string
		paid bool
	}{
		{"Pro", true},
		{" uLtRa ", true},
		{"g1-pro-tier", true},
		{"g1-ultra-tier", true},
		{"g1-pro-plus-tier", true},
		{"g1-ultra-lite-tier", true},
		{" G1-ULTRA-LITE-TIER ", true},
		{"", false},
		{" ", false},
		{"Free", false},
		{"free-tier", false},
		{"enterprise", false},
		{"g1-pro-plus", false},
		{"g1-ultra-lite", false},
		{"g1-enterprise-tier", false},
	} {
		t.Run(tc.plan, func(t *testing.T) {
			account := &Account{Credentials: map[string]any{"plan_type": tc.plan}}
			require.Equal(t, tc.paid, accountHasAntigravityPaidTier(account))
		})
	}
}

func TestAntigravityGeminiEndpointSelection(t *testing.T) {
	old := antigravity.BaseURLs
	antigravity.BaseURLs = []string{"https://prod.test", "https://daily.test"}
	t.Cleanup(func() { antigravity.BaseURLs = old })
	for _, tc := range []struct {
		name, plan, mode, model, want string
	}{
		{"pro", "Pro", "", "gemini-2.5-pro", "https://daily.test"},
		{"ultra", " uLtRa ", "", "gemini-2.5-pro", "https://daily.test"},
		{"tier-id", "g1-pro-tier", "", "models/gemini-2.5-pro", "https://daily.test"},
		{"ultra-tier-id", "g1-ultra-tier", "", "gemini-2.5-pro", "https://daily.test"},
		{"pro-plus-tier-id", "g1-pro-plus-tier", "", "gemini-2.5-pro", "https://daily.test"},
		{"ultra-lite-tier-id", " G1-ULTRA-LITE-TIER ", "", "gemini-2.5-pro", "https://daily.test"},
		{"ultra-lite-claude", "g1-ultra-lite-tier", "", "claude-sonnet-4-5", "https://prod.test"},
		{"ultra-lite-explicit-prod", "g1-ultra-lite-tier", "prod", "gemini-2.5-pro", "https://prod.test"},
		{"pro-plus-explicit-invalid", "g1-pro-plus-tier", "invalid", "gemini-2.5-pro", "https://prod.test"},
		{"ultra-lite-claude-explicit", "g1-ultra-lite-tier", "daily", "claude-sonnet-4-5", "https://daily.test"},
		{"free", "Free", "", "gemini-2.5-pro", "https://prod.test"},
		{"unknown", "enterprise", "", "gemini-2.5-pro", "https://prod.test"},
		{"claude-paid", "Ultra", "", "claude-sonnet-4-5", "https://prod.test"},
		{"explicit-prod", "Pro", "prod", "gemini-2.5-pro", "https://prod.test"},
		{"explicit-invalid", "Pro", "invalid", "gemini-2.5-pro", "https://prod.test"},
		{"explicit-daily", "Free", " DAILY ", "gemini-2.5-pro", "https://daily.test"},
		{"explicit-sandbox", "", "sandbox", "gemini-2.5-pro", "https://daily.test"},
		{"claude-explicit", "Ultra", "daily", "claude-sonnet-4-5", "https://daily.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(antigravityForwardBaseURLEnv, tc.mode)
			account := &Account{Platform: PlatformAntigravity, Credentials: map[string]any{"plan_type": tc.plan}}
			require.Equal(t, tc.want, resolveAntigravityForwardBaseURLForModel(context.Background(), account, tc.model))
		})
	}
	t.Setenv(antigravityForwardBaseURLEnv, "")
	require.Equal(t, "https://prod.test", resolveAntigravityForwardBaseURL())
	require.Equal(t, []string{"https://prod.test"}, resolveAntigravityGeminiBaseURLs(nil))
	account := &Account{Platform: PlatformAntigravity, Credentials: map[string]any{
		"plan_type": "Pro", "model_mapping": map[string]any{"alias": "gemini-2.5-pro", "gemini-alias": "claude-sonnet-4-5"},
	}}
	require.Equal(t, "https://daily.test", resolveAntigravityForwardBaseURLForModel(context.Background(), account, "alias"))
	require.Equal(t, "https://prod.test", resolveAntigravityForwardBaseURLForModel(context.Background(), account, "gemini-alias"))
	antigravity.BaseURLs = antigravity.BaseURLs[:1]
	require.Equal(t, []string{"https://prod.test"}, resolveAntigravityGeminiBaseURLs(account))
	antigravity.BaseURLs = nil
	require.Empty(t, resolveAntigravityForwardBaseURLForModel(context.Background(), account, "alias"))
}

func TestAntigravityGeminiQuotaEndpointMerge(t *testing.T) {
	for _, tc := range []struct {
		name, plan, mode  string
		failDaily         bool
		wantGemini        float64
		wantGeminiPresent bool
	}{
		{"paid", "Pro", "", false, 75, true},
		{"pro-plus", "g1-pro-plus-tier", "", false, 75, true},
		{"ultra-lite", "g1-ultra-lite-tier", "", false, 75, true},
		{"ultra-lite-explicit-prod", "g1-ultra-lite-tier", "prod", false, 50, true},
		{"free", "Free", "", false, 50, true},
		{"explicit-prod", "Ultra", "prod", false, 50, true},
		{"explicit-daily", "Free", "daily", false, 75, true},
		{"daily-failure", "Ultra", "", true, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(antigravityForwardBaseURLEnv, tc.mode)
			prodCalls, dailyCalls, loadCalls := 0, 0, 0
			var mu sync.Mutex
			prod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.URL.Path == "/v1internal:retrieveUserQuotaSummary" {
					_, _ = io.WriteString(w, `{"groups":[{"displayName":"Claude","buckets":[{"bucketId":"claude-5h","window":"5h","remainingFraction":0.9}]},{"displayName":"Gemini","buckets":[{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.5}]}]}`)
					return
				}
				if r.URL.Path == "/v1internal:loadCodeAssist" {
					loadCalls++
					_, _ = io.WriteString(w, `{"paidTier":{"id":"g1-pro-tier"}}`)
					return
				}
				prodCalls++
				_, _ = io.WriteString(w, `{"models":{"claude-sonnet-4-5":{"quotaInfo":{"remainingFraction":0.75}},"gemini-2.5-pro":{"quotaInfo":{"remainingFraction":0.5}}},"deprecatedModelIds":{"claude-old":{"newModelId":"claude-prod"},"gemini-old":{"newModelId":"gemini-prod"}}}`)
			}))
			defer prod.Close()
			daily := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.URL.Path == "/v1internal:retrieveUserQuotaSummary" {
					_, _ = io.WriteString(w, `{"groups":[{"displayName":"Claude","buckets":[{"bucketId":"claude-5h","window":"5h","remainingFraction":0}]},{"displayName":"Gemini","buckets":[{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.25}]}]}`)
					return
				}
				dailyCalls++
				if tc.failDaily {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = io.WriteString(w, `{"models":{"claude-sonnet-4-5":{"quotaInfo":{"remainingFraction":0}},"gemini-2.5-pro":{"quotaInfo":{"remainingFraction":0.25}}},"deprecatedModelIds":{"claude-old":{"newModelId":"claude-daily"},"gemini-old":{"newModelId":"gemini-daily"}}}`)
			}))
			defer daily.Close()
			old := antigravity.BaseURLs
			antigravity.BaseURLs = []string{prod.URL, daily.URL}
			defer func() { antigravity.BaseURLs = old }()
			account := &Account{ID: 1, Platform: PlatformAntigravity, Credentials: map[string]any{
				"access_token": "synthetic-token", "project_id": "synthetic-project", "plan_type": tc.plan,
			}}
			result, err := NewAntigravityQuotaFetcher(nil, nil).FetchQuota(context.Background(), account, "")
			require.NoError(t, err)
			require.Equal(t, 25, result.UsageInfo.AntigravityQuota["claude-sonnet-4-5"].Utilization)
			gemini, ok := result.UsageInfo.AntigravityQuota["gemini-2.5-pro"]
			require.Equal(t, tc.wantGeminiPresent, ok)
			if ok {
				require.EqualValues(t, tc.wantGemini, gemini.Utilization)
			}
			require.Equal(t, "claude-prod", result.UsageInfo.ModelForwardingRules["claude-old"])
			rawModels := result.Raw["models"].(map[string]any)
			_, rawGemini := rawModels["gemini-2.5-pro"]
			require.Equal(t, tc.wantGeminiPresent, rawGemini)
			require.EqualValues(t, 0.75, rawModels["claude-sonnet-4-5"].(map[string]any)["quotaInfo"].(map[string]any)["remainingFraction"])
			if tc.wantGemini == 75 {
				require.Equal(t, "gemini-daily", result.UsageInfo.ModelForwardingRules["gemini-old"])
			}
			groupValues := map[string]float64{}
			for _, group := range result.UsageInfo.AntigravityQuotaGroups {
				groupValues[group.Key] = group.Windows[0].Utilization
			}
			require.InDelta(t, 10, groupValues["claude"], 0.001)
			if tc.plan == "Free" && tc.mode == "" || tc.mode == "prod" {
				require.Equal(t, float64(50), groupValues["gemini"])
			} else {
				require.Equal(t, float64(75), groupValues["gemini"])
			}
			require.Equal(t, 1, loadCalls)
			if tc.plan == "Free" && tc.mode == "" || tc.mode == "prod" {
				require.Equal(t, 2, prodCalls)
				require.Zero(t, dailyCalls)
			} else {
				require.Equal(t, 1, prodCalls)
				require.Equal(t, 1, dailyCalls)
			}
		})
	}
}

type geminiEndpointUpstream struct {
	HTTPUpstream
	urls []string
}

func (u *geminiEndpointUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.urls = append(u.urls, req.URL.String())
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
}

func TestAntigravityGeminiRetryLoopUsesSelectedEndpoint(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "")
	oldURLs, oldAvailability := antigravity.BaseURLs, antigravity.DefaultURLAvailability
	antigravity.BaseURLs = []string{"https://prod.test", "https://daily.test"}
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(0)
	t.Cleanup(func() { antigravity.BaseURLs, antigravity.DefaultURLAvailability = oldURLs, oldAvailability })
	for _, tc := range []struct{ model, want string }{
		{"gemini-2.5-pro", "https://daily.test/v1internal:generateContent"},
		{"claude-sonnet-4-5", "https://prod.test/v1internal:generateContent"},
	} {
		upstream := &geminiEndpointUpstream{}
		account := &Account{ID: 1, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: map[string]any{"plan_type": "Ultra"}}
		svc := &AntigravityGatewayService{}
		result, err := svc.antigravityRetryLoop(antigravityRetryLoopParams{ctx: context.Background(), account: account, requestedModel: tc.model, action: "generateContent", body: []byte(`{}`), httpUpstream: upstream})
		require.NoError(t, err)
		require.Equal(t, []string{tc.want}, upstream.urls)
		require.Equal(t, http.StatusOK, result.resp.StatusCode)
		_ = result.resp.Body.Close()
	}
}
func TestAntigravityGeminiQuotaSurvivesMissingLegacy(t *testing.T) {
	daily := &antigravity.FetchAvailableModelsResponse{Models: map[string]antigravity.ModelInfo{"gemini-4-neon": {}, "claude-sonnet-4-5": {}}}
	merged, raw := mergeAntigravityGeminiQuota(nil, nil, daily, map[string]any{"models": map[string]any{"gemini-4-neon": map[string]any{}, "claude-sonnet-4-5": map[string]any{}}})
	require.Len(t, merged.Models, 1)
	require.Contains(t, merged.Models, "gemini-4-neon")
	require.Len(t, raw["models"], 1)
}
