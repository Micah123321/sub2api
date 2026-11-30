package openai

import "testing"

func TestGPT62NamesAndEfforts(t *testing.T) {
	for _, base := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		for _, suffix := range []string{"", "-low", "-medium", "-high", "-xhigh", "-max", "-openai-compact", "-none", "-minimal"} {
			if got := GPT62ModelBase("openai/" + base + suffix); got != base {
				t.Fatalf("%s%s: %q", base, suffix, got)
			}
		}
		for _, suffix := range []string{"-preview", "-codex", "-20261118", "-ultra", "-gpt-5.5", "x"} {
			if IsGPT62ModelSpelling(base + suffix) {
				t.Fatalf("unknown variant recognized: %s%s", base, suffix)
			}
		}
		for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
			if err := ValidateGPT61ReasoningEffort(base, effort); err != nil {
				t.Fatal(err)
			}
		}
		for _, effort := range []string{"none", "minimal", "ultra", "unknown"} {
			if ValidateGPT61ReasoningEffort(base, effort) == nil {
				t.Fatalf("accepted %s/%s", base, effort)
			}
		}
	}
	if ValidateGPT61ReasoningEffort("gpt-6.1-terra", "none") != nil {
		t.Fatal("Terra none regressed")
	}
}
