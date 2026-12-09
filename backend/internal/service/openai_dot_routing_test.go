package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func dotRoutingFixture(t *testing.T, keyID int64, calls int) (*Account, *dotSession, []string) {
	t.Helper()
	account := &Account{ID: 78101, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{78100},
		Credentials: map[string]any{"chatgpt_account_id": "routing-workspace"}, Extra: map[string]any{"openai_dot_enabled": true}}
	state := &dotSession{Owner: dotOwner(account, keyID), LastResponse: "resp_dot_" + uuid.NewString(),
		Expires: time.Now().Add(time.Hour), Pending: make(map[string]string)}
	var ids []string
	for i := 0; i < calls; i++ {
		id := "call_dot_" + uuid.NewString()
		ids = append(ids, id)
		state.Pending[id] = fmt.Sprintf("request-%d", i)
	}
	dotSessions.Lock()
	dotSessions.responses[state.LastResponse] = state
	for _, id := range ids {
		dotSessions.calls[state.Owner+":"+id] = state
	}
	dotSessions.Unlock()
	t.Cleanup(func() {
		dotSessions.Lock()
		defer dotSessions.Unlock()
		for id, saved := range dotSessions.responses {
			if saved == state {
				delete(dotSessions.responses, id)
			}
		}
		for id, saved := range dotSessions.calls {
			if saved == state {
				delete(dotSessions.calls, id)
			}
		}
	})
	return account, state, ids
}

func TestOpenAIDotRoutingOwnershipAndReadOnly(t *testing.T) {
	account, state, _ := dotRoutingFixture(t, 78102, 0)
	expires := state.Expires
	body := []byte(fmt.Sprintf(`{"previous_response_id":%q,"input":"next"}`, state.LastResponse))
	for i := 0; i < 2; i++ {
		route, err := ResolveOpenAIDotContinuation(78102, OpenAIDotProtocolResponses, body)
		require.NoError(t, err)
		require.Equal(t, account.ID, route.accountID)
		require.False(t, state.Busy)
		require.Equal(t, expires, state.Expires)
	}
	_, err := ResolveOpenAIDotContinuation(78103, OpenAIDotProtocolResponses, body)
	status, _, ok := OpenAIDotRoutingError(err)
	require.True(t, ok)
	require.Equal(t, http.StatusBadRequest, status)
}

func TestOpenAIDotRoutingLatestToolBatch(t *testing.T) {
	_, state, ids := dotRoutingFixture(t, 78102, 2)
	for _, tc := range []struct{ name, protocol, body string }{
		{"responses delta", OpenAIDotProtocolResponses, fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":%q},{"type":"custom_tool_call_output","call_id":%q}]}`, ids[0], ids[1])},
		{"responses history", OpenAIDotProtocolResponses, fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":"call_dot_consumed"},{"role":"assistant","content":"old answer"},{"type":"function_call","call_id":%q},{"type":"function_call_output","call_id":%q},{"type":"custom_tool_call_output","call_id":%q}]}`, ids[0], ids[0], ids[1])},
		{"chat history", OpenAIDotProtocolChat, fmt.Sprintf(`{"messages":[{"role":"tool","tool_call_id":"call_dot_consumed"},{"role":"assistant","content":"old answer"},{"role":"tool","tool_call_id":%q},{"role":"tool","tool_call_id":%q}]}`, ids[0], ids[1])},
		{"messages history", OpenAIDotProtocolMessages, fmt.Sprintf(`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_dot_consumed"}]},{"role":"assistant","content":[{"type":"text","text":"old answer"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":%q},{"type":"tool_result","tool_use_id":%q},{"type":"text","text":"continue"}]}]}`, ids[0], ids[1])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route, err := ResolveOpenAIDotContinuation(78102, tc.protocol, []byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, state.LastResponse, route.responseID)
			require.Equal(t, ids, route.callIDs)
			_, err = ResolveOpenAIDotContinuation(78103, tc.protocol, []byte(tc.body))
			status, _, _ := OpenAIDotRoutingError(err)
			require.Equal(t, http.StatusBadRequest, status)
		})
	}
}

func TestOpenAIDotRoutingRejectsInvalidHandles(t *testing.T) {
	for _, name := range []string{"unknown response", "unknown call", "expired", "stale response", "busy", "partial batch", "duplicate", "mixed sessions"} {
		t.Run(name, func(t *testing.T) {
			_, state, ids := dotRoutingFixture(t, 78102, 2)
			body := fmt.Sprintf(`{"previous_response_id":%q,"input":[{"type":"function_call_output","call_id":%q},{"type":"function_call_output","call_id":%q}]}`, state.LastResponse, ids[0], ids[1])
			wantStatus := http.StatusBadRequest
			switch name {
			case "unknown response":
				body = `{"previous_response_id":"resp_dot_unknown"}`
			case "unknown call":
				body = `{"input":[{"type":"function_call_output","call_id":"call_dot_unknown"}]}`
			case "expired":
				state.Expires = time.Now().Add(-time.Second)
			case "stale response":
				state.LastResponse = "resp_dot_newer"
			case "busy":
				state.Busy = true
				wantStatus = http.StatusConflict
			case "partial batch":
				body = fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":%q}]}`, ids[0])
			case "duplicate":
				body = fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":%q},{"type":"function_call_output","call_id":%q}]}`, ids[0], ids[0])
			case "mixed sessions":
				_, _, other := dotRoutingFixture(t, 78102, 1)
				body = fmt.Sprintf(`{"input":[{"type":"function_call_output","call_id":%q},{"type":"function_call_output","call_id":%q}]}`, ids[0], other[0])
			}
			route, err := ResolveOpenAIDotContinuation(78102, OpenAIDotProtocolResponses, []byte(body))
			require.Nil(t, route)
			status, _, ok := OpenAIDotRoutingError(err)
			require.True(t, ok)
			require.Equal(t, wantStatus, status)
		})
	}
}

func TestOpenAIDotRoutingLeavesCodexAndConsumedHistoryAlone(t *testing.T) {
	for _, tc := range []struct{ protocol, body string }{
		{OpenAIDotProtocolResponses, `{"previous_response_id":"resp_codex","input":[{"type":"function_call_output","call_id":"call_codex"}]}`},
		{OpenAIDotProtocolResponses, `{"input":[{"type":"function_call_output","call_id":"call_dot_consumed"},{"role":"user","content":"new question"}]}`},
		{OpenAIDotProtocolChat, `{"messages":[{"role":"tool","tool_call_id":"call_dot_consumed"},{"role":"user","content":"new question"}]}`},
		{OpenAIDotProtocolMessages, `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_dot_consumed"}]},{"role":"assistant","content":"answer"},{"role":"user","content":"new question"}]}`},
	} {
		route, err := ResolveOpenAIDotContinuation(78102, tc.protocol, []byte(tc.body))
		require.NoError(t, err)
		require.Nil(t, route)
	}
}

func TestOpenAIDotRoutingSchedulerKeepsOriginalAccount(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	original, state, _ := dotRoutingFixture(t, 78102, 0)
	original.Priority = 10
	other := Account{ID: 78104, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
		Schedulable: true, Concurrency: 1, GroupIDs: []int64{78100}}
	groupID := int64(78100)
	for _, name := range []string{"eligible", "wrong group", "failed", "disabled Dot", "disabled account", "workspace changed", "model restricted", "profit veto"} {
		t.Run(name, func(t *testing.T) {
			account := *original
			account.Credentials = map[string]any{"chatgpt_account_id": "routing-workspace"}
			account.Extra = map[string]any{"openai_dot_enabled": true}
			group := groupID
			failed := map[int64]struct{}{999999: {}}
			ctx := context.Background()
			switch name {
			case "wrong group":
				group++
			case "failed":
				failed[account.ID] = struct{}{}
			case "disabled Dot":
				account.Extra["openai_dot_enabled"] = false
			case "disabled account":
				account.Schedulable = false
			case "workspace changed":
				account.Credentials["chatgpt_account_id"] = "different-workspace"
			case "model restricted":
				account.Credentials["model_mapping"] = map[string]any{"other-model": "other-model"}
			case "profit veto":
				ctx = context.WithValue(ctx, openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{groupID: groupID, threshold: 0.1, pricingAt: time.Now()})
				profitControlTestAccountWithRate(&account, 0.9)
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{RunMode: config.RunModeSimple},
				accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{other, account}}}
			route, err := ResolveOpenAIDotContinuation(78102, OpenAIDotProtocolResponses, []byte(fmt.Sprintf(`{"previous_response_id":%q}`, state.LastResponse)))
			require.NoError(t, err)
			selection, _, err := svc.SelectAccountWithSchedulerForDotContinuation(ctx, route, &group, state.LastResponse, "", "gpt-routing", failed,
				OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI)
			if name == "eligible" {
				require.NoError(t, err)
				require.Equal(t, original.ID, selection.Account.ID)
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
				// Without a Dot hint, normal account priority still applies.
				selection, _, err = svc.SelectAccountWithSchedulerForDotContinuation(ctx, nil, &group, "", "", "gpt-routing", nil,
					OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI)
				require.NoError(t, err)
				require.Equal(t, other.ID, selection.Account.ID)
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
			} else {
				require.Error(t, err)
				require.Nil(t, selection)
			}
			wantFailed := 1
			if name == "failed" {
				wantFailed = 2
			}
			require.Len(t, failed, wantFailed)
		})
	}
}

func TestOpenAIDotRoutingAutoFallbackRecovery(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	original, state, _ := dotRoutingFixture(t, 78102, 0)
	state.AutoFallback = true
	original.Extra = map[string]any{OpenAIDotFallbackActiveKey: false, "openai_dot_enabled": false}
	svc := &OpenAIGatewayService{cfg: &config.Config{RunMode: config.RunModeSimple}, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{*original}}}
	group := int64(78100)
	route, err := ResolveOpenAIDotContinuation(78102, OpenAIDotProtocolResponses, []byte(fmt.Sprintf(`{"previous_response_id":%q}`, state.LastResponse)))
	require.NoError(t, err)
	selected, _, err := svc.SelectAccountWithSchedulerForDotContinuation(context.Background(), route, &group, state.LastResponse, "", "gpt-routing", nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI)
	require.NoError(t, err)
	require.True(t, selected.Account.IsOpenAIDotEnabled())
	require.False(t, original.IsOpenAIDotEnabled())
	svc.blockDotQuotaScheduling(original, time.Now().Add(time.Minute))
	blocked, _, blockedErr := svc.SelectAccountWithSchedulerForDotContinuation(context.Background(), route, &group, state.LastResponse, "", "gpt-routing", nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI)
	require.Error(t, blockedErr)
	require.Nil(t, blocked)
	if selected.ReleaseFunc != nil {
		selected.ReleaseFunc()
	}
}

func TestOpenAIDotRoutingSlimSnapshot(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("workspaceChanged=%v", changed), func(t *testing.T) {
			original, state, _ := dotRoutingFixture(t, 78102, 0)
			slim := *original
			slim.Credentials = nil
			full := *original
			if changed {
				full.Credentials = map[string]any{"chatgpt_account_id": "other-workspace"}
			}
			cache := &openAISnapshotCacheStub{snapshotAccounts: []*Account{&slim}, accountsByID: map[int64]*Account{full.ID: &full}}
			svc := &OpenAIGatewayService{cfg: &config.Config{RunMode: config.RunModeSimple}, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{full}}, schedulerSnapshot: &SchedulerSnapshotService{cache: cache}}
			group := int64(78100)
			route, err := ResolveOpenAIDotContinuation(78102, OpenAIDotProtocolResponses, []byte(fmt.Sprintf(`{"previous_response_id":%q}`, state.LastResponse)))
			require.NoError(t, err)
			selected, _, err := svc.SelectAccountWithSchedulerForDotContinuation(context.Background(), route, &group, state.LastResponse, "", "gpt-routing", nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI)
			if changed {
				require.Error(t, err)
				require.Nil(t, selected)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, selected)
			require.Equal(t, full.ID, selected.Account.ID)
			if selected.ReleaseFunc != nil {
				selected.ReleaseFunc()
			}
		})
	}
}

func TestOpenAIDotRoutingRejectsSessionAdvanceBeforeScheduling(t *testing.T) {
	_, state, _ := dotRoutingFixture(t, 78102, 0)
	route, err := ResolveOpenAIDotContinuation(78102, OpenAIDotProtocolResponses, []byte(fmt.Sprintf(`{"previous_response_id":%q}`, state.LastResponse)))
	require.NoError(t, err)
	dotSessions.Lock()
	state.LastResponse = strings.Replace(state.LastResponse, "resp_dot_", "resp_dot_next_", 1)
	dotSessions.Unlock()
	groupID := int64(78100)
	// A zero-dependency service proves rejection precedes all repository access.
	selection, _, err := (&OpenAIGatewayService{}).SelectAccountWithSchedulerForDotContinuation(context.Background(), route, &groupID, "", "", "gpt-routing", nil,
		OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI)
	require.Nil(t, selection)
	status, _, _ := OpenAIDotRoutingError(err)
	require.Equal(t, http.StatusBadRequest, status)
}
