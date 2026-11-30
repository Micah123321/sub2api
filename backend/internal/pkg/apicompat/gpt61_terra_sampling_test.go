package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGPT61TerraSamplingWithReasoningDisabled(t *testing.T) {
	sampling := 0.7
	for _, model := range []string{"gpt-6.1-terra", "openai/GPT_6.1_TERRA"} {
		for _, effort := range []string{"none", "low", "medium", "high", "xhigh", "max"} {
			t.Run(model+"/"+effort, func(t *testing.T) {
				chat, err := ChatCompletionsToResponses(&ChatCompletionsRequest{
					Model: model, ReasoningEffort: effort, Temperature: &sampling, TopP: &sampling,
					Messages: []ChatMessage{{Role: "user", Content: json.RawMessage(`"hello"`)}},
				})
				require.NoError(t, err)
				if effort == "none" {
					require.Equal(t, &sampling, chat.Temperature)
					require.Equal(t, &sampling, chat.TopP)
				} else {
					require.Nil(t, chat.Temperature)
					require.Nil(t, chat.TopP)
				}
				for _, disabled := range []bool{false, true} {
					req := &AnthropicRequest{
						Model: model, OutputConfig: &AnthropicOutputConfig{Effort: effort},
						Temperature: &sampling, TopP: &sampling,
						Messages: []AnthropicMessage{{Role: "user", Content: json.RawMessage(`"hello"`)}},
					}
					if disabled {
						req.Thinking = &AnthropicThinking{Type: "disabled"}
					}
					anthropic, err := AnthropicToResponses(req)
					require.NoError(t, err)
					if effort == "none" || disabled {
						require.Equal(t, &sampling, anthropic.Temperature)
						require.Equal(t, &sampling, anthropic.TopP)
					} else {
						require.Nil(t, anthropic.Temperature)
						require.Nil(t, anthropic.TopP)
					}
				}
			})
		}
	}
}
