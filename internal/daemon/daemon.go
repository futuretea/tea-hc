package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/notify"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/internal/teabridge"
	"github.com/futuretea/tea-relay/pkg/e2e"
	"github.com/futuretea/tea-relay/pkg/relayclient"
)

const daemonVersion = "0.1.0"

// PTYHandle abstracts an attached terminal PTY stream (satisfied by *hcclient.PTYStream).
type PTYHandle interface {
	Data() <-chan []byte
	WriteInput(data []byte) error
	Resize(cols, rows uint16) error
	Close() error
}

// HCBackend abstracts herdr-core operations for testability while defaulting to *hcclient.Client.
type HCBackend interface {
	ListTerminals(ctx context.Context) ([]hcclient.Terminal, error)
	RunTerminal(ctx context.Context, params hcclient.RunParams) (hcclient.Terminal, error)
	KillTerminal(ctx context.Context, address string) error
	Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error)
	Attach(ctx context.Context, address string, cols, rows uint16, history int) (PTYHandle, hcclient.Terminal, error)
}

type realHCBackend struct {
	c *hcclient.Client
}

func (r realHCBackend) ListTerminals(ctx context.Context) ([]hcclient.Terminal, error) {
	return r.c.ListTerminals(ctx)
}

func (r realHCBackend) RunTerminal(ctx context.Context, params hcclient.RunParams) (hcclient.Terminal, error) {
	return r.c.RunTerminal(ctx, params)
}

func (r realHCBackend) KillTerminal(ctx context.Context, address string) error {
	return r.c.KillTerminal(ctx, address)
}

func (r realHCBackend) Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error) {
	return r.c.Subscribe(ctx)
}

func (r realHCBackend) Attach(ctx context.Context, address string, cols, rows uint16, history int) (PTYHandle, hcclient.Terminal, error) {
	return r.c.Attach(ctx, address, cols, rows, history)
}

// Options configures the host daemon.
type Options struct {
	StatePath        string
	BridgeSockPath   string
	HCSocketPath     string
	HCBackend        HCBackend
	LocalListenAddr  string // default "127.0.0.1:0"
	LANListenAddr    string // optional e.g. "0.0.0.0:9443"
	LANAdvertiseURL  string // optional e.g. "ws://192.168.1.10:9443"
	RelayURL         string // optional e.g. "wss://relay.example.com"
	RelayAuthToken   string // optional Bearer token for tea-relay
	TeaBinary        string // default "tea"
	HandshakeTimeout time.Duration
	MaxDirectConns   int
	NotifySink       notify.Sink
	Logger           *slog.Logger
}

// Daemon bridges hc + tea instances to E2E-encrypted local, LAN, and relay clients.
type Daemon struct {
	opts             Options
	log              *slog.Logger
	hc               HCBackend
	bridge           *teabridge.Server
	sink             notify.Sink
	state            State
	connectCode      []byte
	hostname         string
	handshakeTimeout time.Duration
	maxDirectConns   int

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	localSrv    *http.Server
	lanSrv      *http.Server
	localURL    string
	lanURL      string
	relayMux    *relayclient.HostMuxClient
	hcOnline    atomic.Bool
	eventSeq    atomic.Uint64
	nextClient  atomic.Uint64
	directConns atomic.Int64

	projMu    sync.RWMutex
	terminals map[string]hcclient.Terminal

	clientsMu sync.RWMutex
	clients   map[string]*clientSession
}

// New creates a Daemon instance (call Start to bind sockets and begin serving).
func New(opts Options) (*Daemon, error) {
	if opts.StatePath == "" {
		opts.StatePath = DefaultStatePath()
	}
	if opts.BridgeSockPath == "" {
		opts.BridgeSockPath = teabridge.DefaultSocketPath()
	}
	if opts.LocalListenAddr == "" {
		opts.LocalListenAddr = "127.0.0.1:0"
	}
	if opts.TeaBinary == "" {
		opts.TeaBinary = "tea"
	}
	hsTimeout := opts.HandshakeTimeout
	if hsTimeout <= 0 {
		hsTimeout = defaultHandshakeTimeout
	}
	maxDirect := opts.MaxDirectConns
	if maxDirect <= 0 {
		maxDirect = defaultMaxDirectConns
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	sink := opts.NotifySink
	if sink == nil {
		sink = notify.NoopSink{}
	}
	st, err := LoadOrCreateState(opts.StatePath)
	if err != nil {
		return nil, err
	}
	codeBytes, err := e2e.DecodeConnectCode(st.ConnectCode)
	if err != nil {
		return nil, err
	}
	backend := opts.HCBackend
	if backend == nil {
		backend = realHCBackend{c: hcclient.New(opts.HCSocketPath)}
	}
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "localhost"
	}

	d := &Daemon{
		opts:             opts,
		log:              logger,
		hc:               backend,
		sink:             sink,
		state:            st,
		connectCode:      codeBytes,
		hostname:         hostname,
		handshakeTimeout: hsTimeout,
		maxDirectConns:   maxDirect,
		terminals:        make(map[string]hcclient.Terminal),
		clients:          make(map[string]*clientSession),
	}
	d.bridge = teabridge.NewServer(teabridge.Options{
		SocketPath: opts.BridgeSockPath,
		OnBind:     d.onTeaBind,
		OnUnbind:   d.onTeaUnbind,
		OnEvent:    d.onTeaEvent,
	})
	return d, nil
}

// Start starts the teabridge listener, loopback/LAN E2E WS servers, hc subscriber, and optional relay client.
func (d *Daemon) Start(parent context.Context) error {
	d.ctx, d.cancel = context.WithCancel(parent)

	if err := d.bridge.Start(d.ctx); err != nil {
		return err
	}

	localLn, err := net.Listen("tcp", d.opts.LocalListenAddr)
	if err != nil {
		_ = d.bridge.Close()
		return err
	}
	d.localURL = "ws://" + localLn.Addr().String() + "/ws"
	d.localSrv = &http.Server{
		Handler:           d.wsHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		_ = d.localSrv.Serve(localLn)
	}()

	if strings.TrimSpace(d.opts.LANListenAddr) != "" {
		lanLn, err := net.Listen("tcp", d.opts.LANListenAddr)
		if err != nil {
			_ = d.Close()
			return err
		}
		if d.opts.LANAdvertiseURL != "" {
			d.lanURL = d.opts.LANAdvertiseURL
		} else {
			d.lanURL = "ws://" + lanLn.Addr().String() + "/ws"
		}
		d.lanSrv = &http.Server{
			Handler:           d.wsHandler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			_ = d.lanSrv.Serve(lanLn)
		}()
	}

	d.state.LocalURL = d.localURL
	d.state.RelayURL = strings.TrimSpace(d.opts.RelayURL)
	d.state.LANURL = d.lanURL
	if err := SaveState(d.opts.StatePath, d.state); err != nil {
		_ = d.Close()
		return err
	}

	// Start hc events.subscribe loop in background with reconnect.
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.runHCWatchLoop()
	}()

	// Optional outbound tea-relay connection.
	if d.state.RelayURL != "" {
		roomToken, err := e2e.DeriveRoutingToken(d.connectCode)
		if err != nil {
			_ = d.Close()
			return err
		}
		muxClient, err := relayclient.NewHostMuxClient(relayclient.HostMuxOptions{
			RelayURL:     d.state.RelayURL,
			RoutingToken: roomToken,
			AuthToken:    d.opts.RelayAuthToken,
			Handlers: relayclient.HostMuxHandlers{
				OnDisconnected: d.onRelayDisconnected,
				OnClientOpen:   d.onRelayClientOpen,
				OnClientData:   d.onRelayClientData,
				OnClientClose:  d.onRelayClientClose,
			},
		})
		if err != nil {
			_ = d.Close()
			return err
		}
		d.relayMux = muxClient
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			if err := muxClient.Run(d.ctx); err != nil && !errors.Is(err, context.Canceled) {
				d.log.Warn("relay host connection stopped", "err", err)
			}
		}()
	}

	return nil
}

// LocalURL returns the loopback WebSocket endpoint (ws://127.0.0.1:<port>/ws).
func (d *Daemon) LocalURL() string { return d.localURL }

// LANURL returns the optional LAN WebSocket endpoint.
func (d *Daemon) LANURL() string { return d.lanURL }

// BridgeSocketPath returns the listening bridge.sock path.
func (d *Daemon) BridgeSocketPath() string { return d.bridge.SocketPath() }

// StateSnapshot returns the daemon's current State.
func (d *Daemon) StateSnapshot() State { return d.state }

// Close stops all listeners, relay client, teabridge, and active client sessions.
func (d *Daemon) Close() error {
	if d.cancel != nil {
		d.cancel()
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if d.localSrv != nil {
		_ = d.localSrv.Shutdown(shutCtx)
	}
	if d.lanSrv != nil {
		_ = d.lanSrv.Shutdown(shutCtx)
	}
	_ = d.bridge.Close()

	d.clientsMu.Lock()
	all := make([]*clientSession, 0, len(d.clients))
	for k, cs := range d.clients {
		all = append(all, cs)
		delete(d.clients, k)
	}
	d.clientsMu.Unlock()
	for _, cs := range all {
		cs.closeAll()
	}

	d.wg.Wait()
	return nil
}

func (d *Daemon) runHCWatchLoop() {
	for {
		if d.ctx.Err() != nil {
			return
		}
		terms, _, events, closeFn, err := d.hc.Subscribe(d.ctx)
		if err != nil {
			if d.hcOnline.Swap(false) {
				d.broadcastEvent("hc.status", map[string]any{"connected": false})
			}
			timer := time.NewTimer(1 * time.Second)
			select {
			case <-d.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}

		d.hcOnline.Store(true)
		d.projMu.Lock()
		d.terminals = make(map[string]hcclient.Terminal, len(terms))
		for _, t := range terms {
			d.terminals[t.Address] = t
		}
		d.projMu.Unlock()
		d.broadcastEvent("hc.status", map[string]any{"connected": true})
		d.broadcastEvent("sessions.snapshot", map[string]any{"sessions": d.buildSessionsSnapshot()})

		for ev := range events {
			switch ev.Kind {
			case "missed":
				d.projMu.Lock()
				d.terminals = make(map[string]hcclient.Terminal, len(ev.Terminals))
				for _, t := range ev.Terminals {
					d.terminals[t.Address] = t
				}
				d.projMu.Unlock()
				d.broadcastEvent("sessions.snapshot", map[string]any{"sessions": d.buildSessionsSnapshot()})
			case "removed":
				if ev.Terminal != nil {
					addr := ev.Terminal.Address
					d.projMu.Lock()
					delete(d.terminals, addr)
					d.projMu.Unlock()
					key := "hc:" + addr
					if _, hasTea := d.bridge.Get(key); !hasTea {
						d.broadcastEvent("session.removed", map[string]any{"sessionId": key})
					} else if item := d.buildSingleSession(key); item != nil {
						d.broadcastEvent("session.upsert", item)
					}
				}
			default:
				if ev.Terminal != nil {
					d.projMu.Lock()
					d.terminals[ev.Terminal.Address] = *ev.Terminal
					d.projMu.Unlock()
					if item := d.buildSingleSession("hc:" + ev.Terminal.Address); item != nil {
						d.broadcastEvent("session.upsert", item)
					}
				}
			}
		}
		_ = closeFn()
		d.hcOnline.Store(false)
		d.broadcastEvent("hc.status", map[string]any{"connected": false})
	}
}

func (d *Daemon) onTeaBind(snap teabridge.SessionSnapshot) {
	if item := d.buildSingleSession(snap.Key); item != nil {
		d.broadcastEvent("session.upsert", item)
	}
}

func (d *Daemon) onTeaUnbind(key string) {
	if item := d.buildSingleSession(key); item != nil {
		// Terminal still exists in hc -> gracefully degrades to TerminalOnly.
		d.broadcastEvent("session.upsert", item)
		return
	}
	d.broadcastEvent("session.removed", map[string]any{"sessionId": key})
}

func (d *Daemon) onTeaEvent(ev teabridge.Event) {
	switch ev.Type {
	case "session_meta", "agent_state":
		if item := d.buildSingleSession(ev.Key); item != nil {
			d.broadcastEvent("session.upsert", item)
		}
	case "message_block_update":
		d.broadcastEvent("chat.block_update", map[string]any{
			"sessionId": ev.Key,
			"payload":   ev.Payload,
		})
	case "tool_event":
		d.broadcastEvent("chat.tool_event", map[string]any{
			"sessionId": ev.Key,
			"payload":   ev.Payload,
		})
	case "turn_settled":
		if item := d.buildSingleSession(ev.Key); item != nil {
			d.broadcastEvent("session.upsert", item)
		}
		d.broadcastEvent("chat.settled", map[string]any{
			"sessionId": ev.Key,
			"payload":   ev.Payload,
		})
		d.dispatchNotifyAsync(notify.Event{
			Kind:      "turn.settled",
			SessionID: ev.Key,
			Summary:   extractSettledSummary(ev.Payload),
			Timestamp: time.Now().UTC(),
		})
	case "interaction_open":
		if item := d.buildSingleSession(ev.Key); item != nil {
			d.broadcastEvent("session.upsert", item)
		}
		d.broadcastEvent("interaction.open", map[string]any{
			"sessionId": ev.Key,
			"payload":   ev.Payload,
		})
		reqID, title := extractInteractionMeta(ev.Payload)
		d.dispatchNotifyAsync(notify.Event{
			Kind:      "interaction.open",
			SessionID: ev.Key,
			Title:     title,
			RequestID: reqID,
			Timestamp: time.Now().UTC(),
		})
	case "interaction_closed":
		if item := d.buildSingleSession(ev.Key); item != nil {
			d.broadcastEvent("session.upsert", item)
		}
		d.broadcastEvent("interaction.closed", map[string]any{
			"sessionId": ev.Key,
			"payload":   ev.Payload,
		})
	}
}

func (d *Daemon) dispatchNotifyAsync(ev notify.Event) {
	if _, isNoop := d.sink.(notify.NoopSink); isNoop {
		return
	}
	go func() {
		nctx, cancel := context.WithTimeout(d.ctx, 5*time.Second)
		defer cancel()
		if err := d.sink.Notify(nctx, ev); err != nil {
			d.log.Warn("notify sink error", "kind", ev.Kind, "err", err)
		}
	}()
}

func extractSettledSummary(raw json.RawMessage) string {
	var p struct {
		Text  string `json:"text"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &p)
	s := p.Text
	if p.Error != "" {
		s = p.Error
	}
	runes := []rune(s)
	if len(runes) > 200 {
		s = string(runes[:200])
	}
	return s
}

func extractInteractionMeta(raw json.RawMessage) (string, string) {
	var p struct {
		Request struct {
			RequestID string `json:"requestId"`
			Title     string `json:"title"`
			Kind      string `json:"kind"`
		} `json:"request"`
	}
	_ = json.Unmarshal(raw, &p)
	title := p.Request.Title
	if title == "" {
		title = p.Request.Kind
	}
	return p.Request.RequestID, title
}

func (d *Daemon) buildSingleSession(key string) *proto.SessionItem {
	teaSnap, hasTea := d.bridge.Get(key)
	var term hcclient.Terminal
	hasTerm := false
	if strings.HasPrefix(key, "hc:") {
		addr := strings.TrimPrefix(key, "hc:")
		d.projMu.RLock()
		term, hasTerm = d.terminals[addr]
		d.projMu.RUnlock()
	}
	if !hasTerm && !hasTea {
		return nil
	}
	item := mergeSessionItem(key, term, hasTerm, teaSnap, hasTea)
	return &item
}

func (d *Daemon) buildSessionsSnapshot() []proto.SessionItem {
	d.projMu.RLock()
	termsCopy := make(map[string]hcclient.Terminal, len(d.terminals))
	for k, v := range d.terminals {
		termsCopy[k] = v
	}
	d.projMu.RUnlock()

	teaList := d.bridge.Sessions()
	teaByKey := make(map[string]teabridge.SessionSnapshot, len(teaList))
	for _, s := range teaList {
		teaByKey[s.Key] = s
	}

	seen := make(map[string]struct{}, len(termsCopy)+len(teaByKey))
	out := make([]proto.SessionItem, 0, len(termsCopy)+len(teaByKey))
	for addr, t := range termsCopy {
		key := "hc:" + addr
		seen[key] = struct{}{}
		ts, ok := teaByKey[key]
		out = append(out, mergeSessionItem(key, t, true, ts, ok))
	}
	for key, ts := range teaByKey {
		if _, ok := seen[key]; ok {
			continue
		}
		out = append(out, mergeSessionItem(key, hcclient.Terminal{}, false, ts, true))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TeaBound != out[j].TeaBound {
			return out[i].TeaBound
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func mergeSessionItem(key string, term hcclient.Terminal, hasTerm bool, tea teabridge.SessionSnapshot, hasTea bool) proto.SessionItem {
	item := proto.SessionItem{
		ID:       key,
		Kind:     "terminal",
		Status:   "idle",
		HasPTY:   hasTerm,
		TeaBound: hasTea,
	}
	if hasTerm {
		item.HCTerminalID = term.Address
		item.Title = term.Title
		if item.Title == "" && term.Name != nil {
			item.Title = *term.Name
		}
		if item.Title == "" {
			item.Title = term.Address
		}
		item.Cwd = term.Cwd
		item.Cols = term.Cols
		item.Rows = term.Rows
		if term.ExitCode != nil || term.FinishedMs != nil {
			item.Status = "exited"
		} else if st := term.StatusText(); st != "" {
			item.Status = st
		}
	}
	if hasTea {
		item.Kind = "tea"
		item.SessionID = tea.SessionID
		item.SessionFile = tea.SessionFile
		item.SessionName = tea.SessionName
		item.LeafID = tea.LeafID
		item.Model = tea.Model
		item.ThinkingLevel = tea.ThinkingLevel
		item.PendingInteractions = tea.PendingInteractions
		if tea.Cwd != "" {
			item.Cwd = tea.Cwd
		}
		if tea.SessionName != "" {
			item.Title = tea.SessionName
		} else if item.Title == "" {
			item.Title = "tea (" + tea.SessionID + ")"
		}
		if tea.Status != "" {
			item.Status = tea.Status
		}
		if len(tea.PendingInteractions) > 0 {
			item.Status = "blocked"
		}
	}
	return item
}

func (d *Daemon) broadcastEvent(eventName string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	env := proto.Envelope{
		Type:  "evt",
		Event: eventName,
		Seq:   d.eventSeq.Add(1),
		Data:  raw,
	}
	d.clientsMu.RLock()
	targets := make([]*clientSession, 0, len(d.clients))
	for _, cs := range d.clients {
		targets = append(targets, cs)
	}
	d.clientsMu.RUnlock()

	for _, cs := range targets {
		_ = cs.sendJSON(d.ctx, env)
	}
}
