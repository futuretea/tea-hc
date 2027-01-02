package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

// TestCLIRespondWithRealTeaInteractionBridgeE2E runs real tea-hc CLI respond commands
// against real built @futuretea/tea interaction-bridge.js + hc-bridge/index.js and verifies
// the ACTUAL resolved interaction response inside tea (not merely RPC ACK ok=true).
func TestCLIRespondWithRealTeaInteractionBridgeE2E(t *testing.T) {
	if os.Getenv("TEA_HC_E2E") != "1" {
		t.Skip("set TEA_HC_E2E=1 to run cross-repo CLI interaction E2E test")
	}
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node binary required: %v", err)
	}
	teaDir, err := filepath.Abs(filepath.Join("..", "..", "..", "tea"))
	if err != nil {
		t.Fatalf("abs tea: %v", err)
	}
	interactionBridgeJS := filepath.Join(teaDir, "dist", "extensions", "session", "interaction-bridge.js")
	hcBridgeJS := filepath.Join(teaDir, "dist", "extensions", "session", "hc-bridge", "index.js")
	if _, err := os.Stat(interactionBridgeJS); err != nil {
		t.Fatalf("built tea interaction-bridge.js required at %s: %v", interactionBridgeJS, err)
	}

	rootDir, err := os.MkdirTemp("/tmp", "thc-int-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })

	statePath := filepath.Join(rootDir, "daemon.json")
	bridgeSock := filepath.Join(rootDir, "b.sock")
	resultsPath := filepath.Join(rootDir, "results.json")
	driverScript := filepath.Join(rootDir, "driver.mjs")

	d, err := daemon.New(daemon.Options{
		StatePath:      statePath,
		BridgeSockPath: bridgeSock,
		HCBackend:      noopHCBackend{},
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	scriptBody := fmt.Sprintf(`
import fs from "node:fs";
import { registerInteractionBridgeExtension } from %q;
import { registerHcBridgeExtension } from %q;

const eventListeners = new Map();
const hookHandlers = new Map();
const pi = {
  events: {
    on(ch, fn) {
      if (!eventListeners.has(ch)) eventListeners.set(ch, new Set());
      eventListeners.get(ch).add(fn);
      return () => eventListeners.get(ch)?.delete(fn);
    },
    emit(ch, payload) {
      for (const fn of [...(eventListeners.get(ch) ?? [])]) fn(payload);
    },
  },
  on(name, fn) {
    if (!hookHandlers.has(name)) hookHandlers.set(name, []);
    hookHandlers.get(name).push(fn);
  },
  sendUserMessage(text) {
    if (text === "START") void runScenario();
  },
};

const ctx = {
  cwd: %q,
  hasUI: true,
  mode: "interactive",
  model: { provider: "openai", id: "gpt-5", name: "GPT-5" },
  abort() {},
  modelRegistry: { getAvailable() { return []; } },
  sessionManager: {
    getSessionId() { return "int-s1"; },
    getSessionFile() { return ""; },
    getCwd() { return %q; },
    getSessionName() { return "Interaction E2E"; },
    getLeafId() { return ""; },
  },
};

const bridge = registerInteractionBridgeExtension(pi);
registerHcBridgeExtension(pi, process.env);
for (const fn of hookHandlers.get("session_start") ?? []) await fn({ reason: "startup" }, ctx);

const waitTui = (sig) => new Promise((resolve) => {
  sig.addEventListener("abort", () => resolve("aborted"), { once: true });
});

async function runScenario() {
  const results = {};
  results.confirmApprove = await bridge.requestConfirm({
    category: "git-write-auth", title: "Approve Git", message: "allow?", canUseTui: true, runTui: waitTui,
  });
  results.confirmDeny = await bridge.requestConfirm({
    category: "git-write-auth", title: "Deny Git", message: "allow?", canUseTui: true, runTui: waitTui,
  });
  results.planApproveOpt = await bridge.requestPlanReview({
    planId: "p1", revision: 1, title: "Plan 1", content: "A or B",
    options: [{ label: "Option A" }, { label: "Option B" }],
    canUseTui: true, runTui: waitTui,
  });
  results.planRevise = await bridge.requestPlanReview({
    planId: "p2", revision: 1, title: "Plan 2", content: "Draft",
    canUseTui: true, runTui: waitTui,
  });
  results.planCancel = await bridge.requestPlanReview({
    planId: "p3", revision: 1, title: "Plan 3", content: "Close me",
    canUseTui: true, runTui: waitTui,
  });
  results.questionCancel = await bridge.requestQuestion({
    title: "Question 1",
    questions: [{ id: "q1", question: "Pick?", selectionMode: "single", options: [{ id: "o1", label: "One", recommended: true }] }],
    canUseTui: true, runTui: waitTui,
  });
  fs.writeFileSync(%q, JSON.stringify(results));
  setTimeout(() => process.exit(0), 100);
}
setInterval(() => {}, 1000);
`, interactionBridgeJS, hcBridgeJS, rootDir, rootDir, resultsPath)

	if err := os.WriteFile(driverScript, []byte(scriptBody), 0o600); err != nil {
		t.Fatalf("write driver.mjs: %v", err)
	}

	nodeCmd := exec.CommandContext(ctx, nodeBin, driverScript)
	nodeCmd.Env = append(os.Environ(), "TEA_HC_BRIDGE_SOCK="+bridgeSock)
	var nodeOut syncBuffer
	nodeCmd.Stdout = &nodeOut
	nodeCmd.Stderr = &nodeOut
	if err := nodeCmd.Start(); err != nil {
		t.Fatalf("start node driver: %v", err)
	}
	t.Cleanup(func() {
		_ = nodeCmd.Process.Kill()
		_, _ = nodeCmd.Process.Wait()
	})

	ioCfg := cli.IO{
		DaemonStatePath: statePath,
		ProfilesPath:    filepath.Join(rootDir, "hosts.json"),
		Env:             func(string) string { return "" },
	}
	runCLI := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		cfg := ioCfg
		cfg.Stdout = &stdout
		cfg.Stderr = &stderr
		code := cli.Run(ctx, args, cfg)
		return code, stdout.String(), stderr.String()
	}

	// Wait until tea:int-s1 binds via hc-bridge, then trigger START.
	bound := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		code, out, _ := runCLI("ls", "--json")
		if code == 0 && bytes.Contains([]byte(out), []byte(`"tea:int-s1"`)) {
			bound = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !bound {
		t.Fatalf("tea:int-s1 did not bind (node=%s)", nodeOut.String())
	}
	if code, out, errStr := runCLI("send", "tea:int-s1", "START"); code != 0 {
		t.Fatalf("send START failed: code=%d out=%q err=%q", code, out, errStr)
	}

	waitPendingReq := func(wantKind, wantTitle string) string {
		t.Helper()
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
			code, out, _ := runCLI("ls", "--json")
			if code == 0 {
				var list struct {
					Sessions []proto.SessionItem `json:"sessions"`
				}
				if json.Unmarshal([]byte(out), &list) == nil {
					for _, s := range list.Sessions {
						if s.ID == "tea:int-s1" && len(s.PendingInteractions) > 0 {
							var req struct {
								RequestID string `json:"requestId"`
								Kind      string `json:"kind"`
								Title     string `json:"title"`
							}
							if json.Unmarshal(s.PendingInteractions[0], &req) == nil && req.Kind == wantKind && req.Title == wantTitle && req.RequestID != "" {
								return req.RequestID
							}
						}
					}
				}
			}
			time.Sleep(40 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for pending %s/%s interaction (node=%s)", wantKind, wantTitle, nodeOut.String())
		return ""
	}

	// 1. confirm -> --approve --allow-approve
	reqID := waitPendingReq("confirm", "Approve Git")
	if code, out, errStr := runCLI("respond", "tea:int-s1", reqID, "--approve", "--allow-approve", "--json"); code != 0 {
		t.Fatalf("confirm approve failed: code=%d out=%q err=%q", code, out, errStr)
	}

	// 2. confirm -> --deny
	reqID = waitPendingReq("confirm", "Deny Git")
	if code, out, errStr := runCLI("respond", "tea:int-s1", reqID, "--deny", "--json"); code != 0 {
		t.Fatalf("confirm deny failed: code=%d out=%q err=%q", code, out, errStr)
	}

	// 3. plan_review -> invalid --option must fail without resolving, then --approve --allow-approve --option "Option B"
	reqID = waitPendingReq("plan_review", "Plan 1")
	if code, _, _ := runCLI("respond", "tea:int-s1", reqID, "--approve", "--allow-approve", "--option", "Option C"); code == 0 {
		t.Fatalf("expected invalid --option Option C to fail")
	}
	// Raw invalid JSON must ALSO fail (NOT fake ok=true)!
	if code, out, errStr := runCLI("respond", "tea:int-s1", reqID, "--response-json", `{"kind":"approve","selectedOptionLabel":"Option C"}`, "--allow-approve"); code == 0 {
		t.Fatalf("expected rejected raw JSON to fail (not fake ok=true): out=%q err=%q", out, errStr)
	}
	if code, out, errStr := runCLI("respond", "tea:int-s1", reqID, "--approve", "--allow-approve", "--option", "Option B", "--json"); code != 0 {
		t.Fatalf("plan_review approve Option B failed: code=%d out=%q err=%q", code, out, errStr)
	}

	// 4. plan_review -> --revise
	reqID = waitPendingReq("plan_review", "Plan 2")
	if code, out, errStr := runCLI("respond", "tea:int-s1", reqID, "--revise", "tighten scope", "--json"); code != 0 {
		t.Fatalf("plan_review revise failed: code=%d out=%q err=%q", code, out, errStr)
	}

	// 5. plan_review -> --cancel (sends kind="close")
	reqID = waitPendingReq("plan_review", "Plan 3")
	if code, out, errStr := runCLI("respond", "tea:int-s1", reqID, "--cancel", "--json"); code != 0 {
		t.Fatalf("plan_review cancel failed: code=%d out=%q err=%q", code, out, errStr)
	}

	// 6. question -> --cancel (sends kind="cancelled")
	reqID = waitPendingReq("question", "Question 1")
	if code, out, errStr := runCLI("respond", "tea:int-s1", reqID, "--cancel", "--json"); code != 0 {
		t.Fatalf("question cancel failed: code=%d out=%q err=%q", code, out, errStr)
	}

	if err := nodeCmd.Wait(); err != nil {
		t.Fatalf("node driver exited with error: %v\noutput:\n%s", err, nodeOut.String())
	}

	rawRes, err := os.ReadFile(resultsPath)
	if err != nil {
		t.Fatalf("read results.json: %v (node=%s)", err, nodeOut.String())
	}
	var got map[string]struct {
		Source   string         `json:"source"`
		Response map[string]any `json:"response"`
	}
	if err := json.Unmarshal(rawRes, &got); err != nil {
		t.Fatalf("unmarshal results.json: %v (%s)", err, rawRes)
	}
	assertRes := func(name, wantKind, extraKey, extraVal string) {
		t.Helper()
		r, ok := got[name]
		if !ok || r.Source != "external" || r.Response["kind"] != wantKind {
			t.Fatalf("%s mismatch: got %+v (want source=external kind=%s)", name, r, wantKind)
		}
		if extraKey != "" && r.Response[extraKey] != extraVal {
			t.Fatalf("%s[%s] mismatch: got %v want %q", name, extraKey, r.Response[extraKey], extraVal)
		}
	}
	assertRes("confirmApprove", "approved", "", "")
	assertRes("confirmDeny", "denied", "", "")
	assertRes("planApproveOpt", "approve", "selectedOptionLabel", "Option B")
	assertRes("planRevise", "revise", "feedback", "tighten scope")
	assertRes("planCancel", "close", "", "")
	assertRes("questionCancel", "cancelled", "", "")
}

type noopHCBackend struct{}

func (noopHCBackend) ListTerminals(_ context.Context) ([]hcclient.Terminal, error) { return nil, nil }
func (noopHCBackend) RunTerminal(_ context.Context, _ hcclient.RunParams) (hcclient.Terminal, error) {
	return hcclient.Terminal{}, nil
}
func (noopHCBackend) KillTerminal(_ context.Context, _ string) error   { return nil }
func (noopHCBackend) RemoveTerminal(_ context.Context, _ string) error { return nil }
func (noopHCBackend) ServerStatus(_ context.Context) (hcclient.ServerStatusResult, error) {
	return hcclient.ServerStatusResult{}, nil
}
func (noopHCBackend) Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error) {
	ch := make(chan hcclient.EventNotification)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return nil, 1, ch, func() error { return nil }, nil
}
func (noopHCBackend) Attach(_ context.Context, _ string, _, _ uint16, _ int) (daemon.PTYHandle, hcclient.Terminal, error) {
	return nil, hcclient.Terminal{}, nil
}
func (noopHCBackend) ReadTerminal(_ context.Context, _ hcclient.ReadParams) (hcclient.ReadResult, error) {
	return hcclient.ReadResult{}, nil
}
func (noopHCBackend) SendTerminal(_ context.Context, _ hcclient.SendParams) (hcclient.SendResult, error) {
	return hcclient.SendResult{}, nil
}
func (noopHCBackend) KeysTerminal(_ context.Context, _ hcclient.KeysParams) (hcclient.KeysResult, error) {
	return hcclient.KeysResult{}, nil
}
func (noopHCBackend) InterruptTerminal(_ context.Context, _ hcclient.InterruptParams) (hcclient.InterruptResult, error) {
	return hcclient.InterruptResult{}, nil
}
func (noopHCBackend) WaitTerminal(_ context.Context, _ hcclient.WaitParams) (hcclient.WaitResult, error) {
	return hcclient.WaitResult{}, nil
}
func (noopHCBackend) Exec(_ context.Context, _ hcclient.ExecParams) (hcclient.ExecResult, error) {
	return hcclient.ExecResult{}, nil
}
