package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
	"github.com/futuretea/tea-relay/pkg/relayclient"
)

func fileOpsRPCError(err error) *proto.RPCError {
	switch {
	case errors.Is(err, fileops.ErrPathOutsideRoots), errors.Is(err, fileops.ErrSymlinkRefused):
		return &proto.RPCError{Code: "forbidden", Message: err.Error()}
	case errors.Is(err, fileops.ErrInvalidPath), errors.Is(err, fileops.ErrNotRegular),
		errors.Is(err, fileops.ErrChecksumMismatch), errors.Is(err, fileops.ErrTooLarge), errors.Is(err, fileops.ErrIsDir):
		return &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	case errors.Is(err, fileops.ErrExists):
		return &proto.RPCError{Code: "already_exists", Message: err.Error()}
	case errors.Is(err, os.ErrNotExist):
		return &proto.RPCError{Code: "not_found", Message: "file not found"}
	default:
		return &proto.RPCError{Code: "file_error", Message: err.Error()}
	}
}

func (d *Daemon) rpcFileStat(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.FileStatParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	res, err := fileops.Stat(p.Path, cs.policy.AllowedRoots)
	if err != nil {
		return nil, nil, fileOpsRPCError(err)
	}
	return res, nil, nil
}

func (d *Daemon) rpcFileGet(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.FileGetParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	res, err := fileops.ReadChunk(p.Path, p.Offset, p.Length, cs.policy.AllowedRoots)
	if err != nil {
		return nil, nil, fileOpsRPCError(err)
	}
	return res, nil, nil
}

func (d *Daemon) rpcFilePut(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.FilePutParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	res, err := cs.uploads.Put(p, cs.policy.AllowedRoots)
	if err != nil {
		return nil, nil, fileOpsRPCError(err)
	}
	return res, nil, nil
}

func (d *Daemon) rpcTokenCreate(_ context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TokenCreateParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	now := time.Now()
	d.stateMu.Lock()
	active, expiredIDs := PruneExpiredTokens(d.state.Tokens, now)
	if len(active) >= MaxScopedTokens {
		d.stateMu.Unlock()
		return nil, nil, &proto.RPCError{Code: "limit_exceeded", Message: "maximum scoped tokens reached (revoke unused tokens first)"}
	}
	tok, err := BuildScopedToken(p, now)
	if err != nil {
		d.stateMu.Unlock()
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	prev := d.state.Tokens
	d.state.Tokens = append(active, tok)
	stCopy := d.state
	stCopy.Tokens = append([]ScopedToken(nil), d.state.Tokens...)
	if err := SaveState(d.opts.StatePath, stCopy); err != nil {
		d.state.Tokens = prev
		d.stateMu.Unlock()
		return nil, nil, &proto.RPCError{Code: "state_error", Message: err.Error()}
	}
	d.stateMu.Unlock()

	if err := d.syncRelayRooms(); err != nil {
		d.log.Warn("sync relay rooms after token.create failed", "err", err)
	}
	for _, id := range expiredIDs {
		d.revokeTokenSessions(id)
	}
	d.scheduleNextTokenExpiry()
	uri := formatTokenPairingURI(stCopy, tok)
	return proto.TokenCreateResult{
		Token:      tok.Summary(now),
		PairingURI: uri,
	}, nil, nil
}

func formatTokenPairingURI(st State, tok ScopedToken) string {
	if strings.TrimSpace(st.RelayURL) == "" {
		return ""
	}
	code, err := e2e.DecodeConnectCode(tok.ConnectCode)
	if err != nil {
		return ""
	}
	uri, err := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    st.RelayURL,
		LANURL:      st.LANURL,
		ConnectCode: code,
	})
	if err != nil {
		return ""
	}
	return uri
}

func (d *Daemon) rpcTokenList(_ context.Context, _ *clientSession, _ json.RawMessage) (any, func(bool), *proto.RPCError) {
	now := time.Now()
	d.reapExpiredTokens(now)
	d.stateMu.RLock()
	tokens := append([]ScopedToken(nil), d.state.Tokens...)
	d.stateMu.RUnlock()

	out := make([]proto.TokenSummary, 0, len(tokens))
	for _, t := range tokens {
		out = append(out, t.Summary(now))
	}
	return map[string]any{"tokens": out}, nil, nil
}

func (d *Daemon) rpcAuditRecent(_ context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.AuditRecentParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
		}
	}
	path := strings.TrimSpace(d.opts.AuditLogPath)
	if path == "" {
		return map[string]any{"entries": []audit.Entry{}}, nil, nil
	}
	entries, err := audit.ReadRecent(path, audit.ReadOptions{
		Limit:      p.Limit,
		TokenID:    strings.TrimSpace(p.TokenID),
		Method:     strings.TrimSpace(p.Method),
		OnlyErrors: p.OnlyErrors,
	})
	if err != nil {
		return nil, nil, &proto.RPCError{Code: "audit_error", Message: err.Error()}
	}
	return map[string]any{"entries": entries}, nil, nil
}

func (d *Daemon) rpcTokenRevoke(_ context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TokenRevokeParams
	if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.TokenID) == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "tokenId required"}
	}
	id := strings.TrimSpace(p.TokenID)
	d.stateMu.Lock()
	next := make([]ScopedToken, 0, len(d.state.Tokens))
	found := false
	for _, t := range d.state.Tokens {
		if t.ID == id {
			found = true
			continue
		}
		next = append(next, t)
	}
	if !found {
		d.stateMu.Unlock()
		return nil, nil, &proto.RPCError{Code: "not_found", Message: "token not found"}
	}
	prev := d.state.Tokens
	d.state.Tokens = next
	stCopy := d.state
	stCopy.Tokens = append([]ScopedToken(nil), next...)
	if err := SaveState(d.opts.StatePath, stCopy); err != nil {
		d.state.Tokens = prev
		d.stateMu.Unlock()
		return nil, nil, &proto.RPCError{Code: "state_error", Message: err.Error()}
	}
	d.stateMu.Unlock()

	_ = d.syncRelayRooms()
	d.revokeTokenSessions(id)
	d.scheduleNextTokenExpiry()
	return map[string]any{"ok": true, "tokenId": id}, nil, nil
}

func (d *Daemon) reapExpiredTokens(now time.Time) {
	d.stateMu.Lock()
	active, expiredIDs := PruneExpiredTokens(d.state.Tokens, now)
	if len(expiredIDs) == 0 {
		d.stateMu.Unlock()
		d.scheduleNextTokenExpiry()
		return
	}
	prev := d.state.Tokens
	d.state.Tokens = active
	stCopy := d.state
	stCopy.Tokens = append([]ScopedToken(nil), active...)
	if err := SaveState(d.opts.StatePath, stCopy); err != nil {
		d.state.Tokens = prev
		d.stateMu.Unlock()
		d.log.Warn("persist state after reaping expired tokens failed", "err", err)
		return
	}
	d.stateMu.Unlock()

	if err := d.syncRelayRooms(); err != nil {
		d.log.Warn("sync relay rooms after reaping expired tokens failed", "err", err)
	}
	for _, id := range expiredIDs {
		d.revokeTokenSessions(id)
	}
	d.scheduleNextTokenExpiry()
}

func (d *Daemon) earliestTokenExpiry() (time.Time, bool) {
	d.stateMu.RLock()
	defer d.stateMu.RUnlock()
	var earliest time.Time
	for _, tok := range d.state.Tokens {
		if strings.TrimSpace(tok.ExpiresAt) == "" {
			continue
		}
		exp, err := time.Parse(time.RFC3339, tok.ExpiresAt)
		if err != nil {
			return time.Unix(1, 0), true
		}
		if earliest.IsZero() || exp.Before(earliest) {
			earliest = exp
		}
	}
	return earliest, !earliest.IsZero()
}

func (d *Daemon) scheduleNextTokenExpiry() {
	earliest, ok := d.earliestTokenExpiry()
	d.relayMu.Lock()
	defer d.relayMu.Unlock()
	if d.expiryTimer != nil {
		d.expiryTimer.Stop()
		d.expiryTimer = nil
	}
	if !ok || d.closing {
		return
	}
	delay := time.Until(earliest)
	if delay < 20*time.Millisecond {
		delay = 20 * time.Millisecond
	}
	d.expiryTimer = time.AfterFunc(delay, func() {
		d.reapExpiredTokens(time.Now())
	})
}

type relayCredSpec struct {
	code   []byte
	policy ClientPolicy
}

func (d *Daemon) syncRelayRooms() error {
	d.stateMu.RLock()
	relayURL := strings.TrimSpace(d.state.RelayURL)
	tokens := append([]ScopedToken(nil), d.state.Tokens...)
	d.stateMu.RUnlock()
	if relayURL == "" {
		return nil
	}
	desired := d.buildDesiredRelayCreds(tokens)
	d.relayMu.Lock()
	defer d.relayMu.Unlock()
	if d.closing || d.ctx.Err() != nil {
		return nil
	}
	for id, room := range d.relayRooms {
		if _, keep := desired[id]; !keep {
			room.cancel()
			delete(d.relayRooms, id)
		}
	}
	for id, spec := range desired {
		if _, exists := d.relayRooms[id]; exists {
			continue
		}
		if err := d.startRelayRoomLocked(relayURL, id, spec.code, spec.policy); err != nil {
			return err
		}
	}
	return nil
}

func (d *Daemon) closeRelayRooms() {
	d.relayMu.Lock()
	d.closing = true
	if d.expiryTimer != nil {
		d.expiryTimer.Stop()
		d.expiryTimer = nil
	}
	for id, room := range d.relayRooms {
		room.cancel()
		delete(d.relayRooms, id)
	}
	d.relayMu.Unlock()
}

func (d *Daemon) resolveDirectWSCred(room string) ([]byte, ClientPolicy) {
	if room != "" {
		now := time.Now()
		d.stateMu.RLock()
		tokens := append([]ScopedToken(nil), d.state.Tokens...)
		d.stateMu.RUnlock()
		for _, tok := range tokens {
			pol := PolicyFromScopedToken(tok, d.opts.DisableExec)
			if pol.IsExpired(now) {
				continue
			}
			raw, err := e2e.DecodeConnectCode(tok.ConnectCode)
			if err != nil {
				continue
			}
			if rt, err := e2e.DeriveRoutingToken(raw); err == nil && rt == room {
				return raw, pol
			}
		}
	}
	// Unknown or revoked room falls back to primary handshake so auth always fails
	// uniformly with constant-time e2e.ErrAuthFailed (no LAN room-enumeration oracle).
	return d.connectCode, PrimaryPolicy(d.opts.DisableExec)
}

func (d *Daemon) revokeTokenSessions(tokenID string) {
	d.clientsMu.Lock()
	var victims []*clientSession
	for k, cs := range d.clients {
		if cs.policy.TokenID == tokenID {
			victims = append(victims, cs)
			delete(d.clients, k)
		}
	}
	d.clientsMu.Unlock()
	for _, cs := range victims {
		cs.closeAll()
	}
}

func (d *Daemon) buildDesiredRelayCreds(tokens []ScopedToken) map[string]relayCredSpec {
	now := time.Now()
	desired := map[string]relayCredSpec{
		primaryTokenID: {code: d.connectCode, policy: PrimaryPolicy(d.opts.DisableExec)},
	}
	for _, tok := range tokens {
		pol := PolicyFromScopedToken(tok, d.opts.DisableExec)
		if pol.IsExpired(now) {
			continue
		}
		raw, err := e2e.DecodeConnectCode(tok.ConnectCode)
		if err != nil {
			continue
		}
		desired[tok.ID] = relayCredSpec{code: raw, policy: pol}
	}
	return desired
}

func (d *Daemon) startRelayRoomLocked(relayURL, tokenID string, code []byte, policy ClientPolicy) error {
	roomToken, err := e2e.DeriveRoutingToken(code)
	if err != nil {
		return err
	}
	rctx, rcancel := context.WithCancel(d.ctx)
	room := &relayRoom{
		tokenID:     tokenID,
		connectCode: append([]byte(nil), code...),
		policy:      policy,
		cancel:      rcancel,
	}
	muxClient, err := relayclient.NewHostMuxClient(relayclient.HostMuxOptions{
		RelayURL:     relayURL,
		RoutingToken: roomToken,
		AuthToken:    d.opts.RelayAuthToken,
		Handlers: relayclient.HostMuxHandlers{
			OnDisconnected: func(err error) { d.onRelayDisconnected(tokenID, err) },
			OnClientOpen:   func(cid uint32) { d.onRelayClientOpen(tokenID, cid) },
			OnClientData:   func(cid uint32, p []byte) { d.onRelayClientData(tokenID, cid, p) },
			OnClientClose:  func(cid uint32) { d.onRelayClientClose(tokenID, cid) },
		},
	})
	if err != nil {
		rcancel()
		return err
	}
	room.mux = muxClient
	d.relayRooms[tokenID] = room
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		if err := muxClient.Run(rctx); err != nil && !errors.Is(err, context.Canceled) {
			d.log.Warn("relay host connection stopped", "token_id", tokenID, "err", err)
		}
	}()
	return nil
}
