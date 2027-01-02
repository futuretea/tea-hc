package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

type fakeHerdrHost struct {
	mu          sync.Mutex
	available   bool
	nextID      int
	runs        []hcclient.RunParams
	interrupted []string
	killed      []string
	intOutcome  string
	onCreate    func(term hcclient.Terminal, params hcclient.RunParams)
}

func (f *fakeHerdrHost) HerdrAvailable() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.available
}

func (f *fakeHerdrHost) CreateHerdrTerminal(_ context.Context, params hcclient.RunParams, _ string) (hcclient.Terminal, error) {
	f.mu.Lock()
	f.nextID++
	addr := "t" + string(rune('0'+f.nextID))
	f.runs = append(f.runs, params)
	cb := f.onCreate
	f.mu.Unlock()
	term := hcclient.Terminal{
		Address: addr,
		Cwd:     params.Cwd,
		State:   "live",
		Keep:    params.Keep,
		Labels:  params.Labels,
	}
	if cb != nil {
		go cb(term, params)
	}
	return term, nil
}

func (f *fakeHerdrHost) InterruptHerdrTerminal(_ context.Context, addr string) (hcclient.InterruptResult, error) {
	f.mu.Lock()
	f.interrupted = append(f.interrupted, addr)
	outcome := f.intOutcome
	f.mu.Unlock()
	if outcome == "" {
		outcome = "still_working"
	}
	return hcclient.InterruptResult{Key: "esc", Outcome: outcome}, nil
}

func (f *fakeHerdrHost) KillHerdrTerminal(_ context.Context, addr string, _ bool) error {
	f.mu.Lock()
	f.killed = append(f.killed, addr)
	f.mu.Unlock()
	return nil
}

func emitHerdrStatus(mgr *Manager, addr string, turn uint64, st hcclient.HCStatus) {
	emitHerdrTerminalStatus(mgr, hcclient.Terminal{Address: addr, State: "live"}, turn, st)
}

func emitHerdrTerminalStatus(mgr *Manager, term hcclient.Terminal, turn uint64, st hcclient.HCStatus) {
	rawStatus, _ := json.Marshal(st)
	nowMs := uint64(time.Now().UnixMilli())
	term.Reported = true
	term.Status = rawStatus
	term.StatusMs = &nowMs
	term.Turn = turn
	mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "status", Address: term.Address}, term, true)
}

func TestHerdrAgyLifecycleBlockedResumeAndIdentities(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	workDir := filepath.Join(dir, "work")
	_ = os.MkdirAll(binDir, 0o755)
	_ = os.MkdirAll(workDir, 0o755)
	reg := newTestRegistryWithBin(t, binDir, `printf '{"conversation_id":"conv-cli","status":"SUCCESS","response":"cli ok"}\n'`, "")

	host := &fakeHerdrHost{available: true}
	var mgr *Manager
	createdCh := make(chan hcclient.Terminal, 2)
	host.onCreate = func(term hcclient.Terminal, _ hcclient.RunParams) {
		createdCh <- term
	}
	var err error
	mgr, err = NewManager(Config{Dir: filepath.Join(dir, "tasks"), Registry: reg, HerdrHost: host})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	scope := AccessScope{Role: "admin", TokenID: "primary"}
	created, err := mgr.Create("primary", proto.TaskCreateParams{
		Agent:          "agy",
		Backend:        proto.TaskBackendHerdr,
		Prompt:         "fix auth bug",
		Cwd:            workDir,
		SessionID:      "conv-orig-7",
		Model:          "flash",
		IdempotencyKey: "herdr-k1",
		TimeoutSec:     60,
	})
	if err != nil {
		t.Fatalf("Create herdr agy: %v", err)
	}
	if created.Task.Backend != proto.TaskBackendHerdr || created.Task.Protocol != protocolHCOSC7501 || created.Task.ApprovalSupported {
		t.Fatalf("unexpected task metadata: %+v", created.Task)
	}
	if created.Task.NativeSessionID != "conv-orig-7" {
		t.Fatalf("expected nativeSessionId conv-orig-7, got %+v", created.Task)
	}

	term := <-createdCh
	// Wait briefly until bindHerdrTerminal persists hcTerminalId.
	var detail proto.TaskDetail
	for range 40 {
		detail, _ = mgr.Get(created.Task.ID, scope)
		if detail.HCTerminalID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if detail.HCTerminalID != term.Address {
		t.Fatalf("expected hcTerminalId %q, got %+v", term.Address, detail)
	}

	// Verify launched argv never bypasses permissions and carries task labels.
	host.mu.Lock()
	runParams := host.runs[0]
	host.mu.Unlock()
	if !slices.Equal(runParams.Argv, []string{"agy", "--conversation", "conv-orig-7", "--model", "flash", "--prompt-interactive=fix auth bug"}) {
		t.Fatalf("unexpected herdr agy argv: %#v", runParams.Argv)
	}
	if runParams.Labels["tea_hc.task_id"] != created.Task.ID || runParams.Labels["tea_hc.agent"] != "agy" || !runParams.NoParent || !runParams.NoNotify {
		t.Fatalf("unexpected herdr run params: %+v", runParams)
	}

	// Idempotent reconnect returns same task and hcTerminalId without spawning a second terminal.
	dup, err := mgr.Create("primary", proto.TaskCreateParams{
		Agent:          "agy",
		Backend:        proto.TaskBackendHerdr,
		Prompt:         "fix auth bug",
		Cwd:            workDir,
		SessionID:      "conv-orig-7",
		Model:          "flash",
		IdempotencyKey: "herdr-k1",
		TimeoutSec:     60,
	})
	if err != nil || !dup.Deduplicated || dup.Task.ID != created.Task.ID || dup.Task.HCTerminalID != term.Address {
		t.Fatalf("expected deduplicated herdr task, got dup=%+v err=%v", dup, err)
	}
	host.mu.Lock()
	runCount := len(host.runs)
	host.mu.Unlock()
	if runCount != 1 {
		t.Fatalf("expected exactly 1 terminal launch, got %d", runCount)
	}

	// Conflicting backend on same idempotencyKey fails with ErrConflict.
	if _, err := mgr.Create("primary", proto.TaskCreateParams{
		Agent:          "agy",
		Backend:        proto.TaskBackendCLIJSON,
		Prompt:         "fix auth bug",
		Cwd:            workDir,
		SessionID:      "conv-orig-7",
		Model:          "flash",
		IdempotencyKey: "herdr-k1",
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for backend mismatch on idempotencyKey, got %v", err)
	}

	// Title changes and startup idle MUST NOT complete the task.
	mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "title", Address: term.Address}, hcclient.Terminal{Address: term.Address, Title: "Done!"}, true)
	emitHerdrStatus(mgr, term.Address, 0, hcclient.HCStatus{State: "idle", App: "agy", Title: "boot"})
	if cur, _ := mgr.Get(created.Task.ID, scope); cur.Status != proto.TaskStatusRunning {
		t.Fatalf("startup idle/title must keep task running, got %+v", cur)
	}

	// A different terminal bearing the same mutable label must not settle the bound task.
	foreign := term
	foreign.Address = "t999"
	foreign.Reported = true
	foreign.Turn = 1
	foreign.Status, _ = json.Marshal(hcclient.HCStatus{State: "done", App: "agy", Msg: "foreign reply"})
	mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "status", Address: foreign.Address}, foreign, true)
	if cur, _ := mgr.Get(created.Task.ID, scope); cur.Status != proto.TaskStatusRunning {
		t.Fatalf("foreign terminal with duplicate task label settled task: status=%s terminal=%s reply=%q", cur.Status, cur.HCTerminalID, cur.Reply)
	}

	// Workspace trust prompt via OSC 7501 blocked -> pending_interaction with structured payload and NO fake requestId.
	emitHerdrStatus(mgr, term.Address, 0, hcclient.HCStatus{
		State: "blocked", Kind: "permission", App: "agy", Title: "Workspace trust", Msg: "Trust this folder?",
	})
	wBlocked, err := mgr.Wait(context.Background(), created.Task.ID, scope, 2*time.Second)
	if err != nil || wBlocked.Done || wBlocked.Task.Status != proto.TaskStatusPendingInteraction {
		t.Fatalf("expected pending_interaction on OSC 7501 blocked, got %+v err=%v", wBlocked, err)
	}
	if wBlocked.Task.PendingRequestID != "" || wBlocked.Task.ApprovalSupported {
		t.Fatalf("herdr OSC 7501 blocked must not fake requestId or approvalSupported: %+v", wBlocked.Task)
	}
	if !strings.Contains(string(wBlocked.Task.PendingInteraction), `"source":"hc-osc7501"`) ||
		!strings.Contains(string(wBlocked.Task.PendingInteraction), `"hcTerminalId":"`+term.Address+`"`) ||
		!strings.Contains(string(wBlocked.Task.PendingInteraction), `"terminalSessionId":"hc:`+term.Address+`"`) ||
		strings.Contains(string(wBlocked.Task.PendingInteraction), `"sessionId"`) ||
		!strings.Contains(string(wBlocked.Task.PendingInteraction), `"kind":"permission"`) {
		t.Fatalf("unexpected pendingInteraction payload: %s", wBlocked.Task.PendingInteraction)
	}

	// After human confirms trust, agy briefly reports idle (before working), then working, then done.
	emitHerdrStatus(mgr, term.Address, 0, hcclient.HCStatus{State: "idle", App: "agy", Title: "ready"})
	if cur, _ := mgr.Get(created.Task.ID, scope); cur.Status != proto.TaskStatusRunning {
		t.Fatalf("post-trust startup idle must return to running, got %+v", cur)
	}
	emitHerdrStatus(mgr, term.Address, 0, hcclient.HCStatus{State: "working", App: "agy", Title: "Fix auth", Msg: "Running tests"})
	// Real interactive Agy may report idle immediately before its structured done signal.
	emitHerdrStatus(mgr, term.Address, 0, hcclient.HCStatus{State: "idle", App: "agy"})
	if cur, _ := mgr.Get(created.Task.ID, scope); cur.Status != proto.TaskStatusRunning {
		t.Fatalf("transient idle after working must not settle task before done: status=%s error=%q", cur.Status, cur.Error)
	}
	emitHerdrStatus(mgr, term.Address, 1, hcclient.HCStatus{State: "done", App: "agy", Title: "Fix auth", Msg: "All 42 checks passed"})

	wDone, err := mgr.Wait(context.Background(), created.Task.ID, scope, 2*time.Second)
	if err != nil || !wDone.Done || wDone.Task.Status != proto.TaskStatusSucceeded {
		t.Fatalf("expected succeeded after verified working->done, got %+v err=%v", wDone, err)
	}
	if wDone.Task.Reply != "All 42 checks passed" || wDone.Task.HCTerminalID != term.Address || wDone.Task.NativeSessionID != "conv-orig-7" {
		t.Fatalf("unexpected final herdr task detail: %+v", wDone.Task)
	}
	if !wDone.Task.Keep {
		t.Fatalf("expected herdr terminal kept alive after done for human observation/takeover")
	}

	// Fresh task (no --session) must NOT conflate hcTerminalId with nativeSessionId/sessionId.
	fresh, err := mgr.Create("primary", proto.TaskCreateParams{
		Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "fresh task", Cwd: workDir, TimeoutSec: 60,
	})
	if err != nil {
		t.Fatalf("Create fresh herdr agy: %v", err)
	}
	t2 := <-createdCh
	// The create callback may precede the authoritative RPC return. Preserve
	// the terminal labels as the real daemon projection does, so pre-bind
	// events can be buffered and replayed only after the address is confirmed.
	emitHerdrTerminalStatus(mgr, t2, 0, hcclient.HCStatus{State: "working", App: "agy"})
	emitHerdrTerminalStatus(mgr, t2, 1, hcclient.HCStatus{State: "done", App: "agy", Msg: "fresh done"})
	wFresh, err := mgr.Wait(context.Background(), fresh.Task.ID, scope, 2*time.Second)
	if err != nil || wFresh.Task.Status != proto.TaskStatusSucceeded {
		t.Fatalf("fresh herdr task failed: %+v err=%v", wFresh, err)
	}
	if wFresh.Task.HCTerminalID != t2.Address || wFresh.Task.NativeSessionID != "" || wFresh.Task.SessionID != "" {
		t.Fatalf("fresh herdr task must keep hcTerminalId distinct from empty nativeSessionId: %+v", wFresh.Task)
	}
}

func TestHerdrAgyFailClosedSignals(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	reg := newTestRegistryWithBin(t, binDir, `true`, "")

	cases := []struct {
		name       string
		timeoutSec float64
		drive      func(mgr *Manager, addr string)
		wantStatus string
		wantErrSub string
	}{
		{
			name: "exit-0-without-7501-fails",
			drive: func(mgr *Manager, addr string) {
				code := 0
				mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "finished", Address: addr}, hcclient.Terminal{Address: addr, State: "finished", ExitCode: &code}, true)
			},
			wantStatus: proto.TaskStatusFailed,
			wantErrSub: "without reporting any structured OSC 7501",
		},
		{
			name: "working-then-exit-0-without-done-fails",
			drive: func(mgr *Manager, addr string) {
				emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "working", App: "agy"})
				code := 0
				mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "finished", Address: addr}, hcclient.Terminal{Address: addr, State: "finished", ExitCode: &code}, true)
			},
			wantStatus: proto.TaskStatusFailed,
			wantErrSub: "without reporting structured done",
		},
		{
			name:       "working-then-idle-without-done-times-out",
			timeoutSec: 1,
			drive: func(mgr *Manager, addr string) {
				emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "working", App: "agy"})
				emitHerdrStatus(mgr, addr, 1, hcclient.HCStatus{State: "idle", App: "agy"})
			},
			wantStatus: proto.TaskStatusTimedOut,
			wantErrSub: "returned to idle without reporting structured osc 7501 done",
		},
		{
			name: "working-then-idle-then-exit-0-fails",
			drive: func(mgr *Manager, addr string) {
				emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "working", App: "agy"})
				emitHerdrStatus(mgr, addr, 1, hcclient.HCStatus{State: "idle", App: "agy"})
				code := 0
				mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "finished", Address: addr}, hcclient.Terminal{Address: addr, State: "finished", ExitCode: &code}, true)
			},
			wantStatus: proto.TaskStatusFailed,
			wantErrSub: "after returning to idle without reporting structured done",
		},
		{
			name: "working-then-idle-then-error-fails",
			drive: func(mgr *Manager, addr string) {
				emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "working", App: "agy"})
				emitHerdrStatus(mgr, addr, 1, hcclient.HCStatus{State: "idle", App: "agy"})
				emitHerdrStatus(mgr, addr, 1, hcclient.HCStatus{State: "error", App: "agy", Msg: "backend rejected request"})
			},
			wantStatus: proto.TaskStatusFailed,
			wantErrSub: "backend rejected request",
		},
		{
			name: "working-then-idle-then-lost-fails",
			drive: func(mgr *Manager, addr string) {
				emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "working", App: "agy"})
				emitHerdrStatus(mgr, addr, 1, hcclient.HCStatus{State: "idle", App: "agy"})
				mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "lost", Address: addr}, hcclient.Terminal{Address: addr, State: "lost"}, true)
			},
			wantStatus: proto.TaskStatusFailed,
			wantErrSub: "was lost before reporting structured done",
		},
		{
			name: "osc7501-error-fails",
			drive: func(mgr *Manager, addr string) {
				emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "working", App: "agy"})
				emitHerdrStatus(mgr, addr, 1, hcclient.HCStatus{State: "error", App: "agy", Msg: "quota exceeded"})
			},
			wantStatus: proto.TaskStatusFailed,
			wantErrSub: "quota exceeded",
		},
		{
			name:       "stale-done-without-working-and-silence-times-out",
			timeoutSec: 1,
			drive: func(mgr *Manager, addr string) {
				emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "done", App: "agy", Msg: "stale"})
				mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "title", Address: addr}, hcclient.Terminal{Address: addr, Title: "completed"}, true)
			},
			wantStatus: proto.TaskStatusTimedOut,
			wantErrSub: "timed out",
		},
		{
			name: "snapshot-missing-terminal-fails",
			drive: func(mgr *Manager, addr string) {
				emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "working", App: "agy"})
				mgr.OnHerdrSnapshot(nil)
			},
			wantStatus: proto.TaskStatusFailed,
			wantErrSub: "without reporting structured done",
		},
	}

	scope := AccessScope{Role: "admin", TokenID: "primary"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := &fakeHerdrHost{available: true}
			createdCh := make(chan string, 1)
			host.onCreate = func(term hcclient.Terminal, _ hcclient.RunParams) {
				createdCh <- term.Address
			}
			mgr, err := NewManager(Config{Dir: filepath.Join(dir, "tasks-"+tc.name), Registry: reg, HerdrHost: host})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			defer mgr.Close()

			to := tc.timeoutSec
			if to == 0 {
				to = 10
			}
			c, err := mgr.Create("primary", proto.TaskCreateParams{
				Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: tc.name, TimeoutSec: to,
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			addr := <-createdCh
			for range 40 {
				if d, _ := mgr.Get(c.Task.ID, scope); d.HCTerminalID != "" {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			tc.drive(mgr, addr)
			if tc.wantStatus == proto.TaskStatusTimedOut {
				if cur, _ := mgr.Get(c.Task.ID, scope); cur.Status != proto.TaskStatusRunning {
					t.Fatalf("expected task to remain running before timeout, got status=%q err=%q", cur.Status, cur.Error)
				}
			}
			w, err := mgr.Wait(context.Background(), c.Task.ID, scope, 4*time.Second)
			if err != nil {
				t.Fatalf("Wait: %v", err)
			}
			if !w.Done || w.Task.Status != tc.wantStatus {
				t.Fatalf("got status=%q (done=%v err=%q), want %q", w.Task.Status, w.Done, w.Task.Error, tc.wantStatus)
			}
			if !strings.Contains(strings.ToLower(w.Task.Error), strings.ToLower(tc.wantErrSub)) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErrSub, w.Task.Error)
			}
			if !strings.Contains(w.Task.Error, "hc:"+addr) && tc.wantStatus == proto.TaskStatusTimedOut {
				t.Fatalf("expected timeout error to reference Herdr terminal hc:%s, got %q", addr, w.Task.Error)
			}
		})
	}
}

func TestHerdrAgyTransientIdleStateMachine(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	reg := newTestRegistryWithBin(t, binDir, `true`, "")
	scope := AccessScope{Role: "admin", TokenID: "primary"}

	// 1. working -> blocked -> idle resumes to running, ignores foreign duplicate-label done, then authoritative done succeeds.
	t.Run("working-blocked-idle-resume-and-foreign-isolation", func(t *testing.T) {
		host := &fakeHerdrHost{available: true}
		createdCh := make(chan hcclient.Terminal, 1)
		host.onCreate = func(term hcclient.Terminal, _ hcclient.RunParams) { createdCh <- term }
		mgr, err := NewManager(Config{Dir: filepath.Join(dir, "t-resume"), Registry: reg, HerdrHost: host})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()

		c, err := mgr.Create("primary", proto.TaskCreateParams{
			Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "resume after idle", TimeoutSec: 15,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		term := <-createdCh
		for range 40 {
			if d, _ := mgr.Get(c.Task.ID, scope); d.HCTerminalID != "" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		emitHerdrStatus(mgr, term.Address, 0, hcclient.HCStatus{State: "working", App: "agy", Msg: "step 1"})
		emitHerdrStatus(mgr, term.Address, 0, hcclient.HCStatus{State: "blocked", Kind: "permission", App: "agy", Msg: "allow write?"})
		wBlocked, err := mgr.Wait(context.Background(), c.Task.ID, scope, 2*time.Second)
		if err != nil || wBlocked.Done || wBlocked.Task.Status != proto.TaskStatusPendingInteraction {
			t.Fatalf("expected pending_interaction after working->blocked, got %+v err=%v", wBlocked, err)
		}

		// Resolving the prompt may emit idle before done (or working); task must resume running, never fail or succeed early.
		emitHerdrStatus(mgr, term.Address, 0, hcclient.HCStatus{State: "idle", App: "agy"})
		cur, err := mgr.Get(c.Task.ID, scope)
		if err != nil || cur.Status != proto.TaskStatusRunning || cur.PendingDetail != "" || len(cur.PendingInteraction) != 0 {
			t.Fatalf("post-working blocked->idle must resume running and clear pending interaction, got %+v err=%v", cur, err)
		}

		// Foreign terminal carrying duplicate task label must not settle while awaiting done after idle.
		foreign := term
		foreign.Address = "t999"
		foreign.Reported = true
		foreign.Turn = 1
		foreign.Status, _ = json.Marshal(hcclient.HCStatus{State: "done", App: "agy", Msg: "foreign spoof"})
		mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "status", Address: foreign.Address}, foreign, true)
		if cur, _ := mgr.Get(c.Task.ID, scope); cur.Status != proto.TaskStatusRunning {
			t.Fatalf("foreign done after idle must be ignored, got %+v", cur)
		}

		// Authoritative done delivered via snapshot reconciliation still succeeds with exact reply.
		rawDone, _ := json.Marshal(hcclient.HCStatus{State: "done", App: "agy", Msg: "synthetic-ok-line"})
		mgr.OnHerdrSnapshot([]hcclient.Terminal{{
			Address:  term.Address,
			State:    "live",
			Reported: true,
			Turn:     1,
			Status:   rawDone,
			Labels:   term.Labels,
		}})
		wDone, err := mgr.Wait(context.Background(), c.Task.ID, scope, 2*time.Second)
		if err != nil || !wDone.Done || wDone.Task.Status != proto.TaskStatusSucceeded || wDone.Task.Reply != "synthetic-ok-line" {
			t.Fatalf("expected authoritative done via snapshot after idle to succeed, got %+v err=%v", wDone, err)
		}
	})

	// 2. working -> idle remains cancelable and stops the bound Herdr terminal cleanly.
	t.Run("working-idle-then-cancel", func(t *testing.T) {
		host := &fakeHerdrHost{available: true}
		createdCh := make(chan string, 1)
		host.onCreate = func(term hcclient.Terminal, _ hcclient.RunParams) { createdCh <- term.Address }
		mgr, err := NewManager(Config{Dir: filepath.Join(dir, "t-cancel"), Registry: reg, HerdrHost: host})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()

		c, err := mgr.Create("primary", proto.TaskCreateParams{
			Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "cancel after idle", TimeoutSec: 30,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		addr := <-createdCh
		for range 40 {
			if d, _ := mgr.Get(c.Task.ID, scope); d.HCTerminalID != "" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "working", App: "agy"})
		emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "idle", App: "agy"})
		if cur, _ := mgr.Get(c.Task.ID, scope); cur.Status != proto.TaskStatusRunning {
			t.Fatalf("expected running after working->idle before cancel, got %+v", cur)
		}
		canceled, err := mgr.Cancel(context.Background(), c.Task.ID, scope)
		if err != nil || canceled.Status != proto.TaskStatusCanceled {
			t.Fatalf("Cancel after working->idle failed: sum=%+v err=%v", canceled, err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			host.mu.Lock()
			stopped := slices.Contains(host.interrupted, addr) && slices.Contains(host.killed, addr)
			host.mu.Unlock()
			if stopped {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		host.mu.Lock()
		defer host.mu.Unlock()
		t.Fatalf("expected interrupt+kill on cancel after idle for %s, got interrupted=%v killed=%v", addr, host.interrupted, host.killed)
	})
}

func TestHerdrAgyCancelRestartAndExplicitCLIJSON(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	tasksDir := filepath.Join(dir, "tasks")
	_ = os.MkdirAll(binDir, 0o755)
	reg := newTestRegistryWithBin(t, binDir, `printf '{"conversation_id":"conv-headless","status":"SUCCESS","response":"headless ok"}\n'`, `true`)

	host := &fakeHerdrHost{available: true}
	createdCh := make(chan string, 4)
	host.onCreate = func(term hcclient.Terminal, _ hcclient.RunParams) {
		createdCh <- term.Address
	}
	mgr1, err := NewManager(Config{Dir: tasksDir, Registry: reg, HerdrHost: host})
	if err != nil {
		t.Fatalf("NewManager 1: %v", err)
	}
	scope := AccessScope{Role: "admin", TokenID: "primary"}

	// 1. Explicit backend=cli-json still runs headless even when Herdr is online.
	cliTask, err := mgr1.Create("primary", proto.TaskCreateParams{
		Agent: "agy", Backend: proto.TaskBackendCLIJSON, Prompt: "headless check", TimeoutSec: 30,
	})
	if err != nil {
		t.Fatalf("Create cli-json: %v", err)
	}
	wCLI, err := mgr1.Wait(context.Background(), cliTask.Task.ID, scope, 10*time.Second)
	if err != nil || wCLI.Task.Status != proto.TaskStatusSucceeded || wCLI.Task.Backend != proto.TaskBackendCLIJSON || wCLI.Task.NativeSessionID != "conv-headless" || wCLI.Task.HCTerminalID != "" {
		t.Fatalf("unexpected explicit cli-json result: %+v err=%v", wCLI, err)
	}

	// 2. Unsupported backend=herdr for codex fails clearly; auto+herdr picks agy.
	if _, err := mgr1.Create("primary", proto.TaskCreateParams{Agent: "codex", Backend: proto.TaskBackendHerdr, Prompt: "hi"}); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("expected ErrInvalidParams for codex+herdr, got %v", err)
	}

	// 3. Cancel stops Herdr terminal (interrupt + kill when still_working).
	c1, err := mgr1.Create("primary", proto.TaskCreateParams{Agent: "auto", Backend: proto.TaskBackendHerdr, Prompt: "cancel me", TimeoutSec: 60})
	if err != nil || c1.Task.Agent != "agy" || c1.Task.Backend != proto.TaskBackendHerdr {
		t.Fatalf("expected auto+herdr -> agy/herdr, got %+v err=%v", c1, err)
	}
	addr1 := <-createdCh
	for range 40 {
		if d, _ := mgr1.Get(c1.Task.ID, scope); d.HCTerminalID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := mgr1.Cancel(context.Background(), c1.Task.ID, scope); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		host.mu.Lock()
		doneStop := len(host.interrupted) >= 1 && len(host.killed) >= 1
		host.mu.Unlock()
		if doneStop {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	host.mu.Lock()
	if !slices.Contains(host.interrupted, addr1) || !slices.Contains(host.killed, addr1) {
		t.Fatalf("expected interrupt+kill for canceled %s, got interrupted=%v killed=%v", addr1, host.interrupted, host.killed)
	}
	host.mu.Unlock()

	// 4. Graceful daemon restart marks active Herdr task interrupted, preserves hcTerminalId, does NOT kill Herdr terminal, and never re-dispatches!
	c2, err := mgr1.Create("primary", proto.TaskCreateParams{Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "survive restart", TimeoutSec: 60})
	if err != nil {
		t.Fatalf("Create c2: %v", err)
	}
	addr2 := <-createdCh
	for range 40 {
		if d, _ := mgr1.Get(c2.Task.ID, scope); d.HCTerminalID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := mgr1.Close(); err != nil {
		t.Fatalf("Close mgr1: %v", err)
	}
	host.mu.Lock()
	killedAddr2 := slices.Contains(host.killed, addr2)
	runsBeforeReload := len(host.runs)
	host.mu.Unlock()
	if killedAddr2 {
		t.Fatalf("daemon shutdown must NOT kill live Herdr terminal %s", addr2)
	}

	mgr2, err := NewManager(Config{Dir: tasksDir, Registry: reg, HerdrHost: host})
	if err != nil {
		t.Fatalf("NewManager 2: %v", err)
	}
	defer mgr2.Close()

	d2, err := mgr2.Get(c2.Task.ID, scope)
	if err != nil || d2.Status != proto.TaskStatusInterrupted || d2.HCTerminalID != addr2 || !strings.Contains(d2.Error, "hc:"+addr2) {
		t.Fatalf("expected interrupted task preserving hcTerminalId %s, got %+v err=%v", addr2, d2, err)
	}
	host.mu.Lock()
	if len(host.runs) != runsBeforeReload {
		t.Fatalf("daemon reload must not re-dispatch Herdr tasks")
	}
	host.mu.Unlock()
}

func TestHerdrReviewRegressions(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	reg := newTestRegistryWithBin(t, binDir, `printf '{"conversation_id":"c1","status":"SUCCESS","response":"ok"}\n'`, "")
	scope := AccessScope{Role: "admin", TokenID: "primary"}

	// P0-1: Unreported (reported=false) working+done MUST be ignored (never succeed); unreported idle after verified working MUST NOT fail.
	t.Run("unreported-status-ignored", func(t *testing.T) {
		host := &fakeHerdrHost{available: true}
		createdCh := make(chan string, 1)
		host.onCreate = func(term hcclient.Terminal, _ hcclient.RunParams) { createdCh <- term.Address }
		mgr, err := NewManager(Config{Dir: filepath.Join(dir, "t-unrep"), Registry: reg, HerdrHost: host})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()

		c, err := mgr.Create("primary", proto.TaskCreateParams{Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "unrep", TimeoutSec: 10})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		addr := <-createdCh
		for range 40 {
			if d, _ := mgr.Get(c.Task.ID, scope); d.HCTerminalID != "" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		rawWork, _ := json.Marshal(hcclient.HCStatus{State: "working", App: "agy"})
		rawDone, _ := json.Marshal(hcclient.HCStatus{State: "done", App: "agy", Msg: "fake"})
		mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "status", Address: addr}, hcclient.Terminal{Address: addr, State: "live", Reported: false, Status: rawWork}, true)
		mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "status", Address: addr}, hcclient.Terminal{Address: addr, State: "live", Reported: false, Status: rawDone, Turn: 1}, true)
		if cur, _ := mgr.Get(c.Task.ID, scope); cur.Status != proto.TaskStatusRunning {
			t.Fatalf("unreported working+done must keep task running, got %+v", cur)
		}
		// Verified working, then unreported idle (must NOT fail), then verified done -> succeeded.
		emitHerdrStatus(mgr, addr, 0, hcclient.HCStatus{State: "working", App: "agy"})
		rawIdle, _ := json.Marshal(hcclient.HCStatus{State: "idle", App: "agy"})
		mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "status", Address: addr}, hcclient.Terminal{Address: addr, State: "live", Reported: false, Status: rawIdle}, true)
		if cur, _ := mgr.Get(c.Task.ID, scope); cur.Status != proto.TaskStatusRunning {
			t.Fatalf("unreported idle after working must be ignored, got %+v", cur)
		}
		emitHerdrStatus(mgr, addr, 1, hcclient.HCStatus{State: "done", App: "agy", Msg: "verified ok"})
		w, _ := mgr.Wait(context.Background(), c.Task.ID, scope, 2*time.Second)
		if !w.Done || w.Task.Status != proto.TaskStatusSucceeded || w.Task.Reply != "verified ok" {
			t.Fatalf("expected verified done -> succeeded, got %+v", w)
		}
	})

	// P1-3: Timeout cleanup emitting finished/done MUST stay timed_out (never failed or succeeded).
	t.Run("timeout-not-overwritten-by-stop-events", func(t *testing.T) {
		var mgr *Manager
		host := &timeoutEventHost{
			fakeHerdrHost: fakeHerdrHost{available: true},
			onStop: func(addr string) {
				emitHerdrStatus(mgr, addr, 1, hcclient.HCStatus{State: "done", App: "agy", Msg: "late"})
				code := 0
				mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "finished", Address: addr}, hcclient.Terminal{Address: addr, State: "finished", ExitCode: &code}, true)
			},
		}
		var err error
		mgr, err = NewManager(Config{Dir: filepath.Join(dir, "t-timeout"), Registry: reg, HerdrHost: host})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()
		c, err := mgr.Create("primary", proto.TaskCreateParams{Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "slow", TimeoutSec: 1})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		w, err := mgr.Wait(context.Background(), c.Task.ID, scope, 4*time.Second)
		if err != nil || !w.Done || w.Task.Status != proto.TaskStatusTimedOut {
			t.Fatalf("expected timed_out preserved despite stop events, got %+v err=%v", w, err)
		}
	})

	// P1-4: OnHerdrSnapshot reconciles unbound task via tea_hc.task_id label before RunTerminal returns.
	t.Run("snapshot-reconciles-unbound-task", func(t *testing.T) {
		releaseCreate := make(chan struct{})
		createdTaskID := make(chan string, 1)
		host := &blockingCreateHost{
			available: true,
			onStart: func(params hcclient.RunParams) {
				createdTaskID <- params.Labels["tea_hc.task_id"]
				<-releaseCreate
			},
		}
		mgr, err := NewManager(Config{Dir: filepath.Join(dir, "t-snap"), Registry: reg, HerdrHost: host})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()
		c, err := mgr.Create("primary", proto.TaskCreateParams{Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "snap", TimeoutSec: 10})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		tid := <-createdTaskID
		rawDone, _ := json.Marshal(hcclient.HCStatus{State: "done", App: "agy", Msg: "snap done"})
		mgr.OnHerdrSnapshot([]hcclient.Terminal{{
			Address:  "t88",
			State:    "live",
			Reported: true,
			Turn:     1,
			Status:   rawDone,
			Labels:   map[string]string{"tea_hc.task_id": tid},
		}})
		close(releaseCreate)
		w, err := mgr.Wait(context.Background(), c.Task.ID, scope, 3*time.Second)
		if err != nil || !w.Done || w.Task.Status != proto.TaskStatusSucceeded || w.Task.HCTerminalID != "t88" {
			t.Fatalf("expected unbound task reconciled by snapshot, got %+v err=%v", w, err)
		}
	})

	// Correlation hardening: foreign terminals with duplicate mutable tea_hc.task_id labels must never settle, block, fail, or overwrite authoritative binding.
	t.Run("foreign-label-rejected-before-and-after-bind", func(t *testing.T) {
		releaseCreate := make(chan struct{})
		createdTaskID := make(chan string, 1)
		host := &blockingCreateHost{
			available: true,
			onStart: func(params hcclient.RunParams) {
				createdTaskID <- params.Labels["tea_hc.task_id"]
				<-releaseCreate
			},
		}
		mgr, err := NewManager(Config{Dir: filepath.Join(dir, "t-corr"), Registry: reg, HerdrHost: host})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()

		c, err := mgr.Create("primary", proto.TaskCreateParams{Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "corr", TimeoutSec: 10})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		tid := <-createdTaskID
		dupLabels := map[string]string{"tea_hc.task_id": tid}
		rawForeignDone, _ := json.Marshal(hcclient.HCStatus{State: "done", App: "agy", Msg: "foreign early done"})
		rawWork, _ := json.Marshal(hcclient.HCStatus{State: "working", App: "agy", Msg: "real early working"})
		exitZero := 0

		// Before CreateHerdrTerminal returns: foreign t999 sends done/finished AND appears in snapshot alongside real t88.
		mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "status", Address: "t999"}, hcclient.Terminal{
			Address: "t999", State: "live", Reported: true, Turn: 1, Status: rawForeignDone, Labels: dupLabels,
		}, true)
		mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "finished", Address: "t999"}, hcclient.Terminal{
			Address: "t999", State: "finished", ExitCode: &exitZero, Labels: dupLabels,
		}, true)
		mgr.OnHerdrSnapshot([]hcclient.Terminal{
			{Address: "t88", State: "live", Reported: true, Turn: 0, Status: rawWork, Labels: dupLabels},
			{Address: "t999", State: "live", Reported: true, Turn: 1, Status: rawForeignDone, Labels: dupLabels},
		})
		if cur, _ := mgr.Get(c.Task.ID, scope); cur.Status != proto.TaskStatusRunning || cur.HCTerminalID != "" {
			t.Fatalf("pre-bind foreign events/snapshot must not bind or settle task: %+v", cur)
		}

		// Authoritative CreateHerdrTerminal returns t88 -> discards t999, replays t88's early working.
		close(releaseCreate)
		for range 40 {
			if d, _ := mgr.Get(c.Task.ID, scope); d.HCTerminalID == "t88" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if cur, _ := mgr.Get(c.Task.ID, scope); cur.Status != proto.TaskStatusRunning || cur.HCTerminalID != "t88" {
			t.Fatalf("expected bound running on t88 after rejecting early t999, got %+v", cur)
		}

		// After bind to t88: foreign t999 with duplicate label sends blocked, error, done, finished, removed, lost, and snapshot -> ALL ignored.
		rawBlocked, _ := json.Marshal(hcclient.HCStatus{State: "blocked", Kind: "permission", App: "agy", Msg: "foreign prompt"})
		rawErr, _ := json.Marshal(hcclient.HCStatus{State: "error", App: "agy", Msg: "foreign error"})
		for _, ev := range []struct {
			kind string
			term hcclient.Terminal
		}{
			{"status", hcclient.Terminal{Address: "t999", State: "live", Reported: true, Status: rawBlocked, Labels: dupLabels}},
			{"status", hcclient.Terminal{Address: "t999", State: "live", Reported: true, Status: rawErr, Labels: dupLabels}},
			{"status", hcclient.Terminal{Address: "t999", State: "live", Reported: true, Turn: 2, Status: rawForeignDone, Labels: dupLabels}},
			{"finished", hcclient.Terminal{Address: "t999", State: "finished", ExitCode: &exitZero, Labels: dupLabels}},
			{"removed", hcclient.Terminal{Address: "t999", State: "finished", Labels: dupLabels}},
			{"lost", hcclient.Terminal{Address: "t999", State: "lost", Labels: dupLabels}},
		} {
			mgr.OnHerdrEvent(hcclient.EventNotification{Kind: ev.kind, Address: "t999"}, ev.term, true)
		}
		mgr.OnHerdrSnapshot([]hcclient.Terminal{
			{Address: "t88", State: "live", Reported: true, Turn: 0, Status: rawWork},
			{Address: "t999", State: "live", Reported: true, Turn: 2, Status: rawForeignDone, Labels: dupLabels},
		})
		if cur, _ := mgr.Get(c.Task.ID, scope); cur.Status != proto.TaskStatusRunning || cur.HCTerminalID != "t88" {
			t.Fatalf("post-bind foreign signals must not alter t88 task: %+v", cur)
		}

		// Real terminal t88 settles even with its mutable label removed/mutated.
		rawRealDone, _ := json.Marshal(hcclient.HCStatus{State: "done", App: "agy", Msg: "authoritative t88 reply"})
		mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "status", Address: "t88"}, hcclient.Terminal{
			Address: "t88", State: "live", Reported: true, Turn: 1, Status: rawRealDone, Labels: map[string]string{"tea_hc.task_id": "mutated"},
		}, true)
		w, err := mgr.Wait(context.Background(), c.Task.ID, scope, 2*time.Second)
		if err != nil || !w.Done || w.Task.Status != proto.TaskStatusSucceeded || w.Task.Reply != "authoritative t88 reply" || w.Task.HCTerminalID != "t88" {
			t.Fatalf("expected authoritative t88 to settle task, got %+v err=%v", w, err)
		}
	})

	// P1-6 & P1-7: Legacy v0.5.0 tasks.json idempotencyKey deduplicates on upgrade; auto+acp returns ErrInvalidParams.
	t.Run("legacy-v050-idempotency-and-auto-acp", func(t *testing.T) {
		tasksDir := filepath.Join(dir, "t-legacy")
		_ = os.MkdirAll(tasksDir, 0o700)
		legacyReq := proto.TaskCreateParams{Agent: "agy", Prompt: "legacy job", Cwd: dir}
		legacyState := persistedState{
			Version: storeVersion,
			Tasks: []taskRecord{{
				Fingerprint: computeLegacyTaskFingerprint(legacyReq),
				Detail: proto.TaskDetail{
					TaskSummary: proto.TaskSummary{
						ID:             "task-0123456789ab",
						Agent:          "agy",
						Protocol:       "cli-json",
						Status:         proto.TaskStatusSucceeded,
						Cwd:            dir,
						TokenID:        "primary",
						IdempotencyKey: "v050-key",
						CreatedAt:      time.Now().UTC().Format(time.RFC3339),
						UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
						FinishedAt:     time.Now().UTC().Format(time.RFC3339),
					},
				},
			}},
		}
		raw, _ := json.Marshal(legacyState)
		_ = os.WriteFile(filepath.Join(tasksDir, "tasks.json"), raw, 0o600)

		mgr, err := NewManager(Config{Dir: tasksDir, Registry: reg, TeaHost: &fakeTeaHost{}, HerdrHost: &fakeHerdrHost{available: true}})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()

		dup, err := mgr.Create("primary", proto.TaskCreateParams{Agent: "agy", Prompt: "legacy job", Cwd: dir, IdempotencyKey: "v050-key"})
		if err != nil || !dup.Deduplicated || dup.Task.ID != "task-0123456789ab" {
			t.Fatalf("expected legacy v0.5.0 idempotencyKey deduplicated, got dup=%+v err=%v", dup, err)
		}
		if _, err := mgr.Create("primary", proto.TaskCreateParams{Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "legacy job", Cwd: dir, IdempotencyKey: "v050-key"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("expected ErrConflict when retrying legacy cli-json key with backend=herdr, got %v", err)
		}
		if _, err := mgr.Create("primary", proto.TaskCreateParams{Agent: "auto", Backend: proto.TaskBackendACP, Prompt: "hi"}); !errors.Is(err, ErrInvalidParams) {
			t.Fatalf("expected ErrInvalidParams for auto+acp even when tea is available, got %v", err)
		}
	})
}

type timeoutEventHost struct {
	fakeHerdrHost
	onStop func(addr string)
}

func (h *timeoutEventHost) InterruptHerdrTerminal(ctx context.Context, addr string) (hcclient.InterruptResult, error) {
	if h.onStop != nil {
		h.onStop(addr)
	}
	return h.fakeHerdrHost.InterruptHerdrTerminal(ctx, addr)
}

type blockingCreateHost struct {
	available bool
	onStart   func(params hcclient.RunParams)
}

func (h *blockingCreateHost) HerdrAvailable() bool { return h.available }
func (h *blockingCreateHost) CreateHerdrTerminal(_ context.Context, params hcclient.RunParams, _ string) (hcclient.Terminal, error) {
	if h.onStart != nil {
		h.onStart(params)
	}
	return hcclient.Terminal{Address: "t88", State: "live", Labels: params.Labels}, nil
}
func (h *blockingCreateHost) InterruptHerdrTerminal(_ context.Context, _ string) (hcclient.InterruptResult, error) {
	return hcclient.InterruptResult{Key: "esc", Outcome: "stopped"}, nil
}
func (h *blockingCreateHost) KillHerdrTerminal(_ context.Context, _ string, _ bool) error { return nil }

func TestHerdrUnconfirmedCreateCancellationMustNotStopForeignTerminal(t *testing.T) {
	// 1. Direct state check: a sole early created candidate carrying the mutable task label must never be bound/interrupted/killed.
	h := &fakeHerdrHost{available: true}
	st := &herdrTaskState{taskID: "task-cancel-test", doneCh: make(chan struct{})}
	mgr := &Manager{herdrHost: h, herdrByTask: map[string]*herdrTaskState{st.taskID: st}, herdrByAddr: map[string]*herdrTaskState{}}
	term := hcclient.Terminal{Address: "foreign", State: "live", Labels: map[string]string{"tea_hc.task_id": st.taskID}}
	mgr.OnHerdrEvent(hcclient.EventNotification{Kind: "created", Address: "foreign"}, term, true)
	mgr.finishUnconfirmedHerdrCreate(st, context.Canceled)
	h.mu.Lock()
	if len(h.interrupted) != 0 || len(h.killed) != 0 || st.addr != "" || st.bound {
		h.mu.Unlock()
		t.Fatalf("unconfirmed cancellation targeted foreign terminal: interrupted=%v killed=%v bound=%q/%v", h.interrupted, h.killed, st.addr, st.bound)
	}
	h.mu.Unlock()

	// 2. Public Cancel() during in-flight CreateHerdrTerminal: foreign created terminal is untouched,
	//    HCTerminalID remains empty, and Error explicitly reports uncertain terminal identity + Herdr inspection guidance.
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	reg := newTestRegistryWithBin(t, binDir, `true`, "")
	scope := AccessScope{Role: "admin", TokenID: "primary"}

	inFlight := make(chan string, 1)
	createReturned := make(chan struct{}, 1)
	host := &cancelableCreateHost{
		fakeHerdrHost: fakeHerdrHost{available: true},
		onCreateCtx: func(ctx context.Context, params hcclient.RunParams) (hcclient.Terminal, error) {
			inFlight <- params.Labels["tea_hc.task_id"]
			<-ctx.Done()
			createReturned <- struct{}{}
			return hcclient.Terminal{}, ctx.Err()
		},
	}
	realMgr, err := NewManager(Config{Dir: filepath.Join(dir, "tasks-cancel"), Registry: reg, HerdrHost: host})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer realMgr.Close()

	created, err := realMgr.Create("primary", proto.TaskCreateParams{
		Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "cancel during create", TimeoutSec: 30,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	tid := <-inFlight
	foreignTerm := hcclient.Terminal{Address: "foreign", State: "live", Labels: map[string]string{"tea_hc.task_id": tid}}
	realMgr.OnHerdrEvent(hcclient.EventNotification{Kind: "created", Address: "foreign"}, foreignTerm, true)

	canceled, err := realMgr.Cancel(context.Background(), created.Task.ID, scope)
	if err != nil || canceled.Status != proto.TaskStatusCanceled {
		t.Fatalf("Cancel failed: sum=%+v err=%v", canceled, err)
	}
	<-createReturned
	// Wait briefly for runHerdrTask cleanup to finish.
	time.Sleep(30 * time.Millisecond)

	detail, err := realMgr.Get(created.Task.ID, scope)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	host.mu.Lock()
	interrupted := append([]string(nil), host.interrupted...)
	killed := append([]string(nil), host.killed...)
	host.mu.Unlock()
	if len(interrupted) != 0 || len(killed) != 0 || detail.HCTerminalID != "" {
		t.Fatalf("public cancel before authoritative bind must not target foreign terminal: interrupted=%v killed=%v detail=%+v", interrupted, killed, detail)
	}
	if !strings.Contains(detail.Error, "uncertain") || !strings.Contains(detail.Error, "hc ls") {
		t.Fatalf("expected uncertain terminal identity and hc ls guidance in error, got %q", detail.Error)
	}

	// 3. Non-cancel CreateHerdrTerminal error with a sole foreign created candidate: fails without binding or stopping foreign.
	errHost := &cancelableCreateHost{
		fakeHerdrHost: fakeHerdrHost{available: true},
		onCreateCtx: func(_ context.Context, params hcclient.RunParams) (hcclient.Terminal, error) {
			inFlight <- params.Labels["tea_hc.task_id"]
			<-createReturned
			return hcclient.Terminal{}, errors.New("hc socket eof")
		},
	}
	errMgr, err := NewManager(Config{Dir: filepath.Join(dir, "tasks-err"), Registry: reg, HerdrHost: errHost})
	if err != nil {
		t.Fatalf("NewManager errMgr: %v", err)
	}
	defer errMgr.Close()
	cErr, err := errMgr.Create("primary", proto.TaskCreateParams{
		Agent: "agy", Backend: proto.TaskBackendHerdr, Prompt: "fail during create", TimeoutSec: 30,
	})
	if err != nil {
		t.Fatalf("Create errMgr: %v", err)
	}
	tid2 := <-inFlight
	errMgr.OnHerdrEvent(hcclient.EventNotification{Kind: "created", Address: "foreign2"}, hcclient.Terminal{
		Address: "foreign2", State: "live", Labels: map[string]string{"tea_hc.task_id": tid2},
	}, true)
	createReturned <- struct{}{}

	wErr, err := errMgr.Wait(context.Background(), cErr.Task.ID, scope, 2*time.Second)
	if err != nil || !wErr.Done || wErr.Task.Status != proto.TaskStatusFailed {
		t.Fatalf("expected failed on create RPC error, got %+v err=%v", wErr, err)
	}
	errHost.mu.Lock()
	if len(errHost.interrupted) != 0 || len(errHost.killed) != 0 || wErr.Task.HCTerminalID != "" {
		errHost.mu.Unlock()
		t.Fatalf("create RPC error must not bind or stop foreign terminal: interrupted=%v killed=%v task=%+v", errHost.interrupted, errHost.killed, wErr.Task)
	}
	errHost.mu.Unlock()
	if !strings.Contains(wErr.Task.Error, "uncertain") || !strings.Contains(wErr.Task.Error, "hc ls") {
		t.Fatalf("expected uncertain terminal identity and hc ls guidance in create error, got %q", wErr.Task.Error)
	}
}

type cancelableCreateHost struct {
	fakeHerdrHost
	onCreateCtx func(ctx context.Context, params hcclient.RunParams) (hcclient.Terminal, error)
}

func (h *cancelableCreateHost) CreateHerdrTerminal(ctx context.Context, params hcclient.RunParams, _ string) (hcclient.Terminal, error) {
	return h.onCreateCtx(ctx, params)
}
