package hostclient

import (
	"context"
	"errors"

	"github.com/coder/websocket"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

// DialOneShot connects once to profile without a background reconnect loop.
// Ideal for short-lived CLI invocations that want immediate auth/offline diagnostics.
func DialOneShot(ctx context.Context, profile HostProfile, opts ClientOptions) (*Client, Status, error) {
	c := NewClientWithOptions(profile, opts)
	if len(c.connectCode) != e2e.ConnectCodeSize {
		return nil, Status{HostID: profile.ID, State: "auth_failed"}, e2e.ErrProtocol
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())

	wsConn, sess, transport, rttMs, err := c.dialAndHandshake(ctx)
	if err != nil {
		c.cancel()
		if errors.Is(err, e2e.ErrAuthFailed) {
			return nil, Status{HostID: profile.ID, State: "auth_failed", Transport: transport}, e2e.ErrAuthFailed
		}
		if websocket.CloseStatus(err) == 4004 {
			return nil, Status{HostID: profile.ID, State: "offline", Transport: transport}, ErrHostOffline
		}
		return nil, Status{HostID: profile.ID, State: "offline", Transport: transport, LastError: err.Error()}, err
	}

	c.connMu.Lock()
	c.wsConn = wsConn
	c.e2eSess = sess
	c.connMu.Unlock()

	st := Status{
		HostID:    profile.ID,
		State:     "connected",
		Transport: transport,
		RTTMs:     rttMs,
	}
	c.statusMu.Lock()
	c.status = st
	c.statusMu.Unlock()

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer close(c.eventsCh)
		defer close(c.ptyCh)
		_ = c.readLoop(wsConn, sess)
		c.dropActiveConn()
		c.failAllPending()
	}()
	return c, st, nil
}
