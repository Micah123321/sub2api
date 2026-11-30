package openai

import "strings"

// GPT62ModelBase accepts only published IDs and supported local suffix spellings.
// Invalid effort spellings remain identifiable so validation can reject them.
func GPT62ModelBase(model string) string {
	canonical := CanonicalizeOpenAIModelAliasSpelling(model)
	for _, base := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		if canonical == base {
			return base
		}
		if suffix, ok := strings.CutPrefix(canonical, base+"-"); ok {
			switch suffix {
			case "none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact":
				return base
			}
		}
	}
	return ""
}

func IsGPT62ModelSpelling(model string) bool { return GPT62ModelBase(model) != "" }
