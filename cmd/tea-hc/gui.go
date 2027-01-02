//go:build !headless

package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/egoist/mygo"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/web"
)

const buildVariant = "desktop"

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
	rootCtx         context.Context
	rootCancel      context.CancelFunc
	store           *hostclient.ProfileStore
	daemonStatePath string
	daemonEnvPath   string
	auditLogPath    string
	storeMu         sync.Mutex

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
	return newDesktopAPIWithPaths("", daemon.DefaultStatePath())
}

func newDesktopAPIWithPaths(profilesPath, daemonStatePath string) *DesktopAPI {
	ctx, cancel := context.WithCancel(context.Background())
	api := &DesktopAPI{
		rootCtx:         ctx,
		rootCancel:      cancel,
		store:           hostclient.NewProfileStore(profilesPath),
		daemonStatePath: daemonStatePath,
		clients:         make(map[string]*hostclient.Client),
		subs:            make(map[chan BridgeEvent]struct{}),
		ptySubs:         make(map[ptyKey]chan hostclient.PTYChunk),
		ptyEarly:        make(map[ptyKey][]hostclient.PTYChunk),
	}
	api.loadInitialHosts()
	return api
}

func (a *DesktopAPI) loadInitialHosts() {
	var all []hostclient.HostProfile
	// Auto-discover local tea-hc daemon read-only (never create daemon.json on pure client hosts).
	if a.daemonStatePath != "" {
		if st, err := daemon.LoadState(a.daemonStatePath); err == nil && st.LocalURL != "" {
			all = append(all, hostclient.HostProfile{
				ID:          "local",
				Name:        "This Machine (Local)",
				LocalURL:    st.LocalURL,
				ConnectCode: st.ConnectCode,
				IsLocal:     true,
			})
		}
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

func (a *DesktopAPI) reloadLocalHost() {
	if a.daemonStatePath == "" {
		return
	}
	st, err := daemon.LoadState(a.daemonStatePath)
	if err != nil || st.LocalURL == "" || st.ConnectCode == "" {
		a.mu.Lock()
		old := a.clients["local"]
		delete(a.clients, "local")
		a.mu.Unlock()
		if old != nil {
			_ = old.Close()
		}
		return
	}
	localProf := hostclient.HostProfile{
		ID:          "local",
		Name:        "This Machine (Local)",
		LocalURL:    st.LocalURL,
		ConnectCode: st.ConnectCode,
		IsLocal:     true,
	}
	a.mu.Lock()
	replaced := false
	for i := range a.profiles {
		if a.profiles[i].IsLocal {
			a.profiles[i] = localProf
			replaced = true
			break
		}
	}
	if !replaced {
		a.profiles = append([]hostclient.HostProfile{localProf}, a.profiles...)
	}
	a.mu.Unlock()
	a.startClient(localProf)
}

func (a *DesktopAPI) startClient(p hostclient.HostProfile) {
	a.mu.Lock()
	if a.rootCtx.Err() != nil {
		a.mu.Unlock()
		return
	}
	old := a.clients[p.ID]
	delete(a.clients, p.ID)
	a.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}

	c := hostclient.NewClient(p)
	if err := c.Start(a.rootCtx); err != nil {
		return
	}
	a.mu.Lock()
	if a.rootCtx.Err() != nil {
		a.mu.Unlock()
		_ = c.Close()
		return
	}
	prev := a.clients[p.ID]
	a.clients[p.ID] = c
	a.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}

	go a.forwardClientEvents(c)
	go a.forwardClientPTY(p.ID, c)
}

func (a *DesktopAPI) isCurrentClient(hostID string, c *hostclient.Client) bool {
	a.mu.RLock()
	cur := a.clients[hostID]
	a.mu.RUnlock()
	return cur == c
}

func (a *DesktopAPI) forwardClientEvents(c *hostclient.Client) {
	for ev := range c.Events() {
		if !a.isCurrentClient(ev.HostID, c) {
			continue
		}
		if ev.Event == "host.status" {
			var st hostclient.Status
			if json.Unmarshal(ev.Data, &st) == nil && st.State != "connected" {
				a.closeHostPTYs(ev.HostID)
			}
		}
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
	a.storeMu.Lock()
	defer a.storeMu.Unlock()

	a.mu.RLock()
	remoteOnly := collectRemoteProfiles(a.profiles)
	a.mu.RUnlock()
	remoteOnly = append(remoteOnly, prof)

	// Persist BEFORE committing to memory so failed saves never leave phantom hosts.
	if err := a.store.Save(remoteOnly); err != nil {
		return hostclient.PublicHostProfile{}, err
	}
	a.mu.Lock()
	a.profiles = append(a.profiles, prof)
	a.mu.Unlock()

	a.startClient(prof)
	return prof.Public(), nil
}

// RemoveHost removes a saved remote host and closes its connection.
func (a *DesktopAPI) RemoveHost(hostID string) error {
	a.storeMu.Lock()
	defer a.storeMu.Unlock()

	a.mu.RLock()
	next, remoteOnly, err := removeProfileLocked(a.profiles, hostID)
	a.mu.RUnlock()
	if err != nil {
		return err
	}
	if err := a.store.Save(remoteOnly); err != nil {
		return err
	}

	a.mu.Lock()
	a.profiles = next
	c := a.clients[hostID]
	delete(a.clients, hostID)
	a.mu.Unlock()

	if c != nil {
		_ = c.Close()
	}
	return nil
}

func collectRemoteProfiles(all []hostclient.HostProfile) []hostclient.HostProfile {
	out := make([]hostclient.HostProfile, 0, len(all))
	for _, p := range all {
		if !p.IsLocal {
			out = append(out, p)
		}
	}
	return out
}

func removeProfileLocked(all []hostclient.HostProfile, hostID string) ([]hostclient.HostProfile, []hostclient.HostProfile, error) {
	for _, p := range all {
		if p.ID == hostID && p.IsLocal {
			return nil, nil, errors.New("cannot remove local host")
		}
	}
	next := make([]hostclient.HostProfile, 0, len(all))
	remoteOnly := make([]hostclient.HostProfile, 0, len(all))
	for _, p := range all {
		if p.ID == hostID {
			continue
		}
		next = append(next, p)
		if !p.IsLocal {
			remoteOnly = append(remoteOnly, p)
		}
	}
	return next, remoteOnly, nil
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

var allowedDesktopRPCMethods = map[string]bool{
	"host.info":            true,
	"sessions.list":        true,
	"session.create":       true,
	"session.kill":         true,
	"session.history":      true,
	"session.models":       true,
	"session.prompt":       true,
	"session.abort":        true,
	"session.set_model":    true,
	"session.set_thinking": true,
	"interaction.respond":  true,
	"task.list":            true,
	"task.status":          true,
	"task.logs":            true,
	"task.cancel":          true,
}

// Request forwards an explicitly allowlisted non-secret UI RPC method over the host's E2E session.
func (a *DesktopAPI) Request(ctx context.Context, hostID, method, paramsJSON string) (string, error) {
	if !allowedDesktopRPCMethods[method] {
		return "", errors.New("RPC method not allowed from desktop WebView")
	}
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
