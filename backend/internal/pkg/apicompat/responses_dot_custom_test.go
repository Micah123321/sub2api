package apicompat

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestOpenAIDotKeepsProductionServerSearchBuffered(t *testing.T) {
	for _, id := range []string{"xs_123", "as_123", "provider_custom_123"} {
		response := &ResponsesResponse{Status: "completed", Output: []ResponsesOutput{{Type: "custom_tool_call", CallID: id, Name: "x_keyword_search", Input: "{}"}}}
		chat := ResponsesToChatCompletions(response, "grok-fixture")
		require.Empty(t, chat.Choices[0].Message.ToolCalls)
		require.Equal(t, "stop", chat.Choices[0].FinishReason)
		require.Len(t, response.Output, 1)
	}
}

func TestOpenAIDotCustomToolBufferedChat(t *testing.T) {
	r := ResponsesToChatCompletions(&ResponsesResponse{ID: "resp_dot_fixture", Status: "completed", Output: []ResponsesOutput{{Type: "custom_tool_call", CallID: "call_dot_fixture", Name: "apply_patch", Input: "patch content"}}}, "fixture")
	require.Len(t, r.Choices[0].Message.ToolCalls, 1)
	require.Equal(t, "patch content", r.Choices[0].Message.ToolCalls[0].Function.Arguments)
	require.Equal(t, "tool_calls", r.Choices[0].FinishReason)
}
