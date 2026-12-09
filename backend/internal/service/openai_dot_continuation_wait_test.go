package service

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func dotReadUntilEvent(t *testing.T, reader *bufio.Reader, kind string) gjson.Result {
	t.Helper()
	for {
		line, err := reader.ReadString(10)
		require.NoError(t, err)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		event := gjson.Parse(strings.TrimSpace(strings.TrimPrefix(line, "data: ")))
		if event.Get("type").String() == kind {
			return event
		}
	}
}

type dotWaitObservedContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *dotWaitObservedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestOpenAIDotContinuationWaitsInsideRequest(t *testing.T) {
	for _, protocol := range []string{OpenAIDotProtocolResponses, OpenAIDotProtocolChat, OpenAIDotProtocolMessages} {
		t.Run(protocol, func(t *testing.T) {
			account, state, _ := dotRoutingFixture(t, 78102, 0)
			state.Busy = true
			state.Model = "fixture-model"
			state.Turn = "fixture-turn"
			state.Tools = map[string]dotTool{"tool_0": {Kind: "function", Name: "echo"}}
			state.Answered = map[string]bool{}
			id := "resp_dot_" + uuid.NewString()
			deadline, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			ctx, cancel := context.WithCancel(deadline)
			defer cancel()
			cloudReader, cloudWriter := io.Pipe()
			clientReader, clientWriter := io.Pipe()
			defer cloudWriter.Close()
			defer clientReader.Close()
			mock := &dotMockUpstream{}
			client := dotRPCClient{upstream: mock, account: account, token: "synthetic"}
			go client.pump(ctx, cancel, cloudReader, clientWriter, state, id)
			release := make(chan struct{})
			tool := map[string]any{"result": map[string]any{"serverRequest": map[string]any{"itemToolCall": map[string]any{"id": "fixture-request", "params": map[string]any{"turnId": "fixture-turn", "tool": "tool_0", "arguments": map[string]any{"value": 1}}}}}}
			raw, _ := json.Marshal(tool)
			go func() {
				_, _ = cloudWriter.Write(append(raw, 10))
				select {
				case <-release:
				case <-ctx.Done():
				}
				cloudWriter.Close()
			}()
			reader := bufio.NewReader(clientReader)
			event := dotReadUntilEvent(t, reader, "response.output_item.added")
			callID := event.Get("item.call_id").String()
			require.NotEmpty(t, callID)
			var request any
			switch protocol {
			case OpenAIDotProtocolResponses:
				request = map[string]any{"previous_response_id": id, "input": []any{map[string]any{"type": "function_call_output", "call_id": callID, "output": "done"}}}
			case OpenAIDotProtocolChat:
				request = map[string]any{"messages": []any{map[string]any{"role": "tool", "tool_call_id": callID, "content": "done"}}}
			default:
				request = map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": callID, "content": "done"}}}}}
			}
			body, _ := json.Marshal(request)
			// The original immediate lookup reproduces the reported 400 for this body.
			_, err := ResolveOpenAIDotContinuation(78102, protocol, body)
			status, _, _ := OpenAIDotRoutingError(err)
			require.Equal(t, 400, status)
			observed := &dotWaitObservedContext{Context: deadline, entered: make(chan struct{})}
			type answer struct {
				route *OpenAIDotContinuation
				err   error
			}
			result := make(chan answer, 1)
			go func() {
				route, err := ResolveOpenAIDotContinuationContext(observed, 78102, protocol, body)
				result <- answer{route, err}
			}()
			select {
			case <-observed.entered:
			case <-deadline.Done():
				t.Fatal("resolver did not wait for publication")
			}
			close(release)
			_, err = io.Copy(io.Discard, reader)
			require.NoError(t, err)
			select {
			case answer := <-result:
				require.NoError(t, answer.err)
				require.Equal(t, account.ID, answer.route.accountID)
				require.Equal(t, id, answer.route.responseID)
			case <-deadline.Done():
				t.Fatal("continuation did not resume")
			}
			require.Empty(t, mock.requests, "waiting must not replay any upstream side effect")
			require.Nil(t, dotPendingPublication(78102, protocol, body), "published handles must leave the waiting registry")
		})
	}
}

func TestOpenAIDotContinuationWaitKeepsOwnershipAndCancellation(t *testing.T) {
	account, state, _ := dotRoutingFixture(t, 78102, 0)
	id := "resp_dot_" + uuid.NewString()
	pending := dotBeginPublication(dotOwner(account, 78102), id)
	defer pending.finish()
	body, _ := json.Marshal(map[string]any{"previous_response_id": id})
	observed := &dotWaitObservedContext{Context: context.Background(), entered: make(chan struct{})}
	route, err := ResolveOpenAIDotContinuationContext(observed, 78103, OpenAIDotProtocolResponses, body)
	require.Nil(t, route)
	status, _, _ := OpenAIDotRoutingError(err)
	require.Equal(t, 400, status)
	select {
	case <-observed.entered:
		t.Fatal("a different API key must never wait for this session")
	default:
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	route, err = ResolveOpenAIDotContinuationContext(ctx, 78102, OpenAIDotProtocolResponses, body)
	require.Nil(t, route)
	status, _, _ = OpenAIDotRoutingError(err)
	require.Equal(t, http.StatusRequestTimeout, status)
	require.Same(t, pending, dotPendingPublication(78102, OpenAIDotProtocolResponses, body))
	pending.finish()
	route, err = ResolveOpenAIDotContinuationContext(context.Background(), 78102, OpenAIDotProtocolResponses, body)
	require.Nil(t, route)
	status, _, _ = OpenAIDotRoutingError(err)
	require.Equal(t, 400, status, "an aborted publication must not start a new conversation")
	dotSessions.Lock()
	saved := dotSessions.responses[state.LastResponse]
	dotSessions.Unlock()
	require.Same(t, state, saved)
}

func TestOpenAIDotContinuationWaitIsBounded(t *testing.T) {
	account, _, _ := dotRoutingFixture(t, 78102, 0)
	id := "resp_dot_" + uuid.NewString()
	pending := dotBeginPublication(dotOwner(account, 78102), id)
	defer pending.finish()
	body, _ := json.Marshal(map[string]any{"previous_response_id": id})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	route, err := ResolveOpenAIDotContinuationContext(ctx, 78102, OpenAIDotProtocolResponses, body)
	require.Nil(t, route)
	status, _, _ := OpenAIDotRoutingError(err)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.NoError(t, ctx.Err(), "server wait must expire before the caller deadline")
}

func TestOpenAIDotContinuationReadyBeforeTerminalFrameDrains(t *testing.T) {
	account := dotFixtureAccount()
	owner := dotOwner(account, 78102)
	client := dotRPCClient{upstream: &dotMockUpstream{stream: dotTextStream()}, account: account, token: "synthetic"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	response, err := client.responses(ctx, []byte(`{"model":"fixture-model","input":"hi"}`), owner)
	require.NoError(t, err)
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	event := dotReadUntilEvent(t, reader, "response.completed")
	id := event.Get("response.id").String()
	route, err := ResolveOpenAIDotContinuation(78102, OpenAIDotProtocolResponses, []byte(fmt.Sprintf(`{"previous_response_id":%q,"input":"next"}`, id)))
	require.NoError(t, err, "terminal response must be resumable without waiting for [DONE] to drain")
	require.Equal(t, account.ID, route.accountID)
	state, err := dotCheckout(owner, id, nil)
	require.NoError(t, err)
	defer func() { dotDrop(state); dotRelease(state) }()
	_, err = io.Copy(io.Discard, reader)
	require.NoError(t, err)
	dotSessions.Lock()
	busy := state.Busy
	dotSessions.Unlock()
	require.True(t, busy, "old stream cleanup must not release the next request's checkout")
}
