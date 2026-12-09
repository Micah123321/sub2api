package service

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const (
	OpenAIDotProtocolResponses = "responses"
	OpenAIDotProtocolChat      = "chat"
	OpenAIDotProtocolMessages  = "messages"
)

// OpenAIDotContinuation is an immutable routing hint, never a session checkout.
// The forwarder still atomically checks out the session before using it.
type OpenAIDotContinuation struct {
	apiKeyID     int64
	accountID    int64
	owner        string
	responseID   string
	callIDs      []string
	autoFallback bool
}

func dotRoutingOwner(owner string) (apiKeyID, accountID int64, ok bool) {
	parts := strings.SplitN(owner, ":", 3)
	if len(parts) != 3 || parts[2] == "" {
		return 0, 0, false
	}
	apiKeyID, keyErr := strconv.ParseInt(parts[0], 10, 64)
	accountID, accountErr := strconv.ParseInt(parts[1], 10, 64)
	return apiKeyID, accountID, keyErr == nil && accountErr == nil && apiKeyID > 0 && accountID > 0
}

// Historical tool results may already have been consumed. Only the most recent
// result batch participates in routing; protocol parsers retain the full history.
func dotRoutingCallIDs(root gjson.Result, protocol string) []string {
	var ids []string
	switch protocol {
	case OpenAIDotProtocolResponses:
		for _, item := range root.Get("input").Array() {
			switch item.Get("type").String() {
			case "function_call_output", "custom_tool_call_output":
				ids = append(ids, strings.TrimSpace(item.Get("call_id").String()))
			case "message", "", "function_call", "custom_tool_call":
				ids = nil
			}
		}
	case OpenAIDotProtocolChat:
		for _, message := range root.Get("messages").Array() {
			if message.Get("role").String() != "tool" {
				ids = nil
				continue
			}
			ids = append(ids, strings.TrimSpace(message.Get("tool_call_id").String()))
		}
	case OpenAIDotProtocolMessages:
		for _, message := range root.Get("messages").Array() {
			var current []string
			if message.Get("role").String() == "user" {
				for _, block := range message.Get("content").Array() {
					if block.Get("type").String() == "tool_result" {
						current = append(current, strings.TrimSpace(block.Get("tool_use_id").String()))
					}
				}
			}
			if len(current) == 0 {
				ids = nil
			} else {
				ids = append(ids, current...)
			}
		}
	}
	return ids
}

func dotRoutingInvalid() error {
	return dotError(http.StatusBadRequest, "Dot continuation is unknown, expired, or belongs to another API key; resend a new conversation")
}

// ResolveOpenAIDotContinuation verifies ownership under the session lock without
// setting Busy or changing expiry. A prefix alone never grants continuation.
func ResolveOpenAIDotContinuation(apiKeyID int64, protocol string, body []byte) (*OpenAIDotContinuation, error) {
	root := gjson.ParseBytes(body)
	if protocol == OpenAIDotProtocolChat && !root.Get("messages").Exists() && root.Get("input").Exists() {
		protocol = OpenAIDotProtocolResponses
	}
	previous := ""
	if protocol == OpenAIDotProtocolResponses {
		previous = strings.TrimSpace(root.Get("previous_response_id").String())
	}
	ids := dotRoutingCallIDs(root, protocol)
	isDot := strings.HasPrefix(previous, "resp_dot_")
	for _, id := range ids {
		isDot = isDot || strings.HasPrefix(id, "call_dot_")
	}
	if !isDot {
		return nil, nil
	}
	if apiKeyID <= 0 || previous != "" && !strings.HasPrefix(previous, "resp_dot_") {
		return nil, dotRoutingInvalid()
	}

	dotSessions.Lock()
	defer dotSessions.Unlock()
	now := time.Now()
	valid := func(state *dotSession) bool {
		if state == nil || !now.Before(state.Expires) {
			return false
		}
		keyID, _, ok := dotRoutingOwner(state.Owner)
		return ok && keyID == apiKeyID && state.LastResponse != "" && dotSessions.responses[state.LastResponse] == state
	}
	var state *dotSession
	if previous != "" {
		state = dotSessions.responses[previous]
		if !valid(state) || state.LastResponse != previous {
			return nil, dotRoutingInvalid()
		}
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, exists := seen[id]; exists || !strings.HasPrefix(id, "call_dot_") {
			return nil, dotRoutingInvalid()
		}
		seen[id] = struct{}{}
		var matched *dotSession
		if state != nil {
			matched = dotSessions.calls[state.Owner+":"+id]
		} else {
			for key, candidate := range dotSessions.calls {
				if strings.HasSuffix(key, ":"+id) && valid(candidate) && key == candidate.Owner+":"+id {
					if matched != nil && matched != candidate {
						return nil, dotRoutingInvalid()
					}
					matched = candidate
				}
			}
		}
		if !valid(matched) || state != nil && matched != state || matched.Pending[id] == "" {
			return nil, dotRoutingInvalid()
		}
		state = matched
	}
	if !valid(state) {
		return nil, dotRoutingInvalid()
	}
	if state.Busy {
		return nil, dotError(http.StatusConflict, "Dot conversation already has an active request")
	}
	if len(state.Pending) > 0 && len(ids) != len(state.Pending) {
		return nil, dotError(http.StatusBadRequest, "Submit all pending Dot tool results together")
	}
	_, accountID, _ := dotRoutingOwner(state.Owner)
	return &OpenAIDotContinuation{apiKeyID: apiKeyID, accountID: accountID, owner: state.Owner, responseID: state.LastResponse, callIDs: ids, autoFallback: state.AutoFallback}, nil
}

// OpenAIDotRoutingError exposes only client-facing routing errors to handlers.
func OpenAIDotRoutingError(err error) (int, string, bool) {
	if e, ok := err.(*dotRPCError); ok {
		return e.status, e.message, true
	}
	return 0, "", false
}

func (r *OpenAIDotContinuation) validate() error {
	dotSessions.Lock()
	defer dotSessions.Unlock()
	state := dotSessions.responses[r.responseID]
	if state == nil || state.Owner != r.owner || state.AutoFallback != r.autoFallback || state.LastResponse != r.responseID || !time.Now().Before(state.Expires) {
		return dotRoutingInvalid()
	}
	if state.Busy {
		return dotError(http.StatusConflict, "Dot conversation already has an active request")
	}
	for _, id := range r.callIDs {
		if dotSessions.calls[r.owner+":"+id] != state || state.Pending[id] == "" {
			return dotRoutingInvalid()
		}
	}
	if len(state.Pending) > 0 && len(r.callIDs) != len(state.Pending) {
		return dotRoutingInvalid()
	}
	return nil
}

func (r *OpenAIDotContinuation) matchesAccount(account *Account, groupID *int64) bool {
	return account != nil && account.ID == r.accountID && (account.IsOpenAIDotEnabled() || (r.autoFallback && account.IsOpenAIOAuth() && !account.IsShadow() && !account.IsOpenAIPersonalAccessToken() && !account.IsOpenAIAgentIdentity())) &&
		account.IsSchedulable() && dotOwner(account, r.apiKeyID) == r.owner && openAIStickyAccountMatchesGroup(account, groupID)
}

// SelectAccountWithSchedulerForDotContinuation preserves every normal scheduler
// admission check while excluding all accounts except the original Dot owner.
func (s *OpenAIGatewayService) SelectAccountWithSchedulerForDotContinuation(
	ctx context.Context, continuation *OpenAIDotContinuation, groupID *int64,
	previousResponseID, sessionHash, requestedModel string, excludedIDs map[int64]struct{},
	requiredTransport OpenAIUpstreamTransport, requiredCapability OpenAIEndpointCapability,
	requireCompact, previousResponseCanMove, useUpstreamTokenCost bool, platform string,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	if continuation == nil {
		return s.SelectAccountWithSchedulerForCapability(ctx, groupID, previousResponseID, sessionHash, requestedModel, excludedIDs,
			requiredTransport, requiredCapability, requireCompact, previousResponseCanMove, useUpstreamTokenCost, platform)
	}
	decision := OpenAIAccountScheduleDecision{}
	if _, failed := excludedIDs[continuation.accountID]; failed {
		return nil, decision, dotError(http.StatusServiceUnavailable, "Original Dot account failed; continuation cannot move to another account")
	}
	if err := continuation.validate(); err != nil {
		return nil, decision, err
	}
	if NormalizeOpenAICompatiblePlatform(platform) != PlatformOpenAI {
		return nil, decision, dotError(http.StatusBadRequest, "Original Dot account is not available in this group")
	}
	accounts, err := s.listSchedulableAccounts(ctx, groupID, platform)
	if err != nil {
		return nil, decision, fmt.Errorf("list Dot continuation accounts: %w", err)
	}
	excluded := cloneExcludedAccountIDs(excludedIDs)
	if excluded == nil {
		excluded = make(map[int64]struct{}, len(accounts))
	}
	found := false
	for i := range accounts {
		if accounts[i].ID != continuation.accountID {
			excluded[accounts[i].ID] = struct{}{}
			continue
		}
		// Scheduler candidates are slim metadata and omit workspace credentials.
		// The hydrated selection below still verifies the complete owner identity.
		candidate := &accounts[i]
		found = (candidate.IsOpenAIDotEnabled() || continuation.autoFallback) && candidate.IsSchedulable() && openAIStickyAccountMatchesGroup(candidate, groupID)
	}
	if !found {
		return nil, decision, dotError(http.StatusServiceUnavailable, "Original Dot account is unavailable or is not in this group")
	}
	// Dot response handles belong to the in-memory session map, not Codex's
	// previous-response cache. Do not consult or populate that cache for them.
	selection, decision, err := s.SelectAccountWithSchedulerForCapability(ctx, groupID, "", sessionHash, requestedModel, excluded,
		requiredTransport, requiredCapability, requireCompact, false, useUpstreamTokenCost, platform)
	if err != nil {
		return nil, decision, err
	}
	if selection == nil || !continuation.matchesAccount(selection.Account, groupID) {
		if selection != nil && selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		return nil, decision, dotError(http.StatusServiceUnavailable, "Original Dot account is unavailable; continuation cannot move to another account")
	}
	if err := continuation.validate(); err != nil {
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		return nil, decision, err
	}
	// A live auto-Dot conversation keeps its thread after ordinary quota recovers.
	// Only this hydrated, owner-checked request gets the override; new requests use the saved mode.
	if continuation.autoFallback && !selection.Account.IsOpenAIDotEnabled() {
		copyAccount := *selection.Account
		copyAccount.Extra = make(map[string]any, len(selection.Account.Extra)+1)
		for key, value := range selection.Account.Extra {
			copyAccount.Extra[key] = value
		}
		copyAccount.Extra[OpenAIDotFallbackActiveKey] = true
		selection.Account = &copyAccount
	}
	if s.isDotQuotaSchedulingBlocked(selection.Account) {
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		return nil, decision, dotError(http.StatusServiceUnavailable, "Original Dot account is cooling down")
	}
	return selection, decision, nil
}
