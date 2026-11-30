package apicompat

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestV0226IndexlessInterleavedAndLateIDs(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "interleaved", true: "late id"}[late], func(t *testing.T) {
			state := NewChatCompletionsToResponsesStreamState("fixture")
			first := map[string]any{"type": "function", "function": map[string]any{"name": "lookup", "arguments": `{"city":`}}
			if !late {
				first["id"] = "call_a"
				first["index"] = 0
			}
			payload := func(call map[string]any) string {
				b, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{call}}}}})
				require.NoError(t, err)
				return string(b)
			}
			chunks := []string{payload(first)}
			if !late {
				chunks = append(chunks, payload(map[string]any{"index": 1, "id": "call_b", "type": "function", "function": map[string]any{"name": "lookup", "arguments": `{"city":"Beijing"}`}}))
			}
			chunks = append(chunks, payload(map[string]any{"id": "call_a", "function": map[string]any{"arguments": `"Shanghai"}`}}))
			events := feedChatChunks(t, state, chunks)
			require.NoError(t, state.ValidateToolCallArguments())
			events = append(events, FinalizeChatCompletionsResponsesStream(state)...)
			calls := doneFunctionCalls(events)
			expected := 2
			if late {
				expected = 1
			}
			require.Len(t, calls, expected)
			require.Equal(t, "call_a", calls[0].CallID)
			require.JSONEq(t, `{"city":"Shanghai"}`, calls[0].Arguments)
		})
	}
}

func TestV0226ChatObjectArgumentsPreserved(t *testing.T) {
	req := &ResponsesRequest{Model: "fixture", Input: json.RawMessage(`[{"role":"user","content":"weather"},{"type":"function_call","call_id":"call_a","name":"lookup","arguments":{"city":"Shanghai"}},{"type":"function_call_output","call_id":"call_a","output":"sunny"}]`)}
	got, err := ResponsesToChatCompletionsRequest(req)
	require.NoError(t, err)
	var calls []ChatToolCall
	for _, m := range got.Messages {
		calls = append(calls, m.ToolCalls...)
	}
	require.Len(t, calls, 1)
	require.JSONEq(t, `{"city":"Shanghai"}`, calls[0].Function.Arguments)
}
