package service

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
)

// AdaptAntigravityGeminiRequest adapts an INNER generateContent JSON object after
// model mapping and protocol conversion, before v1internal wrapping/signing.
// Use for native Gemini, converted Claude messages, and converted chat/responses.
// Pass output_config.effort / reasoning_effort / reasoning.effort as effort;
// native thinkingLevel takes precedence. Non-Gemini targets are byte-for-byte
// unchanged. Model IDs and maxOutputTokens are never rewritten here.
func AdaptAntigravityGeminiRequest(body []byte, mappedModel, effort string) ([]byte, error) {
	model := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(mappedModel)), "models/")
	if !strings.HasPrefix(model, "gemini-") {
		return body, nil
	}
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("decode Gemini request: %w", err)
	}
	if req == nil {
		return nil, fmt.Errorf("Gemini request must be an object")
	}
	changed := false
	_, isGemini4 := antigravity.ResolveGemini4ThinkingConfig(model, "", nil)
	if isGemini4 {
		gc := map[string]json.RawMessage{}
		if raw := req["generationConfig"]; len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &gc); err != nil {
				return nil, fmt.Errorf("decode Gemini generationConfig: %w", err)
			}
		}
		tc := map[string]json.RawMessage{}
		if raw := gc["thinkingConfig"]; len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &tc); err != nil {
				return nil, fmt.Errorf("decode Gemini thinkingConfig: %w", err)
			}
		}
		var nativeLevel string
		if raw := tc["thinkingLevel"]; len(raw) > 0 {
			if err := json.Unmarshal(raw, &nativeLevel); err != nil {
				return nil, fmt.Errorf("decode Gemini thinkingLevel: %w", err)
			}
		}
		if nativeLevel != "" {
			effort = nativeLevel
		}
		var thinking *antigravity.ThinkingConfig
		if raw := tc["thinkingBudget"]; len(raw) > 0 {
			var budget int
			if err := json.Unmarshal(raw, &budget); err != nil {
				return nil, fmt.Errorf("decode Gemini thinkingBudget: %w", err)
			}
			thinking = &antigravity.ThinkingConfig{Type: "enabled", BudgetTokens: budget}
			if budget == 0 {
				thinking.Type = "disabled"
			}
			if nativeLevel != "" {
				thinking = nil
			}
		}
		cfg, _ := antigravity.ResolveGemini4ThinkingConfig(model, effort, thinking)
		delete(tc, "thinkingBudget")
		if cfg != nil && cfg.ThinkingLevel == "" && (strings.HasSuffix(model, "-low") || strings.HasSuffix(model, "-medium") || strings.HasSuffix(model, "-high") || strings.HasSuffix(model, "-xhigh") || strings.HasSuffix(model, "-tiered")) {
			delete(tc, "thinkingLevel")
			nativeLevel = ""
		}
		// Native levels are protocol fields, including values introduced upstream later.
		if nativeLevel == "" && cfg != nil && cfg.ThinkingLevel != "" {
			tc["thinkingLevel"], _ = json.Marshal(cfg.ThinkingLevel)
		}
		// Preserve includeThoughts, including an explicit false, and future fields.
		if len(tc) > 0 {
			gc["thinkingConfig"], _ = json.Marshal(tc)
		} else {
			delete(gc, "thinkingConfig")
		}
		if len(gc) > 0 {
			req["generationConfig"], _ = json.Marshal(gc)
		} else {
			delete(req, "generationConfig")
		}
		changed = true
	}
	if raw := req["contents"]; len(raw) > 0 && string(raw) != "null" {
		var contents []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &contents); err != nil {
			return nil, fmt.Errorf("decode Gemini contents: %w", err)
		}
		merged := make([]map[string]json.RawMessage, 0, len(contents))
		previousRole := ""
		for _, content := range contents {
			var role string
			_ = json.Unmarshal(content["role"], &role)
			// Do not discard unknown per-content metadata when merging.
			if len(merged) > 0 && (role == "user" || role == "model") && role == previousRole && len(content) == 2 && len(merged[len(merged)-1]) == 2 {
				prev := merged[len(merged)-1]
				var a, b []json.RawMessage
				if err := json.Unmarshal(prev["parts"], &a); err != nil {
					return nil, fmt.Errorf("decode Gemini parts: %w", err)
				}
				if err := json.Unmarshal(content["parts"], &b); err != nil {
					return nil, fmt.Errorf("decode Gemini parts: %w", err)
				}
				// Keep tool-result boundaries created by the protocol converter.
				if geminiPartsContainFunctionResponse(a) || geminiPartsContainFunctionResponse(b) {
					merged = append(merged, content)
					previousRole = role
					continue
				}
				prev["parts"], _ = json.Marshal(append(a, b...))
				changed = true
			} else {
				merged = append(merged, content)
			}
			previousRole = role
		}
		if len(merged) != len(contents) {
			req["contents"], _ = json.Marshal(merged)
		}
	}
	if !changed {
		return body, nil
	}
	return json.Marshal(req)
}

func geminiPartsContainFunctionResponse(parts []json.RawMessage) bool {
	for _, raw := range parts {
		var part map[string]json.RawMessage
		if json.Unmarshal(raw, &part) == nil {
			if _, exists := part["functionResponse"]; exists {
				return true
			}
		}
	}
	return false
}
