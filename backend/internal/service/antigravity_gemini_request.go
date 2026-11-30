package service

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"os"
	"sort"
	"strings"
)

type geminiActualModelContextKey struct{}

func actualAntigravityModel(body []byte, fallback string) string {
	if model := gjson.GetBytes(body, "model").String(); model != "" {
		return model
	}
	return fallback
}

func withGeminiActualModel(ctx context.Context, body []byte) context.Context {
	model := actualAntigravityModel(body, "")
	if !isAntigravityGeminiModel(model) {
		model = ""
	}
	return context.WithValue(ctx, geminiActualModelContextKey{}, model)
}

func geminiActualModel(ctx context.Context) string {
	model, _ := ctx.Value(geminiActualModelContextKey{}).(string)
	return model
}

func (s *GatewayService) WithGeminiSingleAccountGroup(ctx context.Context, groupID *int64) context.Context {
	return WithGeminiSingleAccountGroup(ctx, s.isSingleAntigravityAccountGroup(ctx, groupID))
}

type geminiSingleAccountContextKey struct{}

// WithGeminiSingleAccountGroup only affects the bare Gemini 429 fallback.
func WithGeminiSingleAccountGroup(ctx context.Context, single bool) context.Context {
	return context.WithValue(ctx, geminiSingleAccountContextKey{}, single)
}

func isGeminiSingleAccountGroup(ctx context.Context) bool {
	single, _ := ctx.Value(geminiSingleAccountContextKey{}).(bool)
	return single
}

// Apply configured rules to text fields without rewriting tool arguments or data.
func prepareAntigravityGeminiRequest(body []byte, model, effort string, options ...antigravityGeminiRequestOptions) ([]byte, error) {
	mode := geminiRequestOptions(options).systemPromptMode
	if isAntigravityGeminiModel(model) && mode != "legacy" {
		adapted, err := AdaptAntigravityGeminiRequest(body, model, effort)
		if err != nil {
			return nil, err
		}
		prepared, err := antigravity.ApplyGeminiSystemPrompt(adapted, mode)
		if os.Getenv("GEMINI_SANITIZE_DIAGNOSTICS") == "1" {
			logger.LegacyPrintf("service.antigravity_gateway", "gemini_system_prompt mode=%s applied=%t", mode, err == nil)
		}
		return prepared, err
	}
	var summary antigravity.GeminiSanitizeReport
	checked, wouldChange, changed := 0, 0, 0
	matched, skipped := map[string]struct{}{}, map[string]struct{}{}
	prepared, err := prepareAntigravityGeminiRequestWithSanitizer(body, model, effort, func(text string) string {
		cleaned, report := antigravity.ApplyGeminiSanitizeRulesWithReport(text)
		summary = report
		checked++
		if report.WouldChange {
			wouldChange++
		}
		if report.Changed {
			changed++
		}
		for _, rule := range report.MatchedRules {
			matched[rule] = struct{}{}
		}
		if report.SkippedReason != "" {
			skipped[report.SkippedReason] = struct{}{}
		}
		return cleaned
	})
	// Emit one bounded metadata-only summary, even for long message histories.
	if checked > 0 && os.Getenv("GEMINI_SANITIZE_DIAGNOSTICS") == "1" {
		rules, reasons := make([]string, 0, len(matched)), make([]string, 0, len(skipped))
		for rule := range matched {
			rules = append(rules, rule)
		}
		for reason := range skipped {
			reasons = append(reasons, reason)
		}
		sort.Strings(rules)
		sort.Strings(reasons)
		logger.LegacyPrintf("service.antigravity_gateway", "gemini_sanitize mode=%s config=%s rules=%d matched=%s would_change=%t changed=%t skipped=%s fields_checked=%d fields_would_change=%d fields_changed=%d applied=%t", summary.Mode, summary.ConfigStatus, summary.RuleCount, strings.Join(rules, ","), wouldChange > 0, changed > 0, strings.Join(reasons, ","), checked, wouldChange, changed, err == nil)
	}
	return prepared, err
}

func prepareAntigravityGeminiRequestWithSanitizer(body []byte, model, effort string, sanitize func(string) string) ([]byte, error) {
	if !isAntigravityGeminiModel(model) {
		return body, nil
	}
	adapted, err := AdaptAntigravityGeminiRequest(body, model, effort)
	if err != nil {
		return nil, err
	}
	return sanitizeAntigravityGeminiTextFields(adapted, sanitize)
}

func transformGeminiScopedClaudeRequest(req *antigravity.ClaudeRequest, projectID, model string, opts antigravity.TransformOptions, options ...antigravityGeminiRequestOptions) ([]byte, error) {
	requestOptions := geminiRequestOptions(options)
	// The transformer gates this option on the final model, including search remaps.
	opts.PreserveGeminiSystem = requestOptions.systemPromptMode != "legacy"
	body, err := antigravity.TransformClaudeToGeminiWithOptions(req, projectID, model, opts)
	if err != nil || !isAntigravityGeminiModel(actualAntigravityModel(body, model)) {
		return body, err
	}
	effort := ""
	if req.OutputConfig != nil {
		effort = req.OutputConfig.Effort
	}
	actualModel := gjson.GetBytes(body, "model").String()
	inner, err := prepareAntigravityGeminiRequest([]byte(gjson.GetBytes(body, "request").Raw), actualModel, effort, requestOptions)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, "request", inner)
}
