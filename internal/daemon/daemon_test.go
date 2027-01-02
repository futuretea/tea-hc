package daemon_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/relayclient"
)

type fakePTY struct {
	dataCh chan []byte
	mu     sync.Mutex
	inputs [][]byte
	cols   uint16
	rows   uint16
	closed bool
}

func (f *fakePTY) Data() <-chan []byte { return f.dataCh }
func (f *fakePTY) WriteInput(b []byte) error {
	f.mu.Lock()
	f.inputs = append(f.inputs, append([]byte(nil), b...))
	f.mu.Unlock()
	f.dataCh <- append([]byte("echo:"), b...)
	return nil
}
func (f *fakePTY) Resize(cols, rows uint16) error {
	f.mu.Lock()
	f.cols = cols
	f.rows = rows
	f.mu.Unlock()
	return nil
}
func (f *fakePTY) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		close(f.dataCh)
	}
	return nil
}

type fakeHCBackend struct {
	mu           sync.Mutex
	terms        []hcclient.Terminal
	lastRun      hcclient.RunParams
	lastAttached *fakePTY
}

func (f *fakeHCBackend) ListTerminals(_ context.Context) ([]hcclient.Terminal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hcclient.Terminal(nil), f.terms...), nil
}

func (f *fakeHCBackend) RunTerminal(_ context.Context, params hcclient.RunParams) (hcclient.Terminal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastRun = params
	t := hcclient.Terminal{Address: "t9", Title: "tea", Cwd: params.Cwd, Cols: 80, Rows: 24}
	f.terms = append(f.terms, t)
	return t, nil
}

func (f *fakeHCBackend) KillTerminal(_ context.Context, _ string) error   { return nil }
func (f *fakeHCBackend) RemoveTerminal(_ context.Context, _ string) error { return nil }
func (f *fakeHCBackend) ServerStatus(_ context.Context) (hcclient.ServerStatusResult, error) {
	return hcclient.ServerStatusResult{Version: "0.1.23"}, nil
}

func (f *fakeHCBackend) Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error) {
	f.mu.Lock()
	snap := append([]hcclient.Terminal(nil), f.terms...)
	f.mu.Unlock()
	ch := make(chan hcclient.EventNotification)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return snap, 1, ch, func() error { return nil }, nil
}

func (f *fakeHCBackend) Attach(_ context.Context, address string, cols, rows uint16, _ int) (daemon.PTYHandle, hcclient.Terminal, error) {
	p := &fakePTY{dataCh: make(chan []byte, 8), cols: cols, rows: rows}
	p.dataCh <- []byte("welcome-pty")
	f.mu.Lock()
	f.lastAttached = p
	f.mu.Unlock()
	return p, hcclient.Terminal{Address: address, Cols: cols, Rows: rows}, nil
}

func (f *fakeHCBackend) ReadTerminal(_ context.Context, _ hcclient.ReadParams) (hcclient.ReadResult, error) {
	return hcclient.ReadResult{Text: "screen", Complete: true, How: "screen"}, nil
}

func (f *fakeHCBackend) SendTerminal(_ context.Context, _ hcclient.SendParams) (hcclient.SendResult, error) {
	return hcclient.SendResult{Turn: 1}, nil
}

func (f *fakeHCBackend) KeysTerminal(_ context.Context, _ hcclient.KeysParams) (hcclient.KeysResult, error) {
	return hcclient.KeysResult{Turn: 1}, nil
}

func (f *fakeHCBackend) InterruptTerminal(_ context.Context, _ hcclient.InterruptParams) (hcclient.InterruptResult, error) {
	return hcclient.InterruptResult{Key: "ctrl+c", Outcome: "stopped"}, nil
}

func (f *fakeHCBackend) WaitTerminal(_ context.Context, p hcclient.WaitParams) (hcclient.WaitResult, error) {
	code := 0
	return hcclient.WaitResult{Terminal: p.Terminal, Ended: true, ExitCode: &code, Reason: "exit", Turn: 1}, nil
}

func (f *fakeHCBackend) Exec(_ context.Context, _ hcclient.ExecParams) (hcclient.ExecResult, error) {
	code := 0
	return hcclient.ExecResult{Code: &code, Ms: 1}, nil
}

// testRelay implements a minimal in-test relay speaking pkg/relayclient's 5B mux wire format.
type testRelay struct {
	authToken string
	mu        sync.Mutex
	hostConn  *websocket.Conn
	hostWMu   sync.Mutex
	clients   map[uint32]*websocket.Conn
	nextCID   atomic.Uint32
	hostReady chan struct{}
}

func newTestRelay(authToken string) *testRelay {
	return &testRelay{
		authToken: authToken,
		clients:   make(map[uint32]*websocket.Conn),
		hostReady: make(chan struct{}, 4),
	}
}

func (r *testRelay) writeHost(ctx context.Context, frame []byte) error {
	r.mu.Lock()
	hc := r.hostConn
	r.mu.Unlock()
	if hc == nil {
		return relayclient.ErrNotConnected
	}
	r.hostWMu.Lock()
	defer r.hostWMu.Unlock()
	return hc.Write(ctx, websocket.MessageBinary, frame)
}

func (r *testRelay) kickHostAndResetIDs() {
	r.mu.Lock()
	hc := r.hostConn
	r.hostConn = nil
	list := make([]*websocket.Conn, 0, len(r.clients))
	for cid, c := range r.clients {
		list = append(list, c)
		delete(r.clients, cid)
	}
	r.nextCID.Store(0)
	r.mu.Unlock()
	if hc != nil {
		_ = hc.Close(websocket.StatusGoingAway, "relay_restart")
	}
	for _, c := range list {
		_ = c.Close(websocket.StatusGoingAway, "relay_restart")
	}
}

func (r *testRelay) kickAllClients() {
	r.mu.Lock()
	list := make([]*websocket.Conn, 0, len(r.clients))
	for cid, c := range r.clients {
		list = append(list, c)
		delete(r.clients, cid)
	}
	r.mu.Unlock()
	for _, c := range list {
		_ = c.Close(websocket.StatusGoingAway, "simulated_drop")
	}
}

func (r *testRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch req.URL.Path {
	case "/ws/host":
		if r.authToken != "" && req.Header.Get("Authorization") != "Bearer "+r.authToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(relayclient.MaxMuxFrameSize)
		r.mu.Lock()
		r.hostConn = conn
		r.mu.Unlock()
		select {
		case r.hostReady <- struct{}{}:
		default:
		}
		defer func() {
			r.mu.Lock()
			if r.hostConn == conn {
				r.hostConn = nil
			}
			r.mu.Unlock()
			_ = conn.Close(websocket.StatusNormalClosure, "")
		}()
		for {
			_, raw, err := conn.Read(req.Context())
			if err != nil {
				return
			}
			op, cid, payload, err := relayclient.DecodeMuxFrame(raw)
			if err != nil {
				return
			}
			r.mu.Lock()
			cc := r.clients[cid]
			r.mu.Unlock()
			if op == relayclient.OpClientData && cc != nil {
				_ = cc.Write(req.Context(), websocket.MessageBinary, payload)
			} else if op == relayclient.OpClientClose && cc != nil {
				_ = cc.Close(websocket.StatusNormalClosure, "")
			}
		}
	case "/ws/client":
		conn, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(relayclient.MaxMuxPayloadSize)
		cid := r.nextCID.Add(1)
		r.mu.Lock()
		r.clients[cid] = conn
		r.mu.Unlock()
		openF, _ := relayclient.EncodeMuxFrame(relayclient.OpClientOpen, cid, nil)
		if err := r.writeHost(req.Context(), openF); err != nil {
			r.mu.Lock()
			delete(r.clients, cid)
			r.mu.Unlock()
			_ = conn.Close(4004, "host_offline")
			return
		}
		defer func() {
			r.mu.Lock()
			delete(r.clients, cid)
			r.mu.Unlock()
			closeF, _ := relayclient.EncodeMuxFrame(relayclient.OpClientClose, cid, nil)
			_ = r.writeHost(context.Background(), closeF)
			_ = conn.Close(websocket.StatusNormalClosure, "")
		}()
		for {
			_, raw, err := conn.Read(req.Context())
			if err != nil {
				return
			}
			df, _ := relayclient.EncodeMuxFrame(relayclient.OpClientData, cid, raw)
			if err := r.writeHost(req.Context(), df); err != nil {
				return
			}
		}
	default:
		http.NotFound(w, req)
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "thd-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestDaemonAndHostClientLANFallbackRelayPTYAndReconnectReconciliation(t *testing.T) {
	dir := shortTempDir(t)
	statePath := filepath.Join(dir, "state", "daemon.json")
	bridgeSock := filepath.Join(dir, "state", "bridge.sock")

	tr := newTestRelay("relay-tok")
	relayHTTP := httptest.NewServer(tr)
	defer relayHTTP.Close()
	relayWS := "ws" + strings.TrimPrefix(relayHTTP.URL, "http")

	fakeHC := &fakeHCBackend{
		terms: []hcclient.Terminal{
			{Address: "t7", Title: "tea-pane", Cwd: dir, Cols: 80, Rows: 24},
		},
	}

	d, err := daemon.New(daemon.Options{
		StatePath:      statePath,
		BridgeSockPath: bridgeSock,
		HCBackend:      fakeHC,
		RelayURL:       relayWS,
		RelayAuthToken: "relay-tok",
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	select {
	case <-tr.hostReady:
	case <-ctx.Done():
		t.Fatalf("daemon did not connect to relay")
	}

	// Connect fake tea instance over real Unix bridge.sock with pending interaction req-1
	teaConn, err := net.Dial("unix", bridgeSock)
	if err != nil {
		t.Fatalf("dial bridge.sock: %v", err)
	}
	defer teaConn.Close()
	_, _ = teaConn.Write([]byte(`{"type":"hello","protocol":1,"hcTerminalId":"t7","pid":555,"cwd":"/repo","sessionId":"s1","leafId":"e1","pendingInteractions":[{"kind":"confirm","requestId":"req-1","category":"git-write-auth","title":"Confirm","message":"Run git push?"}]}` + "\n"))

	go func() {
		sc := bufio.NewScanner(teaConn)
		for sc.Scan() {
			var cmd map[string]any
			if json.Unmarshal(sc.Bytes(), &cmd) != nil {
				continue
			}
			res, _ := json.Marshal(map[string]any{"type": "cmd_result", "id": cmd["id"], "ok": true})
			_, _ = teaConn.Write(append(res, '\n'))
		}
	}()

	// Configure hostclient with unreachable LAN URL + reachable Relay URL -> verifies LAN-first + Relay fallback!
	unreachableLn, _ := net.Listen("tcp", "127.0.0.1:0")
	deadLAN := "ws://" + unreachableLn.Addr().String() + "/ws"
	_ = unreachableLn.Close()

	hcClient := hostclient.NewClientWithOptions(hostclient.HostProfile{
		ID:          "remote-1",
		Name:        "TestHost",
		LANURL:      deadLAN,
		RelayURL:    relayWS,
		ConnectCode: d.StateSnapshot().ConnectCode,
	}, hostclient.ClientOptions{
		LANDialTimeout: 120 * time.Millisecond,
		ReconnectMin:   40 * time.Millisecond,
		ReconnectMax:   150 * time.Millisecond,
	})
	if err := hcClient.Start(ctx); err != nil {
		t.Fatalf("hostclient.Start: %v", err)
	}
	defer hcClient.Close()

	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		st := hcClient.Status()
		if st.State == "connected" {
			if st.Transport != "relay" {
				t.Fatalf("expected fallback transport=relay, got %q", st.Transport)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if hcClient.Status().State != "connected" {
		t.Fatalf("hostclient did not connect: %+v", hcClient.Status())
	}

	// Verify session.create sets NoParent: true and injects TEA_HC_BRIDGE_SOCK
	if _, err := hcClient.Request(ctx, "session.create", proto.SessionCreateParams{Cwd: dir, Kind: "tea"}); err != nil {
		t.Fatalf("session.create: %v", err)
	}
	fakeHC.mu.Lock()
	runParams := fakeHC.lastRun
	fakeHC.mu.Unlock()
	if !runParams.NoParent || runParams.Env["TEA_HC_BRIDGE_SOCK"] != bridgeSock {
		t.Fatalf("expected NoParent=true and TEA_HC_BRIDGE_SOCK=%q, got %+v", bridgeSock, runParams)
	}

	// Verify terminal.attach + PTY data over E2E relay
	attachRaw, err := hcClient.Request(ctx, "terminal.attach", proto.TerminalAttachParams{SessionID: "hc:t7", Cols: 90, Rows: 30})
	if err != nil {
		t.Fatalf("terminal.attach: %v", err)
	}
	var attachRes proto.TerminalAttachResult
	_ = json.Unmarshal(attachRaw, &attachRes)
	if attachRes.TermChannelID == 0 {
		t.Fatalf("expected non-zero termChannelId")
	}

	select {
	case chunk := <-hcClient.PTYChunks():
		if string(chunk.Data) != "welcome-pty" {
			t.Fatalf("unexpected PTY banner: %q", chunk.Data)
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for PTY banner")
	}

	if err := hcClient.WritePTY(ctx, attachRes.TermChannelID, []byte("ls\n")); err != nil {
		t.Fatalf("WritePTY: %v", err)
	}
	select {
	case chunk := <-hcClient.PTYChunks():
		if string(chunk.Data) != "echo:ls\n" {
			t.Fatalf("unexpected PTY echo: %q", chunk.Data)
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for PTY echo")
	}

	// TestHostClientReconnectReconcilesState (I6):
	// Drop client link, cancel req-1 on tea while disconnected, then assert reconnect snapshot reconciles clean!
	tr.kickAllClients()
	_, _ = teaConn.Write([]byte(`{"type":"interaction_closed","requestId":"req-1","reason":"resolved_by_tui"}` + "\n"))

	reconciled := false
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		select {
		case ev := <-hcClient.Events():
			if ev.Event == "sessions.snapshot" {
				var snap struct {
					Sessions []proto.SessionItem `json:"sessions"`
				}
				if json.Unmarshal(ev.Data, &snap) == nil {
					for _, s := range snap.Sessions {
						if s.ID == "hc:t7" && len(s.PendingInteractions) == 0 {
							reconciled = true
						}
					}
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
		if reconciled {
			break
		}
	}
	if !reconciled {
		t.Fatalf("expected automatic reconnect sessions.snapshot to clear stale req-1")
	}
}

func TestDaemonHandshakeTimeoutDirectCapRelayPurgeLargePTYAndRapidClose(t *testing.T) {
	dir := shortTempDir(t)
	statePath := filepath.Join(dir, "state", "daemon.json")
	bridgeSock := filepath.Join(dir, "state", "bridge.sock")

	tr := newTestRelay("tok")
	relayHTTP := httptest.NewServer(tr)
	defer relayHTTP.Close()
	relayWS := "ws" + strings.TrimPrefix(relayHTTP.URL, "http")

	fakeHC := &fakeHCBackend{
		terms: []hcclient.Terminal{
			{Address: "t7", Title: "shell", Cwd: dir, Cols: 80, Rows: 24},
		},
	}

	d, err := daemon.New(daemon.Options{
		StatePath:        statePath,
		BridgeSockPath:   bridgeSock,
		HCBackend:        fakeHC,
		RelayURL:         relayWS,
		RelayAuthToken:   "tok",
		HandshakeTimeout: 150 * time.Millisecond,
		MaxDirectConns:   2,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	select {
	case <-tr.hostReady:
	case <-ctx.Done():
		t.Fatalf("daemon did not connect to relay")
	}

	// P1-3: Stalled pre-handshake direct WS connection must be closed by HandshakeTimeout,
	// and excess direct WS connections past MaxDirectConns=2 must receive HTTP 503.
	stalled1, _, err := websocket.Dial(ctx, d.LocalURL(), nil)
	if err != nil {
		t.Fatalf("dial stalled1: %v", err)
	}
	defer stalled1.Close(websocket.StatusNormalClosure, "")
	stalled2, _, err := websocket.Dial(ctx, d.LocalURL(), nil)
	if err != nil {
		t.Fatalf("dial stalled2: %v", err)
	}
	defer stalled2.Close(websocket.StatusNormalClosure, "")

	_, resp3, err := websocket.Dial(ctx, d.LocalURL(), nil)
	if err == nil || resp3 == nil || resp3.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on 3rd direct WS (MaxDirectConns=2), got err=%v resp=%v", err, resp3)
	}

	readCtx, readCancel := context.WithTimeout(ctx, 1*time.Second)
	_, _, rerr := stalled1.Read(readCtx)
	readCancel()
	if rerr == nil {
		t.Fatalf("expected stalled pre-handshake connection to be timed out and closed")
	}

	// P1-4 + P1-7 + P1-8: Connect over relay, attach PTY, send oversized 100 KiB burst (chunked <= 32 KiB),
	// then drop relay host & reset client IDs to 0, verifying old PTY is closed and reconnect works cleanly!
	hcClient := hostclient.NewClientWithOptions(hostclient.HostProfile{
		ID:          "relay-host",
		Name:        "Relay",
		RelayURL:    relayWS,
		ConnectCode: d.StateSnapshot().ConnectCode,
	}, hostclient.ClientOptions{
		ReconnectMin: 30 * time.Millisecond,
		ReconnectMax: 100 * time.Millisecond,
	})
	if err := hcClient.Start(ctx); err != nil {
		t.Fatalf("hcClient.Start: %v", err)
	}

	waitConnected := func() {
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			if hcClient.Status().State == "connected" {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("client did not connect: %+v", hcClient.Status())
	}
	waitConnected()

	if _, err := hcClient.Request(ctx, "terminal.attach", proto.TerminalAttachParams{SessionID: "hc:t7", Cols: 80, Rows: 24}); err != nil {
		t.Fatalf("terminal.attach: %v", err)
	}
	// Receive initial banner first (P1-8 ordering).
	select {
	case chunk := <-hcClient.PTYChunks():
		if string(chunk.Data) != "welcome-pty" {
			t.Fatalf("unexpected banner: %q", chunk.Data)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("missing initial PTY banner")
	}

	// Push 100 KiB single PTY burst -> must arrive chunked in <= 32 KiB pieces without ErrFrameTooLarge.
	fakeHC.mu.Lock()
	pty1 := fakeHC.lastAttached
	fakeHC.mu.Unlock()
	bigBurst := bytes.Repeat([]byte("Z"), 100*1024)
	pty1.dataCh <- bigBurst
	var gotBytes int
	for gotBytes < len(bigBurst) {
		select {
		case chunk := <-hcClient.PTYChunks():
			if len(chunk.Data) > 32*1024 {
				t.Fatalf("expected PTY chunk <= 32 KiB, got %d", len(chunk.Data))
			}
			gotBytes += len(chunk.Data)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out reading chunked PTY burst, got %d/%d", gotBytes, len(bigBurst))
		}
	}

	// Simulate relay restart resetting nextClientID back to 1 (P1-4):
	tr.kickHostAndResetIDs()
	select {
	case <-tr.hostReady:
	case <-time.After(3 * time.Second):
		t.Fatalf("daemon did not reconnect to relay")
	}

	// Verify old PTY attached before relay drop was closed by onRelayDisconnected!
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		pty1.mu.Lock()
		closed := pty1.closed
		pty1.mu.Unlock()
		if closed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	pty1.mu.Lock()
	wasClosed := pty1.closed
	pty1.mu.Unlock()
	if !wasClosed {
		t.Fatalf("expected old relay PTY to be closed on relay disconnect (P1-4)")
	}

	waitConnected()
	if _, err := hcClient.Request(ctx, "sessions.list", nil); err != nil {
		t.Fatalf("RPC after relay host reconnect & clientID=1 reuse failed: %v", err)
	}

	// P1-6: Immediately close client right after connect/reconcile under -race — must never panic.
	if err := hcClient.Close(); err != nil {
		t.Fatalf("hcClient.Close: %v", err)
	}
}
