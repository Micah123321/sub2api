package service

import (
	"context"
	"os"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
)

func accountHasAntigravityPaidTier(account *Account) bool {
	if account == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(account.GetCredential("plan_type"))) {
	case "pro", "ultra", "g1-pro-tier", "g1-ultra-tier":
		return true
	default:
		return false
	}
}

// Explicit modes retain the legacy resolver semantics; only paid Gemini defaults to daily.
func resolveAntigravityGeminiBaseURLs(account *Account) []string {
	baseURL := resolveAntigravityForwardBaseURL()
	if baseURL == "" {
		return nil
	}
	if strings.TrimSpace(os.Getenv(antigravityForwardBaseURLEnv)) == "" &&
		accountHasAntigravityPaidTier(account) && len(antigravity.BaseURLs) > 1 {
		baseURL = antigravity.BaseURLs[1]
	}
	return []string{baseURL}
}

func resolveAntigravityForwardBaseURLForModel(ctx context.Context, account *Account, requestedModel string) string {
	model := geminiActualModel(ctx)
	if model == "" {
		model = resolveFinalAntigravityModelKey(ctx, account, requestedModel)
	}
	if model == "" {
		model = requestedModel
	}
	if isAntigravityGeminiModel(model) {
		if urls := resolveAntigravityGeminiBaseURLs(account); len(urls) > 0 {
			return urls[0]
		}
		return ""
	}
	return resolveAntigravityForwardBaseURL()
}
