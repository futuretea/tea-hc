package hostclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
	"github.com/futuretea/tea-relay/pkg/relayclient"
)

const (
	defaultLANDialTimeout = 800 * time.Millisecond
	defaultReconnectMin   = 250 * time.Millisecond
	defaultReconnectMax   = 10 * time.Second
)

// Status describes the live transport state of a Client.
type Status struct {
	HostID    string `json:"hostId"`
	State     string `json:"state"`     // "connecting" | "connected" | "reconnecting" | "offline" | "auth_failed"
	Transport string `json:"transport"` // "local" | "lan" | "relay" | ""
	RTTMs     int64  `json:"rttMs"`
	LastError string `json:"lastError,omitempty"`
}

// Event is an inbound event emitted to upper layers (MyGo GUI / tests).
type Event struct {
	HostID string          `json:"hostId"`
	Event  string          `json:"event"`
	Seq    uint64          `json:"seq,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// PTYChunk carries decoded ANSI bytes for an attached terminal channel.
type PTYChunk struct {
	HostID        string
	TermChannelID uint32
	Data          []byte
	Closed        bool
}

// ClientOptions tunes timeouts for tests or runtime.
type ClientOptions struct {
	LANDialTimeout time.Duration
	ReconnectMin   time.Duration
	ReconnectMax   time.Duration
}

// Client maintains an E2E-encrypted, auto-reconnecting connection to one HostProfile.
type Client struct {
	profile     HostProfile
	connectCode []byte
	opts        ClientOptions

	ctx         context.Context
	cancel      context.CancelFunc
	closeOnce   sync.Once
	wg          sync.WaitGroup
	reconcileWg sync.WaitGroup

	statusMu sync.RWMutex
	status   Status

	connMu   sync.RWMutex
	wsConn   *relayclient.ClientConn
	e2eSess  *e2e.Session
	sendLock sync.Mutex

	nextReq atomic.Uint64
	pendMu  sync.Mutex
	pending map[string]chan proto.Envelope

	eventsCh chan Event
	ptyCh    chan PTYChunk
}

// NewClient constructs a Client for profile.
func NewClient(profile HostProfile) *Client {
	return NewClientWithOptions(profile, ClientOptions{})
}

// NewClientWithOptions constructs a Client with custom timeouts.
func NewClientWithOptions(profile HostProfile, opts ClientOptions) *Client {
	if opts.LANDialTimeout <= 0 {
		opts.LANDialTimeout = defaultLANDialTimeout
	}
	if opts.ReconnectMin <= 0 {
		opts.ReconnectMin = defaultReconnectMin
	}
	if opts.ReconnectMax <= 0 {
		opts.ReconnectMax = defaultReconnectMax
	}
	code, _ := e2e.DecodeConnectCode(profile.ConnectCode)
	return &Client{
		profile:     profile,
		connectCode: code,
		opts:        opts,
		status:      Status{HostID: profile.ID, State: "connecting"},
		pending:     make(map[string]chan proto.Envelope),
		eventsCh:    make(chan Event, 256),
		ptyCh:       make(chan PTYChunk, 256),
	}
}

// Start launches the connection + reconnect loop.
func (c *Client) Start(parent context.Context) error {
	if len(c.connectCode) != e2e.ConnectCodeSize {
		c.setStatus("auth_failed", "", 0, "invalid connectCode")
		return e2e.ErrProtocol
	}
	c.ctx, c.cancel = context.WithCancel(parent)
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer close(c.eventsCh)
		defer close(c.ptyCh)
		c.runLoop()
		c.reconcileWg.Wait()
	}()
	return nil
}

// Close shuts down the client cleanly.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
		c.dropActiveConn()
		c.wg.Wait()
	})
	return nil
}

// Status returns a snapshot of current connection status.
func (c *Client) Status() Status {
	c.statusMu.RLock()
	defer c.statusMu.RUnlock()
	return c.status
}

// Events returns the channel of decoded protocol + synthetic status/reconcile events.
func (c *Client) Events() <-chan Event { return c.eventsCh }

// PTYChunks returns the channel of decoded PTY terminal stream chunks.
func (c *Client) PTYChunks() <-chan PTYChunk { return c.ptyCh }

func (c *Client) setStatus(state, transport string, rttMs int64, lastErr string) {
	c.statusMu.Lock()
	c.status = Status{
		HostID:    c.profile.ID,
		State:     state,
		Transport: transport,
		RTTMs:     rttMs,
		LastError: lastErr,
	}
	st := c.status
	c.statusMu.Unlock()

	raw, _ := json.Marshal(st)
	c.emitEvent(Event{HostID: c.profile.ID, Event: "host.status", Data: raw})
}

func (c *Client) emitEvent(ev Event) {
	select {
	case c.eventsCh <- ev:
	default:
	}
}

func (c *Client) runLoop() {
	backoff := c.opts.ReconnectMin
	attempt := 0
	for {
		if c.ctx.Err() != nil {
			return
		}
		if attempt == 0 {
			c.setStatus("connecting", "", 0, "")
		} else {
			c.setStatus("reconnecting", "", 0, "")
		}
		attempt++

		wsConn, sess, transport, rttMs, err := c.dialAndHandshake(c.ctx)
		if err != nil {
			if errors.Is(err, e2e.ErrAuthFailed) {
				c.setStatus("auth_failed", transport, 0, "pairing code mismatch or rotated")
				return
			}
			state := "reconnecting"
			if websocket.CloseStatus(err) == 4004 {
				state = "offline"
			}
			c.setStatus(state, "", 0, err.Error())
			timer := time.NewTimer(backoff)
			select {
			case <-c.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff *= 2
			if backoff > c.opts.ReconnectMax {
				backoff = c.opts.ReconnectMax
			}
			continue
		}

		backoff = c.opts.ReconnectMin
		c.connMu.Lock()
		c.wsConn = wsConn
		c.e2eSess = sess
		c.connMu.Unlock()

		c.setStatus("connected", transport, rttMs, "")

		// Reconcile full session & pendingInteraction state right after connect/reconnect.
		c.reconcileWg.Add(1)
		go func() {
			defer c.reconcileWg.Done()
			c.reconcileOnConnect()
		}()

		readErr := c.readLoop(wsConn, sess)
		c.dropActiveConn()
		c.failAllPending()
		if c.ctx.Err() != nil {
			return
		}
		// Post-handshake transport/sequence errors (including ErrReplayOrDrop) close the
		// session and reconnect with fresh ephemeral X25519 keys instead of locking out.
		if readErr != nil {
			c.setStatus("reconnecting", "", 0, readErr.Error())
		}
		timer := time.NewTimer(backoff)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > c.opts.ReconnectMax {
			backoff = c.opts.ReconnectMax
		}
	}
}

func (c *Client) reconcileOnConnect() {
	rctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	raw, err := c.Request(rctx, "sessions.list", nil)
	if err != nil {
		return
	}
	c.emitEvent(Event{
		HostID: c.profile.ID,
		Event:  "sessions.snapshot",
		Data:   raw,
	})
}

func (c *Client) dialAndHandshake(ctx context.Context) (*relayclient.ClientConn, *e2e.Session, string, int64, error) {
	// 1. Local direct loopback
	if c.profile.LocalURL != "" {
		conn, sess, rtt, err := c.tryEndpoint(ctx, c.profile.LocalURL, 2*time.Second)
		if err == nil {
			return conn, sess, "local", rtt, nil
		}
		if errors.Is(err, e2e.ErrAuthFailed) || (c.profile.LANURL == "" && c.profile.RelayURL == "") {
			return nil, nil, "local", 0, err
		}
	}
	// 2. LAN-first short timeout (800ms)
	if c.profile.LANURL != "" {
		conn, sess, rtt, err := c.tryEndpoint(ctx, c.profile.LANURL, c.opts.LANDialTimeout)
		if err == nil {
			return conn, sess, "lan", rtt, nil
		}
		if errors.Is(err, e2e.ErrAuthFailed) || c.profile.RelayURL == "" {
			return nil, nil, "lan", 0, err
		}
	}
	// 3. Relay fallback
	if c.profile.RelayURL != "" {
		room, err := e2e.DeriveRoutingToken(c.connectCode)
		if err != nil {
			return nil, nil, "relay", 0, err
		}
		relayWSURL, err := relayclient.BuildRelayWSURL(c.profile.RelayURL, "client", room)
		if err != nil {
			return nil, nil, "relay", 0, err
		}
		conn, sess, rtt, err := c.tryEndpoint(ctx, relayWSURL, 5*time.Second)
		if err != nil {
			return nil, nil, "relay", 0, err
		}
		return conn, sess, "relay", rtt, nil
	}
	return nil, nil, "", 0, errors.New("hostclient: no endpoint configured")
}

func (c *Client) tryEndpoint(parent context.Context, wsURL string, timeout time.Duration) (*relayclient.ClientConn, *e2e.Session, int64, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	start := time.Now()
	conn, err := relayclient.DialClient(ctx, wsURL)
	if err != nil {
		return nil, nil, 0, err
	}
	ch, err := e2e.NewClientHandshake(c.connectCode)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, nil, 0, err
	}
	hiC, err := ch.Start()
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, nil, 0, err
	}
	if err := conn.WriteFrame(ctx, hiC); err != nil {
		_ = conn.Close(websocket.StatusGoingAway, "")
		return nil, nil, 0, err
	}
	hiH, err := conn.ReadFrame(ctx)
	if err != nil {
		_ = conn.Close(websocket.StatusGoingAway, "")
		return nil, nil, 0, err
	}
	okC, sess, err := ch.Finish(hiH)
	if err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "auth_failed")
		return nil, nil, 0, err
	}
	if err := conn.WriteFrame(ctx, okC); err != nil {
		sess.Close()
		_ = conn.Close(websocket.StatusGoingAway, "")
		return nil, nil, 0, err
	}
	return conn, sess, time.Since(start).Milliseconds(), nil
}

func (c *Client) readLoop(conn *relayclient.ClientConn, sess *e2e.Session) error {
	for {
		raw, err := conn.ReadFrame(c.ctx)
		if err != nil {
			return err
		}
		kind, pt, err := sess.Decrypt(raw)
		if err != nil {
			return err
		}
		switch kind {
		case e2e.FrameKindJSON:
			var env proto.Envelope
			if err := json.Unmarshal(pt, &env); err != nil {
				continue
			}
			switch env.Type {
			case "res":
				c.pendMu.Lock()
				ch, ok := c.pending[env.ID]
				if ok {
					delete(c.pending, env.ID)
				}
				c.pendMu.Unlock()
				if ok {
					ch <- env
					close(ch)
				}
			case "evt":
				c.emitEvent(Event{
					HostID: c.profile.ID,
					Event:  env.Event,
					Seq:    env.Seq,
					Data:   env.Data,
				})
			}
		case e2e.FrameKindPTY:
			chanID, sub, payload, err := proto.DecodePTYFrame(pt)
			if err != nil {
				continue
			}
			chunk := PTYChunk{
				HostID:        c.profile.ID,
				TermChannelID: chanID,
				Data:          append([]byte(nil), payload...),
				Closed:        sub == proto.PTYSubClose,
			}
			select {
			case c.ptyCh <- chunk:
			case <-c.ctx.Done():
				return c.ctx.Err()
			}
		}
	}
}

func (c *Client) dropActiveConn() {
	c.connMu.Lock()
	ws := c.wsConn
	sess := c.e2eSess
	c.wsConn = nil
	c.e2eSess = nil
	c.connMu.Unlock()
	if sess != nil {
		sess.Close()
	}
	if ws != nil {
		_ = ws.Close(websocket.StatusNormalClosure, "closing")
	}
}

func (c *Client) dropConnIfSame(ws *relayclient.ClientConn, sess *e2e.Session) {
	c.connMu.Lock()
	matched := c.wsConn == ws && c.e2eSess == sess
	if matched {
		c.wsConn = nil
		c.e2eSess = nil
	}
	c.connMu.Unlock()
	if sess != nil {
		sess.Close()
	}
	if matched && ws != nil {
		_ = ws.Close(websocket.StatusGoingAway, "send_error")
	}
}

func (c *Client) failAllPending() {
	c.pendMu.Lock()
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.pendMu.Unlock()
}

func (c *Client) sendEncrypted(ctx context.Context, kind byte, payload []byte) error {
	// Hold sendLock across reading active (ws, sess), Encrypt, and WriteFrame so wire
	// frame order strictly matches txSeq order across reconnects and concurrent callers.
	c.sendLock.Lock()
	defer c.sendLock.Unlock()

	c.connMu.RLock()
	ws := c.wsConn
	sess := c.e2eSess
	c.connMu.RUnlock()
	if ws == nil || sess == nil {
		return relayclient.ErrNotConnected
	}
	ct, err := sess.Encrypt(kind, payload)
	if err != nil {
		return err
	}
	if err := ws.WriteFrame(ctx, ct); err != nil {
		// txSeq was already incremented by Encrypt; immediately tear down this transport
		// session so subsequent sends cannot desync txSeq and cause ErrReplayOrDrop.
		c.dropConnIfSame(ws, sess)
		return err
	}
	return nil
}

// Request sends an RPC method over the E2E channel and returns its JSON result.
func (c *Client) Request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		rawParams = b
	}
	id := fmt.Sprintf("r-%d", c.nextReq.Add(1))
	env := proto.Envelope{
		Type:   "req",
		ID:     id,
		Method: method,
		Params: rawParams,
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}

	respCh := make(chan proto.Envelope, 1)
	c.pendMu.Lock()
	c.pending[id] = respCh
	c.pendMu.Unlock()

	if err := c.sendEncrypted(ctx, e2e.FrameKindJSON, raw); err != nil {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, err
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			return nil, relayclient.ErrNotConnected
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("rpc %s (%s): %s", method, resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	case <-ctx.Done():
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, ctx.Err()
	}
}

// WritePTY sends raw user keystrokes to an attached terminal channel.
func (c *Client) WritePTY(ctx context.Context, termChannelID uint32, data []byte) error {
	return c.sendEncrypted(ctx, e2e.FrameKindPTY, proto.EncodePTYFrame(termChannelID, proto.PTYSubData, data))
}

// ResizePTY sends a terminal resize binary frame to an attached terminal channel.
func (c *Client) ResizePTY(ctx context.Context, termChannelID uint32, cols, rows uint16) error {
	return c.sendEncrypted(ctx, e2e.FrameKindPTY, proto.EncodePTYFrame(termChannelID, proto.PTYSubResize, proto.EncodePTYResize(cols, rows)))
}
