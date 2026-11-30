package antigravity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// GeminiSanitizeRulesFileEnv names the optional rules file; there is no default path.
const GeminiSanitizeRulesFileEnv = "GEMINI_SANITIZE_RULES_FILE"

const (
	geminiRulesReloadInterval = 5 * time.Second
	geminiRulesMaxFileBytes   = 1 << 20
	geminiRulesMaxCount       = 128
	geminiRulesMaxFieldBytes  = 4096
	geminiRulesMaxTextBytes   = 4 << 20
	geminiRulesMaxMatches     = 32768
)

type geminiSanitizeRuleConfig struct {
	Pattern     string `json:"pattern"`
	Replacement string `json:"replacement"`
}

type geminiSanitizeConfig struct {
	Mode    *string                    `json:"mode"`
	Presets []string                   `json:"presets"`
	Rules   []geminiSanitizeRuleConfig `json:"rules"`
}

type geminiSanitizeRule struct {
	id          string
	pattern     *regexp.Regexp
	replacement string
}

type geminiSanitizeSnapshot struct {
	mode         string
	configStatus string
	rules        []geminiSanitizeRule
}

// GeminiSanitizeReport contains metadata only, never prompt text or patterns.
type GeminiSanitizeReport struct {
	Mode          string
	ConfigStatus  string
	RuleCount     int
	MatchedRules  []string
	WouldChange   bool
	Changed       bool
	SkippedReason string
}

type geminiRuleSanitizer struct {
	path      func() string
	now       func() time.Time
	reloadMu  sync.Mutex
	nextCheck atomic.Int64
	snapshot  atomic.Pointer[geminiSanitizeSnapshot]
}

// Construction performs no environment lookup or file I/O.
var defaultGeminiRuleSanitizer = newGeminiRuleSanitizer(func() string {
	return os.Getenv(GeminiSanitizeRulesFileEnv)
}, time.Now)

func newGeminiRuleSanitizer(path func() string, now func() time.Time) *geminiRuleSanitizer {
	return &geminiRuleSanitizer{path: path, now: now}
}

// ApplyGeminiSanitizeRules applies optional rules to one Gemini system text.
// Callers must gate on the final Gemini model and pass only system text.
// Off returns the original string byte for byte, including invalid UTF-8.
func ApplyGeminiSanitizeRules(text string) string {
	return defaultGeminiRuleSanitizer.apply(text)
}

// ApplyGeminiSanitizeRulesWithReport supports opt-in diagnostics and audit mode.
func ApplyGeminiSanitizeRulesWithReport(text string) (string, GeminiSanitizeReport) {
	return defaultGeminiRuleSanitizer.applyWithReport(text)
}

func (s *geminiRuleSanitizer) apply(text string) string {
	result, _ := s.applyWithReport(text)
	return result
}

func (s *geminiRuleSanitizer) applyWithReport(text string) (string, GeminiSanitizeReport) {
	s.reloadIfDue()
	snapshot := s.snapshot.Load()
	report := GeminiSanitizeReport{Mode: "off", ConfigStatus: "unset"}
	if snapshot == nil {
		return text, report
	}
	report.Mode, report.ConfigStatus = snapshot.mode, snapshot.configStatus
	report.RuleCount = len(snapshot.rules)
	if snapshot.mode == "off" || len(snapshot.rules) == 0 {
		return text, report
	}
	if len(text) > geminiRulesMaxTextBytes {
		report.SkippedReason = "input_limit"
		return text, report
	}
	result := text
	for _, rule := range snapshot.rules {
		next, ok := applyGeminiLiteralRule(result, rule)
		if !ok {
			report.SkippedReason = "replacement_limit"
			return text, report
		}
		if next != result {
			report.MatchedRules = append(report.MatchedRules, rule.id)
		}
		result = next
	}
	report.WouldChange = result != text
	if snapshot.mode == "audit" {
		return text, report
	}
	report.Changed = report.WouldChange
	return result, report
}

func (s *geminiRuleSanitizer) reloadIfDue() {
	now := s.now()
	if next := s.nextCheck.Load(); next != 0 && now.UnixNano() < next {
		return
	}
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	now = s.now()
	if next := s.nextCheck.Load(); next != 0 && now.UnixNano() < next {
		return
	}
	defer s.nextCheck.Store(now.Add(geminiRulesReloadInterval).UnixNano())
	path := s.path()
	if path == "" {
		s.snapshot.Store(&geminiSanitizeSnapshot{mode: "off", configStatus: "unset"})
		return
	}
	if snapshot, err := loadGeminiSanitizeSnapshot(path); err == nil {
		// Publish only after the entire configuration has been validated.
		s.snapshot.Store(snapshot)
	} else {
		failed := &geminiSanitizeSnapshot{mode: "off", configStatus: "invalid_disabled"}
		if previous := s.snapshot.Load(); previous != nil && (previous.configStatus == "loaded" || previous.configStatus == "invalid_retained") {
			*failed = *previous
			failed.configStatus = "invalid_retained"
		}
		s.snapshot.Store(failed)
	}
}

func loadGeminiSanitizeSnapshot(path string) (*geminiSanitizeSnapshot, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > geminiRulesMaxFileBytes {
		return nil, fmt.Errorf("gemini rules must be a regular file of at most %d bytes", geminiRulesMaxFileBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > geminiRulesMaxFileBytes {
		return nil, fmt.Errorf("gemini rules file changed during open")
	}
	data, err := io.ReadAll(io.LimitReader(file, geminiRulesMaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > geminiRulesMaxFileBytes {
		return nil, fmt.Errorf("gemini rules file exceeds size limit")
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return nil, fmt.Errorf("gemini rules must be a JSON object")
	}
	mode := "off"
	config := geminiSanitizeConfig{Mode: &mode}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("gemini rules contain trailing data")
	}
	if config.Mode == nil {
		return nil, fmt.Errorf("invalid Gemini rules mode")
	}
	mode = *config.Mode
	switch mode {
	case "off", "audit", "merge", "replace":
	default:
		return nil, fmt.Errorf("invalid Gemini rules mode")
	}
	if len(config.Presets) > geminiRulesMaxCount || len(config.Rules) > geminiRulesMaxCount {
		return nil, fmt.Errorf("too many Gemini rules")
	}
	snapshot := &geminiSanitizeSnapshot{mode: mode, configStatus: "loaded"}
	seen := make(map[string]bool)
	for _, name := range config.Presets {
		if seen[name] {
			return nil, fmt.Errorf("duplicate Gemini preset")
		}
		seen[name] = true
		preset, ok := geminiSanitizePreset(name)
		if !ok {
			return nil, fmt.Errorf("unknown Gemini preset")
		}
		for i, rule := range preset {
			if err := appendGeminiSanitizeRule(snapshot, fmt.Sprintf("%s/%d", name, i+1), rule); err != nil {
				return nil, err
			}
		}
	}
	// Explicit presets run first; external rules can refine their neutral output.
	for i, rule := range config.Rules {
		if err := appendGeminiSanitizeRule(snapshot, fmt.Sprintf("rule/%d", i+1), rule); err != nil {
			return nil, err
		}
	}
	return snapshot, nil
}

func appendGeminiSanitizeRule(snapshot *geminiSanitizeSnapshot, id string, rule geminiSanitizeRuleConfig) error {
	if len(snapshot.rules) >= geminiRulesMaxCount {
		return fmt.Errorf("too many Gemini rules")
	}
	if rule.Pattern == "" || len(rule.Pattern) > geminiRulesMaxFieldBytes || len(rule.Replacement) > geminiRulesMaxFieldBytes {
		return fmt.Errorf("invalid Gemini rule field length")
	}
	pattern, err := regexp.Compile(rule.Pattern)
	if err != nil {
		return err
	}
	snapshot.rules = append(snapshot.rules, geminiSanitizeRule{id: id, pattern: pattern, replacement: rule.Replacement})
	return nil
}

// Replacements are literal text. Bound matching and expansion before allocating.
func applyGeminiLiteralRule(text string, rule geminiSanitizeRule) (string, bool) {
	matches := rule.pattern.FindAllStringIndex(text, geminiRulesMaxMatches+1)
	if len(matches) == 0 {
		return text, true
	}
	if len(matches) > geminiRulesMaxMatches {
		return text, false
	}
	size := len(text)
	for _, match := range matches {
		size += len(rule.replacement) - (match[1] - match[0])
		if size > geminiRulesMaxTextBytes {
			return text, false
		}
	}
	var output strings.Builder
	output.Grow(size)
	start := 0
	for _, match := range matches {
		_, _ = output.WriteString(text[start:match[0]])
		_, _ = output.WriteString(rule.replacement)
		start = match[1]
	}
	_, _ = output.WriteString(text[start:])
	return output.String(), true
}
