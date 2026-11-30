//go:build unit

package service

import (
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestV0226ObservedUsageBilling(t *testing.T) {
	billing := NewBillingService(&config.Config{}, nil)
	charge := func(model string, usage *ClaudeUsage) *CostBreakdown {
		t.Helper()
		cost, err := billing.CalculateCost(model, UsageTokens{InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, CacheReadTokens: usage.CacheReadInputTokens}, 1)
		require.NoError(t, err)
		return cost
	}
	t.Run("anthropic partial and cumulative", func(t *testing.T) {
		for name, parse := range messageStartUsageParsers() {
			t.Run(name, func(t *testing.T) {
				usage := &ClaudeUsage{}
				parse(`{"type":"message_start","message":{"usage":{"input_tokens":2,"output_tokens":8,"cache_read_input_tokens":1000}}}`, usage)
				require.InDelta(t, 0.000426, charge("claude-sonnet-4", usage).TotalCost, 1e-12)
				parse(`{"type":"message_delta","usage":{"output_tokens":20}}`, usage)
				require.InDelta(t, 0.000606, charge("claude-sonnet-4", usage).TotalCost, 1e-12)
			})
		}
	})
	t.Run("gemini empty trailers retain billable counts", func(t *testing.T) {
		stream := strings.Join([]string{
			`data: {"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":13,"cachedContentTokenCount":3,"candidatesTokenCount":4,"thoughtsTokenCount":1}}`,
			`data: {"usageMetadata":{}}`,
			`data: {"usageMetadata":null}`,
			`data: [DONE]`, "",
		}, string([]byte{10, 10}))
		_, usage, err := collectGeminiSSE(nil, strings.NewReader(stream), false)
		require.NoError(t, err)
		require.NotNil(t, usage)
		require.InDelta(t, 0.0000703, charge("gemini-4-argon", usage).TotalCost, 1e-12)
	})
}
