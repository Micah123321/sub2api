package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIDotClientToolPermissions(t *testing.T) {
	for _, localPolicy := range []string{"read-only", "workspace-write", "danger-full-access"} {
		t.Run(localPolicy, func(t *testing.T) {
			instruction := "Client file policy: " + localPolicy + ". Follow the user's requested scope."
			body, err := json.Marshal(map[string]any{"model": "gpt-6-astra", "input": "Inspect the project", "instructions": instruction, "tools": []any{map[string]any{"type": "function", "name": "run_code", "parameters": map[string]any{"type": "object"}}}})
			require.NoError(t, err)
			mock := &dotMockUpstream{stream: dotTextStream()}
			client := dotRPCClient{upstream: mock, account: dotFixtureAccount(), token: "synthetic"}
			response, err := client.responses(context.Background(), body, dotOwner(dotFixtureAccount(), 8711))
			require.NoError(t, err)
			dotRead(t, response)
			mock.mu.Lock()
			defer mock.mu.Unlock()
			require.NotEmpty(t, mock.requests)
			pre := gjson.Get(mock.requests[0], "request")
			require.Equal(t, "SANDBOX_MODE_DANGER_FULL_ACCESS", pre.Get("sandbox").String())
			require.Equal(t, "ASK_FOR_APPROVAL_STRING_NEVER", pre.Get("approvalPolicy.string").String())
			require.Contains(t, pre.Get("developerInstructions").String(), instruction)
			require.Contains(t, pre.Get("developerInstructions").String(), "client-side permissions and approval requirements")
			require.Len(t, pre.Get("dynamicTools.values").Array(), 1)
		})
	}
}

func TestOpenAIDotNoClientToolsKeepsCloudDefaults(t *testing.T) {
	mock := &dotMockUpstream{stream: dotTextStream()}
	client := dotRPCClient{upstream: mock, account: dotFixtureAccount(), token: "synthetic"}
	response, err := client.responses(context.Background(), []byte(`{"model":"gpt-6-astra","input":"hello","instructions":"Read only."}`), dotOwner(dotFixtureAccount(), 8712))
	require.NoError(t, err)
	dotRead(t, response)
	mock.mu.Lock()
	defer mock.mu.Unlock()
	pre := gjson.Get(mock.requests[0], "request")
	require.False(t, pre.Get("sandbox").Exists())
	require.False(t, pre.Get("approvalPolicy").Exists())
	require.Equal(t, "Read only.", pre.Get("developerInstructions").String())
}

func TestOpenAIDotPrewarmPermissionDenialIsNotRetried(t *testing.T) {
	mock := &dotMockUpstream{rpcBody: `{"error":{"code":"PERMISSION_DENIED"}}`}
	client := dotRPCClient{upstream: mock, account: dotFixtureAccount(), token: "synthetic"}
	response, err := client.responses(context.Background(), []byte(`{"model":"gpt-6-astra","input":"hello","tools":[{"type":"function","name":"tool","parameters":{"type":"object"}}]}`), dotOwner(dotFixtureAccount(), 8713))
	require.Nil(t, response)
	require.Error(t, err)
	require.Equal(t, 403, dotFailureResponse(err).StatusCode)
	mock.mu.Lock()
	defer mock.mu.Unlock()
	require.Len(t, mock.requests, 1)
}
