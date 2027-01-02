package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/proto"
)

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return p
}

type fakeCLIAdapter struct {
	name string
	bin  string
}

func (f fakeCLIAdapter) Name() string           { return f.name }
func (f fakeCLIAdapter) Protocol() string       { return "cli-json" }
func (f fakeCLIAdapter) SupportsSession() bool  { return true }
func (f fakeCLIAdapter) SupportsApproval() bool { return false }
func (f fakeCLIAdapter) Available() bool        { return true }
func (f fakeCLIAdapter) Run(ctx context.Context, req proto.AgentAskParams) (proto.AgentAskResult, error) {
	return f.RunWithOptions(ctx, req, agents.RunOptions{})
}
func (f fakeCLIAdapter) RunWithOptions(ctx context.Context, req proto.AgentAskParams, opts agents.RunOptions) (proto.AgentAskResult, error) {
	// Delegate to a real Registry wrapping built-in agy/codex parser via a temp PATH-resolved adapter is tested below;
	// here we exercise real process execution through agents.DefaultRegistry with PATH override or direct script.
	return proto.AgentAskResult{}, errors.New("unused")
}

func newTestRegistryWithBin(t *testing.T, binDir, agyScript, codexScript string) *agents.Registry {
	t.Helper()
	if agyScript != "" {
		writeScript(t, binDir, "agy", agyScript)
	}
	if codexScript != "" {
		writeScript(t, binDir, "codex", codexScript)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return agents.DefaultRegistry("nonexistent-tea-bin")
}

func TestManagerLifecycleLogsIdempotencyIsolationAndPrune(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	workDir := filepath.Join(dir, "work")
	_ = os.MkdirAll(workDir, 0o755)
	roots, err := fileops.NormalizeRoots([]string{workDir})
	if err != nil {
		t.Fatalf("NormalizeRoots: %v", err)
	}

	reg := newTestRegistryWithBin(t, binDir, `
echo "step 1 Bearer secret-token-1234567890" >&2
echo "uri tea-hc://connect?u=wss://example.com&k=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" >&2
printf '{"conversation_id":"conv-42","status":"SUCCESS","response":"all checks passed"}\n'
`, "")

	mgr, err := NewManager(Config{Dir: filepath.Join(dir, "tasks"), Registry: reg})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	scopeA := AccessScope{Role: "agent", TokenID: "tok-a", AllowedRoots: roots}
	scopeB := AccessScope{Role: "agent", TokenID: "tok-b", AllowedRoots: roots}
	scopeAdmin := AccessScope{Role: "admin", TokenID: "primary"}

	created, err := mgr.Create("tok-a", proto.TaskCreateParams{
		Agent:          "agy",
		Prompt:         "run checks",
		Cwd:            workDir,
		TimeoutSec:     600,
		IdempotencyKey: "req-1",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Deduplicated || created.Task.ID == "" || created.Task.TimeoutSec != 600 {
		t.Fatalf("unexpected create result: %+v", created)
	}

	// Idempotent retry returns the same task without re-running.
	dup, err := mgr.Create("tok-a", proto.TaskCreateParams{
		Agent:          "agy",
		Prompt:         "run checks",
		Cwd:            workDir,
		TimeoutSec:     600,
		IdempotencyKey: "req-1",
	})
	if err != nil || !dup.Deduplicated || dup.Task.ID != created.Task.ID {
		t.Fatalf("expected deduplicated task %s, got dup=%+v err=%v", created.Task.ID, dup, err)
	}
	// Conflicting payload on same idempotencyKey fails with ErrConflict.
	if _, err := mgr.Create("tok-a", proto.TaskCreateParams{
		Agent:          "agy",
		Prompt:         "different prompt",
		Cwd:            workDir,
		IdempotencyKey: "req-1",
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for mismatched idempotencyKey, got %v", err)
	}

	waited, err := mgr.Wait(context.Background(), created.Task.ID, scopeA, 10*time.Second)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !waited.Done || waited.Task.Status != proto.TaskStatusSucceeded || waited.Task.Reply != "all checks passed" || waited.Task.SessionID != "conv-42" {
		t.Fatalf("unexpected wait result: %+v", waited)
	}

	// Logs must be scrubbed of secrets.
	logs, err := mgr.Logs(scopeA, proto.TaskLogsParams{TaskID: created.Task.ID})
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if strings.Contains(logs.Content, "secret-token-1234567890") || strings.Contains(logs.Content, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA") {
		t.Fatalf("expected secrets scrubbed from task logs, got %q", logs.Content)
	}
	if !strings.Contains(logs.Content, "[REDACTED]") || !strings.Contains(logs.Content, "[REDACTED_PAIR_URI]") {
		t.Fatalf("expected redaction markers in logs, got %q", logs.Content)
	}

	// Token isolation: Token B cannot see, read logs, or cancel Token A's task.
	if _, err := mgr.Get(created.Task.ID, scopeB); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-token Get, got %v", err)
	}
	if listB := mgr.List(scopeB, proto.TaskListParams{All: true}); len(listB) != 0 {
		t.Fatalf("expected empty list for Token B, got %+v", listB)
	}
	// Admin can see it.
	if listAdmin := mgr.List(scopeAdmin, proto.TaskListParams{All: true}); len(listAdmin) != 1 {
		t.Fatalf("expected admin to see 1 task, got %d", len(listAdmin))
	}

	// Prune removes terminal task and its log file.
	pruned, err := mgr.Prune(scopeA, proto.TaskPruneParams{OlderThanSec: 0, KeepRecent: 0})
	if err != nil || pruned.Removed != 1 || pruned.Remaining != 0 {
		t.Fatalf("unexpected prune result: %+v err=%v", pruned, err)
	}
}

func TestManagerRestartRecoveryAndCancel(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	tasksDir := filepath.Join(dir, "tasks")
	marker := filepath.Join(dir, "ran-count")

	reg := newTestRegistryWithBin(t, binDir, `
echo x >> "`+marker+`"
sleep 30
printf '{"conversation_id":"c-slow","status":"SUCCESS","response":"late"}\n'
`, "")

	waitMarker := func(want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if data, err := os.ReadFile(marker); err == nil && strings.Count(string(data), "\n") >= want {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		data, _ := os.ReadFile(marker)
		t.Fatalf("timed out waiting for %d marker lines, got %d", want, strings.Count(string(data), "\n"))
	}

	// 1. Cancel running task.
	mgr1, err := NewManager(Config{Dir: tasksDir, Registry: reg})
	if err != nil {
		t.Fatalf("NewManager 1: %v", err)
	}
	scope := AccessScope{Role: "admin", TokenID: "primary"}
	c1, err := mgr1.Create("primary", proto.TaskCreateParams{Agent: "agy", Prompt: "slow 1", TimeoutSec: 600})
	if err != nil {
		t.Fatalf("Create 1: %v", err)
	}
	waitMarker(1)
	canceled, err := mgr1.Cancel(context.Background(), c1.Task.ID, scope)
	if err != nil || canceled.Status != proto.TaskStatusCanceled {
		t.Fatalf("expected canceled task, got %+v err=%v", canceled, err)
	}

	// 2. Start second slow task, then close/restart daemon -> must transition to interrupted and NOT re-execute!
	c2, err := mgr1.Create("primary", proto.TaskCreateParams{Agent: "agy", Prompt: "slow 2", TimeoutSec: 600})
	if err != nil {
		t.Fatalf("Create 2: %v", err)
	}
	waitMarker(2)
	if err := mgr1.Close(); err != nil {
		t.Fatalf("Close mgr1: %v", err)
	}

	// Also simulate an ungraceful crash by writing an active running task directly into tasks.json.
	stPath := filepath.Join(tasksDir, "tasks.json")
	raw, _ := os.ReadFile(stPath)
	var st persistedState
	_ = json.Unmarshal(raw, &st)
	st.Tasks = append(st.Tasks, taskRecord{
		Detail: proto.TaskDetail{
			TaskSummary: proto.TaskSummary{
				ID:        "task-deadbeef0001",
				Agent:     "agy",
				Status:    proto.TaskStatusRunning,
				TokenID:   "primary",
				CreatedAt: time.Now().UTC().Format(time.RFC3339),
				UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			},
		},
	})
	patched, _ := json.Marshal(st)
	_ = os.WriteFile(stPath, patched, 0o600)

	mgr2, err := NewManager(Config{Dir: tasksDir, Registry: reg})
	if err != nil {
		t.Fatalf("NewManager 2: %v", err)
	}
	defer mgr2.Close()

	d2, err := mgr2.Get(c2.Task.ID, scope)
	if err != nil || d2.Status != proto.TaskStatusInterrupted {
		t.Fatalf("expected graceful-shutdown task interrupted, got %+v err=%v", d2, err)
	}
	dCrash, err := mgr2.Get("task-deadbeef0001", scope)
	if err != nil || dCrash.Status != proto.TaskStatusInterrupted {
		t.Fatalf("expected crashed task interrupted on reload, got %+v err=%v", dCrash, err)
	}

	// Verify marker file only recorded 2 executions (no automatic re-run on restart).
	time.Sleep(150 * time.Millisecond)
	data, _ := os.ReadFile(marker)
	if lines := strings.Count(string(data), "\n"); lines != 2 {
		t.Fatalf("expected exactly 2 executions (no duplicate re-run on restart), got %d", lines)
	}
}

type fakeTeaHost struct {
	mu      sync.Mutex
	created []string
	aborted []string
	killed  []string
	onPrompt func(sid string)
}

func (f *fakeTeaHost) TeaAvailable() bool             { return true }
func (f *fakeTeaHost) SessionCwd(string) string       { return "" }
func (f *fakeTeaHost) NativeSessionID(string) string  { return "tea-native-99" }
func (f *fakeTeaHost) CreateAndBindTeaSession(_ context.Context, _, _, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sid := "hc:t99"
	f.created = append(f.created, sid)
	return sid, nil
}
func (f *fakeTeaHost) PromptTeaSession(_ context.Context, sid, _ string) error {
	if f.onPrompt != nil {
		go f.onPrompt(sid)
	}
	return nil
}
func (f *fakeTeaHost) AbortTeaSession(_ context.Context, sid string) error {
	f.mu.Lock()
	f.aborted = append(f.aborted, sid)
	f.mu.Unlock()
	return nil
}
func (f *fakeTeaHost) KillTeaSession(_ context.Context, sid string, _ bool) error {
	f.mu.Lock()
	f.killed = append(f.killed, sid)
	f.mu.Unlock()
	return nil
}
func (f *fakeTeaHost) LatestTeaAssistantText(string) string { return "" }

func TestManagerTeaApprovalFlow(t *testing.T) {
	dir := t.TempDir()
	host := &fakeTeaHost{}
	var mgr *Manager
	host.onPrompt = func(sid string) {
		time.Sleep(40 * time.Millisecond)
		mgr.OnTeaEvent(sid, "interaction_open", json.RawMessage(`{"request":{"requestId":"req-7","kind":"confirm","title":"Run deploy"}}`))
	}
	var err error
	mgr, err = NewManager(Config{Dir: filepath.Join(dir, "tasks"), TeaHost: host})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	scope := AccessScope{Role: "admin", TokenID: "primary"}
	created, err := mgr.Create("primary", proto.TaskCreateParams{Agent: "tea", Prompt: "deploy app", TimeoutSec: 60})
	if err != nil {
		t.Fatalf("Create tea task: %v", err)
	}
	if !created.Task.ApprovalSupported {
		t.Fatalf("expected tea task approvalSupported=true")
	}

	w1, err := mgr.Wait(context.Background(), created.Task.ID, scope, 5*time.Second)
	if err != nil {
		t.Fatalf("Wait 1: %v", err)
	}
	if w1.Done || w1.Task.Status != proto.TaskStatusPendingInteraction || w1.Task.PendingRequestID != "req-7" || w1.Task.TeaSessionID != "hc:t99" {
		t.Fatalf("expected pending_interaction on req-7, got %+v", w1)
	}

	// P1-2 regression: a second concurrent async tea task targeting the same live tea session must fail with ErrConflict.
	if _, err := mgr.Create("primary", proto.TaskCreateParams{Agent: "tea", SessionID: "hc:t99", Prompt: "second concurrent"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for concurrent tea task on same session, got %v", err)
	}

	// Simulate user approving interaction via tea-hc respond, then turn settling with huge reply (P1-3 regression).
	mgr.OnTeaEvent("hc:t99", "interaction_closed", json.RawMessage(`{"requestId":"req-7","reason":"resolved_by_external"}`))
	hugeReply := strings.Repeat("deploy-finished-", 25000) // ~400 KiB > 256 KiB cap
	payload, _ := json.Marshal(map[string]any{"text": hugeReply, "aborted": false})
	mgr.OnTeaEvent("hc:t99", "turn_settled", payload)

	w2, err := mgr.Wait(context.Background(), created.Task.ID, scope, 5*time.Second)
	if err != nil {
		t.Fatalf("Wait 2: %v", err)
	}
	if !w2.Done || w2.Task.Status != proto.TaskStatusSucceeded || !strings.HasPrefix(w2.Task.Reply, "deploy-finished-") || !strings.HasSuffix(w2.Task.Reply, "...[truncated]") || len(w2.Task.Reply) > maxTaskReplyBytes+64 {
		t.Fatalf("expected succeeded with bounded reply, got status=%q len=%d", w2.Task.Status, len(w2.Task.Reply))
	}
}
