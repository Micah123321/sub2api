package service

import (
	"os"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
)

const accountGeminiSystemPromptModeKey = "gemini_system_prompt_mode"

// Options are copied per request so account overrides never change process state.
type antigravityGeminiRequestOptions struct {
	systemPromptMode string
}

func resolveAccountGeminiSystemPromptMode(account *Account) string {
	if account != nil && account.Platform == PlatformAntigravity {
		if value, ok := account.Extra[accountGeminiSystemPromptModeKey].(string); ok {
			switch mode := strings.ToLower(strings.TrimSpace(value)); mode {
			case "legacy", "native_prefix", "native_history":
				return mode
			}
		}
	}
	return antigravity.NormalizeGeminiSystemPromptMode(os.Getenv(antigravity.GeminiSystemPromptModeEnv))
}

func accountGeminiRequestOptions(account *Account) antigravityGeminiRequestOptions {
	return antigravityGeminiRequestOptions{systemPromptMode: resolveAccountGeminiSystemPromptMode(account)}
}

func geminiRequestOptions(options []antigravityGeminiRequestOptions) antigravityGeminiRequestOptions {
	if len(options) > 0 && options[0].systemPromptMode != "" {
		return antigravityGeminiRequestOptions{systemPromptMode: antigravity.NormalizeGeminiSystemPromptMode(options[0].systemPromptMode)}
	}
	return accountGeminiRequestOptions(nil)
}

func nativeGeminiSystemPrompt(model string, options antigravityGeminiRequestOptions) bool {
	return isAntigravityGeminiModel(model) && options.systemPromptMode != "legacy"
}
