package hostclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

func TestHostProfileAtomicWriteRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg", "hosts.json")
	store := hostclient.NewProfileStore(path)

	in := []hostclient.HostProfile{{
		ID:          "h1",
		Name:        "Mac",
		RelayURL:    "wss://relay.example.com",
		ConnectCode: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}}
	if err := store.Save(in); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 hosts.json, got err=%v mode=%v", err, info.Mode().Perm())
	}
	loaded, err := store.Load()
	if err != nil || len(loaded) != 1 || loaded[0].ID != "h1" {
		t.Fatalf("Load mismatch: loaded=%+v err=%v", loaded, err)
	}

	target := filepath.Join(dir, "secret.txt")
	_ = os.WriteFile(target, []byte("untouched"), 0o600)
	sym := filepath.Join(dir, "sym-hosts.json")
	_ = os.Symlink(target, sym)
	if err := hostclient.NewProfileStore(sym).Save(in); err == nil {
		t.Fatalf("expected symlink save to fail")
	}
	if b, _ := os.ReadFile(target); string(b) != "untouched" {
		t.Fatalf("symlink target modified: %q", b)
	}
}

func TestProfileFromPairingURIAndPublicStripsSecret(t *testing.T) {
	code, _ := e2e.GenerateConnectCode()
	uri, err := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    "wss://relay.example.com",
		LANURL:      "ws://192.168.1.9:9443/ws",
		ConnectCode: code,
	})
	if err != nil {
		t.Fatalf("FormatPairingURI: %v", err)
	}

	prof, err := hostclient.ProfileFromPairingURI("", uri)
	if err != nil {
		t.Fatalf("ProfileFromPairingURI: %v", err)
	}
	if prof.Name != "Remote Host" || !strings.HasPrefix(prof.ID, "remote-") {
		t.Fatalf("unexpected profile defaults: %+v", prof)
	}
	if prof.RelayURL != "wss://relay.example.com" || prof.LANURL != "ws://192.168.1.9:9443/ws" {
		t.Fatalf("unexpected profile endpoints: %+v", prof)
	}
	pub := prof.Public()
	raw, _ := json.Marshal(pub)
	if strings.Contains(string(raw), prof.ConnectCode) || strings.Contains(string(raw), "connectCode") {
		t.Fatalf("PublicHostProfile leaked connectCode: %s", raw)
	}
	if _, err := hostclient.ProfileFromPairingURI("bad", "https://example.com"); err == nil {
		t.Fatalf("expected invalid URI error")
	}
}

func performServerHandshake(ctx context.Context, conn *websocket.Conn, code []byte) (*e2e.Session, error) {
	hh, err := e2e.NewHostHandshake(code)
	if err != nil {
		return nil, err
	}
	_, hiC, err := conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	hiH, err := hh.Accept(hiC)
	if err != nil {
		return nil, err
	}
	if err := conn.Write(ctx, websocket.MessageBinary, hiH); err != nil {
		return nil, err
	}
	_, okC, err := conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	return hh.Confirm(okC)
}

func TestClientLANFallbackToRelayReconcileRPCAndPTY(t *testing.T) {
	code, _ := e2e.GenerateConnectCode()
	codeStr, _ := e2e.EncodeConnectCode(code)

	ptyInCh := make(chan []byte, 4)
	resizeCh := make(chan [2]uint16, 4)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "done")

		sess, err := performServerHandshake(r.Context(), conn, code)
		if err != nil {
			return
		}
		defer sess.Close()

		for {
			_, raw, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			kind, pt, err := sess.Decrypt(raw)
			if err != nil {
				return
			}
			if kind == e2e.FrameKindPTY {
				cid, sub, payload, err := proto.DecodePTYFrame(pt)
				if err != nil {
					continue
				}
				switch sub {
				case proto.PTYSubData:
					ptyInCh <- append([]byte(nil), payload...)
					out := proto.EncodePTYFrame(cid, proto.PTYSubData, append([]byte("echo:"), payload...))
					ct, _ := sess.Encrypt(e2e.FrameKindPTY, out)
					_ = conn.Write(r.Context(), websocket.MessageBinary, ct)
				case proto.PTYSubResize:
					if cols, rows, err := proto.DecodePTYResize(payload); err == nil {
						resizeCh <- [2]uint16{cols, rows}
					}
					closedF := proto.EncodePTYFrame(cid, proto.PTYSubClose, nil)
					ct, _ := sess.Encrypt(e2e.FrameKindPTY, closedF)
					_ = conn.Write(r.Context(), websocket.MessageBinary, ct)
				}
				continue
			}

			var req proto.Envelope
			if json.Unmarshal(pt, &req) != nil || req.Type != "req" {
				continue
			}
			var resp proto.Envelope
			resp.Type = "res"
			resp.ID = req.ID
			switch req.Method {
			case "sessions.list":
				resp.Result = json.RawMessage(`{"sessions":[{"id":"hc:t1","kind":"tea","title":"demo","teaBound":true}]}`)
			case "host.info":
				resp.Result = json.RawMessage(`{"hostId":"h-relay","version":"0.1.0"}`)
			case "fail.method":
				resp.Error = &proto.RPCError{Code: "bad_req", Message: "rejected"}
			case "hang.method":
				continue
			}
			respBytes, _ := json.Marshal(resp)
			ct, _ := sess.Encrypt(e2e.FrameKindJSON, respBytes)
			_ = conn.Write(r.Context(), websocket.MessageBinary, ct)
		}
	}))
	defer ts.Close()

	relayWS := "ws" + strings.TrimPrefix(ts.URL, "http")
	client := hostclient.NewClientWithOptions(hostclient.HostProfile{
		ID:          "remote-1",
		Name:        "Remote",
		LANURL:      "ws://127.0.0.1:1/ws", // unreachable -> falls back to RelayURL
		RelayURL:    relayWS,
		ConnectCode: codeStr,
	}, hostclient.ClientOptions{
		LANDialTimeout: 80 * time.Millisecond,
		ReconnectMin:   20 * time.Millisecond,
		ReconnectMax:   80 * time.Millisecond,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer client.Close()

	// Wait for automatic sessions.snapshot reconciliation after connecting over relay.
	gotSnapshot := false
	for !gotSnapshot {
		select {
		case ev := <-client.Events():
			if ev.Event == "sessions.snapshot" && strings.Contains(string(ev.Data), "hc:t1") {
				gotSnapshot = true
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for sessions.snapshot, status=%+v", client.Status())
		}
	}
	if st := client.Status(); st.State != "connected" || st.Transport != "relay" {
		t.Fatalf("expected connected via relay after LAN fallback, got %+v", st)
	}

	// Successful RPC + RPC error + timeout cancellation.
	infoRaw, err := client.Request(ctx, "host.info", nil)
	if err != nil || !strings.Contains(string(infoRaw), "h-relay") {
		t.Fatalf("host.info mismatch: raw=%s err=%v", infoRaw, err)
	}
	if _, err := client.Request(ctx, "fail.method", nil); err == nil || !strings.Contains(err.Error(), "bad_req") {
		t.Fatalf("expected RPC error bad_req, got %v", err)
	}
	toCtx, toCancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer toCancel()
	if _, err := client.Request(toCtx, "hang.method", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded on hung RPC, got %v", err)
	}

	// PTY write + echo + resize + close frame.
	if err := client.WritePTY(ctx, 9, []byte("ls\n")); err != nil {
		t.Fatalf("WritePTY: %v", err)
	}
	if got := <-ptyInCh; !bytes.Equal(got, []byte("ls\n")) {
		t.Fatalf("server got wrong PTY input: %q", got)
	}
	chunk := <-client.PTYChunks()
	if chunk.TermChannelID != 9 || string(chunk.Data) != "echo:ls\n" || chunk.Closed {
		t.Fatalf("unexpected PTY echo chunk: %+v", chunk)
	}
	if err := client.ResizePTY(ctx, 9, 120, 40); err != nil {
		t.Fatalf("ResizePTY: %v", err)
	}
	if sz := <-resizeCh; sz != [2]uint16{120, 40} {
		t.Fatalf("unexpected PTY resize: %v", sz)
	}
	closeChunk := <-client.PTYChunks()
	if closeChunk.TermChannelID != 9 || !closeChunk.Closed {
		t.Fatalf("expected PTY closed chunk, got %+v", closeChunk)
	}
}

func TestClientAuthFailedLocksOutWithoutSpinning(t *testing.T) {
	hostCode, _ := e2e.GenerateConnectCode()
	wrongCode, _ := e2e.GenerateConnectCode()
	wrongStr, _ := e2e.EncodeConnectCode(wrongCode)

	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		_, _ = performServerHandshake(r.Context(), conn, hostCode)
	}))
	defer ts.Close()

	client := hostclient.NewClientWithOptions(hostclient.HostProfile{
		ID:          "bad-auth",
		Name:        "Bad",
		LocalURL:    "ws" + strings.TrimPrefix(ts.URL, "http"),
		ConnectCode: wrongStr,
	}, hostclient.ClientOptions{
		ReconnectMin: 20 * time.Millisecond,
		ReconnectMax: 40 * time.Millisecond,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer client.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if client.Status().State == "auth_failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := client.Status(); st.State != "auth_failed" {
		t.Fatalf("expected auth_failed state, got %+v", st)
	}
	time.Sleep(100 * time.Millisecond)
	if n := attempts.Load(); n != 1 {
		t.Fatalf("expected client to stop after 1 auth_failed attempt, got %d", n)
	}
}

func TestClientOfflineStatusAndStabilityGatedBackoff(t *testing.T) {
	code, _ := e2e.GenerateConnectCode()
	codeStr, _ := e2e.EncodeConnectCode(code)

	var mu sync.Mutex
	var dialTimes []time.Time
	var stableCloseAt time.Time

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")

		mu.Lock()
		dialTimes = append(dialTimes, time.Now())
		attempt := len(dialTimes)
		mu.Unlock()

		switch {
		case attempt == 1:
			// Simulate tea-relay StatusHostOffline (4004).
			_ = conn.Close(websocket.StatusCode(4004), "host_offline")
		case attempt <= 4:
			// Handshake succeeds then server immediately closes -> backoff must escalate!
			sess, err := performServerHandshake(r.Context(), conn, code)
			if err == nil {
				sess.Close()
			}
			_ = conn.Close(websocket.StatusGoingAway, "flapping")
		case attempt == 5:
			// Survive past stableThreshold (min(2s, ReconnectMax=120ms)), then drop.
			sess, err := performServerHandshake(r.Context(), conn, code)
			if err != nil {
				return
			}
			defer sess.Close()
			time.Sleep(150 * time.Millisecond)
			mu.Lock()
			stableCloseAt = time.Now()
			mu.Unlock()
			_ = conn.Close(websocket.StatusGoingAway, "restart")
		default:
			// Stay connected on attempt 6.
			sess, err := performServerHandshake(r.Context(), conn, code)
			if err != nil {
				return
			}
			defer sess.Close()
			<-r.Context().Done()
		}
	}))
	defer ts.Close()

	client := hostclient.NewClientWithOptions(hostclient.HostProfile{
		ID:          "flap",
		Name:        "Flap",
		LocalURL:    "ws" + strings.TrimPrefix(ts.URL, "http"),
		ConnectCode: codeStr,
	}, hostclient.ClientOptions{
		ReconnectMin: 25 * time.Millisecond,
		ReconnectMax: 120 * time.Millisecond,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer client.Close()

	sawOffline := false
	for {
		select {
		case ev := <-client.Events():
			if ev.Event == "host.status" {
				var st hostclient.Status
				if json.Unmarshal(ev.Data, &st) == nil && st.State == "offline" {
					sawOffline = true
				}
			}
			mu.Lock()
			n := len(dialTimes)
			mu.Unlock()
			if n >= 6 && client.Status().State == "connected" {
				goto verify
			}
		case <-ctx.Done():
			mu.Lock()
			n := len(dialTimes)
			mu.Unlock()
			t.Fatalf("timed out waiting for 6 attempts, got %d status=%+v", n, client.Status())
		}
	}

verify:
	if !sawOffline {
		t.Fatalf("expected to observe offline status after 4004 close")
	}
	mu.Lock()
	defer mu.Unlock()
	gap1 := dialTimes[1].Sub(dialTimes[0])
	gap4 := dialTimes[4].Sub(dialTimes[3])
	if gap4 <= gap1+25*time.Millisecond {
		t.Fatalf("expected backoff escalation on immediate post-handshake close: gap1=%v gap4=%v", gap1, gap4)
	}
	postStableGap := dialTimes[5].Sub(stableCloseAt)
	if postStableGap >= 95*time.Millisecond {
		t.Fatalf("expected backoff reset after stable connection, got %v", postStableGap)
	}
}
