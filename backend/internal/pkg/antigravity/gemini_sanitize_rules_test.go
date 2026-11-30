package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func geminiTestRulesJSON(t *testing.T, mode string, rules ...geminiSanitizeRuleConfig) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"mode": mode, "rules": rules})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func geminiTestWriteRules(t *testing.T, path, config string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
}

func geminiTestSanitizer(t *testing.T, config string) (*geminiRuleSanitizer, *atomic.Int64, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rules.json")
	geminiTestWriteRules(t, path, config)
	clock := new(atomic.Int64)
	clock.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	sanitizer := newGeminiRuleSanitizer(func() string { return path }, func() time.Time {
		return time.Unix(0, clock.Load())
	})
	return sanitizer, clock, path
}

func TestGeminiSanitizeRulesOffIsByteExact(t *testing.T) {
	inputs := []string{
		"", " \t\r\n", "\ufeff\u200b\u200c\u200d\u2060\u202e\u00a0\r\n",
		"\u4e2d\u6587 e\u0301 \U0001f469\u200d\U0001f4bb", string([]byte{0, 0xff, 0xfe, 0x80}),
		strings.Repeat("x", geminiRulesMaxTextBytes+1),
	}
	for _, config := range []string{
		`{}`,
		geminiTestRulesJSON(t, "off", geminiSanitizeRuleConfig{Pattern: `(?s).+`, Replacement: "changed"}),
	} {
		sanitizer, _, _ := geminiTestSanitizer(t, config)
		for i, input := range inputs {
			if got := sanitizer.apply(input); got != input {
				t.Fatalf("off changed input %d: got %q", i, got)
			}
		}
	}
	lookups := 0
	sanitizer := newGeminiRuleSanitizer(func() string { lookups++; return "" }, time.Now)
	if lookups != 0 {
		t.Fatal("construction performed a path lookup")
	}
	for _, input := range inputs {
		if got := sanitizer.apply(input); got != input {
			t.Fatal("unset path changed bytes")
		}
	}
}

func TestApplyGeminiSanitizeRules(t *testing.T) {
	sanitizer, clock, path := geminiTestSanitizer(t, geminiTestRulesJSON(t, "replace",
		geminiSanitizeRuleConfig{Pattern: `\r\n`, Replacement: "\n"}))
	t.Setenv(GeminiSanitizeRulesFileEnv, path)
	previous := defaultGeminiRuleSanitizer
	defaultGeminiRuleSanitizer = newGeminiRuleSanitizer(func() string {
		return os.Getenv(GeminiSanitizeRulesFileEnv)
	}, sanitizer.now)
	t.Cleanup(func() { defaultGeminiRuleSanitizer = previous })
	if got := ApplyGeminiSanitizeRules("a\r\nb"); got != "a\nb" {
		t.Fatalf("exported API returned %q", got)
	}
	t.Setenv(GeminiSanitizeRulesFileEnv, "")
	clock.Add(int64(geminiRulesReloadInterval))
	if got := ApplyGeminiSanitizeRules("a\r\nb\u200b"); got != "a\r\nb\u200b" {
		t.Fatalf("unsetting path did not disable rules: %q", got)
	}
}

func TestGeminiSanitizeRulesModesAndLiteralReplacement(t *testing.T) {
	for _, mode := range []string{"merge", "replace"} {
		t.Run(mode, func(t *testing.T) {
			sanitizer, _, _ := geminiTestSanitizer(t, geminiTestRulesJSON(t, mode))
			input := "Gemini Claude system constraints tool_code \u200b\r\n"
			if got := sanitizer.apply(input); got != input {
				t.Fatal("empty built-ins changed text")
			}
			sanitizer, _, _ = geminiTestSanitizer(t, geminiTestRulesJSON(t, mode,
				geminiSanitizeRuleConfig{Pattern: `\r\n`, Replacement: "\n"},
				geminiSanitizeRuleConfig{Pattern: `(hello)`, Replacement: "$1"}))
			if got := sanitizer.apply("hello\r\n\u200b"); got != "$1\n\u200b" {
				t.Fatalf("rules or literal replacement returned %q", got)
			}
		})
	}
}

func TestGeminiSanitizeRulesRequestTriggeredReload(t *testing.T) {
	sanitizer, clock, path := geminiTestSanitizer(t, geminiTestRulesJSON(t, "replace",
		geminiSanitizeRuleConfig{Pattern: "source", Replacement: "first"}))
	if got := sanitizer.apply("source"); got != "first" {
		t.Fatalf("initial load returned %q", got)
	}
	geminiTestWriteRules(t, path, geminiTestRulesJSON(t, "merge",
		geminiSanitizeRuleConfig{Pattern: "source", Replacement: "second"}))
	clock.Add(int64(geminiRulesReloadInterval - time.Nanosecond))
	if got := sanitizer.apply("source"); got != "first" {
		t.Fatalf("reloaded before five seconds: %q", got)
	}
	clock.Add(1)
	if got := sanitizer.apply("source"); got != "second" {
		t.Fatalf("failed to reload at five seconds: %q", got)
	}
	geminiTestWriteRules(t, path, geminiTestRulesJSON(t, "off",
		geminiSanitizeRuleConfig{Pattern: "source", Replacement: "changed"}))
	clock.Add(int64(geminiRulesReloadInterval))
	input := "source\u200b\r\n" + string([]byte{0xff})
	if got := sanitizer.apply(input); got != input {
		t.Fatal("hot-reloaded off did not preserve bytes")
	}
}

func TestGeminiSanitizeRulesBadConfigKeepsSnapshot(t *testing.T) {
	tooMany := make([]geminiSanitizeRuleConfig, geminiRulesMaxCount+1)
	for i := range tooMany {
		tooMany[i] = geminiSanitizeRuleConfig{Pattern: "source", Replacement: "changed"}
	}
	cases := map[string]string{
		"json":       `{"mode":`,
		"regex":      `{"mode":"replace","rules":[{"pattern":"source","replacement":"partial"},{"pattern":"["}]}`,
		"mode":       `{"mode":"invalid"}`,
		"null-mode":  `{"mode":null}`,
		"null":       `null`,
		"array":      `[]`,
		"trailing":   `{"mode":"off"} {}`,
		"unknown":    `{"mode":"off","typo":true}`,
		"rule-typo":  `{"mode":"off","rules":[{"pattern":"source","replace":"wrong"}]}`,
		"empty-rule": `{"mode":"replace","rules":[{}]}`,
		"size":       strings.Repeat(" ", geminiRulesMaxFileBytes+1),
		"count":      geminiTestRulesJSON(t, "replace", tooMany...),
		"pattern-size": geminiTestRulesJSON(t, "replace", geminiSanitizeRuleConfig{
			Pattern: strings.Repeat("x", geminiRulesMaxFieldBytes+1),
		}),
		"replacement-size": geminiTestRulesJSON(t, "replace", geminiSanitizeRuleConfig{
			Pattern: "source", Replacement: strings.Repeat("x", geminiRulesMaxFieldBytes+1),
		}),
	}
	for name, config := range cases {
		t.Run(name, func(t *testing.T) {
			sanitizer, clock, path := geminiTestSanitizer(t, geminiTestRulesJSON(t, "replace",
				geminiSanitizeRuleConfig{Pattern: "source", Replacement: "valid"}))
			if got := sanitizer.apply("source"); got != "valid" {
				t.Fatalf("initial load: %q", got)
			}
			geminiTestWriteRules(t, path, config)
			clock.Add(int64(geminiRulesReloadInterval))
			if got := sanitizer.apply("source"); got != "valid" {
				t.Fatalf("bad config replaced valid snapshot: %q", got)
			}
			geminiTestWriteRules(t, path, `{"mode":"off"}`)
			clock.Add(int64(geminiRulesReloadInterval))
			if got := sanitizer.apply("source"); got != "source" {
				t.Fatal("valid config did not recover after bad config")
			}
		})
	}
}

func TestGeminiSanitizeRulesMissingAndUnreadableKeepSnapshot(t *testing.T) {
	sanitizer, clock, path := geminiTestSanitizer(t, geminiTestRulesJSON(t, "replace",
		geminiSanitizeRuleConfig{Pattern: "source", Replacement: "valid"}))
	if got := sanitizer.apply("source"); got != "valid" {
		t.Fatalf("initial load: %q", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	clock.Add(int64(geminiRulesReloadInterval))
	if got := sanitizer.apply("source"); got != "valid" {
		t.Fatal("deleting file discarded snapshot")
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	clock.Add(int64(geminiRulesReloadInterval))
	if got := sanitizer.apply("source"); got != "valid" {
		t.Fatal("unreadable non-regular file discarded snapshot")
	}
	missing := filepath.Join(t.TempDir(), "missing.json")
	fresh := newGeminiRuleSanitizer(func() string { return missing }, time.Now)
	if got := fresh.apply("source\u200b"); got != "source\u200b" {
		t.Fatal("first load failure did not default to off")
	}
}

func TestGeminiSanitizeRulesExpansionLimitsAreAtomic(t *testing.T) {
	cases := []struct {
		name, input, replacement string
	}{
		{"input-size", strings.Repeat("x", geminiRulesMaxTextBytes+1), "y"},
		{"match-count", strings.Repeat("x", geminiRulesMaxMatches+1), "y"},
		{"output-size", strings.Repeat("x", 2048), strings.Repeat("y", geminiRulesMaxFieldBytes)},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			sanitizer, _, _ := geminiTestSanitizer(t, geminiTestRulesJSON(t, "replace",
				geminiSanitizeRuleConfig{Pattern: "prefix", Replacement: "modified"},
				geminiSanitizeRuleConfig{Pattern: "x", Replacement: test.replacement}))
			input := "prefix" + test.input
			if got := sanitizer.apply(input); got != input {
				t.Fatal("limit failure returned a partially transformed string")
			}
		})
	}
}

func TestGeminiSanitizeRulesConcurrentAtomicReload(t *testing.T) {
	config := func(version string) string {
		return geminiTestRulesJSON(t, "replace",
			geminiSanitizeRuleConfig{Pattern: "source", Replacement: "half-" + version},
			geminiSanitizeRuleConfig{Pattern: "half-" + version, Replacement: "final-" + version})
	}
	sanitizer, clock, path := geminiTestSanitizer(t, config("a"))
	if got := sanitizer.apply("source"); got != "final-a" {
		t.Fatalf("initial load: %q", got)
	}
	var workers sync.WaitGroup
	start := make(chan struct{})
	errors := make(chan string, 8)
	for range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			for range 1024 {
				got := sanitizer.apply("source")
				if got != "final-a" && got != "final-b" {
					errors <- got
					return
				}
			}
		}()
	}
	defer workers.Wait()
	close(start)
	for i := range 64 {
		version := "a"
		if i%2 == 0 {
			version = "b"
		}
		geminiTestWriteRules(t, path, config(version))
		clock.Add(int64(geminiRulesReloadInterval))
		if got := sanitizer.apply("source"); got != "final-"+version {
			t.Fatalf("reload returned %q, want version %s", got, version)
		}
	}
	workers.Wait()
	close(errors)
	for got := range errors {
		t.Errorf("observed a partial snapshot: %q", got)
	}
}
