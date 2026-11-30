// Package gemini provides minimal fallback model metadata for Gemini native endpoints.
// It is used when upstream model listing is unavailable (e.g. OAuth token missing AI Studio scopes).
package gemini

import "strings"

type Model struct {
	Name                       string   `json:"name"`
	DisplayName                string   `json:"displayName,omitempty"`
	Description                string   `json:"description,omitempty"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods,omitempty"`
}

type ModelsListResponse struct {
	Models []Model `json:"models"`
}

func DefaultModels() []Model {
	methods := []string{"generateContent", "streamGenerateContent"}
	return []Model{
		{Name: "models/gemini-4-carbon-low", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-carbon-medium", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-carbon-high", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-neon", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-neon-low", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-neon-medium", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-neon-high", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-neon-xhigh", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-neon-tiered", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-hydrogen", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-hydrogen-low", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-hydrogen-medium", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-hydrogen-high", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-hydrogen-xhigh", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-hydrogen-tiered", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-argon-low", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-argon-medium", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-argon-high", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.1-flash-image", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.1-flash-image-preview", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.1-flash-lite-image", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3-pro-image", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3-pro-image-preview", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3-flash", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3-flash-preview", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.1-pro-preview", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.1-pro-preview-customtools", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.1-flash-lite", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.1-flash-lite-preview", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.5-flash", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.5-flash-lite", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.6-flash", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.7-flash", SupportedGenerationMethods: methods},
		{Name: "models/gemini-3.8-flash", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-argon", SupportedGenerationMethods: methods},
		{Name: "models/gemini-4-carbon", SupportedGenerationMethods: methods},
	}
}

func HasFallbackModel(model string) bool {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return false
	}
	if !strings.HasPrefix(trimmed, "models/") {
		trimmed = "models/" + trimmed
	}
	for _, model := range DefaultModels() {
		if model.Name == trimmed {
			return true
		}
	}
	return false
}

func FallbackModelsList() ModelsListResponse {
	return ModelsListResponse{Models: DefaultModels()}
}

func FallbackModel(model string) Model {
	methods := []string{"generateContent", "streamGenerateContent"}
	if model == "" {
		return Model{Name: "models/unknown", SupportedGenerationMethods: methods}
	}
	if len(model) >= 7 && model[:7] == "models/" {
		return Model{Name: model, SupportedGenerationMethods: methods}
	}
	return Model{Name: "models/" + model, SupportedGenerationMethods: methods}
}
