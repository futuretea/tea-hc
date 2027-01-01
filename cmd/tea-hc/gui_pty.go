//go:build !headless

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/egoist/mygo"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

func (a *DesktopAPI) forwardClientPTY(hostID string, c *hostclient.Client) {
	defer a.closeHostPTYs(hostID)
	for chunk := range c.PTYChunks() {
		k := ptyKey{hostID: chunk.HostID, chanID: chunk.TermChannelID}
		a.subsMu.Lock()
		ch := a.ptySubs[k]
		if ch == nil {
			a.bufferEarlyPTYLocked(k, chunk)
		}
		a.subsMu.Unlock()
		if ch != nil {
			select {
			case ch <- chunk:
			default:
			}
		}
	}
}

func sendClosedChunkNonBlocking(ch chan hostclient.PTYChunk, k ptyKey) {
	closed := hostclient.PTYChunk{HostID: k.hostID, TermChannelID: k.chanID, Closed: true}
	select {
	case ch <- closed:
		return
	default:
	}
	// Make room for the terminal Closed marker if the subscriber queue is saturated.
	select {
	case <-ch:
	default:
	}
	select {
	case ch <- closed:
	default:
	}
}

// closeHostPTYs notifies all active StreamPTY subscribers for hostID that their remote
// PTY channels ended (e.g. host transport disconnected) and clears buffered early frames.
func (a *DesktopAPI) closeHostPTYs(hostID string) {
	a.subsMu.Lock()
	var closedSubs []struct {
		k  ptyKey
		ch chan hostclient.PTYChunk
	}
	for k, ch := range a.ptySubs {
		if k.hostID == hostID {
			closedSubs = append(closedSubs, struct {
				k  ptyKey
				ch chan hostclient.PTYChunk
			}{k: k, ch: ch})
			delete(a.ptySubs, k)
		}
	}
	kept := a.ptyEarlyOrder[:0]
	for _, k := range a.ptyEarlyOrder {
		if k.hostID == hostID {
			delete(a.ptyEarly, k)
			continue
		}
		kept = append(kept, k)
	}
	a.ptyEarlyOrder = kept
	a.subsMu.Unlock()

	for _, item := range closedSubs {
		sendClosedChunkNonBlocking(item.ch, item.k)
	}
}

func (a *DesktopAPI) bufferEarlyPTYLocked(k ptyKey, chunk hostclient.PTYChunk) {
	_, exists := a.ptyEarly[k]
	if !exists && chunk.Closed && len(chunk.Data) == 0 {
		return
	}
	if !exists {
		if len(a.ptyEarly) >= 16 && len(a.ptyEarlyOrder) > 0 {
			oldest := a.ptyEarlyOrder[0]
			a.ptyEarlyOrder = a.ptyEarlyOrder[1:]
			delete(a.ptyEarly, oldest)
		}
		a.ptyEarlyOrder = append(a.ptyEarlyOrder, k)
	}
	if len(a.ptyEarly[k]) < 128 {
		a.ptyEarly[k] = append(a.ptyEarly[k], chunk)
	}
}

func (a *DesktopAPI) removeEarlyKeyLocked(k ptyKey) {
	for i, existing := range a.ptyEarlyOrder {
		if existing == k {
			a.ptyEarlyOrder = append(a.ptyEarlyOrder[:i], a.ptyEarlyOrder[i+1:]...)
			return
		}
	}
}

// OpenPTY attaches a remote hc terminal and returns its channel handle immediately.
func (a *DesktopAPI) OpenPTY(ctx context.Context, hostID, sessionID string, cols, rows int) (OpenPTYResult, error) {
	a.mu.RLock()
	c := a.clients[hostID]
	a.mu.RUnlock()
	if c == nil {
		return OpenPTYResult{}, errors.New("host not connected")
	}
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	raw, err := c.Request(ctx, "terminal.attach", proto.TerminalAttachParams{
		SessionID: sessionID,
		Cols:      uint16(cols),
		Rows:      uint16(rows),
	})
	if err != nil {
		return OpenPTYResult{}, err
	}
	var res proto.TerminalAttachResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return OpenPTYResult{}, err
	}
	a.registerPTYSub(ptyKey{hostID: hostID, chanID: res.TermChannelID})
	return OpenPTYResult{
		TermChannelID: res.TermChannelID,
		Cols:          res.Cols,
		Rows:          res.Rows,
	}, nil
}

func (a *DesktopAPI) registerPTYSub(k ptyKey) {
	sub := make(chan hostclient.PTYChunk, 128)
	a.subsMu.Lock()
	if early := a.ptyEarly[k]; len(early) > 0 {
		for _, chunk := range early {
			select {
			case sub <- chunk:
			default:
			}
		}
		delete(a.ptyEarly, k)
		a.removeEarlyKeyLocked(k)
	}
	a.ptySubs[k] = sub
	a.subsMu.Unlock()
}

func flushPTYBuffer(hostID string, termChannelID uint32, pending *[]byte, closed bool, send func(PTYBridgeEvent) error) error {
	if len(*pending) == 0 && !closed {
		return nil
	}
	ev := PTYBridgeEvent{
		HostID:        hostID,
		TermChannelID: termChannelID,
		Closed:        closed,
	}
	if len(*pending) > 0 {
		ev.DataBase64 = base64.StdEncoding.EncodeToString(*pending)
		*pending = (*pending)[:0]
	}
	return send(ev)
}

func (a *DesktopAPI) pumpCoalescedPTY(
	ctx context.Context,
	hostID string,
	termChannelID uint32,
	sub <-chan hostclient.PTYChunk,
	send func(PTYBridgeEvent) error,
) {
	ticker := time.NewTicker(16 * time.Millisecond)
	defer ticker.Stop()

	var pending []byte
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.rootCtx.Done():
			return
		case chunk := <-sub:
			pending = append(pending, chunk.Data...)
			if len(pending) >= 32*1024 && flushPTYBuffer(hostID, termChannelID, &pending, false, send) != nil {
				return
			}
			if chunk.Closed {
				_ = flushPTYBuffer(hostID, termChannelID, &pending, true, send)
				return
			}
		case <-ticker.C:
			if flushPTYBuffer(hostID, termChannelID, &pending, false, send) != nil {
				return
			}
		}
	}
}

// StreamPTY forwards coalesced (16ms) base64 PTY chunks onto ch to keep WKWebView responsive.
func (a *DesktopAPI) StreamPTY(ctx context.Context, hostID string, termChannelID uint32, ch *mygo.Channel[PTYBridgeEvent]) error {
	k := ptyKey{hostID: hostID, chanID: termChannelID}
	a.subsMu.Lock()
	sub := a.ptySubs[k]
	a.subsMu.Unlock()
	if sub == nil {
		return fmt.Errorf("pty channel %d not open", termChannelID)
	}
	defer func() {
		a.subsMu.Lock()
		if a.ptySubs[k] == sub {
			delete(a.ptySubs, k)
		}
		a.subsMu.Unlock()
	}()

	a.pumpCoalescedPTY(ctx, hostID, termChannelID, sub, ch.Send)
	return nil
}

// WritePTY forwards base64-encoded user keystrokes to an attached PTY channel.
func (a *DesktopAPI) WritePTY(ctx context.Context, hostID string, termChannelID uint32, dataBase64 string) error {
	a.mu.RLock()
	c := a.clients[hostID]
	a.mu.RUnlock()
	if c == nil {
		return errors.New("host not connected")
	}
	raw, err := base64.StdEncoding.DecodeString(dataBase64)
	if err != nil {
		return err
	}
	return c.WritePTY(ctx, termChannelID, raw)
}

// ResizePTY resizes an attached PTY channel.
func (a *DesktopAPI) ResizePTY(ctx context.Context, hostID string, termChannelID uint32, cols, rows int) error {
	a.mu.RLock()
	c := a.clients[hostID]
	a.mu.RUnlock()
	if c == nil {
		return errors.New("host not connected")
	}
	if cols <= 0 || rows <= 0 {
		return nil
	}
	return c.ResizePTY(ctx, termChannelID, uint16(cols), uint16(rows))
}

// DetachPTY detaches an attached PTY channel.
func (a *DesktopAPI) DetachPTY(ctx context.Context, hostID string, termChannelID uint32) error {
	k := ptyKey{hostID: hostID, chanID: termChannelID}
	a.subsMu.Lock()
	delete(a.ptySubs, k)
	delete(a.ptyEarly, k)
	a.removeEarlyKeyLocked(k)
	a.subsMu.Unlock()

	a.mu.RLock()
	c := a.clients[hostID]
	a.mu.RUnlock()
	if c == nil {
		return nil
	}
	_, err := c.Request(ctx, "terminal.detach", proto.TerminalDetachParams{TermChannelID: termChannelID})
	return err
}
