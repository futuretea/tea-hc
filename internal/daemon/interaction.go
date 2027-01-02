package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/proto"
)

const interactionVerifyGrace = 500 * time.Millisecond

func interactionKey(sessionID, requestID string) string {
	return sessionID + "\x00" + requestID
}

func hasPendingInteraction(pending []json.RawMessage, requestID string) bool {
	for _, raw := range pending {
		var r struct {
			RequestID string `json:"requestId"`
		}
		if json.Unmarshal(raw, &r) == nil && r.RequestID == requestID {
			return true
		}
	}
	return false
}

func (d *Daemon) notifyInteractionClosed(sessionKey, requestID, reason string) {
	if requestID == "" {
		return
	}
	key := interactionKey(sessionKey, requestID)
	d.interactMu.Lock()
	waiters := d.interactWaiters[key]
	delete(d.interactWaiters, key)
	d.interactMu.Unlock()
	for _, ch := range waiters {
		select {
		case ch <- reason:
		default:
		}
	}
}

func (d *Daemon) notifySessionInteractionUnbound(sessionKey string) {
	prefix := sessionKey + "\x00"
	d.interactMu.Lock()
	var wake []chan string
	for k, list := range d.interactWaiters {
		if strings.HasPrefix(k, prefix) {
			wake = append(wake, list...)
			delete(d.interactWaiters, k)
		}
	}
	d.interactMu.Unlock()
	for _, ch := range wake {
		select {
		case ch <- "session_unbound":
		default:
		}
	}
}

func (d *Daemon) claimInteractionResponse(sessionID, requestID string) (chan string, func(), *proto.RPCError) {
	key := interactionKey(sessionID, requestID)
	ch := make(chan string, 1)
	d.interactMu.Lock()
	if _, busy := d.interactInFlight[key]; busy {
		d.interactMu.Unlock()
		return nil, nil, &proto.RPCError{Code: "conflict", Message: "concurrent response already in progress for interaction " + requestID}
	}
	d.interactInFlight[key] = struct{}{}
	d.interactWaiters[key] = append(d.interactWaiters[key], ch)
	d.interactMu.Unlock()

	release := func() {
		d.interactMu.Lock()
		delete(d.interactInFlight, key)
		list := d.interactWaiters[key]
		filtered := list[:0]
		for _, w := range list {
			if w != ch {
				filtered = append(filtered, w)
			}
		}
		if len(filtered) == 0 {
			delete(d.interactWaiters, key)
		} else {
			d.interactWaiters[key] = filtered
		}
		d.interactMu.Unlock()
	}
	return ch, release, nil
}

func (d *Daemon) rpcInteractionRespond(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.InteractionRespondParams
	if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.SessionID) == "" || strings.TrimSpace(p.RequestID) == "" || len(p.Response) == 0 {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "sessionId, requestId, response required"}
	}
	p.SessionID = strings.TrimSpace(p.SessionID)
	p.RequestID = strings.TrimSpace(p.RequestID)

	// Claim and subscribe waiter BEFORE checking PendingInteractions so any concurrent
	// TUI/abort close either happens before claim (rejected as not_found) or delivers its
	// exact reason to waitCh after claim.
	waitCh, release, claimErr := d.claimInteractionResponse(p.SessionID, p.RequestID)
	if claimErr != nil {
		return nil, nil, claimErr
	}
	defer release()

	snap, ok := d.bridge.Get(p.SessionID)
	if !ok {
		return nil, nil, &proto.RPCError{Code: "tea_unavailable", Message: "tea session not connected"}
	}
	if !hasPendingInteraction(snap.PendingInteractions, p.RequestID) {
		return nil, nil, &proto.RPCError{Code: "not_found", Message: "interaction is not pending or already resolved"}
	}

	_, err := d.forwardTeaCommand(ctx, p.SessionID, map[string]any{
		"type":      "interaction_respond",
		"requestId": p.RequestID,
		"response":  p.Response,
	})
	if err != nil {
		return nil, nil, err
	}
	return d.verifyInteractionSettlement(ctx, p.SessionID, p.RequestID, waitCh)
}

func (d *Daemon) verifyInteractionSettlement(ctx context.Context, sessionID, requestID string, waitCh <-chan string) (any, func(bool), *proto.RPCError) {
	timer := time.NewTimer(interactionVerifyGrace)
	defer timer.Stop()

	select {
	case reason := <-waitCh:
		return interpretInteractionReason(reason)
	case <-ctx.Done():
		return nil, nil, &proto.RPCError{Code: "timeout", Message: "timed out waiting for interaction confirmation"}
	case <-timer.C:
		snap, ok := d.bridge.Get(sessionID)
		if !ok {
			return nil, nil, &proto.RPCError{Code: "tea_unavailable", Message: "tea session disconnected before confirming interaction"}
		}
		if hasPendingInteraction(snap.PendingInteractions, requestID) {
			return nil, nil, &proto.RPCError{Code: "tea_rejected", Message: "interaction response rejected or not applied (interaction still pending)"}
		}
		return map[string]any{"ok": true, "resolved": true, "reason": "resolved_by_external"}, nil, nil
	}
}

func interpretInteractionReason(reason string) (any, func(bool), *proto.RPCError) {
	switch reason {
	case "", "resolved_by_external":
		return map[string]any{"ok": true, "resolved": true, "reason": "resolved_by_external"}, nil, nil
	case "session_unbound":
		return nil, nil, &proto.RPCError{Code: "tea_unavailable", Message: "tea session disconnected while resolving interaction"}
	default:
		return nil, nil, &proto.RPCError{Code: "conflict", Message: "interaction was closed concurrently (" + reason + ")"}
	}
}
