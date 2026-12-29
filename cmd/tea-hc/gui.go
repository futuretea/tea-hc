package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/web"
)

// BridgeEvent is pushed from Go to the WebView over *mygo.Channel[BridgeEvent].
type BridgeEvent struct {
	HostID   string `json:"hostId"`
	Event    string `json:"event"`
	Seq      uint64 `json:"seq,omitempty"`
	DataJSON string `json:"dataJSON,omitempty"`
}

// PTYBridgeEvent carries coalesced base64 ANSI terminal chunks to the WebView.
type PTYBridgeEvent struct {
	HostID        string `json:"hostId"`
	TermChannelID uint32 `json:"termChannelId"`
	DataBase64    string `json:"dataBase64,omitempty"`
	Closed        bool   `json:"closed,omitempty"`
}

// OpenPTYResult mirrors proto.TerminalAttachResult for WebView IPC.
type OpenPTYResult struct {
	TermChannelID uint32 `json:"termChannelId"`
	Cols          uint16 `json:"cols"`
	Rows          uint16 `json:"rows"`
}

type ptyKey struct {
	hostID string
	chanID uint32
}

// DesktopAPI is the minimal, tightly bounded Go service bound to MyGo WebView.
// ConnectCode is kept strictly inside Go and never serialized to the WebView.
type DesktopAPI struct {
	rootCtx    context.Context
	rootCancel context.CancelFunc
	store      *hostclient.ProfileStore

	mu       sync.RWMutex
	profiles []hostclient.HostProfile
	clients  map[string]*hostclient.Client

	subsMu        sync.Mutex
	subs          map[chan BridgeEvent]struct{}
	ptySubs       map[ptyKey]chan hostclient.PTYChunk
	ptyEarly      map[ptyKey][]hostclient.PTYChunk
	ptyEarlyOrder []ptyKey
}

func newDesktopAPI() *DesktopAPI {
	ctx, cancel := context.WithCancel(context.Background())
	api := &DesktopAPI{
		rootCtx:    ctx,
		rootCancel: cancel,
		store:      hostclient.NewProfileStore(""),
		clients:    make(map[string]*hostclient.Client),
		subs:       make(map[chan BridgeEvent]struct{}),
		ptySubs:    make(map[ptyKey]chan hostclient.PTYChunk),
		ptyEarly:   make(map[ptyKey][]hostclient.PTYChunk),
	}
	api.loadInitialHosts()
	return api
}

func (a *DesktopAPI) loadInitialHosts() {
	var all []hostclient.HostProfile
	// Auto-discover local tea-hc daemon read-only (never create daemon.json on pure client hosts).
	if st, err := daemon.LoadState(daemon.DefaultStatePath()); err == nil && st.LocalURL != "" {
		all = append(all, hostclient.HostProfile{
			ID:          "local",
			Name:        "This Machine (Local)",
			LocalURL:    st.LocalURL,
			ConnectCode: st.ConnectCode,
			IsLocal:     true,
		})
	}
	if saved, err := a.store.Load(); err == nil {
		all = append(all, saved...)
	}
	a.mu.Lock()
	a.profiles = all
	a.mu.Unlock()
	for _, p := range all {
		a.startClient(p)
	}
}

func (a *DesktopAPI) startClient(p hostclient.HostProfile) {
	c := hostclient.NewClient(p)
	if err := c.Start(a.rootCtx); err != nil {
		return
	}
	a.mu.Lock()
	if old := a.clients[p.ID]; old != nil {
		_ = old.Close()
	}
	a.clients[p.ID] = c
	a.mu.Unlock()

	go func() {
		for ev := range c.Events() {
			be := BridgeEvent{
				HostID:   ev.HostID,
				Event:    ev.Event,
				Seq:      ev.Seq,
				DataJSON: string(ev.Data),
			}
			a.subsMu.Lock()
			for sub := range a.subs {
				select {
				case sub <- be:
				default:
				}
			}
			a.subsMu.Unlock()
		}
	}()

	go func() {
		for chunk := range c.PTYChunks() {
			k := ptyKey{hostID: chunk.HostID, chanID: chunk.TermChannelID}
			a.subsMu.Lock()
			ch := a.ptySubs[k]
			if ch == nil {
				// Buffer initial PTY frames arriving before OpenPTY registers a.ptySubs[k],
				// skipping trailing close-only frames from recently detached channels and
				// evicting the oldest pending key if > 16 keys accumulate.
				_, exists := a.ptyEarly[k]
				if exists || !(chunk.Closed && len(chunk.Data) == 0) {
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
			}
			a.subsMu.Unlock()
			if ch != nil {
				select {
				case ch <- chunk:
				default:
				}
			}
		}
	}()
}

func (a *DesktopAPI) closeAll() {
	a.rootCancel()
	a.subsMu.Lock()
	clear(a.ptyEarly)
	a.ptyEarlyOrder = nil
	clear(a.ptySubs)
	a.subsMu.Unlock()
	a.mu.Lock()
	clients := make([]*hostclient.Client, 0, len(a.clients))
	for k, c := range a.clients {
		clients = append(clients, c)
		delete(a.clients, k)
	}
	a.mu.Unlock()
	for _, c := range clients {
		_ = c.Close()
	}
}

// ListHosts returns redacted host profiles (never exposing connectCode).
func (a *DesktopAPI) ListHosts() []hostclient.PublicHostProfile {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]hostclient.PublicHostProfile, 0, len(a.profiles))
	for _, p := range a.profiles {
		out = append(out, p.Public())
	}
	return out
}

// AddHostByURI parses a tea-hc://connect?... URI, saves it in 0600 storage, and connects.
func (a *DesktopAPI) AddHostByURI(name, uri string) (hostclient.PublicHostProfile, error) {
	prof, err := hostclient.ProfileFromPairingURI(name, uri)
	if err != nil {
		return hostclient.PublicHostProfile{}, err
	}
	a.mu.Lock()
	a.profiles = append(a.profiles, prof)
	remoteOnly := make([]hostclient.HostProfile, 0, len(a.profiles))
	for _, p := range a.profiles {
		if !p.IsLocal {
			remoteOnly = append(remoteOnly, p)
		}
	}
	a.mu.Unlock()
	if err := a.store.Save(remoteOnly); err != nil {
		return hostclient.PublicHostProfile{}, err
	}
	a.startClient(prof)
	return prof.Public(), nil
}

// RemoveHost removes a saved remote host and closes its connection.
func (a *DesktopAPI) RemoveHost(hostID string) error {
	a.mu.Lock()
	for _, p := range a.profiles {
		if p.ID == hostID && p.IsLocal {
			a.mu.Unlock()
			return errors.New("cannot remove local host")
		}
	}
	next := make([]hostclient.HostProfile, 0, len(a.profiles))
	remoteOnly := make([]hostclient.HostProfile, 0, len(a.profiles))
	for _, p := range a.profiles {
		if p.ID == hostID {
			continue
		}
		next = append(next, p)
		if !p.IsLocal {
			remoteOnly = append(remoteOnly, p)
		}
	}
	a.profiles = next
	c := a.clients[hostID]
	delete(a.clients, hostID)
	a.mu.Unlock()

	if c != nil {
		_ = c.Close()
	}
	return a.store.Save(remoteOnly)
}

// GetHostStatus returns the live connection status for hostID.
func (a *DesktopAPI) GetHostStatus(hostID string) (hostclient.Status, error) {
	a.mu.RLock()
	c := a.clients[hostID]
	a.mu.RUnlock()
	if c == nil {
		return hostclient.Status{HostID: hostID, State: "offline"}, nil
	}
	return c.Status(), nil
}

// Request forwards a whitelisted RPC method over the host's E2E session.
func (a *DesktopAPI) Request(ctx context.Context, hostID, method, paramsJSON string) (string, error) {
	a.mu.RLock()
	c := a.clients[hostID]
	a.mu.RUnlock()
	if c == nil {
		return "", errors.New("host not connected")
	}
	var params any
	if paramsJSON != "" {
		var raw json.RawMessage = []byte(paramsJSON)
		params = raw
	}
	res, err := c.Request(ctx, method, params)
	if err != nil {
		return "", err
	}
	return string(res), nil
}

// SubscribeEvents streams host events to the WebView until ctx is canceled.
func (a *DesktopAPI) SubscribeEvents(ctx context.Context, ch *mygo.Channel[BridgeEvent]) error {
	sub := make(chan BridgeEvent, 128)
	a.subsMu.Lock()
	a.subs[sub] = struct{}{}
	a.subsMu.Unlock()
	defer func() {
		a.subsMu.Lock()
		delete(a.subs, sub)
		a.subsMu.Unlock()
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-a.rootCtx.Done():
			return nil
		case ev := <-sub:
			if err := ch.Send(ev); err != nil {
				return nil
			}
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
	k := ptyKey{hostID: hostID, chanID: res.TermChannelID}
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
	return OpenPTYResult{
		TermChannelID: res.TermChannelID,
		Cols:          res.Cols,
		Rows:          res.Rows,
	}, nil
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
		delete(a.ptySubs, k)
		a.subsMu.Unlock()
	}()

	ticker := time.NewTicker(16 * time.Millisecond)
	defer ticker.Stop()

	var pending []byte
	flush := func(closed bool) error {
		if len(pending) == 0 && !closed {
			return nil
		}
		ev := PTYBridgeEvent{
			HostID:        hostID,
			TermChannelID: termChannelID,
			Closed:        closed,
		}
		if len(pending) > 0 {
			ev.DataBase64 = base64.StdEncoding.EncodeToString(pending)
			pending = pending[:0]
		}
		return ch.Send(ev)
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-a.rootCtx.Done():
			return nil
		case chunk := <-sub:
			if len(chunk.Data) > 0 {
				pending = append(pending, chunk.Data...)
				if len(pending) >= 32*1024 {
					if err := flush(false); err != nil {
						return nil
					}
				}
			}
			if chunk.Closed {
				_ = flush(true)
				return nil
			}
		case <-ticker.C:
			if err := flush(false); err != nil {
				return nil
			}
		}
	}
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

func (a *DesktopAPI) removeEarlyKeyLocked(k ptyKey) {
	for i, existing := range a.ptyEarlyOrder {
		if existing == k {
			a.ptyEarlyOrder = append(a.ptyEarlyOrder[:i], a.ptyEarlyOrder[i+1:]...)
			return
		}
	}
}

func runDesktopGUI() error {
	mygo.SetFrontend(web.DistFS())
	api := newDesktopAPI()
	mygo.Bind(api)

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:  "tea-hc",
			Width:  1180,
			Height: 760,
			URL:    "/",
		})
		win.OnClosed(func() {
			api.closeAll()
		})
	})
	return mygo.App.Run()
}
