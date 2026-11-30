package apicompat

import (
	"encoding/json"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestResponsesStopPassthroughStringAndArray(t *testing.T) {
	for _, stop := range []string{`"END"`, `["END","STOP"]`} {
		t.Run(stop, func(t *testing.T) {
			var request ResponsesRequest
			require.NoError(t, json.Unmarshal([]byte(`{"model":"fixture","input":"hello","stop":`+stop+`}`), &request))
			converted, err := ResponsesToChatCompletionsRequestWithOptions(&request, nil)
			require.NoError(t, err)
			wire, err := json.Marshal(converted)
			require.NoError(t, err)
			var result map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(wire, &result))
			require.JSONEq(t, stop, string(result["stop"]))
		})
	}
}
