package geminicli

// Model represents a selectable Gemini model for UI/testing purposes.
// Keep JSON fields consistent with existing frontend expectations.
type Model struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	DisplayName string `json:"display_name"`
	CreatedAt   string `json:"created_at"`
}

// DefaultModels is the curated Gemini model list used by the admin UI "test account" flow.
var DefaultModels = []Model{
	{ID: "gemini-4-carbon-low", Type: "model", DisplayName: "Gemini 4 Carbon low", CreatedAt: ""},
	{ID: "gemini-4-carbon-medium", Type: "model", DisplayName: "Gemini 4 Carbon medium", CreatedAt: ""},
	{ID: "gemini-4-carbon-high", Type: "model", DisplayName: "Gemini 4 Carbon high", CreatedAt: ""},
	{ID: "gemini-4-neon", Type: "model", DisplayName: "Gemini 4 Neon", CreatedAt: ""},
	{ID: "gemini-4-neon-low", Type: "model", DisplayName: "Gemini 4 Neon low", CreatedAt: ""},
	{ID: "gemini-4-neon-medium", Type: "model", DisplayName: "Gemini 4 Neon medium", CreatedAt: ""},
	{ID: "gemini-4-neon-high", Type: "model", DisplayName: "Gemini 4 Neon high", CreatedAt: ""},
	{ID: "gemini-4-neon-xhigh", Type: "model", DisplayName: "Gemini 4 Neon xhigh", CreatedAt: ""},
	{ID: "gemini-4-neon-tiered", Type: "model", DisplayName: "Gemini 4 Neon tiered", CreatedAt: ""},
	{ID: "gemini-4-hydrogen", Type: "model", DisplayName: "Gemini 4 Hydrogen", CreatedAt: ""},
	{ID: "gemini-4-hydrogen-low", Type: "model", DisplayName: "Gemini 4 Hydrogen low", CreatedAt: ""},
	{ID: "gemini-4-hydrogen-medium", Type: "model", DisplayName: "Gemini 4 Hydrogen medium", CreatedAt: ""},
	{ID: "gemini-4-hydrogen-high", Type: "model", DisplayName: "Gemini 4 Hydrogen high", CreatedAt: ""},
	{ID: "gemini-4-hydrogen-xhigh", Type: "model", DisplayName: "Gemini 4 Hydrogen xhigh", CreatedAt: ""},
	{ID: "gemini-4-hydrogen-tiered", Type: "model", DisplayName: "Gemini 4 Hydrogen tiered", CreatedAt: ""},
	{ID: "gemini-4-argon-low", Type: "model", DisplayName: "Gemini 4 Argon low", CreatedAt: ""},
	{ID: "gemini-4-argon-medium", Type: "model", DisplayName: "Gemini 4 Argon medium", CreatedAt: ""},
	{ID: "gemini-4-argon-high", Type: "model", DisplayName: "Gemini 4 Argon high", CreatedAt: ""},
	{ID: "gemini-3.1-flash-image", Type: "model", DisplayName: "Gemini 3.1 Flash Image", CreatedAt: ""},
	{ID: "gemini-3.1-flash-image-preview", Type: "model", DisplayName: "Gemini 3.1 Flash Image Preview", CreatedAt: ""},
	{ID: "gemini-3.1-flash-lite-image", Type: "model", DisplayName: "Gemini 3.1 Flash Lite Image", CreatedAt: ""},
	{ID: "gemini-3-pro-image", Type: "model", DisplayName: "Gemini 3 Pro Image", CreatedAt: ""},
	{ID: "gemini-3-pro-image-preview", Type: "model", DisplayName: "Gemini 3 Pro Image Preview", CreatedAt: ""},
	{ID: "gemini-3-flash", Type: "model", DisplayName: "Gemini 3 Flash", CreatedAt: ""},
	{ID: "gemini-3-flash-preview", Type: "model", DisplayName: "Gemini 3 Flash Preview", CreatedAt: ""},
	{ID: "gemini-3.1-pro-preview", Type: "model", DisplayName: "Gemini 3.1 Pro Preview", CreatedAt: ""},
	{ID: "gemini-3.1-pro-preview-customtools", Type: "model", DisplayName: "Gemini 3.1 Pro Preview Custom Tools", CreatedAt: ""},
	{ID: "gemini-3.1-flash-lite", Type: "model", DisplayName: "Gemini 3.1 Flash Lite", CreatedAt: ""},
	{ID: "gemini-3.1-flash-lite-preview", Type: "model", DisplayName: "Gemini 3.1 Flash Lite Preview", CreatedAt: ""},
	{ID: "gemini-3.5-flash", Type: "model", DisplayName: "Gemini 3.5 Flash", CreatedAt: ""},
	{ID: "gemini-3.5-flash-lite", Type: "model", DisplayName: "Gemini 3.5 Flash Lite", CreatedAt: ""},
	{ID: "gemini-3.6-flash", Type: "model", DisplayName: "Gemini 3.6 Flash", CreatedAt: ""},
	{ID: "gemini-3.7-flash", Type: "model", DisplayName: "Gemini 3.7 Flash", CreatedAt: ""},
	{ID: "gemini-3.8-flash", Type: "model", DisplayName: "Gemini 3.8 Flash", CreatedAt: ""},
	{ID: "gemini-4-argon", Type: "model", DisplayName: "Gemini 4 Argon", CreatedAt: ""},
	{ID: "gemini-4-carbon", Type: "model", DisplayName: "Gemini 4 Carbon", CreatedAt: ""},
}

// GoogleOneModels is the conservative model set exposed for legacy Google One
// OAuth accounts. Newer subscription models are served through Antigravity
// OAuth rather than the retired consumer Gemini CLI / Code Assist channel.
var GoogleOneModels = []Model{
	{ID: "gemini-2.5-flash", Type: "model", DisplayName: "Gemini 2.5 Flash", CreatedAt: ""},
	{ID: "gemini-2.5-pro", Type: "model", DisplayName: "Gemini 2.5 Pro", CreatedAt: ""},
	{ID: "gemini-2.0-flash", Type: "model", DisplayName: "Gemini 2.0 Flash", CreatedAt: ""},
}

// GoogleOneModelMapping returns a new whitelist map for each account so callers
// cannot mutate the package-level catalog.
func GoogleOneModelMapping() map[string]string {
	mapping := make(map[string]string, len(GoogleOneModels))
	for _, model := range GoogleOneModels {
		mapping[model.ID] = model.ID
	}
	return mapping
}

// DefaultTestModel is the default model to preselect in test flows.
const DefaultTestModel = "gemini-3.5-flash"
