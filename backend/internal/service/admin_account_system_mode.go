package service

import infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"

func validateGeminiSystemPromptModeExtra(platform string, extra map[string]any) error {
	raw, provided := extra["gemini_system_prompt_mode"]
	if !provided {
		return nil
	}
	mode, ok := raw.(string)
	if !ok {
		return infraerrors.BadRequest("GEMINI_SYSTEM_PROMPT_MODE_INVALID", "gemini_system_prompt_mode must be inherit, legacy, native_prefix or native_history")
	}
	switch mode {
	case "inherit", "legacy", "native_prefix", "native_history":
	default:
		return infraerrors.BadRequest("GEMINI_SYSTEM_PROMPT_MODE_INVALID", "gemini_system_prompt_mode must be inherit, legacy, native_prefix or native_history")
	}
	if platform != PlatformAntigravity {
		return infraerrors.BadRequest("GEMINI_SYSTEM_PROMPT_MODE_PLATFORM", "gemini_system_prompt_mode is only supported for Antigravity accounts")
	}
	return nil
}
