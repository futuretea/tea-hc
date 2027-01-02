//go:build !headless

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

type fakePTY struct {
	dataCh   chan []byte
	mu       sync.Mutex
	inputs   [][]byte
	resizes  [][2]uint16
	closed   bool
	closeCh  chan struct{}
	closeOne sync.Once
}

func newFakePTY() *fakePTY {
	return &fakePTY{
		dataCh:  make(chan []byte, 16),
		closeCh: make(chan struct{}),
	}
}

func (f *fakePTY) Data() <-chan []byte { return f.dataCh }
func (f *fakePTY) WriteInput(b []byte) error {
	f.mu.Lock()
	f.inputs = append(f.inputs, append([]byte(nil), b...))
	f.mu.Unlock()
	select {
	case f.dataCh <- append([]byte("pty:"), b...):
	default:
	}
	return nil
}
func (f *fakePTY) Resize(cols, rows uint16) error {
	f.mu.Lock()
	f.resizes = append(f.resizes, [2]uint16{cols, rows})
	f.mu.Unlock()
	return nil
}
func (f *fakePTY) Close() error {
	f.closeOne.Do(func() {
		f.mu.Lock()
		f.closed = true
		f.mu.Unlock()
		close(f.dataCh)
		close(f.closeCh)
	})
	return nil
}

type fakeHCBackend struct {
	mu   sync.Mutex
	term hcclient.Terminal
	pty  *fakePTY
}

func (b *fakeHCBackend) ListTerminals(_ context.Context) ([]hcclient.Terminal, error) {
	return []hcclient.Terminal{b.term}, nil
}
func (b *fakeHCBackend) RunTerminal(_ context.Context, _ hcclient.RunParams) (hcclient.Terminal, error) {
	return b.term, nil
}
func (b *fakeHCBackend) KillTerminal(_ context.Context, _ string) error   { return nil }
func (b *fakeHCBackend) RemoveTerminal(_ context.Context, _ string) error { return nil }
func (b *fakeHCBackend) ServerStatus(_ context.Context) (hcclient.ServerStatusResult, error) {
	return hcclient.ServerStatusResult{Version: "0.1.23"}, nil
}
func (b *fakeHCBackend) Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error) {
	ch := make(chan hcclient.EventNotification)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return []hcclient.Terminal{b.term}, 1, ch, func() error { return nil }, nil
}
func (b *fakeHCBackend) Attach(_ context.Context, _ string, cols, rows uint16, _ int) (daemon.PTYHandle, hcclient.Terminal, error) {
	b.mu.Lock()
	b.pty = newFakePTY()
	p := b.pty
	t := b.term
	t.Cols = cols
	t.Rows = rows
	b.mu.Unlock()
	return p, t, nil
}
func (b *fakeHCBackend) ReadTerminal(_ context.Context, _ hcclient.ReadParams) (hcclient.ReadResult, error) {
	return hcclient.ReadResult{Text: "ok", Complete: true, How: "screen"}, nil
}
func (b *fakeHCBackend) SendTerminal(_ context.Context, _ hcclient.SendParams) (hcclient.SendResult, error) {
	return hcclient.SendResult{Turn: 1}, nil
}
func (b *fakeHCBackend) KeysTerminal(_ context.Context, _ hcclient.KeysParams) (hcclient.KeysResult, error) {
	return hcclient.KeysResult{Turn: 1}, nil
}
func (b *fakeHCBackend) InterruptTerminal(_ context.Context, _ hcclient.InterruptParams) (hcclient.InterruptResult, error) {
	return hcclient.InterruptResult{Key: "ctrl+c", Outcome: "stopped"}, nil
}
func (b *fakeHCBackend) WaitTerminal(_ context.Context, p hcclient.WaitParams) (hcclient.WaitResult, error) {
	code := 0
	return hcclient.WaitResult{Terminal: p.Terminal, Ended: true, ExitCode: &code, Reason: "exit", Turn: 1}, nil
}
func (b *fakeHCBackend) Exec(_ context.Context, _ hcclient.ExecParams) (hcclient.ExecResult, error) {
	code := 0
	return hcclient.ExecResult{Code: &code, Ms: 1}, nil
}

func TestDesktopAPILifecycleHostPersistenceRPCAndPTY(t *testing.T) {
	dir := t.TempDir()
	// Keep Unix socket path short for macOS 104-byte sun_path limit.
	sockDir, err := os.MkdirTemp("/tmp", "thc-gui-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(sockDir)

	daemonStatePath := filepath.Join(dir, "daemon.json")
	profilesPath := filepath.Join(dir, "hosts.json")
	backend := &fakeHCBackend{
		term: hcclient.Terminal{Address: "t1", Title: "zsh", Cwd: "/repo", Cols: 80, Rows: 24},
	}

	d, err := daemon.New(daemon.Options{
		StatePath:       daemonStatePath,
		BridgeSockPath:  filepath.Join(sockDir, "b.sock"),
		HCBackend:       backend,
		LocalListenAddr: "127.0.0.1:0",
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	dCtx, dCancel := context.WithCancel(context.Background())
	defer dCancel()
	if err := d.Start(dCtx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	api := newDesktopAPIWithPaths(profilesPath, daemonStatePath)
	defer api.closeAll()

	hosts := api.ListHosts()
	if len(hosts) != 1 || hosts[0].ID != "local" || !hosts[0].IsLocal {
		t.Fatalf("expected auto-discovered local host, got %+v", hosts)
	}
	rawHosts, _ := json.Marshal(hosts)
	if strings.Contains(string(rawHosts), "connectCode") {
		t.Fatalf("ListHosts leaked connectCode: %s", rawHosts)
	}

	// Wait for local client E2E connection.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := api.GetHostStatus("local")
		if st.State == "connected" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st, _ := api.GetHostStatus("local"); st.State != "connected" {
		t.Fatalf("local host did not connect: %+v", st)
	}

	// Verify Request forwards over E2E session.
	reqCtx, reqCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer reqCancel()
	infoJSON, err := api.Request(reqCtx, "local", "host.info", "")
	if err != nil || !strings.Contains(infoJSON, d.StateSnapshot().HostID) {
		t.Fatalf("host.info RPC mismatch: json=%s err=%v", infoJSON, err)
	}

	// Verify PTY open, write, resize, coalesced streaming, and detach.
	opened, err := api.OpenPTY(reqCtx, "local", "hc:t1", 100, 30)
	if err != nil || opened.TermChannelID == 0 || opened.Cols != 100 || opened.Rows != 30 {
		t.Fatalf("OpenPTY mismatch: res=%+v err=%v", opened, err)
	}
	k := ptyKey{hostID: "local", chanID: opened.TermChannelID}
	api.subsMu.Lock()
	sub := api.ptySubs[k]
	api.subsMu.Unlock()
	if sub == nil {
		t.Fatalf("expected ptySubs entry after OpenPTY")
	}

	streamCtx, streamCancel := context.WithCancel(reqCtx)
	evCh := make(chan PTYBridgeEvent, 8)
	go api.pumpCoalescedPTY(streamCtx, "local", opened.TermChannelID, sub, func(ev PTYBridgeEvent) error {
		evCh <- ev
		return nil
	})

	if err := api.WritePTY(reqCtx, "local", opened.TermChannelID, base64.StdEncoding.EncodeToString([]byte("hi"))); err != nil {
		t.Fatalf("WritePTY: %v", err)
	}
	if err := api.ResizePTY(reqCtx, "local", opened.TermChannelID, 120, 40); err != nil {
		t.Fatalf("ResizePTY: %v", err)
	}
	select {
	case ev := <-evCh:
		decoded, _ := base64.StdEncoding.DecodeString(ev.DataBase64)
		if string(decoded) != "pty:hi" {
			t.Fatalf("unexpected PTY bridge output: %q", decoded)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for coalesced PTY output")
	}
	streamCancel()
	if err := api.DetachPTY(reqCtx, "local", opened.TermChannelID); err != nil {
		t.Fatalf("DetachPTY: %v", err)
	}

	// Verify AddHostByURI, RemoveHost local guard, and remote removal.
	remoteCode, _ := e2e.GenerateConnectCode()
	remoteURI, _ := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    "wss://relay.example.com",
		ConnectCode: remoteCode,
	})
	added, err := api.AddHostByURI("Lab", remoteURI)
	if err != nil || added.Name != "Lab" {
		t.Fatalf("AddHostByURI: %+v err=%v", added, err)
	}
	if len(api.ListHosts()) != 2 {
		t.Fatalf("expected 2 hosts after AddHostByURI, got %d", len(api.ListHosts()))
	}
	if err := api.RemoveHost("local"); err == nil {
		t.Fatalf("expected RemoveHost(local) to be rejected")
	}
	if err := api.RemoveHost(added.ID); err != nil {
		t.Fatalf("RemoveHost(remote): %v", err)
	}
	if len(api.ListHosts()) != 1 {
		t.Fatalf("expected 1 host after RemoveHost, got %d", len(api.ListHosts()))
	}

	// Verify failed store.Save (symlink profilesPath) rolls back and does NOT leave phantom host in memory.
	symTarget := filepath.Join(dir, "victim.json")
	_ = os.WriteFile(symTarget, []byte("keep"), 0o600)
	symPath := filepath.Join(dir, "sym-hosts.json")
	_ = os.Symlink(symTarget, symPath)
	api2 := newDesktopAPIWithPaths(symPath, "")
	defer api2.closeAll()
	if _, err := api2.AddHostByURI("ShouldFail", remoteURI); err == nil {
		t.Fatalf("expected symlink store save to fail")
	}
	if len(api2.ListHosts()) != 0 {
		t.Fatalf("phantom host remained in memory after Save failure: %+v", api2.ListHosts())
	}

	// Verify host disconnect pushes synthetic Closed=true to active StreamPTY subscribers.
	opened2, err := api.OpenPTY(reqCtx, "local", "hc:t1", 80, 24)
	if err != nil {
		t.Fatalf("OpenPTY before disconnect: %v", err)
	}
	k2 := ptyKey{hostID: "local", chanID: opened2.TermChannelID}
	api.subsMu.Lock()
	sub2 := api.ptySubs[k2]
	api.subsMu.Unlock()
	stream2Done := make(chan bool, 1)
	go func() {
		sawClosed := false
		api.pumpCoalescedPTY(reqCtx, "local", opened2.TermChannelID, sub2, func(ev PTYBridgeEvent) error {
			if ev.Closed {
				sawClosed = true
			}
			return nil
		})
		stream2Done <- sawClosed
	}()

	_ = d.Close()
	select {
	case sawClosed := <-stream2Done:
		if !sawClosed {
			t.Fatalf("expected synthetic Closed=true PTY event on host disconnect")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("StreamPTY subscriber hung after host disconnect instead of receiving Closed=true")
	}
}

func TestDesktopAPIRequestMethodAllowlistBlocksSecretRPCs(t *testing.T) {
	dir := t.TempDir()
	api := newDesktopAPIWithPaths(filepath.Join(dir, "hosts.json"), filepath.Join(dir, "missing.json"))
	defer api.closeAll()

	for _, blocked := range []string{"token.create", "token.revoke", "host.exec", "file.get", "file.put", "task.create", "task.prune"} {
		_, err := api.Request(context.Background(), "local", blocked, "{}")
		if err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("expected allowlist rejection for %q, got %v", blocked, err)
		}
	}
	for _, allowed := range []string{"task.list", "task.status", "task.logs", "task.cancel"} {
		_, err := api.Request(context.Background(), "local", allowed, "{}")
		if err == nil || strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("expected %q to pass WebView allowlist (and fail only on host not connected), got %v", allowed, err)
		}
	}

	// CopyLocalPairingURI without Relay URL must fail cleanly without creating daemon.json.
	api.daemonEnvPath = filepath.Join(dir, "daemon.env")
	if _, err := api.CopyLocalPairingURI(context.Background(), false); err == nil || !strings.Contains(err.Error(), "Relay URL") {
		t.Fatalf("expected Relay URL error from CopyLocalPairingURI, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "missing.json")); !os.IsNotExist(err) {
		t.Fatalf("failed CopyLocalPairingURI must not create daemon.json, stat err=%v", err)
	}
}
