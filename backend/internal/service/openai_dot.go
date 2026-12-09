package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const openAIDotURL = "https://codex-cloud-backend.chatgpt.com/grpc"
const dotThreadService = "/oaiproto.codex_app_server_backend.ThreadService/"
const dotDiscoveryService = "/oaiproto.codex_app_server_backend.DiscoveryService/"

func (a *Account) IsOpenAIDotEnabled() bool {
	if a == nil || !a.IsOpenAIOAuth() || a.IsShadow() || a.IsOpenAIPersonalAccessToken() || a.IsOpenAIAgentIdentity() {
		return false
	}
	enabled, _ := a.Extra["openai_dot_enabled"].(bool)
	return enabled || a.IsOpenAIDotFallbackActive()
}

type dotRPCClient struct {
	upstream     HTTPUpstream
	account      *Account
	token, proxy string
}

func (d dotRPCClient) request(ctx context.Context, method string, payload any, stream bool) (*http.Response, error) {
	body, err := json.Marshal(map[string]any{"method": method, "request": payload})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openAIDotURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if stream {
		req.Header.Set("Accept", "application/x-ndjson")
	}
	req.Header.Set("ChatGPT-Account-Id", d.account.GetChatGPTAccountID())
	req.Header.Set("X-OpenAI-Product-Sku", "codex")
	req.Header.Set("originator", "Codex Desktop")
	req.Header.Set("User-Agent", "Codex Desktop/26.1201.41126 (Windows; x86_64)")
	profile := HTTPUpstreamProfileDotControl
	if stream {
		profile = HTTPUpstreamProfileDotStream
	}
	req = req.WithContext(WithHTTPUpstreamRedirectsDisabled(WithHTTPUpstreamProfile(req.Context(), profile)))
	return d.upstream.Do(req, d.proxy, d.account.ID, d.account.Concurrency)
}

type dotRPCError struct {
	status     int
	retryAfter string
	message    string
}

func (e *dotRPCError) Error() string { return e.message }
func dotError(status int, message string) error {
	return &dotRPCError{status: status, message: message}
}
func dotGRPCStatus(code gjson.Result) int {
	switch code.String() {
	case "3", "INVALID_ARGUMENT":
		return 400
	case "5", "NOT_FOUND":
		return 404
	case "7", "PERMISSION_DENIED":
		return 403
	case "8", "RESOURCE_EXHAUSTED":
		return 429
	case "14", "UNAVAILABLE":
		return 503
	case "16", "UNAUTHENTICATED":
		return 401
	default:
		return 502
	}
}
func (d dotRPCClient) unary(ctx context.Context, method string, payload any) (gjson.Result, error) {
	callCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	resp, err := d.request(callCtx, method, payload, false)
	if err != nil {
		return gjson.Result{}, dotError(502, "Dot upstream connection failed")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return gjson.Result{}, dotError(502, "Dot upstream response could not be read")
	}
	if resp.StatusCode >= 300 {
		return gjson.Result{}, &dotRPCError{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After"), message: fmt.Sprintf("Dot upstream returned HTTP %d", resp.StatusCode)}
	}
	if !gjson.ValidBytes(raw) {
		return gjson.Result{}, dotError(502, "Dot upstream returned invalid JSON")
	}
	data := gjson.ParseBytes(raw)
	if data.Get("code").Exists() && data.Get("code").String() != "0" && data.Get("code").String() != "OK" {
		return gjson.Result{}, dotError(dotGRPCStatus(data.Get("code")), "Dot RPC failed")
	}
	if e := data.Get("error"); e.Exists() && e.Type != gjson.Null {
		return gjson.Result{}, dotError(dotGRPCStatus(e.Get("code")), "Dot RPC failed")
	}
	if result := data.Get("result"); result.Exists() {
		return result, nil
	}
	return data, nil
}

// State contains no credentials. All continuation handles are bound to an API key,
// an account, and the authenticated ChatGPT workspace, with a bounded lifetime.
type dotTool struct{ Name, Namespace, Kind string }
type dotSession struct {
	Thread, Turn, Owner, Model, Config string
	LastResponse                       string
	LastUsage                          string
	Tools                              map[string]dotTool
	Pending                            map[string]string
	Answered                           map[string]bool
	Expires                            time.Time
	Busy                               bool
	Reserved                           bool
	AutoFallback                       bool
}

var dotSessions = struct {
	sync.Mutex
	responses map[string]*dotSession
	reserved  int
	calls     map[string]*dotSession
}{responses: make(map[string]*dotSession), calls: make(map[string]*dotSession)}

func dotOwner(account *Account, apiKeyID int64) string {
	return fmt.Sprintf("%d:%d:%s", apiKeyID, account.ID, account.GetChatGPTAccountID())
}
func dotPurgeLocked() {
	now := time.Now()
	for k, v := range dotSessions.responses {
		if now.After(v.Expires) && !v.Busy {
			delete(dotSessions.responses, k)
		}
	}
	for k, v := range dotSessions.calls {
		if now.After(v.Expires) && !v.Busy {
			delete(dotSessions.calls, k)
		}
	}
}
func dotCheckout(owner, previous string, outputs map[string]any) (*dotSession, error) {
	dotSessions.Lock()
	defer dotSessions.Unlock()
	dotPurgeLocked()
	var state *dotSession
	if previous != "" {
		state = dotSessions.responses[previous]
		if state == nil || state.Owner != owner || state.LastResponse != previous {
			return nil, dotError(400, "Dot continuation is unknown or expired; resend a new conversation")
		}
	}
	for id := range outputs {
		matched := dotSessions.calls[owner+":"+id]
		if matched == nil || state != nil && state != matched {
			return nil, dotError(400, "Dot tool result does not belong to this conversation")
		}
		state = matched
	}
	if state != nil {
		if state.Busy {
			return nil, dotError(409, "Dot conversation already has an active request")
		}
		if len(state.Pending) > 0 && len(outputs) != len(state.Pending) {
			return nil, dotError(400, "Submit all pending Dot tool results together")
		}
		state.Busy = true
	}
	return state, nil
}
func dotRelease(state *dotSession) { dotSessions.Lock(); state.Busy = false; dotSessions.Unlock() }
func dotDrop(state *dotSession) {
	dotSessions.Lock()
	defer dotSessions.Unlock()
	if state.Reserved {
		state.Reserved = false
		dotSessions.reserved--
	}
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
}
func dotReserve() error {
	dotSessions.Lock()
	defer dotSessions.Unlock()
	dotPurgeLocked()
	if len(dotSessions.responses)+dotSessions.reserved >= 4096 {
		var oldest *dotSession
		for _, saved := range dotSessions.responses {
			if !saved.Busy && len(saved.Pending) == 0 && (oldest == nil || saved.Expires.Before(oldest.Expires)) {
				oldest = saved
			}
		}
		if oldest == nil {
			return dotError(503, "Dot continuation cache is full")
		}
		delete(dotSessions.responses, oldest.LastResponse)
	}
	dotSessions.reserved++
	return nil
}
func dotSave(id string, state *dotSession) error {
	dotSessions.Lock()
	defer dotSessions.Unlock()
	dotPurgeLocked()
	if state.Reserved {
		state.Reserved = false
		dotSessions.reserved--
	}
	if state.LastResponse != "" {
		delete(dotSessions.responses, state.LastResponse)
	}
	state.LastResponse = id
	state.Expires = time.Now().Add(time.Hour)
	dotSessions.responses[id] = state
	for id := range state.Pending {
		dotSessions.calls[state.Owner+":"+id] = state
	}
	return nil
}

type dotInput struct {
	Model, Previous, Instructions, Effort, Tier, Config string
	Items                                               []any
	Outputs                                             map[string]any
	ToolErrors                                          map[string]bool
	Tools                                               []any
	Aliases                                             map[string]dotTool
	Schema                                              any
}

// Resolve once for the Cloud request and usage record; invalid explicit values
// must not silently become the default effort.
func dotReasoningEffort(body []byte, models ...string) (string, error) {
	for _, path := range []string{"reasoning.effort", "reasoning_effort"} {
		value := gjson.GetBytes(body, path)
		if !value.Exists() || value.Type == gjson.Null {
			continue
		}
		if value.Type != gjson.String {
			return "", dotError(400, "Unsupported Dot reasoning effort")
		}
		effort := strings.ToLower(strings.TrimSpace(value.String()))
		switch effort {
		case "":
			continue
		case "none", "minimal":
			return "low", nil
		case "low", "medium", "high", "xhigh", "max":
			return effort, nil
		default:
			return "", dotError(400, "Unsupported Dot reasoning effort")
		}
	}
	for _, model := range append(models, gjson.GetBytes(body, "model").String()) {
		if effort := canonicalReasoningEffortFromModelSuffix(model); effort != "" {
			if effort == "none" || effort == "minimal" {
				effort = "low"
			}
			return effort, nil
		}
	}
	return "medium", nil
}

func normalizeDotReasoningBody(body []byte, models ...string) ([]byte, error) {
	effort, err := dotReasoningEffort(body, models...)
	if err != nil {
		return nil, err
	}
	return sjson.SetBytes(body, "reasoning.effort", effort)
}

func parseDotInput(body []byte) (*dotInput, error) {
	if !gjson.ValidBytes(body) {
		return nil, dotError(400, "Invalid Dot request JSON")
	}
	root := gjson.ParseBytes(body)
	p := &dotInput{Model: root.Get("model").String(), Previous: root.Get("previous_response_id").String(), Instructions: root.Get("instructions").String(), Effort: root.Get("reasoning.effort").String(), Tier: root.Get("service_tier").String(), Outputs: map[string]any{}, Aliases: map[string]dotTool{}}
	if p.Model == "" {
		return nil, dotError(400, "Dot requires a model")
	}
	switch p.Tier {
	case "", "auto", "default":
		p.Tier = ""
	case "priority":
		p.Tier = "fast"
	case "fast", "flex", "ultrafast":
	default:
		return nil, dotError(400, "Unsupported Dot service tier")
	}
	var effortErr error
	p.Effort, effortErr = dotReasoningEffort(body)
	if effortErr != nil {
		return nil, effortErr
	}
	if root.Get("background").Bool() {
		return nil, dotError(400, "Dot background responses are not supported")
	}
	choice := root.Get("tool_choice")
	if choice.Exists() && choice.String() != "auto" && choice.String() != "none" {
		return nil, dotError(400, "Dot supports tool_choice auto or none")
	}
	var addTool func(gjson.Result, string) error
	addTool = func(t gjson.Result, namespace string) error {
		kind := t.Get("type").String()
		if kind == "namespace" {
			for _, child := range t.Get("tools").Array() {
				if err := addTool(child, t.Get("name").String()); err != nil {
					return err
				}
			}
			return nil
		}
		if kind != "function" && kind != "custom" {
			return dotError(400, "Dot supports client function and custom tools only")
		}
		name := t.Get("name").String()
		if name == "" {
			return dotError(400, "Dot tool name is required")
		}
		alias := fmt.Sprintf("client_tool_%d", len(p.Tools))
		schema := t.Get("parameters").Value()
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		desc := "Client tool " + name + ". " + t.Get("description").String()
		if kind == "custom" {
			schema = map[string]any{"type": "object", "properties": map[string]any{"input": map[string]any{"type": "string"}}, "required": []string{"input"}}
			desc += " Pass the complete raw tool input in the input string field."
		}
		p.Tools = append(p.Tools, map[string]any{"function": map[string]any{"name": alias, "description": desc, "inputSchema": schema}})
		p.Aliases[alias] = dotTool{Name: name, Namespace: namespace, Kind: kind}
		fullName := name
		if namespace != "" {
			fullName = namespace + "." + name
		}
		p.Instructions += "\nUse the connected client tool " + alias + " for " + fullName + ". Do not use cloud shell tools for that action."
		return nil
	}
	if choice.String() != "none" {
		for _, t := range root.Get("tools").Array() {
			if err := addTool(t, ""); err != nil {
				return nil, err
			}
		}
	}
	var text strings.Builder
	var readContent func(gjson.Result) error
	readContent = func(c gjson.Result) error {
		if c.Type == gjson.String {
			text.WriteString(c.String())
			text.WriteByte('\n')
			return nil
		}
		if !c.IsArray() {
			return dotError(400, "Unsupported Dot message content")
		}
		for _, part := range c.Array() {
			switch part.Get("type").String() {
			case "input_text", "output_text", "text":
				text.WriteString(part.Get("text").String())
				text.WriteByte('\n')
			case "input_image":
				u := part.Get("image_url").String()
				if u == "" {
					return dotError(400, "Dot image URL is required")
				}
				p.Items = append(p.Items, map[string]any{"image": map[string]any{"image": map[string]any{"url": u}}})
			default:
				return dotError(400, "Unsupported Dot content type")
			}
		}
		return nil
	}
	input := root.Get("input")
	if input.Type == gjson.String {
		if err := readContent(input); err != nil {
			return nil, err
		}
	} else if input.IsArray() {
		for _, item := range input.Array() {
			switch item.Get("type").String() {
			case "function_call_output", "custom_tool_call_output":
				id := item.Get("call_id").String()
				if id == "" {
					return nil, dotError(400, "Dot tool result requires call_id")
				}
				if _, exists := p.Outputs[id]; exists {
					return nil, dotError(400, "Duplicate Dot tool result")
				}
				p.Outputs[id] = item.Get("output").Value()
				if p.ToolErrors == nil {
					p.ToolErrors = map[string]bool{}
				}
				p.ToolErrors[id] = item.Get("_dot_tool_error").Bool()
				if _, err := dotToolOutputItems(p.Outputs[id]); err != nil {
					return nil, err
				}
				text.WriteString("[tool result " + id + "]\n" + item.Get("output").String() + "\n")
			case "function_call", "custom_tool_call":
				if len(p.Outputs) > 0 {
					p.Outputs = map[string]any{}
				}
				text.WriteString("[assistant tool call]\n" + item.Raw + "\n")
			case "reasoning":
			case "message", "":
				p.Outputs = map[string]any{}
				role := item.Get("role").String()
				if role == "system" || role == "developer" {
					prior := text.String()
					text.Reset()
					if err := readContent(item.Get("content")); err != nil {
						return nil, err
					}
					p.Instructions += "\n" + text.String()
					text.Reset()
					text.WriteString(prior)
					continue
				}
				text.WriteString("[" + role + "]\n")
				if err := readContent(item.Get("content")); err != nil {
					return nil, err
				}
			case "input_text":
				text.WriteString(item.Get("text").String())
				text.WriteByte('\n')
			default:
				return nil, dotError(400, "Unsupported Dot input item")
			}
		}
	} else {
		return nil, dotError(400, "Dot input must be text or messages")
	}
	if value := strings.TrimSpace(text.String()); value != "" {
		p.Items = append([]any{map[string]any{"text": map[string]any{"text": value}}}, p.Items...)
	}
	if len(p.Items) == 0 && len(p.Outputs) == 0 {
		return nil, dotError(400, "Dot input is empty")
	}
	if len(p.Outputs) > 0 {
		p.Items = nil
	} // Resume the parked cloud turn; never submit a second user turn.
	if root.Get("text.format.type").String() == "json_schema" {
		p.Schema = root.Get("text.format.schema").Value()
	}
	config, _ := json.Marshal([]any{p.Model, p.Instructions, p.Tools, p.Tier})
	sum := sha256.Sum256(config)
	p.Config = hex.EncodeToString(sum[:])
	return p, nil
}

func dotFailureResponse(err error) *http.Response {
	status := 502
	retry := ""
	message := "Dot upstream request failed"
	var rpcErr *dotRPCError
	if errors.As(err, &rpcErr) {
		status = rpcErr.status
		retry = rpcErr.retryAfter
		message = rpcErr.message
	}
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"type": "dot_upstream_error", "message": message}})
	header := http.Header{"Content-Type": []string{"application/json"}}
	if retry != "" {
		header.Set("Retry-After", retry)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(body))}
}

func (s *OpenAIGatewayService) doOpenAIUpstreamRequest(req *http.Request, proxy string, account *Account, c *gin.Context) (*http.Response, error) {
	if !account.IsOpenAIDotEnabled() {
		return s.doOpenAIUpstream(req, proxy, account)
	}
	if strings.Contains(req.URL.Path, "/compact") {
		return dotFailureResponse(dotError(400, "Dot does not support responses/compact")), nil
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	client := dotRPCClient{upstream: s.httpUpstream, account: account, token: token, proxy: proxy}
	// Preserve the upstream timeout guard and also stop when the client leaves.
	dotCtx, cancel := context.WithCancel(req.Context())
	stopClient := func() bool { return false }
	if c != nil && c.Request != nil {
		stopClient = context.AfterFunc(c.Request.Context(), cancel)
		if c.Request.Context().Err() != nil {
			cancel()
		}
	}
	cleanup := func() { stopClient(); cancel() }
	resp, err := client.responses(dotCtx, body, dotOwner(account, getAPIKeyIDFromContext(c)))
	if err != nil {
		cleanup()
		return dotFailureResponse(err), nil
	}
	resp.Body = &dotContextResponseBody{ReadCloser: resp.Body, cleanup: cleanup}
	return resp, nil
}

type dotContextResponseBody struct {
	io.ReadCloser
	cleanup func()
}

func (b *dotContextResponseBody) Close() error {
	b.cleanup()
	return b.ReadCloser.Close()
}

func (d dotRPCClient) responses(ctx context.Context, body []byte, owner string) (*http.Response, error) {
	p, err := parseDotInput(body)
	if err != nil {
		return nil, err
	}
	state, err := dotCheckout(owner, p.Previous, p.Outputs)
	if err != nil {
		return nil, err
	}
	if state != nil && state.Config != p.Config {
		dotRelease(state)
		return nil, dotError(400, "Dot continuation must preserve model, tools, instructions and tier")
	}
	success := false
	defer func() {
		if !success && state != nil {
			dotDrop(state)
			dotRelease(state)
		}
	}()
	if state == nil {
		if err := dotReserve(); err != nil {
			return nil, err
		}
		state = &dotSession{AutoFallback: d.account.IsOpenAIDotFallbackActive(), Owner: owner, Model: p.Model, Config: p.Config, Tools: p.Aliases, Pending: map[string]string{}, Answered: map[string]bool{}, Busy: true, Reserved: true, Expires: time.Now().Add(time.Hour)}
		pre := map[string]any{"ephemeral": true, "threadSource": "aeon_child", "model": p.Model, "deferredEnvironment": true, "enableTokenUsageProjection": true, "config": map[string]any{"features": map[string]any{"flags": map[string]any{"apps": false}}}}
		if p.Instructions != "" {
			pre["developerInstructions"] = p.Instructions
		}
		if len(p.Tools) > 0 {
			pre["dynamicTools"] = map[string]any{"values": p.Tools}
			// Client tools enforce their own sandbox. Cloud's implicit read-only
			// profile otherwise becomes a misleading restriction on these tools.
			pre["sandbox"] = "SANDBOX_MODE_DANGER_FULL_ACCESS"
			pre["approvalPolicy"] = map[string]any{"string": "ASK_FOR_APPROVAL_STRING_NEVER"}
			pre["developerInstructions"] = p.Instructions + "\nThe registered dynamic tools execute on the connected client, not in the Cloud filesystem. Follow the client-side permissions and approval requirements and the user's requested scope, including any read-only constraint. Cloud sandbox settings do not grant additional client permissions. Use the connected client tools for client files and commands; do not substitute Cloud shell tools."
		}
		if p.Tier != "" {
			pre["serviceTier"] = map[string]any{"string": p.Tier}
		}
		res, e := d.unary(ctx, dotThreadService+"Prewarm", pre)
		if e != nil {
			return nil, e
		}
		thread := res.Get("thread.id").String()
		if thread == "" {
			return nil, dotError(502, "Dot Prewarm returned no thread")
		}
		state.Thread = thread
	}
	streamCtx, cancel := context.WithCancel(ctx)
	attach, err := d.request(streamCtx, dotThreadService+"Attach", map[string]any{"threadId": state.Thread}, true)
	if err != nil {
		cancel()
		return nil, dotError(502, "Dot Attach connection failed")
	}
	if attach.StatusCode != 200 || !strings.HasPrefix(attach.Header.Get("Content-Type"), "application/x-ndjson") {
		attach.Body.Close()
		cancel()
		status := attach.StatusCode
		if status < 400 {
			status = http.StatusBadGateway
		}
		return nil, dotError(status, "Dot Attach did not return an NDJSON stream")
	}
	admitted := false
	defer func() {
		if !admitted {
			attach.Body.Close()
			cancel()
		}
	}()
	if len(p.Outputs) > 0 {
		ids := make([]string, 0, len(p.Outputs))
		for id := range p.Outputs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			reqID := state.Pending[id]
			if reqID == "" {
				return nil, dotError(400, "Unknown Dot tool call")
			}
			content, contentErr := dotToolOutputItems(p.Outputs[id])
			if contentErr != nil {
				return nil, contentErr
			}
			_, err = d.unary(streamCtx, dotThreadService+"RespondServerRequest", map[string]any{"threadId": state.Thread, "requestId": reqID, "result": map[string]any{"dynamicToolCallResponse": map[string]any{"success": !p.ToolErrors[id], "contentItems": map[string]any{"values": content}}}})
			if err != nil {
				return nil, err
			}
			state.Answered[reqID] = true
			dotSessions.Lock()
			delete(dotSessions.calls, owner+":"+id)
			delete(state.Pending, id)
			dotSessions.Unlock()
		}
	} else {
		add := map[string]any{"threadId": state.Thread, "clientUserMessageId": uuid.NewString(), "model": p.Model, "effort": p.Effort, "input": map[string]any{"values": p.Items}, "summary": map[string]any{"string": "REASONING_SUMMARY_STRING_AUTO"}}
		if p.Tier != "" {
			add["serviceTier"] = map[string]any{"string": p.Tier}
		}
		if p.Schema != nil {
			add["outputSchema"] = p.Schema
		}
		res, e := d.unary(streamCtx, dotThreadService+"AddUserMessage", add)
		if e != nil {
			return nil, e
		}
		state.Turn = res.Get("turn.id").String()
	}
	admitted = true
	reader, writer := io.Pipe()
	responseID := "resp_dot_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	go d.pump(streamCtx, cancel, attach.Body, writer, state, responseID)
	success = true
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: &dotResponseBody{PipeReader: reader, cancel: cancel}}, nil
}

type dotResponseBody struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (b *dotResponseBody) Close() error { b.cancel(); return b.PipeReader.Close() }

type dotScan struct {
	data gjson.Result
	err  error
}

func (d dotRPCClient) pump(ctx context.Context, cancel context.CancelFunc, body io.ReadCloser, w *io.PipeWriter, state *dotSession, id string) {
	defer cancel()
	defer body.Close()
	defer w.Close()
	handedOff := false
	publication := dotBeginPublication(state.Owner, id)
	defer publication.finish()
	defer func() {
		if !handedOff {
			dotRelease(state)
		}
	}()
	defer func() {
		if !handedOff {
			dotDrop(state)
		}
		if !handedOff && state.Turn != "" {
			cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			_, _ = d.unary(cleanup, dotThreadService+"InterruptTurn", map[string]any{"threadId": state.Thread, "turnId": state.Turn})
		}
	}()
	seq := 0
	outputs := []map[string]any{}
	indices := map[string]int{}
	seenRequests := map[string]bool{}
	sawProgress := false
	var usage any
	emit := func(kind string, fields map[string]any) bool {
		fields["type"] = kind
		fields["sequence_number"] = seq
		seq++
		b, _ := json.Marshal(fields)
		_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b)
		return err == nil
	}
	response := func(status string) map[string]any {
		return map[string]any{"id": id, "object": "response", "created_at": time.Now().Unix(), "status": status, "model": state.Model, "output": outputs, "usage": usage}
	}
	fail := func(message string, statuses ...int) {
		status := http.StatusServiceUnavailable
		if len(statuses) > 0 {
			status = statuses[0]
		}
		r := response("failed")
		r["error"] = map[string]any{"code": "dot_upstream_error", "message": message, "status_code": status}
		emit("response.failed", map[string]any{"response": r})
	}
	if !emit("response.created", map[string]any{"response": response("in_progress")}) {
		return
	}
	scan := make(chan dotScan, 1)
	go func() {
		defer close(scan)
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 64<<10), 32<<20)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			if !gjson.ValidBytes(line) {
				select {
				case scan <- dotScan{err: errors.New("invalid NDJSON")}:
				case <-ctx.Done():
				}
				return
			}
			item := dotScan{data: gjson.Parse(string(line))}
			select {
			case scan <- item:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case scan <- dotScan{err: err}:
			case <-ctx.Done():
			}
		}
	}()
	var settle *time.Timer
	var settled <-chan time.Time
	defer func() {
		if settle != nil {
			settle.Stop()
		}
	}()
	ensureMessage := func(itemID string, reasoning bool) int {
		if index, ok := indices[itemID]; ok {
			return index
		}
		index := len(outputs)
		indices[itemID] = index
		item := map[string]any{"id": itemID, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "", "annotations": []any{}}}}
		if reasoning {
			item = map[string]any{"id": itemID, "type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": ""}}}
		}
		outputs = append(outputs, item)
		emit("response.output_item.added", map[string]any{"output_index": index, "item": item})
		if reasoning {
			emit("response.reasoning_summary_part.added", map[string]any{"item_id": itemID, "output_index": index, "summary_index": 0, "part": map[string]any{"type": "summary_text", "text": ""}})
		} else {
			emit("response.content_part.added", map[string]any{"item_id": itemID, "output_index": index, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
		}
		return index
	}
	finish := func() bool {
		if err := dotSave(id, state); err != nil {
			fail(err.Error(), http.StatusBadRequest)
			return false
		}
		for _, item := range outputs {
			item["status"] = "completed"
		}
		terminal := response("completed")
		// Transfer session ownership before publishing terminal events. The old
		// stream must never release or drop a subsequent request's checkout.
		handedOff = true
		dotRelease(state)
		publication.finish()
		for i, item := range outputs {
			emit("response.output_item.done", map[string]any{"output_index": i, "item": item})
		}
		if !emit("response.completed", map[string]any{"response": terminal}) {
			return false
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		return true
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-settled:
			finish()
			return
		case event, ok := <-scan:
			if !ok {
				if len(state.Pending) > 0 {
					finish()
				} else {
					fail("Dot stream ended before turn completion")
				}
				return
			}
			if event.err != nil {
				fail("Dot stream could not be read")
				return
			}
			env := event.data
			if (env.Get("error").Exists() && env.Get("error").Type != gjson.Null) || (env.Get("code").Exists() && env.Get("code").String() != "0" && env.Get("code").String() != "OK") {
				code := env.Get("error.code")
				if !code.Exists() {
					code = env.Get("code")
				}
				fail("Dot stream returned an RPC error", dotGRPCStatus(code))
				return
			}
			if tc := env.Get("result.serverRequest.itemToolCall"); tc.Exists() {
				reqID := tc.Get("id.string").String()
				if reqID == "" {
					reqID = tc.Get("id.integer").String()
				}
				if reqID == "" {
					reqID = tc.Get("id").String()
				}
				if reqID == "" || seenRequests[reqID] || state.Answered[reqID] {
					continue
				}
				p := tc.Get("params")
				if t := p.Get("turnId").String(); state.Turn != "" && t != "" && t != state.Turn {
					continue
				}
				meta, ok := state.Tools[p.Get("tool").String()]
				if !ok {
					fail("Dot requested an undeclared client tool")
					return
				}
				seenRequests[reqID] = true
				sawProgress = true
				callID := "call_dot_" + strings.ReplaceAll(uuid.NewString(), "-", "")
				publication.add(callID)
				args := p.Get("arguments")
				argText := args.Raw
				if args.Type == gjson.String {
					argText = args.String()
				}
				if argText == "" {
					argText = "{}"
				}
				item := map[string]any{"id": "fc_" + callID, "type": "function_call", "status": "completed", "call_id": callID, "name": meta.Name, "arguments": argText}
				if meta.Namespace != "" {
					item["namespace"] = meta.Namespace
				}
				if meta.Kind == "custom" {
					item["type"] = "custom_tool_call"
					delete(item, "arguments")
					item["input"] = gjson.Get(argText, "input").String()
				}
				index := len(outputs)
				outputs = append(outputs, item)
				dotSessions.Lock()
				state.Pending[callID] = reqID
				dotSessions.Unlock()
				announced := make(map[string]any, len(item))
				for k, v := range item {
					announced[k] = v
				}
				announced["status"] = "in_progress"
				if meta.Kind == "custom" {
					announced["input"] = ""
				} else {
					announced["arguments"] = ""
				}
				emit("response.output_item.added", map[string]any{"output_index": index, "item": announced})
				if meta.Kind != "custom" {
					emit("response.function_call_arguments.delta", map[string]any{"item_id": item["id"], "output_index": index, "delta": argText})
					emit("response.function_call_arguments.done", map[string]any{"item_id": item["id"], "output_index": index, "arguments": argText})
				} else {
					emit("response.custom_tool_call_input.delta", map[string]any{"item_id": item["id"], "output_index": index, "delta": item["input"]})
					emit("response.custom_tool_call_input.done", map[string]any{"item_id": item["id"], "output_index": index, "input": item["input"]})
				}
				if settle == nil {
					settle = time.NewTimer(250 * time.Millisecond)
					settled = settle.C
				} else {
					settle.Reset(250 * time.Millisecond)
				}
				continue
			}
			if env.Get("result.serverRequest").Exists() {
				fail("Dot requested an unsupported cloud tool or approval")
				return
			}
			notif := env.Get("result.notification")
			if !notif.Exists() {
				continue
			}
			for name, n := range notif.Map() {
				p := n.Get("params")
				if t := p.Get("turnId").String(); state.Turn != "" && t != "" && t != state.Turn {
					continue
				}
				switch name {
				case "error":
					if !p.Get("willRetry").Bool() {
						fail("Dot cloud turn failed")
						return
					}
				case "turnStarted":
					if state.Turn == "" {
						state.Turn = p.Get("turn.id").String()
					}
				case "modelRerouted":
					if m := p.Get("toModel").String(); m != "" {
						state.Model = m
					}
				case "itemAgentMessageDelta", "itemReasoningSummaryTextDelta", "itemReasoningTextDelta":
					sawProgress = true
					reasoning := name != "itemAgentMessageDelta"
					itemID := p.Get("itemId").String()
					if itemID == "" {
						itemID = "msg_" + id
					}
					if reasoning {
						itemID = "rs_" + itemID
					}
					index := ensureMessage(itemID, reasoning)
					delta := p.Get("delta").String()
					item := outputs[index]
					if reasoning {
						part := item["summary"].([]any)[0].(map[string]any)
						part["text"] = part["text"].(string) + delta
						if !emit("response.reasoning_summary_text.delta", map[string]any{"item_id": itemID, "output_index": index, "summary_index": 0, "delta": delta}) {
							return
						}
					} else {
						part := item["content"].([]any)[0].(map[string]any)
						part["text"] = part["text"].(string) + delta
						if !emit("response.output_text.delta", map[string]any{"item_id": itemID, "output_index": index, "content_index": 0, "delta": delta}) {
							return
						}
					}
				case "itemCompleted":
					if m := p.Get("item.agentMessage"); m.Exists() {
						itemID := m.Get("id").String()
						if itemID == "" {
							itemID = "msg_" + id
						}
						index := ensureMessage(itemID, false)
						part := outputs[index]["content"].([]any)[0].(map[string]any)
						text := m.Get("text").String()
						if part["text"] == "" && text != "" {
							part["text"] = text
							emit("response.output_text.delta", map[string]any{"item_id": itemID, "output_index": index, "content_index": 0, "delta": text})
						}
						emit("response.output_text.done", map[string]any{"item_id": itemID, "output_index": index, "content_index": 0, "text": part["text"]})
					}
				case "threadTokenUsageUpdated":
					if u := p.Get("tokenUsage.last"); u.Exists() {
						if !sawProgress && state.LastUsage == u.Raw {
							continue
						}
						state.LastUsage = u.Raw
						in, out := u.Get("inputTokens").Int(), u.Get("outputTokens").Int()
						usage = map[string]any{"input_tokens": in, "output_tokens": out, "total_tokens": in + out, "input_tokens_details": map[string]any{"cached_tokens": u.Get("cachedInputTokens").Int()}, "output_tokens_details": map[string]any{"reasoning_tokens": u.Get("reasoningOutputTokens").Int()}}
					}
				case "turnCompleted":
					if t := p.Get("turn.id").String(); state.Turn != "" && t != "" && t != state.Turn {
						continue
					}
					status := p.Get("turn.status").String()
					if p.Get("turn.error").Exists() && p.Get("turn.error").Type != gjson.Null || status != "TURN_STATUS_COMPLETED" && status != "completed" {
						statusCode := http.StatusServiceUnavailable
						if code := p.Get("turn.error.code"); code.Exists() {
							statusCode = dotGRPCStatus(code)
						}
						fail("Dot turn did not complete successfully", statusCode)
						return
					}
					finish()
					return
				}
			}
		}
	}
}

// Keep images and errors attached to their original tool call in the final user turn.
func dotRestoreAnthropicToolResults(converted, original []byte) ([]byte, error) {
	messages := gjson.GetBytes(original, "messages").Array()
	if len(messages) == 0 || messages[len(messages)-1].Get("role").String() != "user" {
		return converted, nil
	}
	blocks := messages[len(messages)-1].Get("content").Array()
	outputs := []any{}
	notes := []any{}
	for _, block := range blocks {
		if block.Get("type").String() == "tool_result" {
			content := block.Get("content").Value()
			if content == nil {
				content = ""
			}
			outputs = append(outputs, map[string]any{"type": "function_call_output", "call_id": block.Get("tool_use_id").String(), "output": content, "_dot_tool_error": block.Get("is_error").Bool()})
		} else {
			notes = append(notes, block.Value())
		}
	}
	if len(outputs) == 0 {
		return converted, nil
	}
	if len(notes) > 0 {
		first := outputs[0].(map[string]any)
		content, ok := first["output"].([]any)
		if !ok {
			content = []any{map[string]any{"type": "text", "text": fmt.Sprint(first["output"])}}
		}
		first["output"] = append(content, notes...)
	}
	var root map[string]any
	if err := json.Unmarshal(converted, &root); err != nil {
		return nil, err
	}
	// The generic converter places the system prompt in a developer input message.
	for _, item := range gjson.GetBytes(converted, "input").Array() {
		role := item.Get("role").String()
		if role == "system" || role == "developer" {
			outputs = append([]any{item.Value()}, outputs...)
		}
	}
	root["input"] = outputs
	return json.Marshal(root)
}
func dotToolOutputItems(output any) ([]any, error) {
	raw, _ := json.Marshal(output)
	value := gjson.ParseBytes(raw)
	if value.Type == gjson.String {
		return []any{map[string]any{"inputText": map[string]any{"text": value.String()}}}, nil
	}
	if !value.IsArray() {
		return []any{map[string]any{"inputText": map[string]any{"text": string(raw)}}}, nil
	}
	items := []any{}
	for _, part := range value.Array() {
		switch part.Get("type").String() {
		case "text", "input_text", "output_text":
			items = append(items, map[string]any{"inputText": map[string]any{"text": part.Get("text").String()}})
		case "input_image", "image_url", "image":
			url := part.Get("image_url").String()
			if part.Get("image_url").IsObject() {
				url = part.Get("image_url.url").String()
			}
			if part.Get("source.type").String() == "base64" {
				mt := part.Get("source.media_type").String()
				if mt == "" {
					mt = "image/png"
				}
				url = "data:" + mt + ";base64," + part.Get("source.data").String()
			}
			if part.Get("source.type").String() == "url" {
				url = part.Get("source.url").String()
			}
			if url == "" {
				return nil, dotError(400, "Dot tool image URL is required")
			}
			items = append(items, map[string]any{"inputImage": map[string]any{"imageUrl": url}})
		default:
			return nil, dotError(400, "Unsupported Dot tool result content")
		}
	}
	if len(items) == 0 {
		items = append(items, map[string]any{"inputText": map[string]any{"text": ""}})
	}
	return items, nil
}
