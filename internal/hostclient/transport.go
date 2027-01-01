package hostclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/coder/websocket"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
	"github.com/futuretea/tea-relay/pkg/relayclient"
)

var ErrHostOffline = errors.New("hostclient: host offline on relay")

// RPCError represents a structured RPC failure returned by the remote daemon.
type RPCError struct {
	Method  string
	Code    string
	Message string
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("rpc %s (%s): %s", e.Method, e.Code, e.Message)
}

type dialCandidate struct {
	transport string
	url       string
	timeout   time.Duration
}

func (c *Client) buildDialCandidates() ([]dialCandidate, error) {
	var list []dialCandidate
	if c.profile.LocalURL != "" {
		list = append(list, dialCandidate{transport: "local", url: c.profile.LocalURL, timeout: 2 * time.Second})
	}
	if c.profile.LANURL != "" {
		lanURL := c.profile.LANURL
		if room, err := e2e.DeriveRoutingToken(c.connectCode); err == nil {
			if u, uerr := url.Parse(lanURL); uerr == nil {
				q := u.Query()
				if q.Get("room") == "" {
					q.Set("room", room)
					u.RawQuery = q.Encode()
					lanURL = u.String()
				}
			}
		}
		list = append(list, dialCandidate{transport: "lan", url: lanURL, timeout: c.opts.LANDialTimeout})
	}
	if c.profile.RelayURL != "" {
		room, err := e2e.DeriveRoutingToken(c.connectCode)
		if err != nil {
			return nil, err
		}
		relayWSURL, err := relayclient.BuildRelayWSURL(c.profile.RelayURL, "client", room)
		if err != nil {
			return nil, err
		}
		list = append(list, dialCandidate{transport: "relay", url: relayWSURL, timeout: 5 * time.Second})
	}
	if len(list) == 0 {
		return nil, errors.New("hostclient: no endpoint configured")
	}
	return list, nil
}

func (c *Client) dialAndHandshake(ctx context.Context) (*relayclient.ClientConn, *e2e.Session, string, int64, error) {
	candidates, err := c.buildDialCandidates()
	if err != nil {
		return nil, nil, "", 0, err
	}
	var lastErr error
	var lastTransport string
	for _, cand := range candidates {
		conn, sess, rtt, err := c.tryEndpoint(ctx, cand.url, cand.timeout)
		if err == nil {
			return conn, sess, cand.transport, rtt, nil
		}
		lastErr = err
		lastTransport = cand.transport
		if errors.Is(err, e2e.ErrAuthFailed) {
			return nil, nil, cand.transport, 0, err
		}
	}
	return nil, nil, lastTransport, 0, lastErr
}

func (c *Client) tryEndpoint(parent context.Context, wsURL string, timeout time.Duration) (*relayclient.ClientConn, *e2e.Session, int64, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	start := time.Now()
	conn, err := relayclient.DialClient(ctx, wsURL)
	if err != nil {
		return nil, nil, 0, err
	}
	sess, err := c.performHandshake(ctx, conn)
	if err != nil {
		return nil, nil, 0, err
	}
	return conn, sess, time.Since(start).Milliseconds(), nil
}

func (c *Client) performHandshake(ctx context.Context, conn *relayclient.ClientConn) (*e2e.Session, error) {
	ch, err := e2e.NewClientHandshake(c.connectCode)
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	hiC, err := ch.Start()
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, err
	}
	if err := conn.WriteFrame(ctx, hiC); err != nil {
		_ = conn.Close(websocket.StatusGoingAway, "")
		return nil, err
	}
	hiH, err := conn.ReadFrame(ctx)
	if err != nil {
		_ = conn.Close(websocket.StatusGoingAway, "")
		return nil, err
	}
	okC, sess, err := ch.Finish(hiH)
	if err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "auth_failed")
		return nil, err
	}
	if err := conn.WriteFrame(ctx, okC); err != nil {
		sess.Close()
		_ = conn.Close(websocket.StatusGoingAway, "")
		return nil, err
	}
	return sess, nil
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
		if err := c.dispatchDecryptedFrame(kind, pt); err != nil {
			return err
		}
	}
}

func (c *Client) dispatchDecryptedFrame(kind byte, pt []byte) error {
	switch kind {
	case e2e.FrameKindJSON:
		c.handleJSONFrame(pt)
		return nil
	case e2e.FrameKindPTY:
		return c.handlePTYFrame(pt)
	default:
		return nil
	}
}

func (c *Client) handleJSONFrame(pt []byte) {
	var env proto.Envelope
	if err := json.Unmarshal(pt, &env); err != nil {
		return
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
}

func (c *Client) handlePTYFrame(pt []byte) error {
	chanID, sub, payload, err := proto.DecodePTYFrame(pt)
	if err != nil {
		return nil
	}
	chunk := PTYChunk{
		HostID:        c.profile.ID,
		TermChannelID: chanID,
		Data:          append([]byte(nil), payload...),
		Closed:        sub == proto.PTYSubClose,
	}
	select {
	case c.ptyCh <- chunk:
		return nil
	case <-c.ctx.Done():
		return c.ctx.Err()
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
			return nil, &RPCError{Method: method, Code: resp.Error.Code, Message: resp.Error.Message}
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
