package daemon_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

type customHCBackend struct {
	fakeHCBackend
	readFn func(ctx context.Context, p hcclient.ReadParams) (hcclient.ReadResult, error)
	waitFn func(ctx context.Context, p hcclient.WaitParams) (hcclient.WaitResult, error)
	execFn func(ctx context.Context, p hcclient.ExecParams) (hcclient.ExecResult, error)
}

func (c *customHCBackend) ReadTerminal(ctx context.Context, p hcclient.ReadParams) (hcclient.ReadResult, error) {
	if c.readFn != nil {
		return c.readFn(ctx, p)
	}
	return c.fakeHCBackend.ReadTerminal(ctx, p)
}

func (c *customHCBackend) WaitTerminal(ctx context.Context, p hcclient.WaitParams) (hcclient.WaitResult, error) {
	if c.waitFn != nil {
		return c.waitFn(ctx, p)
	}
	return c.fakeHCBackend.WaitTerminal(ctx, p)
}

func (c *customHCBackend) Exec(ctx context.Context, p hcclient.ExecParams) (hcclient.ExecResult, error) {
	if c.execFn != nil {
		return c.execFn(ctx, p)
	}
	return c.fakeHCBackend.Exec(ctx, p)
}

func TestDaemonTerminalRPCsTruncationDisableExecAndClientCancel(t *testing.T) {
	dir := shortTempDir(t)
	waitCanceled := make(chan struct{}, 1)

	hc := &customHCBackend{
		readFn: func(_ context.Context, _ hcclient.ReadParams) (hcclient.ReadResult, error) {
			// > 1 MiB heavy JSON-escaped multi-byte + ANSI ESC + HTML chars (6x expansion!)
			// to verify JSON-size-bounded UTF-8 tail truncation never triggers response_too_large.
			big := strings.Repeat("\x1b[31m<你>&\"好\n", 90000)
			return hcclient.ReadResult{Text: big, Complete: true, How: "history"}, nil
		},
		waitFn: func(ctx context.Context, _ hcclient.WaitParams) (hcclient.WaitResult, error) {
			<-ctx.Done()
			select {
			case waitCanceled <- struct{}{}:
			default:
			}
			return hcclient.WaitResult{}, ctx.Err()
		},
		execFn: func(_ context.Context, _ hcclient.ExecParams) (hcclient.ExecResult, error) {
			code := 0
			outRaw := make([]byte, 1200*1024)
			for i := range outRaw {
				outRaw[i] = 'A'
			}
			return hcclient.ExecResult{
				Code:   &code,
				Ms:     42,
				Stdout: base64.StdEncoding.EncodeToString(outRaw),
				Stderr: base64.StdEncoding.EncodeToString([]byte("warn\n")),
			}, nil
		},
	}

	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      hc,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	profile := hostclient.HostProfile{
		ID:          "local",
		Name:        "Local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}
	client, _, err := hostclient.DialOneShot(ctx, profile, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("DialOneShot: %v", err)
	}

	// 1. terminal.read truncates >1 MiB UTF-8 cleanly without hitting response_too_large.
	rawRead, err := client.Request(ctx, "terminal.read", proto.TerminalReadParams{SessionID: "hc:t1", Lines: 200})
	if err != nil {
		t.Fatalf("terminal.read: %v", err)
	}
	var readRes proto.TerminalReadResult
	if err := json.Unmarshal(rawRead, &readRes); err != nil {
		t.Fatalf("unmarshal read: %v", err)
	}
	if !readRes.Truncated || readRes.Complete || !utf8.ValidString(readRes.Text) || len(readRes.Text) > 1024*1024 {
		t.Fatalf("unexpected truncated read result: len=%d truncated=%v complete=%v validUTF8=%v",
			len(readRes.Text), readRes.Truncated, readRes.Complete, utf8.ValidString(readRes.Text))
	}

	// 2. host.exec truncates oversized output cleanly under 2 MiB E2E frame cap.
	rawExec, err := client.Request(ctx, "host.exec", proto.HostExecParams{Argv: []string{"echo", "big"}})
	if err != nil {
		t.Fatalf("host.exec: %v", err)
	}
	var execRes proto.HostExecResult
	if err := json.Unmarshal(rawExec, &execRes); err != nil {
		t.Fatalf("unmarshal exec: %v", err)
	}
	if !execRes.Truncated || execRes.ExitCode == nil || *execRes.ExitCode != 0 {
		t.Fatalf("unexpected exec result: truncated=%v code=%v", execRes.Truncated, execRes.ExitCode)
	}

	// 3. session.create supports shell with name + argv and rejects argv+line.
	if _, err := client.Request(ctx, "session.create", proto.SessionCreateParams{
		Kind: "shell",
		Name: "tests",
		Argv: []string{"go", "test", "./..."},
	}); err != nil {
		t.Fatalf("session.create shell argv: %v", err)
	}
	if _, err := client.Request(ctx, "session.create", proto.SessionCreateParams{
		Kind: "shell",
		Argv: []string{"echo"},
		Line: "echo hi",
	}); err == nil {
		t.Fatalf("expected error for mutually exclusive argv+line")
	}

	// 4. Client disconnect immediately cancels in-flight terminal.wait on daemon.
	go func() {
		_, _ = client.Request(ctx, "terminal.wait", proto.TerminalWaitParams{SessionID: "hc:t1", TimeoutSec: 60})
	}()
	time.Sleep(80 * time.Millisecond)
	_ = client.Close()
	select {
	case <-waitCanceled:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected client close to cancel in-flight terminal.wait")
	}

	// 5. DisableExec rejects host.exec with RPC code "disabled".
	dir2 := shortTempDir(t)
	d2, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir2, "daemon.json"),
		BridgeSockPath: filepath.Join(dir2, "bridge.sock"),
		HCBackend:      hc,
		DisableExec:    true,
	})
	if err != nil {
		t.Fatalf("daemon.New d2: %v", err)
	}
	if err := d2.Start(ctx); err != nil {
		t.Fatalf("daemon.Start d2: %v", err)
	}
	defer d2.Close()

	c2, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "local2",
		LocalURL:    d2.LocalURL(),
		ConnectCode: d2.StateSnapshot().ConnectCode,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("DialOneShot d2: %v", err)
	}
	defer c2.Close()
	_, err = c2.Request(ctx, "host.exec", proto.HostExecParams{Argv: []string{"echo", "hi"}})
	var rpcErr *hostclient.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != "disabled" {
		t.Fatalf("expected RPCError disabled, got %v", err)
	}
}

func TestDaemonAsyncTaskRPCsPolicyAndIsolation(t *testing.T) {
	dir := shortTempDir(t)
	binDir := filepath.Join(dir, "bin")
	workDir := filepath.Join(dir, "work")
	_ = os.MkdirAll(binDir, 0o755)
	_ = os.MkdirAll(workDir, 0o755)
	agyBin := filepath.Join(binDir, "agy")
	script := "#!/bin/sh\nset -eu\nsleep 0.25\necho \"progress step\" >&2\nprintf '{\"conversation_id\":\"conv-e2e\",\"status\":\"SUCCESS\",\"response\":\"async ok\"}\\n'\n"
	if err := os.WriteFile(agyBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	auditPath := filepath.Join(dir, "audit.jsonl")
	al, err := audit.NewFileLogger(auditPath, 1024*1024, 2)
	if err != nil {
		t.Fatalf("NewFileLogger: %v", err)
	}
	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      &fakeHCBackend{},
		AgentRegistry:  agents.DefaultRegistry("nonexistent-tea"),
		AuditLogger:    al,
		AuditLogPath:   auditPath,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	dial := func(code string, isPrimary bool) *hostclient.Client {
		t.Helper()
		prof := hostclient.HostProfile{
			ID:          "t",
			ConnectCode: code,
			IsLocal:     isPrimary,
		}
		if isPrimary {
			prof.LocalURL = d.LocalURL()
		} else {
			prof.LANURL = d.LocalURL()
		}
		c, _, err := hostclient.DialOneShot(ctx, prof, hostclient.ClientOptions{})
		if err != nil {
			t.Fatalf("DialOneShot: %v", err)
		}
		return c
	}

	admin := dial(d.StateSnapshot().ConnectCode, true)
	defer admin.Close()

	mintToken := func(label, role string) string {
		t.Helper()
		raw, err := admin.Request(ctx, "token.create", proto.TokenCreateParams{
			Label:        label,
			Role:         role,
			AllowedRoots: []string{workDir},
		})
		if err != nil {
			t.Fatalf("token.create %s: %v", label, err)
		}
		var res proto.TokenCreateResult
		_ = json.Unmarshal(raw, &res)
		for _, tok := range d.StateSnapshot().Tokens {
			if tok.ID == res.Token.ID {
				return tok.ConnectCode
			}
		}
		t.Fatalf("token %s missing from state", res.Token.ID)
		return ""
	}

	codeA := mintToken("agent-a", daemon.RoleAgent)
	codeB := mintToken("agent-b", daemon.RoleAgent)
	codeRO := mintToken("ro", daemon.RoleReadOnly)

	// 1. Agent A submits async task with secret-like prompt, then disconnects immediately!
	clientA1 := dial(codeA, false)
	rawCreate, err := clientA1.Request(ctx, "task.create", proto.TaskCreateParams{
		Agent:          "agy",
		Prompt:         "SUPER_SECRET_PROMPT_NEVER_AUDIT",
		Cwd:            workDir,
		TimeoutSec:     900,
		IdempotencyKey: "job-1",
	})
	if err != nil {
		t.Fatalf("task.create: %v", err)
	}
	var created proto.TaskCreateResult
	_ = json.Unmarshal(rawCreate, &created)
	_ = clientA1.Close()

	// 2. Agent A reconnects on a fresh client and waits for completion.
	clientA2 := dial(codeA, false)
	defer clientA2.Close()
	rawWait, err := clientA2.Request(ctx, "task.wait", proto.TaskWaitParams{
		TaskID:     created.Task.ID,
		TimeoutSec: 10,
	})
	if err != nil {
		t.Fatalf("task.wait after reconnect: %v", err)
	}
	var waited proto.TaskWaitResult
	_ = json.Unmarshal(rawWait, &waited)
	if !waited.Done || waited.Task.Status != proto.TaskStatusSucceeded || waited.Task.Reply != "async ok" {
		t.Fatalf("unexpected task.wait after reconnect: %+v", waited)
	}

	// 3. Agent B cannot see or inspect Agent A's task.
	clientB := dial(codeB, false)
	defer clientB.Close()
	if _, err := clientB.Request(ctx, "task.status", proto.TaskIDParams{TaskID: created.Task.ID}); err == nil {
		t.Fatalf("expected Agent B task.status on Agent A's task to fail")
	}

	// 4. Readonly token can read task.status & task.logs within AllowedRoots, but cannot create/cancel/prune.
	clientRO := dial(codeRO, false)
	defer clientRO.Close()
	if _, err := clientRO.Request(ctx, "task.status", proto.TaskIDParams{TaskID: created.Task.ID}); err != nil {
		t.Fatalf("expected readonly task.status in allowedRoots to succeed, got %v", err)
	}
	if _, err := clientRO.Request(ctx, "task.create", proto.TaskCreateParams{Agent: "agy", Prompt: "nope", Cwd: workDir}); err == nil {
		t.Fatalf("expected readonly task.create to be denied")
	}
	if _, err := clientRO.Request(ctx, "task.cancel", proto.TaskIDParams{TaskID: created.Task.ID}); err == nil {
		t.Fatalf("expected readonly task.cancel to be denied")
	}
	if _, err := clientRO.Request(ctx, "task.prune", proto.TaskPruneParams{}); err == nil {
		t.Fatalf("expected readonly task.prune to be denied")
	}

	// 5. P0-1 regression: root-restricted token CANNOT bypass AllowedRoots by passing non-tea agent + hc: sessionId with empty cwd.
	_, err = clientA2.Request(ctx, "task.create", proto.TaskCreateParams{
		Agent:     "agy",
		SessionID: "hc:t1",
		Prompt:    "attempt root bypass",
	})
	var rpcErr *hostclient.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != "forbidden" {
		t.Fatalf("expected forbidden for non-tea task.create with empty cwd and hc: sessionId, got %v", err)
	}

	// 6. Audit log must record task:agy and NEVER contain the prompt text.
	rawAudit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	if strings.Contains(string(rawAudit), "SUPER_SECRET_PROMPT_NEVER_AUDIT") {
		t.Fatalf("audit log leaked prompt text!")
	}
	if !strings.Contains(string(rawAudit), `"command":"task:agy"`) {
		t.Fatalf("expected redacted command task:agy in audit log, got %s", string(rawAudit))
	}
}

type eventedFakeHC struct {
	fakeHCBackend
	evCh chan hcclient.EventNotification
}

func newEventedFakeHC() *eventedFakeHC {
	return &eventedFakeHC{evCh: make(chan hcclient.EventNotification, 32)}
}

func (f *eventedFakeHC) Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error) {
	ch := make(chan hcclient.EventNotification, 32)
	go func() {
		defer close(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-f.evCh:
				select {
				case ch <- ev:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return nil, 1, ch, func() error { return nil }, nil
}

func (f *eventedFakeHC) RunTerminal(_ context.Context, params hcclient.RunParams) (hcclient.Terminal, error) {
	f.mu.Lock()
	f.lastRun = params
	t := hcclient.Terminal{
		Address: "t42",
		Title:   "agy",
		Cwd:     params.Cwd,
		Cols:    200,
		Rows:    120,
		State:   "live",
		Keep:    params.Keep,
		Labels:  params.Labels,
	}
	f.terms = append(f.terms, t)
	f.mu.Unlock()
	f.evCh <- hcclient.EventNotification{Kind: "created", Address: t.Address, Terminal: &t}
	return t, nil
}

func TestDaemonHerdrAgyTaskRPCsReconnectAndPolicyBoundary(t *testing.T) {
	dir := shortTempDir(t)
	binDir := filepath.Join(dir, "bin")
	workDir := filepath.Join(dir, "work")
	_ = os.MkdirAll(binDir, 0o755)
	_ = os.MkdirAll(workDir, 0o755)
	if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte("#!/bin/sh\ntrue\n"), 0o755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	hc := newEventedFakeHC()
	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      hc,
		AgentRegistry:  agents.DefaultRegistry("nonexistent-tea"),
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	dial := func(code string, isPrimary bool) *hostclient.Client {
		t.Helper()
		prof := hostclient.HostProfile{ID: "t", ConnectCode: code, IsLocal: isPrimary}
		if isPrimary {
			prof.LocalURL = d.LocalURL()
		} else {
			prof.LANURL = d.LocalURL()
		}
		c, _, err := hostclient.DialOneShot(ctx, prof, hostclient.ClientOptions{})
		if err != nil {
			t.Fatalf("DialOneShot: %v", err)
		}
		return c
	}

	admin := dial(d.StateSnapshot().ConnectCode, true)
	defer admin.Close()
	time.Sleep(50 * time.Millisecond)

	// 1. host.info advertises herdr + cli-json backends for agy when hc is online.
	rawInfo, err := admin.Request(ctx, "host.info", nil)
	if err != nil {
		t.Fatalf("host.info: %v", err)
	}
	if !strings.Contains(string(rawInfo), `"name":"agy"`) || !strings.Contains(string(rawInfo), `"herdr"`) {
		t.Fatalf("expected agy herdr backend advertised in host.info, got %s", rawInfo)
	}

	// 2. Mint a scoped agent token with allowAgent=true, allowTerminal=false, allowApprove=false, allowedRoots=[workDir].
	yes, no := true, false
	rawTok, err := admin.Request(ctx, "token.create", proto.TokenCreateParams{
		Label: "herdr-agent", Role: daemon.RoleAgent, AllowedRoots: []string{workDir},
		AllowExec: false, AllowTerminal: &no, AllowAgent: &yes, AllowApprove: false,
	})
	if err != nil {
		t.Fatalf("token.create: %v", err)
	}
	var tokRes proto.TokenCreateResult
	_ = json.Unmarshal(rawTok, &tokRes)
	var agentCode string
	for _, tok := range d.StateSnapshot().Tokens {
		if tok.ID == tokRes.Token.ID {
			agentCode = tok.ConnectCode
		}
	}

	c1 := dial(agentCode, false)
	rawCreate, err := c1.Request(ctx, "task.create", proto.TaskCreateParams{
		Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "inspect repo",
		Cwd: workDir, IdempotencyKey: "herdr-e2e-1", TimeoutSec: 120,
	})
	if err != nil {
		t.Fatalf("task.create herdr agy: %v", err)
	}
	var created proto.TaskCreateResult
	_ = json.Unmarshal(rawCreate, &created)
	_ = c1.Close()

	// 3. Reconnect on fresh client with same idempotencyKey -> deduplicated, same hcTerminalId, zero duplicate terminals.
	c2 := dial(agentCode, false)
	defer c2.Close()
	for range 40 {
		rawSt, _ := c2.Request(ctx, "task.status", proto.TaskIDParams{TaskID: created.Task.ID})
		var st proto.TaskDetail
		if json.Unmarshal(rawSt, &st) == nil && st.HCTerminalID == "t42" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	rawDup, err := c2.Request(ctx, "task.create", proto.TaskCreateParams{
		Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "inspect repo",
		Cwd: workDir, IdempotencyKey: "herdr-e2e-1", TimeoutSec: 120,
	})
	if err != nil {
		t.Fatalf("dedup task.create: %v", err)
	}
	var dup proto.TaskCreateResult
	_ = json.Unmarshal(rawDup, &dup)
	if !dup.Deduplicated || dup.Task.ID != created.Task.ID || dup.Task.HCTerminalID != "t42" || dup.Task.Backend != proto.TaskBackendHerdr {
		t.Fatalf("unexpected dedup task: %+v", dup)
	}

	// 4. OSC 7501 blocked -> task.wait returns pending_interaction; agent token STILL cannot bypass terminal/approve gates!
	hc.evCh <- hcclient.EventNotification{
		Kind: "status", Address: "t42",
		Data: json.RawMessage(`{"reported":true,"status":{"app":"agy","kind":"permission","msg":"Trust folder?","state":"blocked","title":"Workspace trust"},"status_ms":1001}`),
	}
	rawWait1, err := c2.Request(ctx, "task.wait", proto.TaskWaitParams{TaskID: created.Task.ID, TimeoutSec: 5})
	if err != nil {
		t.Fatalf("task.wait blocked: %v", err)
	}
	var w1 proto.TaskWaitResult
	_ = json.Unmarshal(rawWait1, &w1)
	if w1.Done || w1.Task.Status != proto.TaskStatusPendingInteraction || w1.Task.HCTerminalID != "t42" || w1.Task.ApprovalSupported {
		t.Fatalf("unexpected blocked wait result: %+v", w1)
	}

	for _, check := range []struct {
		method string
		params any
	}{
		{"terminal.send", proto.TerminalSendParams{SessionID: "hc:t42", Text: "y", Force: true}},
		{"terminal.keys", proto.TerminalKeysParams{SessionID: "hc:t42", Keys: []string{"enter"}}},
		{"interaction.respond", proto.InteractionRespondParams{SessionID: "hc:t42", RequestID: "fake", Response: json.RawMessage(`{"kind":"approved"}`)}},
	} {
		_, err := c2.Request(ctx, check.method, check.params)
		var rpcErr *hostclient.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != "forbidden" {
			t.Fatalf("expected forbidden for %s under allowTerminal=false/allowApprove=false, got %v", check.method, err)
		}
	}

	// 5. Human confirms in Herdr -> working -> done -> task.wait returns succeeded!
	hc.evCh <- hcclient.EventNotification{
		Kind: "status", Address: "t42",
		Data: json.RawMessage(`{"reported":true,"status":{"app":"agy","msg":"Inspecting","state":"working","title":"Inspect"},"status_ms":1002}`),
	}
	for range 50 {
		rawSt, _ := c2.Request(ctx, "task.status", proto.TaskIDParams{TaskID: created.Task.ID})
		var st proto.TaskDetail
		if json.Unmarshal(rawSt, &st) == nil && st.Status == proto.TaskStatusRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	hc.evCh <- hcclient.EventNotification{
		Kind: "status", Address: "t42",
		Data: json.RawMessage(`{"reported":true,"status":{"app":"agy","msg":"Repo clean","state":"done","title":"Inspect"},"status_ms":1003}`),
	}
	rawWait2, err := c2.Request(ctx, "task.wait", proto.TaskWaitParams{TaskID: created.Task.ID, TimeoutSec: 5})
	if err != nil {
		t.Fatalf("task.wait done: %v", err)
	}
	var w2 proto.TaskWaitResult
	_ = json.Unmarshal(rawWait2, &w2)
	if !w2.Done || w2.Task.Status != proto.TaskStatusSucceeded || w2.Task.Reply != "Repo clean" || w2.Task.HCTerminalID != "t42" {
		t.Fatalf("unexpected done wait result: %+v", w2)
	}
}
