package daemon

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-hc/internal/daemon/tasks"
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
	RemoveTerminal(ctx context.Context, address string) error
	ServerStatus(ctx context.Context) (hcclient.ServerStatusResult, error)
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

func (r realHCBackend) ListTerminals(ctx context.Context) ([]hcclient.Terminal, error) { return r.c.ListTerminals(ctx) }
func (r realHCBackend) RunTerminal(ctx context.Context, p hcclient.RunParams) (hcclient.Terminal, error) { return r.c.RunTerminal(ctx, p) }
func (r realHCBackend) KillTerminal(ctx context.Context, addr string) error { return r.c.KillTerminal(ctx, addr) }
func (r realHCBackend) RemoveTerminal(ctx context.Context, addr string) error { return r.c.RemoveTerminal(ctx, addr) }
func (r realHCBackend) ServerStatus(ctx context.Context) (hcclient.ServerStatusResult, error) { return r.c.ServerStatus(ctx) }
func (r realHCBackend) Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error) { return r.c.Subscribe(ctx) }
func (r realHCBackend) Attach(ctx context.Context, a string, c, rows uint16, h int) (PTYHandle, hcclient.Terminal, error) { return r.c.Attach(ctx, a, c, rows, h) }
func (r realHCBackend) ReadTerminal(ctx context.Context, p hcclient.ReadParams) (hcclient.ReadResult, error) { return r.c.ReadTerminal(ctx, p) }
func (r realHCBackend) SendTerminal(ctx context.Context, p hcclient.SendParams) (hcclient.SendResult, error) { return r.c.SendTerminal(ctx, p) }
func (r realHCBackend) KeysTerminal(ctx context.Context, p hcclient.KeysParams) (hcclient.KeysResult, error) { return r.c.KeysTerminal(ctx, p) }
func (r realHCBackend) InterruptTerminal(ctx context.Context, p hcclient.InterruptParams) (hcclient.InterruptResult, error) { return r.c.InterruptTerminal(ctx, p) }
func (r realHCBackend) WaitTerminal(ctx context.Context, p hcclient.WaitParams) (hcclient.WaitResult, error) { return r.c.WaitTerminal(ctx, p) }
func (r realHCBackend) Exec(ctx context.Context, p hcclient.ExecParams) (hcclient.ExecResult, error) { return r.c.Exec(ctx, p) }

// Options configures the host daemon.
type Options struct {
	StatePath                   string
	BridgeSockPath              string
	HCSocketPath                string
	HCBackend                   HCBackend
	LocalListenAddr             string   // default "127.0.0.1:0"
	LANListenAddr               string   // optional e.g. "0.0.0.0:9443"
	LANAdvertiseURL             string   // optional e.g. "ws://192.168.1.10:9443"
	RelayURL                    string   // optional e.g. "wss://relay.example.com"
	RelayAuthToken              string   // optional Bearer token for tea-relay
	TeaBinary                   string   // default "tea"
	DisableExec                 bool     // disables host.exec (hc machine.exec) RPC
	AgyTrustedWorktreeRepos     []string // owner-enrolled Git repos eligible for session-only Herdr Agy worktree trust
	AgyAutoApproveWorktreeRepos []string // separate owner opt-in; only verified linked worktrees also enrolled for trust
	HandshakeTimeout            time.Duration
	MaxDirectConns              int
	NotifySink                  notify.Sink
	AuditLogger                 audit.Logger
	AuditLogPath                string
	AgentRegistry               *agents.Registry
	Version                     string
	Logger                      *slog.Logger
}

type relayRoom struct {
	tokenID     string
	connectCode []byte
	policy      ClientPolicy
	mux         *relayclient.HostMuxClient
	cancel      context.CancelFunc
}

// Daemon bridges hc + tea instances to E2E-encrypted local, LAN, and relay clients.
type Daemon struct {
	opts             Options
	log              *slog.Logger
	hc               HCBackend
	bridge           *teabridge.Server
	agents           *agents.Registry
	tasks            *tasks.Manager
	sink             notify.Sink
	audit            audit.Logger
	stateMu          sync.RWMutex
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
	relayMu     sync.Mutex
	closing     bool
	relayRooms  map[string]*relayRoom
	expiryTimer *time.Timer
	hcOnline    atomic.Bool
	eventSeq    atomic.Uint64
	nextClient  atomic.Uint64
	directConns atomic.Int64

	projMu    sync.RWMutex
	terminals map[string]hcclient.Terminal
	hcVersion string

	ownerMu        sync.RWMutex
	createdByToken map[string]string

	interactMu       sync.Mutex
	interactInFlight map[string]struct{}
	interactWaiters  map[string][]chan string

	clientsMu sync.RWMutex
	clients   map[string]*clientSession
}

func defaultStr(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

func normalizeOptions(opts Options) Options {
	opts.StatePath = defaultStr(opts.StatePath, DefaultStatePath())
	opts.BridgeSockPath = defaultStr(opts.BridgeSockPath, teabridge.DefaultSocketPath())
	opts.LocalListenAddr = defaultStr(opts.LocalListenAddr, "127.0.0.1:0")
	opts.TeaBinary = defaultStr(opts.TeaBinary, "tea")
	opts.Version = defaultStr(opts.Version, daemonVersion)
	opts.AgyTrustedWorktreeRepos = append([]string(nil), opts.AgyTrustedWorktreeRepos...)
	opts.AgyAutoApproveWorktreeRepos = append([]string(nil), opts.AgyAutoApproveWorktreeRepos...)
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
	if opts.AuditLogger == nil {
		opts.AuditLogger = audit.NoopLogger{}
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

	reg := opts.AgentRegistry
	if reg == nil {
		reg = agents.DefaultRegistry(opts.TeaBinary)
	}

	d := &Daemon{
		opts:             opts,
		log:              opts.Logger,
		hc:               backend,
		agents:           reg,
		sink:             opts.NotifySink,
		audit:            opts.AuditLogger,
		state:            st,
		connectCode:      codeBytes,
		hostname:         hostname,
		handshakeTimeout: opts.HandshakeTimeout,
		maxDirectConns:   opts.MaxDirectConns,
		relayRooms:       make(map[string]*relayRoom),
		terminals:        make(map[string]hcclient.Terminal),
		createdByToken:   make(map[string]string),
		interactInFlight: make(map[string]struct{}),
		interactWaiters:  make(map[string][]chan string),
		clients:          make(map[string]*clientSession),
	}
	d.bridge = teabridge.NewServer(teabridge.Options{
		SocketPath: opts.BridgeSockPath,
		OnBind:     d.onTeaBind,
		OnUnbind:   d.onTeaUnbind,
		OnEvent:    d.onTeaEvent,
	})
	if err := d.initTasks(); err != nil {
		return nil, err
	}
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
	d.stateMu.Lock()
	d.state.LocalURL = d.localURL
	d.state.RelayURL = strings.TrimSpace(d.opts.RelayURL)
	d.state.LANURL = d.lanURL
	d.state.Tokens, _ = PruneExpiredTokens(d.state.Tokens, time.Now())
	stCopy := d.state
	stCopy.Tokens = append([]ScopedToken(nil), d.state.Tokens...)
	d.stateMu.Unlock()
	if err := SaveState(d.opts.StatePath, stCopy); err != nil {
		_ = d.Close()
		return err
	}
	d.scheduleNextTokenExpiry()
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.runHCWatchLoop()
	}()
	if stCopy.RelayURL != "" {
		if err := d.syncRelayRooms(); err != nil {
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

// LocalURL returns the loopback WebSocket endpoint (ws://127.0.0.1:<port>/ws).
func (d *Daemon) LocalURL() string { return d.localURL }

// LANURL returns the optional LAN WebSocket endpoint.
func (d *Daemon) LANURL() string { return d.lanURL }

// BridgeSocketPath returns the listening bridge.sock path.
func (d *Daemon) BridgeSocketPath() string { return d.bridge.SocketPath() }

// StateSnapshot returns a copy of the daemon's current State.
func (d *Daemon) StateSnapshot() State {
	d.stateMu.RLock()
	defer d.stateMu.RUnlock()
	cp := d.state
	cp.Tokens = append([]ScopedToken(nil), d.state.Tokens...)
	return cp
}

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

	// Close active client sessions and relay rooms before teardown/wg.Wait so
	// concurrent syncRelayRooms cannot call wg.Add(1) during shutdown.
	if d.tasks != nil {
		_ = d.tasks.Close()
	}
	d.closeAllClients()
	d.closeRelayRooms()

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
	_ = d.audit.Close()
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
		d.refreshHCVersion()
		d.replaceTerminals(terms)
		d.broadcastEvent("hc.status", map[string]any{"connected": true})
		d.broadcastSessionsSnapshot()

		for ev := range events {
			d.applyHCEvent(ev)
		}
		_ = closeFn()
		d.hcOnline.Store(false)
		d.broadcastEvent("hc.status", map[string]any{"connected": false})
	}
}

func (d *Daemon) refreshHCVersion() {
	sctx, cancel := context.WithTimeout(d.ctx, 2*time.Second)
	defer cancel()
	st, err := d.hc.ServerStatus(sctx)
	if err != nil || strings.TrimSpace(st.Version) == "" {
		return
	}
	d.projMu.Lock()
	d.hcVersion = strings.TrimSpace(st.Version)
	d.projMu.Unlock()
}

func (d *Daemon) currentHCVersion() string {
	d.projMu.RLock()
	defer d.projMu.RUnlock()
	return d.hcVersion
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
