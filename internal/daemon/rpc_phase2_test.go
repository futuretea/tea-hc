package daemon_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

func TestDaemonScopedTokensPolicyRevocationFileTransferAndAudit(t *testing.T) {
	dir := shortTempDir(t)
	allowedDir := filepath.Join(dir, "work")
	outsideDir := filepath.Join(dir, "outside")
	_ = os.MkdirAll(allowedDir, 0o700)
	_ = os.MkdirAll(outsideDir, 0o700)
	_ = os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("nope"), 0o600)

	tr := newTestRelay("tok")
	relayHTTP := httptest.NewServer(tr)
	defer relayHTTP.Close()
	relayWS := "ws" + strings.TrimPrefix(relayHTTP.URL, "http")

	auditPath := filepath.Join(dir, "audit.jsonl")
	auditLog, err := audit.NewFileLogger(auditPath, 1024*1024, 2)
	if err != nil {
		t.Fatalf("NewFileLogger: %v", err)
	}

	fakeHC := &fakeHCBackend{
		terms: []hcclient.Terminal{
			{Address: "pre", Title: "existing", Cwd: allowedDir, Cols: 80, Rows: 24},
			{Address: "ext", Title: "outside", Cwd: outsideDir, Cols: 80, Rows: 24},
		},
	}

	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      fakeHC,
		RelayURL:       relayWS,
		RelayAuthToken: "tok",
		AuditLogger:    auditLog,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	select {
	case <-tr.hostReady:
	case <-ctx.Done():
		t.Fatalf("primary relay room did not connect")
	}

	// Admin connects locally.
	adminClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("admin DialOneShot: %v", err)
	}
	defer adminClient.Close()

	// Create a scoped agent token restricted to allowedDir with allowExec=false, allowApprove=false.
	rawTok, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label:        "chatgpt",
		Role:         "agent",
		AllowedRoots: []string{allowedDir},
		AllowExec:    false,
		AllowApprove: false,
		TTLSeconds:   3600,
	})
	if err != nil {
		t.Fatalf("token.create: %v", err)
	}
	var created proto.TokenCreateResult
	if err := json.Unmarshal(rawTok, &created); err != nil || created.PairingURI == "" {
		t.Fatalf("unexpected token.create result: %s", rawTok)
	}

	// Wait briefly for the new scoped token's relay room to register on testRelay.
	agentProf, err := hostclient.ProfileFromPairingURI("agent", created.PairingURI)
	if err != nil {
		t.Fatalf("ProfileFromPairingURI: %v", err)
	}
	// Note: testRelay only holds one hostConn at a time; connect agent via direct WS with ?room=<routingToken>
	// to test multi-token auth & policy simultaneously alongside admin!
	agentProf.RelayURL = ""
	agentProf.LocalURL = d.LocalURL() + "?room=" + mustRoutingToken(t, agentProf.ConnectCode)
	agentClient, _, err := hostclient.DialOneShot(ctx, agentProf, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("agent DialOneShot: %v", err)
	}
	defer agentClient.Close()

	// 1. host.info advertises role="agent" and omits "exec"/"approve"/"token.manage".
	rawInfo, err := agentClient.Request(ctx, "host.info", nil)
	if err != nil {
		t.Fatalf("agent host.info: %v", err)
	}
	var info proto.HostInfo
	_ = json.Unmarshal(rawInfo, &info)
	if info.Role != "agent" || info.TokenID != created.Token.ID || info.TerminalCount != 1 {
		t.Fatalf("unexpected scoped host.info (expected 1 visible terminal in allowedDir): %+v", info)
	}

	// 2. Policy enforcement: host.exec, shell terminal creation/control (--no-exec closes shell escape!),
	// interaction.respond, token.list, outside read, and killing pre-existing terminal are all forbidden.
	assertForbidden := func(method string, params any) {
		t.Helper()
		_, err := agentClient.Request(ctx, method, params)
		var re *hostclient.RPCError
		if !errors.As(err, &re) || re.Code != "forbidden" {
			t.Fatalf("expected forbidden for %s, got %v", method, err)
		}
	}
	assertForbidden("host.exec", proto.HostExecParams{Argv: []string{"uname"}, Cwd: allowedDir})
	assertForbidden("session.create", proto.SessionCreateParams{Kind: "shell", Cwd: allowedDir})
	assertForbidden("terminal.send", proto.TerminalSendParams{SessionID: "hc:pre", Text: "echo hi"})
	assertForbidden("terminal.keys", proto.TerminalKeysParams{SessionID: "hc:pre", Keys: []string{"enter"}})
	assertForbidden("terminal.attach", proto.TerminalAttachParams{SessionID: "hc:pre", Cols: 80, Rows: 24})
	assertForbidden("interaction.respond", proto.InteractionRespondParams{SessionID: "hc:pre", RequestID: "r1", Response: json.RawMessage(`{"approved":true}`)})
	assertForbidden("token.list", nil)
	assertForbidden("terminal.read", proto.TerminalReadParams{SessionID: "hc:ext"})
	assertForbidden("session.kill", proto.SessionIDParams{SessionID: "hc:pre"})
	assertForbidden("file.stat", proto.FileStatParams{Path: filepath.Join(outsideDir, "secret.txt")})

	// 3. Agent with allowExec=false still allows file transfer inside allowedDir (when write not disabled).
	data := bytes.Repeat([]byte("chunk-data-0123456789\n"), 40000)
	sum := sha256.Sum256(data)
	wantSHA := hex.EncodeToString(sum[:])
	remoteFile := filepath.Join(allowedDir, "upload.bin")
	var upID string
	for off := 0; off < len(data); off += fileops.MaxChunkBytes {
		end := min(off+fileops.MaxChunkBytes, len(data))
		raw, err := agentClient.Request(ctx, "file.put", proto.FilePutParams{
			UploadID:       upID,
			Path:           remoteFile,
			Offset:         int64(off),
			DataBase64:     base64.StdEncoding.EncodeToString(data[off:end]),
			Final:          end == len(data),
			ExpectedSHA256: wantSHA,
		})
		if err != nil {
			t.Fatalf("file.put offset=%d: %v", off, err)
		}
		var pr proto.FilePutResult
		_ = json.Unmarshal(raw, &pr)
		upID = pr.UploadID
	}
	rawGet, err := agentClient.Request(ctx, "file.get", proto.FileGetParams{Path: remoteFile, Offset: 0, Length: 16})
	if err != nil || !strings.Contains(string(rawGet), base64.StdEncoding.EncodeToString(data[:16])) {
		t.Fatalf("file.get failed: err=%v raw=%s", err, rawGet)
	}

	// 4. Live revocation immediately disconnects agentClient and blocks new connections.
	if _, err := adminClient.Request(ctx, "token.revoke", proto.TokenRevokeParams{TokenID: created.Token.ID}); err != nil {
		t.Fatalf("token.revoke: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := agentClient.Request(ctx, "host.info", nil); err == nil {
		t.Fatalf("expected revoked agent session to be disconnected")
	}
	if _, _, err := hostclient.DialOneShot(ctx, agentProf, hostclient.ClientOptions{}); err == nil {
		t.Fatalf("expected revoked token dial to fail")
	}

	// 5. Audit log recorded operations without leaking connectCode.
	rawAudit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	auditText := string(rawAudit)
	if !strings.Contains(auditText, `"method":"token.revoke"`) || !strings.Contains(auditText, `"errorCode":"forbidden"`) {
		t.Fatalf("expected token.revoke and forbidden entries in audit log:\n%s", auditText)
	}
	if strings.Contains(auditText, agentProf.ConnectCode) || strings.Contains(auditText, d.StateSnapshot().ConnectCode) {
		t.Fatalf("audit log leaked connectCode!")
	}
}

func TestDaemonPhase2SecurityRegressions(t *testing.T) {
	dir := shortTempDir(t)
	allowedDir := filepath.Join(dir, "allowed")
	outsideDir := filepath.Join(dir, "outside")
	_ = os.MkdirAll(allowedDir, 0o700)
	_ = os.MkdirAll(outsideDir, 0o700)

	dupName := "shared"
	fakeHC := &fakeHCBackend{
		terms: []hcclient.Terminal{
			{Address: "in1", Title: "in", Name: &dupName, Cwd: allowedDir, Cols: 80, Rows: 24},
			{Address: "out1", Title: "out", Name: &dupName, Cwd: outsideDir, Cols: 80, Rows: 24},
		},
	}
	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      fakeHC,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	// P1-8: Admin role with allowedRoots must be rejected at creation time.
	if _, err := daemon.BuildScopedToken(proto.TokenCreateParams{
		Label:        "bad-admin",
		Role:         daemon.RoleAdmin,
		AllowedRoots: []string{allowedDir},
	}, time.Now()); err == nil {
		t.Fatalf("expected error for RoleAdmin with AllowedRoots")
	}

	// P2-13: Corrupt non-empty ExpiresAt must fail closed as expired.
	badExp := daemon.PolicyFromScopedToken(daemon.ScopedToken{
		ID:        "tok-bad",
		Role:      daemon.RoleAgent,
		ExpiresAt: "not-a-timestamp",
	}, false)
	if !badExp.IsExpired(time.Now()) {
		t.Fatalf("expected unparseable ExpiresAt to fail closed as expired")
	}

	adminClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("admin DialOneShot: %v", err)
	}
	defer adminClient.Close()

	// Create an agent token WITH allowApprove=true + allowedRoots=[allowedDir] to test P0-1, P0-2, P0-3, P1-8.
	rawTok, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label:        "scoped-approver",
		Role:         "agent",
		AllowedRoots: []string{allowedDir},
		AllowExec:    true,
		AllowApprove: true,
	})
	if err != nil {
		t.Fatalf("token.create: %v", err)
	}
	var created proto.TokenCreateResult
	_ = json.Unmarshal(rawTok, &created)
	snap := d.StateSnapshot()
	var tokCode string
	for _, tk := range snap.Tokens {
		if tk.ID == created.Token.ID {
			tokCode = tk.ConnectCode
		}
	}

	agentClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "scoped",
		LocalURL:    d.LocalURL() + "?room=" + mustRoutingToken(t, tokCode),
		ConnectCode: tokCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("scoped DialOneShot: %v", err)
	}
	defer agentClient.Close()

	assertCode := func(method string, rawParams json.RawMessage, want string) {
		t.Helper()
		_, err := agentClient.Request(ctx, method, rawParams)
		var re *hostclient.RPCError
		if !errors.As(err, &re) || re.Code != want {
			t.Fatalf("expected %s for %s(%s), got %v", want, method, rawParams, err)
		}
	}

	// P0-1: Case-variant key, duplicate case-variant key, and missing sessionId must all be rejected!
	assertCode("terminal.read", json.RawMessage(`{"SessionID":"hc:out1"}`), "forbidden")
	assertCode("terminal.read", json.RawMessage(`{"sessionId":"hc:in1","SessionID":"hc:out1"}`), "invalid_params")
	assertCode("host.exec", json.RawMessage(`{"argv":["true"],"cwd":"`+allowedDir+`","CWD":"`+outsideDir+`"}`), "invalid_params")
	assertCode("terminal.read", json.RawMessage(`{}`), "invalid_params")

	// P0-3: interaction.respond targeting outside allowedRoots must be forbidden even with allowApprove=true.
	assertCode("interaction.respond", json.RawMessage(`{"sessionId":"hc:out1","requestId":"r1","response":{"ok":true}}`), "forbidden")

	// P1-8: Ambiguous terminal name ("shared" matches both in1 and out1) must fail closed.
	assertCode("terminal.read", json.RawMessage(`{"sessionId":"hc:shared"}`), "forbidden")

	// P0-2: Creating an outside terminal via admin must NOT leak session.upsert to scoped agentClient!
	if _, err := adminClient.Request(ctx, "session.create", proto.SessionCreateParams{Kind: "shell", Cwd: outsideDir}); err != nil {
		t.Fatalf("admin session.create outside: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	var receivedEvents []hostclient.Event
	for {
		select {
		case ev := <-agentClient.Events():
			receivedEvents = append(receivedEvents, ev)
		default:
			goto checkedEvents
		}
	}
checkedEvents:
	for _, ev := range receivedEvents {
		if strings.Contains(string(ev.Data), outsideDir) {
			t.Fatalf("P0-2 leak: scoped client received outsideDir event %s: %s", ev.Event, ev.Data)
		}
	}

	// P1-5: Short-TTL token must be actively disconnected by expiry timer even without sending RPCs.
	rawShort, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label:      "ephemeral",
		Role:       "agent",
		TTLSeconds: 1,
	})
	if err != nil {
		t.Fatalf("token.create short ttl: %v", err)
	}
	var shortRes proto.TokenCreateResult
	_ = json.Unmarshal(rawShort, &shortRes)
	snap = d.StateSnapshot()
	var shortCode string
	for _, tk := range snap.Tokens {
		if tk.ID == shortRes.Token.ID {
			shortCode = tk.ConnectCode
		}
	}
	shortClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "short",
		LocalURL:    d.LocalURL() + "?room=" + mustRoutingToken(t, shortCode),
		ConnectCode: shortCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("short DialOneShot: %v", err)
	}
	defer shortClient.Close()
	if _, err := shortClient.Request(ctx, "host.info", nil); err != nil {
		t.Fatalf("short host.info before expiry: %v", err)
	}
	time.Sleep(1250 * time.Millisecond)
	if _, err := shortClient.Request(ctx, "host.info", nil); err == nil {
		t.Fatalf("expected expired short-TTL session to be disconnected")
	}
}

func mustRoutingToken(t *testing.T, encodedCode string) string {
	t.Helper()
	raw, err := e2e.DecodeConnectCode(encodedCode)
	if err != nil {
		t.Fatalf("decode code: %v", err)
	}
	rt, err := e2e.DeriveRoutingToken(raw)
	if err != nil {
		t.Fatalf("derive routing token: %v", err)
	}
	return rt
}

type multiRoomRelayTracker struct {
	mu    sync.Mutex
	rooms map[string]int
}

func newMultiRoomRelayTracker() *multiRoomRelayTracker {
	return &multiRoomRelayTracker{rooms: make(map[string]int)}
}

func (m *multiRoomRelayTracker) activeRooms() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.rooms {
		if c > 0 {
			n++
		}
	}
	return n
}

func (m *multiRoomRelayTracker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/ws/host" {
		http.NotFound(w, r)
		return
	}
	room := r.URL.Query().Get("room")
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	m.mu.Lock()
	m.rooms[room]++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.rooms[room]--
		m.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()
	for {
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
	}
}

func TestDaemonOnlineTokenExpiryQuotaAndResourceReclamation(t *testing.T) {
	dir := shortTempDir(t)
	relayTracker := newMultiRoomRelayTracker()
	relaySrv := httptest.NewServer(relayTracker)
	defer relaySrv.Close()
	relayWS := "ws" + strings.TrimPrefix(relaySrv.URL, "http")

	statePath := filepath.Join(dir, "daemon.json")
	d, err := daemon.New(daemon.Options{
		StatePath:      statePath,
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      &fakeHCBackend{},
		RelayURL:       relayWS,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	adminClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("admin DialOneShot: %v", err)
	}
	defer adminClient.Close()

	for i := range daemon.MaxScopedTokens {
		if _, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
			Label:      "short-" + string(rune('a'+i)),
			Role:       daemon.RoleAgent,
			TTLSeconds: 3,
		}); err != nil {
			t.Fatalf("token.create[%d]: %v", i, err)
		}
	}
	// While all 8 are unexpired, the 9th must fail with limit_exceeded.
	// Use a TTL with margin for second-granularity expiry and concurrent race-test load.
	_, err = adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label: "blocked-9th",
		Role:  daemon.RoleAgent,
	})
	var re *hostclient.RPCError
	if !errors.As(err, &re) || re.Code != "limit_exceeded" {
		t.Fatalf("expected limit_exceeded for 9th active token, got %v", err)
	}

	// Wait for all 8 scoped tokens to expire naturally and verify relay rooms drop back to 1 (primary only).
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if relayTracker.activeRooms() == 1 && len(d.StateSnapshot().Tokens) == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := relayTracker.activeRooms(); got != 1 {
		t.Fatalf("expected expired token relay rooms to be released (want 1 primary room, got %d)", got)
	}
	if got := len(d.StateSnapshot().Tokens); got != 0 {
		t.Fatalf("expected expired tokens to be reaped from daemon state, got %d remaining", got)
	}

	// Creating the 9th token after natural expiry must now succeed and persist cleanly.
	raw9, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label:      "recovered-9th",
		Role:       daemon.RoleAgent,
		TTLSeconds: 60,
	})
	if err != nil {
		t.Fatalf("expected 9th token after expiry to succeed, got %v", err)
	}
	var res9 proto.TokenCreateResult
	_ = json.Unmarshal(raw9, &res9)
	reloaded, err := daemon.LoadState(statePath)
	if err != nil || len(reloaded.Tokens) != 1 || reloaded.Tokens[0].ID != res9.Token.ID {
		t.Fatalf("persisted state after expiry recovery mismatch: err=%v tokens=%d", err, len(reloaded.Tokens))
	}
}

func TestDaemonInteractionRespondVerification(t *testing.T) {
	dir := shortTempDir(t)
	bridgeSock := filepath.Join(dir, "bridge.sock")
	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: bridgeSock,
		HCBackend:      &fakeHCBackend{},
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	// Connect a mock tea process directly over bridge.sock.
	conn, err := net.Dial("unix", bridgeSock)
	if err != nil {
		t.Fatalf("dial bridge.sock: %v", err)
	}
	defer conn.Close()

	var connMu sync.Mutex
	writeLine := func(v any) {
		b, _ := json.Marshal(v)
		connMu.Lock()
		_, _ = conn.Write(append(b, '\n'))
		connMu.Unlock()
	}
	writeLine(map[string]any{
		"type":         "hello",
		"protocol":     1,
		"hcTerminalId": "t1",
		"pid":          1234,
		"cwd":          dir,
		"sessionId":    "s1",
		"status":       "blocked",
		"pendingInteractions": []map[string]any{
			{"kind": "confirm", "requestId": "req-reject", "title": "Confirm", "message": "ok?"},
			{"kind": "confirm", "requestId": "req-tui", "title": "Confirm TUI", "message": "ok?"},
			{"kind": "confirm", "requestId": "req-ok", "title": "Confirm OK", "message": "ok?"},
		},
	})

	var mode atomic.Int32 // 0=reject(no close), 1=tui race, 2=accept
	go func() {
		buf := make([]byte, 64*1024)
		var rem []byte
		for {
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			rem = append(rem, buf[:n]...)
			for {
				idx := bytes.IndexByte(rem, '\n')
				if idx < 0 {
					break
				}
				line := rem[:idx]
				rem = rem[idx+1:]
				var cmd struct {
					ID        string `json:"id"`
					Type      string `json:"type"`
					RequestID string `json:"requestId"`
				}
				if json.Unmarshal(line, &cmd) != nil || cmd.Type != "interaction_respond" {
					continue
				}
				switch cmd.RequestID {
				case "req-reject":
					// Simulate tea rejecting invalid payload: ACK cmd_result ok=true, but NEVER emit interaction_closed!
					writeLine(map[string]any{"type": "cmd_result", "id": cmd.ID, "ok": true})
				case "req-tui":
					// Simulate concurrent local TUI resolution winning the race.
					writeLine(map[string]any{"type": "interaction_closed", "requestId": cmd.RequestID, "reason": "resolved_by_tui"})
					writeLine(map[string]any{"type": "cmd_result", "id": cmd.ID, "ok": true})
				case "req-ok":
					_ = mode.Load()
					writeLine(map[string]any{"type": "interaction_closed", "requestId": cmd.RequestID, "reason": "resolved_by_external"})
					writeLine(map[string]any{"type": "cmd_result", "id": cmd.ID, "ok": true})
				}
			}
		}
	}()

	// Wait until mock tea session binds.
	adminClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("admin DialOneShot: %v", err)
	}
	defer adminClient.Close()

	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		raw, err := adminClient.Request(ctx, "sessions.list", nil)
		if err == nil && strings.Contains(string(raw), `"req-ok"`) {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// 1. Rejected payload (stays pending despite cmd_result ok=true) MUST return tea_rejected error!
	_, err = adminClient.Request(ctx, "interaction.respond", proto.InteractionRespondParams{
		SessionID: "hc:t1",
		RequestID: "req-reject",
		Response:  json.RawMessage(`{"approved":true}`),
	})
	var re *hostclient.RPCError
	if !errors.As(err, &re) || re.Code != "tea_rejected" {
		t.Fatalf("expected tea_rejected when interaction remains pending, got %v", err)
	}

	// 2. Concurrent local TUI resolution MUST return conflict error (not false success)!
	_, err = adminClient.Request(ctx, "interaction.respond", proto.InteractionRespondParams{
		SessionID: "hc:t1",
		RequestID: "req-tui",
		Response:  json.RawMessage(`{"kind":"approved"}`),
	})
	if !errors.As(err, &re) || re.Code != "conflict" {
		t.Fatalf("expected conflict on resolved_by_tui race, got %v", err)
	}

	// 3. Valid external resolution MUST succeed with resolved=true and reason=resolved_by_external!
	rawOK, err := adminClient.Request(ctx, "interaction.respond", proto.InteractionRespondParams{
		SessionID: "hc:t1",
		RequestID: "req-ok",
		Response:  json.RawMessage(`{"kind":"approved"}`),
	})
	if err != nil || !strings.Contains(string(rawOK), `"resolved_by_external"`) {
		t.Fatalf("expected resolved_by_external success, got err=%v raw=%s", err, rawOK)
	}

	// 4. Responding again to an already-resolved interaction MUST fail with not_found!
	_, err = adminClient.Request(ctx, "interaction.respond", proto.InteractionRespondParams{
		SessionID: "hc:t1",
		RequestID: "req-ok",
		Response:  json.RawMessage(`{"kind":"approved"}`),
	})
	if !errors.As(err, &re) || re.Code != "not_found" {
		t.Fatalf("expected not_found for already-resolved interaction, got %v", err)
	}
}

func TestAuditRecentAndActiveClientsAdminOnly(t *testing.T) {
	dir := shortTempDir(t)
	auditPath := filepath.Join(dir, "audit.jsonl")
	al, err := audit.NewFileLogger(auditPath, 1024*1024, 2)
	if err != nil {
		t.Fatalf("NewFileLogger: %v", err)
	}
	defer al.Close()

	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      &fakeHCBackend{},
		AuditLogger:    al,
		AuditLogPath:   auditPath,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	adminProf := hostclient.HostProfile{
		ID:          "local",
		Name:        "local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}
	adminClient, _, err := hostclient.DialOneShot(ctx, adminProf, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("dial admin: %v", err)
	}
	defer adminClient.Close()

	rawTok, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label: "scoped-agent",
		Role:  daemon.RoleAgent,
	})
	if err != nil {
		t.Fatalf("token.create: %v", err)
	}
	var created proto.TokenCreateResult
	_ = json.Unmarshal(rawTok, &created)
	agentCode := d.StateSnapshot().Tokens[0].ConnectCode
	agentClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "agent",
		Name:        "agent",
		LocalURL:    d.LocalURL() + "?room=" + mustRoutingToken(t, agentCode),
		ConnectCode: agentCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	defer agentClient.Close()

	// Admin sees ActiveClients >= 2 and can read audit.recent.
	rawAdminInfo, err := adminClient.Request(ctx, "host.info", nil)
	if err != nil {
		t.Fatalf("admin host.info: %v", err)
	}
	var adminInfo proto.HostInfo
	_ = json.Unmarshal(rawAdminInfo, &adminInfo)
	if adminInfo.ActiveClients < 2 {
		t.Fatalf("expected admin ActiveClients >= 2, got %d", adminInfo.ActiveClients)
	}
	rawAudit, err := adminClient.Request(ctx, "audit.recent", proto.AuditRecentParams{Limit: 10})
	if err != nil || !strings.Contains(string(rawAudit), `"token.create"`) {
		t.Fatalf("expected audit.recent to include token.create, got err=%v raw=%s", err, rawAudit)
	}

	// Non-admin agent MUST NOT see ActiveClients and MUST be forbidden from audit.recent.
	rawAgentInfo, err := agentClient.Request(ctx, "host.info", nil)
	if err != nil {
		t.Fatalf("agent host.info: %v", err)
	}
	var agentInfo proto.HostInfo
	_ = json.Unmarshal(rawAgentInfo, &agentInfo)
	if agentInfo.ActiveClients != 0 {
		t.Fatalf("expected agent ActiveClients to be omitted (0), got %d", agentInfo.ActiveClients)
	}
	_, err = agentClient.Request(ctx, "audit.recent", proto.AuditRecentParams{Limit: 5})
	var re *hostclient.RPCError
	if !errors.As(err, &re) || re.Code != "forbidden" {
		t.Fatalf("expected forbidden for agent audit.recent, got %v", err)
	}
}

type stubAgentAdapter struct {
	name string
}

func (s stubAgentAdapter) Name() string           { return s.name }
func (s stubAgentAdapter) Protocol() string       { return "cli-json" }
func (s stubAgentAdapter) SupportsSession() bool  { return true }
func (s stubAgentAdapter) SupportsApproval() bool { return false }
func (s stubAgentAdapter) Available() bool        { return true }
func (s stubAgentAdapter) Run(_ context.Context, req proto.AgentAskParams) (proto.AgentAskResult, error) {
	return proto.AgentAskResult{
		Agent:     s.name,
		Status:    "settled",
		SessionID: "stub-sess-1",
		Reply:     "reply:" + req.Prompt + "@" + req.Cwd,
		Kept:      true,
		Protocol:  "cli-json",
	}, nil
}

func TestDaemonFineGrainedCapabilitiesAndAgentAsk(t *testing.T) {
	dir := shortTempDir(t)
	allowedDir := filepath.Join(dir, "work")
	outsideDir := filepath.Join(dir, "outside")
	_ = os.MkdirAll(allowedDir, 0o700)
	_ = os.MkdirAll(outsideDir, 0o700)
	_ = os.WriteFile(filepath.Join(allowedDir, "hello.txt"), []byte("hello"), 0o600)

	fakeHC := &fakeHCBackend{
		terms: []hcclient.Terminal{{Address: "pre", Title: "existing", Cwd: allowedDir, Cols: 80, Rows: 24}},
	}
	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      fakeHC,
		AgentRegistry:  agents.NewRegistry(stubAgentAdapter{name: "codex"}),
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	dialToken := func(connectCode string) *hostclient.Client {
		t.Helper()
		c, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
			ID:          "tok",
			LocalURL:    d.LocalURL() + "?room=" + mustRoutingToken(t, connectCode),
			ConnectCode: connectCode,
			IsLocal:     true,
		}, hostclient.ClientOptions{})
		if err != nil {
			t.Fatalf("dial token: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	assertForbid := func(c *hostclient.Client, method string, params any) {
		t.Helper()
		_, err := c.Request(ctx, method, params)
		var re *hostclient.RPCError
		if !errors.As(err, &re) || re.Code != "forbidden" {
			t.Fatalf("expected forbidden for %s, got %v", method, err)
		}
	}

	adminClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID: "local", LocalURL: d.LocalURL(), ConnectCode: d.StateSnapshot().ConnectCode, IsLocal: true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("dial admin: %v", err)
	}
	defer adminClient.Close()

	// 1. True readonly token blocks all mutations, exec, terminal control, and agent delegation.
	if _, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label: "ro", Role: daemon.RoleReadOnly, AllowedRoots: []string{allowedDir},
	}); err != nil {
		t.Fatalf("create readonly: %v", err)
	}
	roClient := dialToken(d.StateSnapshot().Tokens[0].ConnectCode)
	if _, err := roClient.Request(ctx, "file.stat", proto.FileStatParams{Path: filepath.Join(allowedDir, "hello.txt")}); err != nil {
		t.Fatalf("readonly file.stat allowed: %v", err)
	}
	assertForbid(roClient, "file.put", proto.FilePutParams{Path: filepath.Join(allowedDir, "x.txt"), DataBase64: base64.StdEncoding.EncodeToString([]byte("x")), Final: true})
	assertForbid(roClient, "host.exec", proto.HostExecParams{Argv: []string{"true"}, Cwd: allowedDir})
	assertForbid(roClient, "session.create", proto.SessionCreateParams{Kind: "shell", Cwd: allowedDir})
	assertForbid(roClient, "session.create", proto.SessionCreateParams{Kind: "tea", Cwd: allowedDir})
	assertForbid(roClient, "agent.ask", proto.AgentAskParams{Agent: "codex", Prompt: "hi", Cwd: allowedDir})

	// 2. Agent with --no-write and --no-agent allows exec+terminal but blocks file.put & agent.ask.
	no := false
	yes := true
	if _, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label: "exec-only", Role: daemon.RoleAgent, AllowedRoots: []string{allowedDir},
		AllowExec: true, AllowTerminal: &yes, AllowWrite: &no, AllowAgent: &no,
	}); err != nil {
		t.Fatalf("create exec-only: %v", err)
	}
	execClient := dialToken(d.StateSnapshot().Tokens[1].ConnectCode)
	assertForbid(execClient, "file.put", proto.FilePutParams{Path: filepath.Join(allowedDir, "x.txt"), DataBase64: base64.StdEncoding.EncodeToString([]byte("x")), Final: true})
	assertForbid(execClient, "agent.ask", proto.AgentAskParams{Agent: "codex", Prompt: "hi", Cwd: allowedDir})
	assertForbid(execClient, "session.create", proto.SessionCreateParams{Kind: "tea", Cwd: allowedDir})
	if _, err := execClient.Request(ctx, "session.create", proto.SessionCreateParams{Kind: "shell", Cwd: allowedDir}); err != nil {
		t.Fatalf("exec-only shell session.create: %v", err)
	}
	if _, err := execClient.Request(ctx, "session.kill", proto.SessionIDParams{SessionID: "hc:t9"}); err != nil {
		t.Fatalf("exec-only session.kill own terminal: %v", err)
	}

	// 3. Agent with allowAgent=true can call agent.ask inside allowedDir but NOT outsideDir.
	if _, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label: "agent-only", Role: daemon.RoleAgent, AllowedRoots: []string{allowedDir},
		AllowExec: false, AllowWrite: &no, AllowAgent: &yes,
	}); err != nil {
		t.Fatalf("create agent-only: %v", err)
	}
	agClient := dialToken(d.StateSnapshot().Tokens[2].ConnectCode)
	assertForbid(agClient, "agent.ask", proto.AgentAskParams{Agent: "codex", Prompt: "hi", Cwd: outsideDir})
	rawAsk, err := agClient.Request(ctx, "agent.ask", proto.AgentAskParams{Agent: "codex", Prompt: "review", Cwd: allowedDir})
	if err != nil {
		t.Fatalf("agent.ask inside allowedDir: %v", err)
	}
	var askRes proto.AgentAskResult
	if err := json.Unmarshal(rawAsk, &askRes); err != nil || askRes.Status != "settled" || askRes.SessionID != "stub-sess-1" || !strings.Contains(askRes.Reply, "reply:review@") {
		t.Fatalf("unexpected agent.ask result: %s", rawAsk)
	}
}

func TestDaemonSessionListFilteringRemoveAndOSC7501Status(t *testing.T) {
	dir := shortTempDir(t)
	workDir := filepath.Join(dir, "work")
	_ = os.MkdirAll(workDir, 0o700)
	exitZero := 0
	fakeHC := &fakeHCBackend{
		terms: []hcclient.Terminal{
			{
				Address: "live1",
				Title:   "codex",
				Cwd:     workDir,
				Cols:    100,
				Rows:    30,
				State:   "live",
				Status:  json.RawMessage(`{"state":"blocked","kind":"permission","app":"codex","msg":"Allow git push?"}`),
			},
			{
				Address:  "done1",
				Title:    "old-shell",
				Cwd:      workDir,
				Cols:     80,
				Rows:     24,
				State:    "finished",
				ExitCode: &exitZero,
			},
		},
	}
	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      fakeHC,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	adminClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID: "local", LocalURL: d.LocalURL(), ConnectCode: d.StateSnapshot().ConnectCode, IsLocal: true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("dial admin: %v", err)
	}
	defer adminClient.Close()

	// Wait briefly for initial subscribe snapshot.
	time.Sleep(50 * time.Millisecond)

	// 1. host.info distinguishes live terminalCount=1 vs finishedCount=1 and reports hcVersion.
	rawInfo, err := adminClient.Request(ctx, "host.info", nil)
	if err != nil {
		t.Fatalf("host.info: %v", err)
	}
	var info proto.HostInfo
	_ = json.Unmarshal(rawInfo, &info)
	if info.TerminalCount != 1 || info.FinishedCount != 1 || info.HCVersion != "0.1.23" {
		t.Fatalf("unexpected host.info counts/version: %+v", info)
	}

	// 2. Default sessions.list returns active-only with OSC 7501 HCStatus preserved.
	rawList, err := adminClient.Request(ctx, "sessions.list", nil)
	if err != nil {
		t.Fatalf("sessions.list: %v", err)
	}
	var activeList struct {
		Sessions []proto.SessionItem `json:"sessions"`
	}
	_ = json.Unmarshal(rawList, &activeList)
	if len(activeList.Sessions) != 1 || activeList.Sessions[0].ID != "hc:live1" {
		t.Fatalf("expected only active hc:live1, got %+v", activeList.Sessions)
	}
	s0 := activeList.Sessions[0]
	if s0.Status != "blocked" || s0.HCStatus == nil || s0.HCStatus.Kind != "permission" || s0.HCStatus.Msg != "Allow git push?" {
		t.Fatalf("expected OSC 7501 blocked(permission) status, got %+v", s0)
	}

	// 3. sessions.list({all:true}) returns both active and finished sessions.
	rawAll, err := adminClient.Request(ctx, "sessions.list", proto.SessionsListParams{All: true})
	if err != nil {
		t.Fatalf("sessions.list all: %v", err)
	}
	var allList struct {
		Sessions []proto.SessionItem `json:"sessions"`
	}
	_ = json.Unmarshal(rawAll, &allList)
	if len(allList.Sessions) != 2 {
		t.Fatalf("expected 2 sessions with all=true, got %+v", allList.Sessions)
	}

	// 4. session.rm removes finished terminal cleanly and blocks readonly tokens.
	if _, err := adminClient.Request(ctx, "token.create", proto.TokenCreateParams{
		Label: "ro-rm", Role: daemon.RoleReadOnly, AllowedRoots: []string{workDir},
	}); err != nil {
		t.Fatalf("create readonly: %v", err)
	}
	roCode := d.StateSnapshot().Tokens[0].ConnectCode
	roClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID: "ro", LocalURL: d.LocalURL() + "?room=" + mustRoutingToken(t, roCode), ConnectCode: roCode, IsLocal: true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("dial ro: %v", err)
	}
	defer roClient.Close()
	if _, err := roClient.Request(ctx, "session.rm", proto.SessionIDParams{SessionID: "hc:done1"}); err == nil {
		t.Fatalf("expected readonly session.rm to be forbidden")
	}

	if _, err := adminClient.Request(ctx, "session.rm", proto.SessionIDParams{SessionID: "hc:done1"}); err != nil {
		t.Fatalf("admin session.rm: %v", err)
	}
	rawAll2, _ := adminClient.Request(ctx, "sessions.list", proto.SessionsListParams{All: true})
	var allList2 struct {
		Sessions []proto.SessionItem `json:"sessions"`
	}
	_ = json.Unmarshal(rawAll2, &allList2)
	if len(allList2.Sessions) != 1 || allList2.Sessions[0].ID != "hc:live1" {
		t.Fatalf("expected hc:done1 removed after session.rm, got %+v", allList2.Sessions)
	}
}

type recordingHerdrHCBackend struct {
	fakeHCBackend
	runCh chan hcclient.RunParams
}

func (r *recordingHerdrHCBackend) RunTerminal(ctx context.Context, params hcclient.RunParams) (hcclient.Terminal, error) {
	term, err := r.fakeHCBackend.RunTerminal(ctx, params)
	if err == nil && r.runCh != nil {
		r.runCh <- params
	}
	return term, err
}

func TestDaemonRemoteTaskCreateCannotEnableOrWidenAgyWorktreeTrust(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary required for daemon worktree trust test")
	}
	rawDir := shortTempDir(t)
	dir, err := filepath.EvalSymlinks(rawDir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", rawDir, err)
	}
	repoDir := filepath.Join(dir, "owner-repo")
	worktreesDir := filepath.Join(dir, "worktrees")
	wtDir := filepath.Join(worktreesDir, "wt-1")
	otherDir := filepath.Join(worktreesDir, "unregistered")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q", repoDir)
	runGit("-C", repoDir, "-c", "user.name=tester", "-c", "user.email=tester@example.invalid", "commit", "-q", "--allow-empty", "-m", "init")
	runGit("-C", repoDir, "worktree", "add", "-q", wtDir, "-b", "feat-1")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. Default daemon (owner has NOT enrolled any repo): remote RPC extra fields MUST NOT inject --settings.
	disabledHC := &recordingHerdrHCBackend{runCh: make(chan hcclient.RunParams, 2)}
	dDisabled, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "disabled-daemon.json"),
		BridgeSockPath: filepath.Join(dir, "disabled-bridge.sock"),
		HCBackend:      disabledHC,
		AgentRegistry:  agents.NewRegistry(stubAgentAdapter{name: "agy"}),
	})
	if err != nil {
		t.Fatalf("daemon.New disabled: %v", err)
	}
	if err := dDisabled.Start(ctx); err != nil {
		t.Fatalf("daemon.Start disabled: %v", err)
	}
	defer dDisabled.Close()

	adminDisabled, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID: "local", LocalURL: dDisabled.LocalURL(), ConnectCode: dDisabled.StateSnapshot().ConnectCode, IsLocal: true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("dial disabled admin: %v", err)
	}
	defer adminDisabled.Close()
	time.Sleep(50 * time.Millisecond)

	// Send forged extra JSON fields via raw map to prove remote task requests cannot opt in or inject argv.
	if _, err := adminDisabled.Request(ctx, "task.create", map[string]any{
		"agent":                   "agy",
		"backend":                 proto.TaskBackendHerdr,
		"prompt":                  "remote attempt",
		"cwd":                     wtDir,
		"trustedWorkspaces":       []string{wtDir},
		"settings":                `{"trustedWorkspaces":["` + wtDir + `"]}`,
		"agyTrustedWorktreeRepos": []string{repoDir},
		"argv":                    []string{"agy", "--dangerously-skip-permissions"},
	}); err != nil {
		t.Fatalf("task.create disabled: %v", err)
	}
	select {
	case params := <-disabledHC.runCh:
		want := []string{"agy", "--prompt-interactive=remote attempt"}
		if !slices.Equal(params.Argv, want) {
			t.Fatalf("disabled daemon injected unexpected argv: got %#v want %#v", params.Argv, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for disabled RunTerminal")
	}

	// 2. Owner-enrolled daemon with scoped agent token limited to worktreesDir:
	//    - registered wtDir inside allowedRoots -> gets exact session-only --settings
	//    - unregistered otherDir inside allowedRoots -> NO --settings
	//    - owner repoDir outside allowedRoots -> still blocked with forbidden!
	enabledHC := &recordingHerdrHCBackend{runCh: make(chan hcclient.RunParams, 4)}
	dEnabled, err := daemon.New(daemon.Options{
		StatePath:               filepath.Join(dir, "enabled-daemon.json"),
		BridgeSockPath:          filepath.Join(dir, "enabled-bridge.sock"),
		HCBackend:               enabledHC,
		AgentRegistry:           agents.NewRegistry(stubAgentAdapter{name: "agy"}),
		AgyTrustedWorktreeRepos: []string{repoDir},
	})
	if err != nil {
		t.Fatalf("daemon.New enabled: %v", err)
	}
	if err := dEnabled.Start(ctx); err != nil {
		t.Fatalf("daemon.Start enabled: %v", err)
	}
	defer dEnabled.Close()

	adminEnabled, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID: "local", LocalURL: dEnabled.LocalURL(), ConnectCode: dEnabled.StateSnapshot().ConnectCode, IsLocal: true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("dial enabled admin: %v", err)
	}
	defer adminEnabled.Close()
	time.Sleep(50 * time.Millisecond)

	if _, err := adminEnabled.Request(ctx, "token.create", proto.TokenCreateParams{
		Label:        "wt-agent",
		Role:         daemon.RoleAgent,
		AllowedRoots: []string{worktreesDir},
	}); err != nil {
		t.Fatalf("token.create: %v", err)
	}
	agentCode := dEnabled.StateSnapshot().Tokens[0].ConnectCode
	agentClient, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "agent",
		LocalURL:    dEnabled.LocalURL() + "?room=" + mustRoutingToken(t, agentCode),
		ConnectCode: agentCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	defer agentClient.Close()

	// Scoped token targeting enrolled repo outside allowedRoots is STILL forbidden.
	_, err = agentClient.Request(ctx, "task.create", proto.TaskCreateParams{
		Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "outside", Cwd: repoDir,
	})
	var re *hostclient.RPCError
	if !errors.As(err, &re) || re.Code != "forbidden" {
		t.Fatalf("expected forbidden outside allowedRoots, got %v", err)
	}

	// Scoped token targeting registered linked worktree inside allowedRoots gets exact session-only trust.
	if _, err := agentClient.Request(ctx, "task.create", proto.TaskCreateParams{
		Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "trusted wt", Cwd: wtDir,
	}); err != nil {
		t.Fatalf("task.create wtDir: %v", err)
	}
	select {
	case params := <-enabledHC.runCh:
		wantSettings, _ := json.Marshal(map[string][]string{"trustedWorkspaces": {wtDir}})
		want := []string{"agy", "--settings", string(wantSettings), "--prompt-interactive=trusted wt"}
		if !slices.Equal(params.Argv, want) || params.Cwd != wtDir {
			t.Fatalf("unexpected trusted argv/cwd: argv=%#v cwd=%q wantArgv=%#v", params.Argv, params.Cwd, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for enabled wtDir RunTerminal")
	}

	// Scoped token targeting unregistered directory inside allowedRoots gets NO --settings.
	if _, err := agentClient.Request(ctx, "task.create", proto.TaskCreateParams{
		Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "unregistered dir", Cwd: otherDir,
	}); err != nil {
		t.Fatalf("task.create otherDir: %v", err)
	}
	select {
	case params := <-enabledHC.runCh:
		want := []string{"agy", "--prompt-interactive=unregistered dir"}
		if !slices.Equal(params.Argv, want) {
			t.Fatalf("unexpected argv for unregistered dir: got %#v want %#v", params.Argv, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for enabled otherDir RunTerminal")
	}
}
