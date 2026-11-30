//go:build unit

package service

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestGPT61TerraCodexUltraUsageEffort(t *testing.T) {
	body := []byte(`{"model":"gpt-6.1-terra","reasoning":{"effort":"ultra"}}`)
	effort := extractOpenAIReasoningEffortFromBody(body, "gpt-6.1-terra")
	require.NotNil(t, effort, "Codex ultra effort must not disappear from usage records")
	require.Equal(t, "ultra", *effort)
	require.Empty(t, normalizeOpenAIReasoningEffortForModel("ultra", "gpt-5.4"))
}
