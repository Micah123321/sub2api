package service

import (
	"context"
	"github.com/tidwall/gjson"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

const dotContinuationPublishWait = 5 * time.Second

// Only handles actually emitted by this process may wait for publication.
// Unknown, stale and cross-key handles never become a new conversation.
type dotPublication struct {
	owner   string
	ready   chan struct{}
	handles []string
	closed  bool
}

var dotPublications = struct {
	sync.Mutex
	handles map[string]*dotPublication
}{handles: make(map[string]*dotPublication)}

func dotBeginPublication(owner, id string) *dotPublication {
	p := &dotPublication{owner: owner, ready: make(chan struct{})}
	p.add(id)
	return p
}
func (p *dotPublication) add(id string) {
	dotPublications.Lock()
	defer dotPublications.Unlock()
	if p.closed {
		return
	}
	p.handles = append(p.handles, id)
	dotPublications.handles[id] = p
}
func (p *dotPublication) finish() {
	dotPublications.Lock()
	defer dotPublications.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	for _, id := range p.handles {
		if dotPublications.handles[id] == p {
			delete(dotPublications.handles, id)
		}
	}
	close(p.ready)
}

func dotPendingPublication(apiKeyID int64, protocol string, body []byte) *dotPublication {
	root := gjson.ParseBytes(body)
	if protocol == OpenAIDotProtocolChat && !root.Get("messages").Exists() && root.Get("input").Exists() {
		protocol = OpenAIDotProtocolResponses
	}
	ids := dotRoutingCallIDs(root, protocol)
	if protocol == OpenAIDotProtocolResponses {
		if previous := strings.TrimSpace(root.Get("previous_response_id").String()); previous != "" {
			ids = append(ids, previous)
		}
	}
	dotPublications.Lock()
	defer dotPublications.Unlock()
	var pending *dotPublication
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := seen[id]; duplicate {
			return nil
		}
		seen[id] = struct{}{}
		candidate := dotPublications.handles[id]
		if candidate == nil || pending != nil && candidate != pending {
			return nil
		}
		keyID, _, ok := dotRoutingOwner(candidate.owner)
		if !ok || keyID != apiKeyID {
			return nil
		}
		pending = candidate
	}
	return pending
}

// Wait within the incoming request instead of exposing a transient invalid-ID
// error or replaying a tool result that may already have reached the upstream.
func ResolveOpenAIDotContinuationContext(ctx context.Context, apiKeyID int64, protocol string, body []byte) (*OpenAIDotContinuation, error) {
	route, err := ResolveOpenAIDotContinuation(apiKeyID, protocol, body)
	if err == nil {
		return route, nil
	}
	status, _, ok := OpenAIDotRoutingError(err)
	if !ok || status != http.StatusBadRequest && status != http.StatusConflict {
		return route, err
	}
	pending := dotPendingPublication(apiKeyID, protocol, body)
	if pending == nil {
		// Publication may have finished between the first read and this lookup.
		return ResolveOpenAIDotContinuation(apiKeyID, protocol, body)
	}
	started := time.Now()
	timer := time.NewTimer(dotContinuationPublishWait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, dotError(http.StatusRequestTimeout, "Dot continuation request canceled while awaiting the preceding response")
	case <-timer.C:
		return nil, dotError(http.StatusServiceUnavailable, "Dot preceding response is still finishing; retry this request")
	case <-pending.ready:
	}
	if ctx.Err() != nil {
		return nil, dotError(http.StatusRequestTimeout, "Dot continuation request canceled while awaiting the preceding response")
	}
	route, err = ResolveOpenAIDotContinuation(apiKeyID, protocol, body)
	if err == nil && route != nil {
		slog.Info("dot_continuation_wait_completed", "account_id", route.accountID, "wait_ms", time.Since(started).Milliseconds())
	}
	return route, err
}
