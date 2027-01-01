package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/notify"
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
	ReadTerminal(ctx context.Context, params hcclient.ReadParams) (hcclient.ReadResult, error)
	SendTerminal(ctx context.Context, params hcclient.SendParams) (hcclient.SendResult, error)
	KeysTerminal(ctx context.Context, params hcclient.KeysParams) (hcclient.KeysResult, error)
	InterruptTerminal(ctx context.Context, params hcclient.InterruptParams) (hcclient.InterruptResult, error)
	WaitTerminal(ctx context.Context, params hcclient.WaitParams) (hcclient.WaitResult, error)
	Exec(ctx context.Context, params hcclient.ExecParams) (hcclient.ExecResult, error)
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

func (r realHCBackend) ReadTerminal(ctx context.Context, params hcclient.ReadParams) (hcclient.ReadResult, error) {
	return r.c.ReadTerminal(ctx, params)
}

func (r realHCBackend) SendTerminal(ctx context.Context, params hcclient.SendParams) (hcclient.SendResult, error) {
	return r.c.SendTerminal(ctx, params)
}

func (r realHCBackend) KeysTerminal(ctx context.Context, params hcclient.KeysParams) (hcclient.KeysResult, error) {
	return r.c.KeysTerminal(ctx, params)
}

func (r realHCBackend) InterruptTerminal(ctx context.Context, params hcclient.InterruptParams) (hcclient.InterruptResult, error) {
	return r.c.InterruptTerminal(ctx, params)
}

func (r realHCBackend) WaitTerminal(ctx context.Context, params hcclient.WaitParams) (hcclient.WaitResult, error) {
	return r.c.WaitTerminal(ctx, params)
}

func (r realHCBackend) Exec(ctx context.Context, params hcclient.ExecParams) (hcclient.ExecResult, error) {
	return r.c.Exec(ctx, params)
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
	DisableExec      bool   // disables host.exec (hc machine.exec) RPC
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

func normalizeOptions(opts Options) Options {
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
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = defaultHandshakeTimeout
	}
	if opts.MaxDirectConns <= 0 {
		opts.MaxDirectConns = defaultMaxDirectConns
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.NotifySink == nil {
		opts.NotifySink = notify.NoopSink{}
	}
	return opts
}

// New creates a Daemon instance (call Start to bind sockets and begin serving).
func New(opts Options) (*Daemon, error) {
	opts = normalizeOptions(opts)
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
		log:              opts.Logger,
		hc:               backend,
		sink:             opts.NotifySink,
		state:            st,
		connectCode:      codeBytes,
		hostname:         hostname,
		handshakeTimeout: opts.HandshakeTimeout,
		maxDirectConns:   opts.MaxDirectConns,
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
	if err := d.startWSListeners(); err != nil {
		_ = d.Close()
		return err
	}
	d.state.LocalURL = d.localURL
	d.state.RelayURL = strings.TrimSpace(d.opts.RelayURL)
	d.state.LANURL = d.lanURL
	if err := SaveState(d.opts.StatePath, d.state); err != nil {
		_ = d.Close()
		return err
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.runHCWatchLoop()
	}()
	if d.state.RelayURL != "" {
		if err := d.startRelayClient(); err != nil {
			_ = d.Close()
			return err
		}
	}
	return nil
}

func (d *Daemon) startWSListeners() error {
	localLn, err := net.Listen("tcp", d.opts.LocalListenAddr)
	if err != nil {
		return err
	}
	d.localURL = "ws://" + localLn.Addr().String() + "/ws"
	d.localSrv = &http.Server{Handler: d.wsHandler(), ReadHeaderTimeout: 10 * time.Second}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		_ = d.localSrv.Serve(localLn)
	}()

	if strings.TrimSpace(d.opts.LANListenAddr) == "" {
		return nil
	}
	lanLn, err := net.Listen("tcp", d.opts.LANListenAddr)
	if err != nil {
		return err
	}
	if d.opts.LANAdvertiseURL != "" {
		d.lanURL = d.opts.LANAdvertiseURL
	} else {
		d.lanURL = "ws://" + lanLn.Addr().String() + "/ws"
	}
	d.lanSrv = &http.Server{Handler: d.wsHandler(), ReadHeaderTimeout: 10 * time.Second}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		_ = d.lanSrv.Serve(lanLn)
	}()
	return nil
}

func (d *Daemon) startRelayClient() error {
	roomToken, err := e2e.DeriveRoutingToken(d.connectCode)
	if err != nil {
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

func (d *Daemon) closeAllClients() {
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
}

// Close stops all listeners, relay client, teabridge, and active client sessions.
func (d *Daemon) Close() error {
	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Close active client sessions first so direct WS peers get clean close frames
	// before listener teardown and root context cancellation.
	d.closeAllClients()

	if d.cancel != nil {
		d.cancel()
	}
	if d.localSrv != nil {
		_ = d.localSrv.Shutdown(shutCtx)
	}
	if d.lanSrv != nil {
		_ = d.lanSrv.Shutdown(shutCtx)
	}
	_ = d.bridge.Close()

	d.wg.Wait()
	// Drain any straggler sessions accepted before listeners/relay stopped.
	d.closeAllClients()
	return nil
}

func (d *Daemon) runHCWatchLoop() {
	for {
		if d.ctx.Err() != nil {
			return
		}
		terms, _, events, closeFn, err := d.hc.Subscribe(d.ctx)
		if err != nil {
			d.handleHCSubscribeError()
			continue
		}
		d.hcOnline.Store(true)
		d.replaceTerminals(terms)
		d.broadcastEvent("hc.status", map[string]any{"connected": true})
		d.broadcastEvent("sessions.snapshot", map[string]any{"sessions": d.buildSessionsSnapshot()})

		for ev := range events {
			d.applyHCEvent(ev)
		}
		_ = closeFn()
		d.hcOnline.Store(false)
		d.broadcastEvent("hc.status", map[string]any{"connected": false})
	}
}

func (d *Daemon) handleHCSubscribeError() {
	if d.hcOnline.Swap(false) {
		d.broadcastEvent("hc.status", map[string]any{"connected": false})
	}
	timer := time.NewTimer(1 * time.Second)
	select {
	case <-d.ctx.Done():
		timer.Stop()
	case <-timer.C:
	}
}

func (d *Daemon) replaceTerminals(terms []hcclient.Terminal) {
	d.projMu.Lock()
	d.terminals = make(map[string]hcclient.Terminal, len(terms))
	for _, t := range terms {
		d.terminals[t.Address] = t
	}
	d.projMu.Unlock()
}

func (d *Daemon) applyHCEvent(ev hcclient.EventNotification) {
	switch ev.Kind {
	case "missed":
		d.replaceTerminals(ev.Terminals)
		d.broadcastEvent("sessions.snapshot", map[string]any{"sessions": d.buildSessionsSnapshot()})
	case "removed":
		if ev.Terminal == nil {
			return
		}
		addr := ev.Terminal.Address
		d.projMu.Lock()
		delete(d.terminals, addr)
		d.projMu.Unlock()
		key := "hc:" + addr
		if _, hasTea := d.bridge.Get(key); !hasTea {
			d.broadcastEvent("session.removed", map[string]any{"sessionId": key})
		} else {
			d.broadcastUpsert(key)
		}
	default:
		if ev.Terminal == nil {
			return
		}
		d.projMu.Lock()
		d.terminals[ev.Terminal.Address] = *ev.Terminal
		d.projMu.Unlock()
		d.broadcastUpsert("hc:" + ev.Terminal.Address)
	}
}
