package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
	"github.com/futuretea/tea-relay/pkg/relayclient"
)

const (
	defaultHandshakeTimeout = 10 * time.Second
	defaultMaxDirectConns   = 64
)

type clientSession struct {
	id      string
	ctx     context.Context
	cancel  context.CancelFunc
	policy  ClientPolicy
	uploads *fileops.StageManager
	sendRaw func(ctx context.Context, raw []byte) error
	closeFn func()

	sendMu   sync.Mutex
	mu       sync.Mutex
	hs       *e2e.HostHandshake
	hsTimer  *time.Timer
	expTimer *time.Timer
	sess     *e2e.Session
	nextPTY  uint32
	ptys     map[uint32]PTYHandle
	closed   bool
}

func (cs *clientSession) closeAll() {
	cs.mu.Lock()
	if cs.closed {
		cs.mu.Unlock()
		return
	}
	cs.closed = true
	cancel := cs.cancel
	if cs.hsTimer != nil {
		cs.hsTimer.Stop()
		cs.hsTimer = nil
	}
	if cs.expTimer != nil {
		cs.expTimer.Stop()
		cs.expTimer = nil
	}
	if cs.sess != nil {
		cs.sess.Close()
		cs.sess = nil
	}
	cs.hs = nil
	ptys := make([]PTYHandle, 0, len(cs.ptys))
	for k, p := range cs.ptys {
		ptys = append(ptys, p)
		delete(cs.ptys, k)
	}
	cs.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cs.uploads != nil {
		cs.uploads.CloseAll()
	}
	for _, p := range ptys {
		_ = p.Close()
	}
	if cs.closeFn != nil {
		cs.closeFn()
	}
}

func (cs *clientSession) sendEncrypted(ctx context.Context, kind byte, payload []byte) error {
	// Hold sendMu across Encrypt + sendRaw so wire order strictly matches txSeq order.
	cs.sendMu.Lock()

	cs.mu.Lock()
	sess := cs.sess
	cs.mu.Unlock()
	if sess == nil {
		cs.sendMu.Unlock()
		return e2e.ErrSessionClosed
	}

	ct, err := sess.Encrypt(kind, payload)
	if err != nil {
		// Encrypt rejects ErrFrameTooLarge before incrementing txSeq, so the session stays valid.
		shouldClose := !errors.Is(err, e2e.ErrFrameTooLarge)
		if shouldClose {
			sess.Close()
		}
		cs.sendMu.Unlock()
		if shouldClose {
			cs.closeAll()
		}
		return err
	}

	if err := cs.sendRaw(ctx, ct); err != nil {
		// txSeq was already incremented by Encrypt; fail closed immediately so future
		// frames never skip a sequence number and trigger ErrReplayOrDrop on the peer.
		sess.Close()
		cs.sendMu.Unlock()
		cs.closeAll()
		return err
	}

	cs.sendMu.Unlock()
	return nil
}

func (cs *clientSession) sendJSON(ctx context.Context, env proto.Envelope) error {
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return cs.sendEncrypted(ctx, e2e.FrameKindJSON, raw)
}

func (d *Daemon) wsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", d.handleDirectWS)
	return mux
}

func (d *Daemon) handleDirectWS(w http.ResponseWriter, r *http.Request) {
	if d.directConns.Add(1) > int64(d.maxDirectConns) {
		d.directConns.Add(-1)
		http.Error(w, "too many connections", http.StatusServiceUnavailable)
		return
	}
	defer d.directConns.Add(-1)

	code, policy := d.resolveDirectWSCred(strings.TrimSpace(r.URL.Query().Get("room")))
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(relayclient.MaxMuxPayloadSize)

	var wmu sync.Mutex
	cid := fmt.Sprintf("ws-%d", d.nextClient.Add(1))
	cs, err := d.newClientSession(cid, code, policy, func(ctx context.Context, raw []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return conn.Write(wctx, websocket.MessageBinary, raw)
	}, func() {
		_ = conn.Close(websocket.StatusNormalClosure, "closed")
	})
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "init_error")
		return
	}
	defer d.removeClientSession(cid)

	for {
		msgType, data, err := conn.Read(d.ctx)
		if err != nil {
			return
		}
		if msgType != websocket.MessageBinary {
			continue
		}
		if !d.handleClientRawFrame(cs, data) {
			return
		}
	}
}

func relayClientKey(tokenID string, clientID uint32) string {
	return fmt.Sprintf("relay-%s-%d", tokenID, clientID)
}

func (d *Daemon) onRelayDisconnected(tokenID string, _ error) {
	// Relay rooms reset clientID sequences on reconnect; purge all prior sessions for this room
	// and their attached PTY streams so stale ciphertext can never leak into new clients.
	prefix := fmt.Sprintf("relay-%s-", tokenID)
	d.clientsMu.Lock()
	var stale []*clientSession
	for k, cs := range d.clients {
		if strings.HasPrefix(k, prefix) {
			stale = append(stale, cs)
			delete(d.clients, k)
		}
	}
	d.clientsMu.Unlock()
	for _, cs := range stale {
		cs.closeAll()
	}
}

func (d *Daemon) onRelayClientOpen(tokenID string, clientID uint32) {
	d.relayMu.Lock()
	room := d.relayRooms[tokenID]
	d.relayMu.Unlock()
	if room == nil || room.policy.IsExpired(time.Now()) {
		if room != nil && room.mux != nil {
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = room.mux.CloseClient(cctx, clientID)
		}
		return
	}
	key := relayClientKey(tokenID, clientID)
	mux := room.mux
	_, err := d.newClientSession(key, room.connectCode, room.policy, func(ctx context.Context, raw []byte) error {
		return mux.SendToClient(ctx, clientID, raw)
	}, func() {
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = mux.CloseClient(cctx, clientID)
	})
	if err != nil {
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = mux.CloseClient(cctx, clientID)
	}
}

func (d *Daemon) onRelayClientData(tokenID string, clientID uint32, payload []byte) {
	key := relayClientKey(tokenID, clientID)
	d.clientsMu.RLock()
	cs := d.clients[key]
	d.clientsMu.RUnlock()
	if cs == nil {
		return
	}
	if !d.handleClientRawFrame(cs, payload) {
		d.removeClientSession(key)
	}
}

func (d *Daemon) onRelayClientClose(tokenID string, clientID uint32) {
	d.removeClientSession(relayClientKey(tokenID, clientID))
}

func (d *Daemon) newClientSession(id string, connectCode []byte, policy ClientPolicy, sendRaw func(context.Context, []byte) error, closeFn func()) (*clientSession, error) {
	hs, err := e2e.NewHostHandshake(connectCode)
	if err != nil {
		return nil, err
	}
	cctx, ccancel := context.WithCancel(d.ctx)
	cs := &clientSession{
		id:      id,
		ctx:     cctx,
		cancel:  ccancel,
		policy:  policy,
		uploads: fileops.NewStageManager(),
		sendRaw: sendRaw,
		closeFn: closeFn,
		hs:      hs,
		ptys:    make(map[uint32]PTYHandle),
	}
	d.clientsMu.Lock()
	old := d.clients[id]
	d.clients[id] = cs
	d.clientsMu.Unlock()
	if old != nil {
		old.closeAll()
	}

	// Re-check token status AFTER inserting into d.clients to close the race window
	// where token.revoke swept d.clients before this session was registered.
	if !d.isSessionAuthorized(cs, time.Now()) {
		d.removeClientSessionIfSame(id, cs)
		return nil, errors.New("pairing token expired or revoked")
	}

	d.armSessionTimers(id, cs)
	return cs, nil
}

func (d *Daemon) armSessionTimers(id string, cs *clientSession) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.closed {
		return
	}
	if d.handshakeTimeout > 0 && cs.sess == nil {
		cs.hsTimer = time.AfterFunc(d.handshakeTimeout, func() {
			cs.mu.Lock()
			established := cs.sess != nil
			cs.mu.Unlock()
			if !established {
				d.removeClientSessionIfSame(id, cs)
			}
		})
	}
	if !cs.policy.ExpiresAt.IsZero() {
		rem := time.Until(cs.policy.ExpiresAt)
		if rem <= 0 {
			go d.removeClientSessionIfSame(id, cs)
			return
		}
		cs.expTimer = time.AfterFunc(rem, func() {
			d.removeClientSessionIfSame(id, cs)
		})
	}
}

func (d *Daemon) removeClientSession(id string) {
	d.clientsMu.Lock()
	cs := d.clients[id]
	delete(d.clients, id)
	d.clientsMu.Unlock()
	if cs != nil {
		cs.closeAll()
	}
}

func (d *Daemon) removeClientSessionIfSame(id string, target *clientSession) {
	d.clientsMu.Lock()
	cs := d.clients[id]
	if cs == target {
		delete(d.clients, id)
	}
	d.clientsMu.Unlock()
	if cs == target && target != nil {
		target.closeAll()
	}
}

func (d *Daemon) handleHandshakeFrame(cs *clientSession, hs *e2e.HostHandshake, data []byte) bool {
	if hs == nil {
		return false
	}
	if data[0] == 0x10 {
		hiH, err := hs.Accept(data)
		if err != nil {
			return false
		}
		return cs.sendRaw(d.ctx, hiH) == nil
	}
	established, err := hs.Confirm(data)
	if err != nil {
		return false
	}
	cs.mu.Lock()
	if cs.closed {
		cs.mu.Unlock()
		established.Close()
		return false
	}
	if cs.hsTimer != nil {
		cs.hsTimer.Stop()
		cs.hsTimer = nil
	}
	cs.sess = established
	cs.hs = nil
	cs.mu.Unlock()
	return true
}

func (d *Daemon) handleClientRawFrame(cs *clientSession, data []byte) bool {
	if len(data) == 0 {
		return false
	}
	cs.mu.Lock()
	sess := cs.sess
	hs := cs.hs
	cs.mu.Unlock()

	if sess == nil {
		return d.handleHandshakeFrame(cs, hs, data)
	}
	if !d.isSessionAuthorized(cs, time.Now()) {
		d.removeClientSessionIfSame(cs.id, cs)
		return false
	}
	kind, pt, err := sess.Decrypt(data)
	if err != nil {
		return false
	}
	switch kind {
	case e2e.FrameKindJSON:
		var env proto.Envelope
		if json.Unmarshal(pt, &env) == nil && env.Type == "req" {
			go d.handleRPC(cs, env)
		}
		return true
	case e2e.FrameKindPTY:
		d.handleClientPTYFrame(cs, pt)
		return true
	default:
		return false
	}
}

func (d *Daemon) handleClientPTYFrame(cs *clientSession, pt []byte) {
	if !d.isSessionAuthorized(cs, time.Now()) {
		d.removeClientSessionIfSame(cs.id, cs)
		return
	}
	if cs.policy.Role == RoleReadOnly || !cs.policy.AllowTerminal {
		return
	}
	termChanID, sub, payload, err := proto.DecodePTYFrame(pt)
	if err != nil {
		return
	}
	cs.mu.Lock()
	p := cs.ptys[termChanID]
	cs.mu.Unlock()
	if p == nil {
		return
	}
	switch sub {
	case proto.PTYSubData:
		_ = p.WriteInput(payload)
	case proto.PTYSubResize:
		if cols, rows, err := proto.DecodePTYResize(payload); err == nil {
			_ = p.Resize(cols, rows)
		}
	case proto.PTYSubClose:
		cs.mu.Lock()
		delete(cs.ptys, termChanID)
		cs.mu.Unlock()
		_ = p.Close()
	}
}
