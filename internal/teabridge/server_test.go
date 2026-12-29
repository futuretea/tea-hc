package teabridge_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/teabridge"
)

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "thb-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestTeaBridgeRejectsForeignUIDAndRebindsOnCrash(t *testing.T) {
	dir := shortTempDir(t)
	sockDir := filepath.Join(dir, "state")
	sockPath := filepath.Join(sockDir, "bridge.sock")

	// 1. Foreign UID rejection via injected PeerUIDFn (degraded single-user fault injection per I5)
	foreignSrv := teabridge.NewServer(teabridge.Options{
		SocketPath: sockPath,
		PeerUIDFn: func(*net.UnixConn) (uint32, error) {
			return uint32(os.Getuid()) + 999, nil
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := foreignSrv.Start(ctx); err != nil {
		t.Fatalf("Start foreignSrv: %v", err)
	}
	// Verify 0700 dir and 0600 socket permissions
	if st, err := os.Stat(sockDir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 socket dir, got err=%v mode=%v", err, st.Mode().Perm())
	}
	if st, err := os.Stat(sockPath); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 socket file, got err=%v mode=%v", err, st.Mode().Perm())
	}

	cForeign, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial foreign: %v", err)
	}
	_, _ = cForeign.Write([]byte(`{"type":"hello","protocol":1,"hcTerminalId":"t7","pid":1,"cwd":"/tmp","sessionId":"s1"}` + "\n"))
	_ = cForeign.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, 16)
	_, rerr := cForeign.Read(buf)
	_ = cForeign.Close()
	if rerr == nil {
		t.Fatalf("expected server to close foreign UID connection immediately")
	}
	if len(foreignSrv.Sessions()) != 0 {
		t.Fatalf("foreign UID should not register session")
	}
	_ = foreignSrv.Close()

	// 2. Real OS PeerCred (default same UID) + crash rebind on same HC_TERMINAL_ID
	sockPath2 := filepath.Join(shortTempDir(t), "s", "bridge.sock")
	boundCh := make(chan teabridge.SessionSnapshot, 4)
	srv := teabridge.NewServer(teabridge.Options{
		SocketPath: sockPath2,
		OnBind:     func(snap teabridge.SessionSnapshot) { boundCh <- snap },
	})
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start real PeerCred server: %v", err)
	}
	defer srv.Close()

	conn1, err := net.Dial("unix", sockPath2)
	if err != nil {
		t.Fatalf("dial conn1: %v", err)
	}
	defer conn1.Close()
	_, _ = conn1.Write([]byte(`{"type":"hello","protocol":1,"hcTerminalId":"t7","pid":100,"cwd":"/a","sessionId":"s-old","leafId":"l1"}` + "\n"))

	select {
	case snap := <-boundCh:
		if snap.Key != "hc:t7" || snap.PID != 100 || snap.LeafID != "l1" {
			t.Fatalf("unexpected first bind: %+v", snap)
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for conn1 bind")
	}

	// Simulate crash/rebind: new tea process connects with same HC_TERMINAL_ID=t7
	conn2, err := net.Dial("unix", sockPath2)
	if err != nil {
		t.Fatalf("dial conn2: %v", err)
	}
	defer conn2.Close()
	_, _ = conn2.Write([]byte(`{"type":"hello","protocol":1,"hcTerminalId":"t7","pid":200,"cwd":"/b","sessionId":"s-new","leafId":"l2"}` + "\n"))

	select {
	case snap := <-boundCh:
		if snap.Key != "hc:t7" || snap.PID != 200 || snap.SessionID != "s-new" || snap.LeafID != "l2" {
			t.Fatalf("unexpected rebind snapshot: %+v", snap)
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for conn2 rebind")
	}

	// Closing stale conn1 must NOT unbind newer conn2!
	_ = conn1.Close()
	time.Sleep(50 * time.Millisecond)
	cur, ok := srv.Get("hc:t7")
	if !ok || cur.PID != 200 {
		t.Fatalf("closing old connection unbound newer conn2: ok=%v cur=%+v", ok, cur)
	}

	// Roundtrip command -> cmd_result on active conn2
	go func() {
		sc := bufio.NewScanner(conn2)
		if sc.Scan() {
			var cmd map[string]any
			_ = json.Unmarshal(sc.Bytes(), &cmd)
			res, _ := json.Marshal(map[string]any{"type": "cmd_result", "id": cmd["id"], "ok": true})
			_, _ = conn2.Write(append(res, '\n'))
		}
	}()
	rawRes, err := srv.SendCommand(ctx, "hc:t7", map[string]any{"type": "abort"})
	if err != nil {
		t.Fatalf("SendCommand: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawRes, &parsed); err != nil || parsed["ok"] != true {
		t.Fatalf("unexpected cmd_result: %s err=%v", rawRes, err)
	}
}
