package antigravity

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"strings"
	"testing"
)

func TestGeminiSystemPromptTransport(t *testing.T) {
	require.Len(t, GeminiNativeSystemPrefix, 296)
	policy := strings.Repeat("Preserve all developer restrictions.\n", 5000)
	parts := []any{map[string]any{"text": policy}, map[string]any{"text": "Second instruction", "thoughtSignature": "fixture-signature"}}
	original, err := json.Marshal(map[string]any{"systemInstruction": map[string]any{"role": "user", "parts": parts, "custom": "retained"}, "contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}}, "tools": []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object", "maximum": json.Number("9007199254740993")}}}}}, "custom": json.Number("9007199254740993")})
	require.NoError(t, err)
	for _, mode := range []string{"legacy", "native_prefix", "native_history", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			got, err := ApplyGeminiSystemPrompt(original, mode)
			require.NoError(t, err)
			if mode == "legacy" || mode == "invalid" {
				require.Equal(t, original, got)
				return
			}
			require.JSONEq(t, gjson.GetBytes(original, "tools").Raw, gjson.GetBytes(got, "tools").Raw)
			require.Equal(t, "9007199254740993", gjson.GetBytes(got, "custom").Raw)
			require.Equal(t, "retained", gjson.GetBytes(got, "systemInstruction.custom").String())
			if mode == "native_history" {
				require.Equal(t, policy, gjson.GetBytes(got, "contents.0.parts.0.text").String())
				require.Equal(t, "fixture-signature", gjson.GetBytes(got, "contents.0.parts.1.thoughtSignature").String())
				require.Equal(t, "model", gjson.GetBytes(got, "contents.1.role").String())
				require.Equal(t, "hello", gjson.GetBytes(got, "contents.2.parts.0.text").String())
				require.Equal(t, GeminiNativeSystemPrefix+geminiInstructionBridge, gjson.GetBytes(got, "systemInstruction.parts.0.text").String())
				require.Len(t, gjson.GetBytes(got, "systemInstruction.parts").Array(), 1)
			} else {
				require.Equal(t, GeminiNativeSystemPrefix, gjson.GetBytes(got, "systemInstruction.parts.0.text").String())
				require.Equal(t, policy, gjson.GetBytes(got, "systemInstruction.parts.1.text").String())
				require.JSONEq(t, gjson.GetBytes(original, "contents").Raw, gjson.GetBytes(got, "contents").Raw)
			}
			again, err := ApplyGeminiSystemPrompt(got, mode)
			require.NoError(t, err)
			require.Equal(t, got, again)
		})
	}
}

func TestGeminiSystemPromptEmptyAndMalformed(t *testing.T) {
	for _, body := range []string{
		"null", "[]", "{}",
		`{"systemInstruction":[],"contents":[{}]}`,
		`{"systemInstruction":{"parts":{}},"contents":[{}]}`,
		`{"contents":{}}`,
	} {
		_, err := ApplyGeminiSystemPrompt([]byte(body), "native_history")
		require.Error(t, err, body)
	}
	for _, body := range []string{
		`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`,
		`{"systemInstruction":{"parts":[]},"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`,
	} {
		got, err := ApplyGeminiSystemPrompt([]byte(body), "native_history")
		require.NoError(t, err)
		require.Len(t, gjson.GetBytes(got, "contents").Array(), 1)
		require.Equal(t, GeminiNativeSystemPrefix, gjson.GetBytes(got, "systemInstruction.parts.0.text").String())
	}
}

func TestGeminiSystemPromptRejectsIncompleteBridge(t *testing.T) {
	for _, first := range []any{map[string]any{"role": "user"}, map[string]any{"role": "model", "parts": []any{map[string]any{"text": "not instructions"}}}} {
		body, err := json.Marshal(map[string]any{
			"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": GeminiNativeSystemPrefix + geminiInstructionBridge}}},
			"contents":          []any{first, map[string]any{"role": "model", "parts": []any{map[string]any{"text": geminiInstructionAck}}}, map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
		})
		require.NoError(t, err)
		_, err = ApplyGeminiSystemPrompt(body, "native_history")
		require.ErrorContains(t, err, "instruction history is incomplete")
	}
}
