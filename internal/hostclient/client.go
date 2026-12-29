package hostclient

import (
	"context"
	"encoding/json"
	"errors"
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
	defaultStableConn     = 2 * time.Second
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
	if opts.ReconnectMax < opts.ReconnectMin {
		opts.ReconnectMax = opts.ReconnectMin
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

func (c *Client) stableThreshold() time.Duration {
	if c.opts.ReconnectMax > 0 && c.opts.ReconnectMax < defaultStableConn {
		return c.opts.ReconnectMax
	}
	return defaultStableConn
}

func (c *Client) waitBackoff(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-c.ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *Client) runLoop() {
	backoff := c.opts.ReconnectMin
	for attempt := 0; c.ctx.Err() == nil; attempt++ {
		if attempt == 0 {
			c.setStatus("connecting", "", 0, "")
		} else {
			c.setStatus("reconnecting", "", 0, "")
		}

		uptime, stopLoop := c.runAttempt()
		if stopLoop || c.ctx.Err() != nil {
			return
		}
		if uptime >= c.stableThreshold() {
			backoff = c.opts.ReconnectMin
		}
		if !c.waitBackoff(backoff) {
			return
		}
		backoff = min(backoff*2, c.opts.ReconnectMax)
	}
}

// runAttempt dials, handshakes, and runs one connection lifecycle.
// Returns connection uptime (0 if dial/handshake failed) and stopLoop=true on terminal auth failure.
func (c *Client) runAttempt() (time.Duration, bool) {
	wsConn, sess, transport, rttMs, err := c.dialAndHandshake(c.ctx)
	if err != nil {
		if errors.Is(err, e2e.ErrAuthFailed) {
			c.setStatus("auth_failed", transport, 0, "pairing code mismatch or rotated")
			return 0, true
		}
		state := "reconnecting"
		if websocket.CloseStatus(err) == 4004 {
			state = "offline"
		}
		c.setStatus(state, "", 0, err.Error())
		return 0, false
	}

	connectedAt := time.Now()
	c.connMu.Lock()
	c.wsConn = wsConn
	c.e2eSess = sess
	c.connMu.Unlock()

	c.setStatus("connected", transport, rttMs, "")
	c.reconcileWg.Add(1)
	go func() {
		defer c.reconcileWg.Done()
		c.reconcileOnConnect()
	}()

	readErr := c.readLoop(wsConn, sess)
	c.dropActiveConn()
	c.failAllPending()
	if c.ctx.Err() != nil {
		return time.Since(connectedAt), true
	}
	if readErr != nil {
		c.setStatus("reconnecting", "", 0, readErr.Error())
	}
	return time.Since(connectedAt), false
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
