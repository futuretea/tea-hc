package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/internal/transcript"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestFullThreeRepoE2E(t *testing.T) {
	if os.Getenv("TEA_HC_E2E") != "1" {
		t.Skip("set TEA_HC_E2E=1 to run full cross-repo integration test")
	}

	hcBin, err := exec.LookPath("hc")
	if err != nil {
		t.Fatalf("hc binary required for E2E test: %v", err)
	}
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node binary required for E2E test: %v", err)
	}

	// Short /tmp prefix strictly keeping all Unix sockets (including hc holder.sock) < 104B on Darwin (R5).
	rootDir, err := os.MkdirTemp("/tmp", "thc-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })

	hcSession := "e2e"
	xdgState := filepath.Join(rootDir, "s")
	xdgConfig := filepath.Join(rootDir, "c")
	xdgRuntime := filepath.Join(rootDir, "r")
	teaHome := filepath.Join(rootDir, "t")
	hcSocket := filepath.Join(xdgState, "herdr-core", hcSession, hcSession+".sock")
	bridgeSock := filepath.Join(rootDir, "b.sock")
	daemonState := filepath.Join(rootDir, "daemon.json")

	for _, d := range []string{xdgState, xdgConfig, xdgRuntime, teaHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", d, err)
		}
	}
	// Assert Darwin AF_UNIX 104-byte safety including hc's `.holder.<8hex>.sock` (+16B).
	if len(hcSocket)+16 >= 104 || len(bridgeSock) >= 104 {
		t.Fatalf("unix socket path too long for Darwin AF_UNIX 104B limit: hc=%d bridge=%d", len(hcSocket)+16, len(bridgeSock))
	}

	isolatedEnv := append(os.Environ(),
		"HC_SESSION="+hcSession,
		"XDG_STATE_HOME="+xdgState,
		"XDG_CONFIG_HOME="+xdgConfig,
		"XDG_RUNTIME_DIR="+xdgRuntime,
		"HC_SOCKET="+hcSocket,
		"TEA_HOME="+teaHome,
	)

	// 1. Build and launch real tea-relay binary from sibling repo
	relayDir, err := filepath.Abs(filepath.Join("..", "..", "..", "tea-relay"))
	if err != nil {
		t.Fatalf("abs tea-relay: %v", err)
	}
	teaDir, err := filepath.Abs(filepath.Join("..", "..", "..", "tea"))
	if err != nil {
		t.Fatalf("abs tea: %v", err)
	}
	relayBin := filepath.Join(rootDir, "tea-relay")

	buildRelay := exec.Command("go", "build", "-o", relayBin, "./cmd/tea-relay")
	buildRelay.Dir = relayDir
	if out, err := buildRelay.CombinedOutput(); err != nil {
		t.Fatalf("build tea-relay: %v\n%s", err, out)
	}

	relayAddr := freeLoopbackAddr(t)
	relayToken := "e2e-host-secret-token"
	relayCmd := exec.Command(relayBin, "-addr", relayAddr, "-token", relayToken)
	var relayLogs syncBuffer
	relayCmd.Stdout = &relayLogs
	relayCmd.Stderr = &relayLogs
	if err := relayCmd.Start(); err != nil {
		t.Fatalf("start tea-relay: %v", err)
	}
	t.Cleanup(func() {
		_ = relayCmd.Process.Kill()
		_, _ = relayCmd.Process.Wait()
	})

	healthURL := "http://" + relayAddr + "/healthz"
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		resp, err := http.Get(healthURL)
		if err == nil && resp.StatusCode == http.StatusOK {
			resp.Body.Close()
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// 2. Boot isolated hc daemon (never touches user's default hc session!)
	bootHC := exec.Command(hcBin, "ls")
	bootHC.Env = isolatedEnv
	if out, err := bootHC.CombinedOutput(); err != nil {
		t.Fatalf("start isolated hc: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		stopHC := exec.Command(hcBin, "server", "stop")
		stopHC.Env = isolatedEnv
		_ = stopHC.Run()
	})

	// 3. Start real tea-hc daemon against isolated hc + real tea-relay binary
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	relayWS := "ws://" + relayAddr
	d, err := daemon.New(daemon.Options{
		StatePath:      daemonState,
		BridgeSockPath: bridgeSock,
		HCSocketPath:   hcSocket,
		RelayURL:       relayWS,
		RelayAuthToken: relayToken,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	// 4. Connect real hostclient.Client over real tea-relay E2E X25519+AES-GCM
	client := hostclient.NewClientWithOptions(hostclient.HostProfile{
		ID:          "e2e-host",
		Name:        "E2E Host",
		RelayURL:    relayWS,
		ConnectCode: d.StateSnapshot().ConnectCode,
	}, hostclient.ClientOptions{
		ReconnectMin: 50 * time.Millisecond,
		ReconnectMax: 200 * time.Millisecond,
	})
	if err := client.Start(ctx); err != nil {
		t.Fatalf("hostclient.Start: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if client.Status().State == "connected" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if st := client.Status(); st.State != "connected" || st.Transport != "relay" {
		t.Fatalf("expected connected via relay, got %+v\nrelay logs:\n%s", st, relayLogs.String())
	}

	// 5. S9: Create a real isolated hc shell terminal, attach PTY over E2E relay, run command & resize!
	shellRaw, err := client.Request(ctx, "session.create", proto.SessionCreateParams{Cwd: rootDir, Kind: "shell"})
	if err != nil {
		t.Fatalf("session.create shell: %v", err)
	}
	var shellCreated struct {
		Session proto.SessionItem `json:"session"`
	}
	if err := json.Unmarshal(shellRaw, &shellCreated); err != nil || shellCreated.Session.ID == "" {
		t.Fatalf("unexpected shell create response: %s err=%v", shellRaw, err)
	}

	attachRaw, err := client.Request(ctx, "terminal.attach", proto.TerminalAttachParams{
		SessionID: shellCreated.Session.ID,
		Cols:      80,
		Rows:      24,
	})
	if err != nil {
		t.Fatalf("terminal.attach: %v", err)
	}
	var attachRes proto.TerminalAttachResult
	_ = json.Unmarshal(attachRaw, &attachRes)
	if err := client.ResizePTY(ctx, attachRes.TermChannelID, 100, 32); err != nil {
		t.Fatalf("ResizePTY: %v", err)
	}
	if err := client.WritePTY(ctx, attachRes.TermChannelID, []byte("echo TEA_HC_PTY_VERIFIED\r")); err != nil {
		t.Fatalf("WritePTY: %v", err)
	}
	var ptyOut bytes.Buffer
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		select {
		case chunk := <-client.PTYChunks():
			ptyOut.Write(chunk.Data)
		case <-time.After(50 * time.Millisecond):
		}
		if strings.Contains(ptyOut.String(), "TEA_HC_PTY_VERIFIED") {
			break
		}
	}
	if !strings.Contains(ptyOut.String(), "TEA_HC_PTY_VERIFIED") {
		t.Fatalf("expected PTY command echo over E2E relay, got %q", ptyOut.String())
	}

	// 6. S5 + S6 + S7 + Tree JSONL: Run real built @futuretea/tea hc-bridge + interaction-bridge in an isolated hc terminal!
	sessionFile := filepath.Join(rootDir, "tea-session.jsonl")
	jsonl := `{"type":"session","version":3,"id":"e2e-tea-s1","timestamp":"2026-12-29T00:00:00Z","cwd":"` + rootDir + `"}
{"type":"message","id":"m1","parentId":null,"timestamp":"2026-12-29T00:00:01Z","message":{"role":"user","content":"initial prompt"}}
{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-12-29T00:00:02Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hidden chain"},{"type":"text","text":"initial reply"}]}}
{"type":"message","id":"m3_rewound","parentId":"m2","timestamp":"2026-12-29T00:00:03Z","message":{"role":"user","content":"discarded branch"}}
{"type":"message","id":"m4_active","parentId":"m2","timestamp":"2026-12-29T00:00:04Z","message":{"role":"user","content":"active branch"}}
`
	if err := os.WriteFile(sessionFile, []byte(jsonl), 0o600); err != nil {
		t.Fatalf("write session jsonl: %v", err)
	}

	driverScript := filepath.Join(rootDir, "tea-driver.mjs")
	scriptBody := fmt.Sprintf(`
import { registerInteractionBridgeExtension } from %q;
import { registerHcBridgeExtension } from %q;

const handlers = new Map();
const bus = new Map();
const availableModels = [
  { provider: "anthropic", id: "claude-sonnet-4", name: "Claude Sonnet 4", reasoning: true },
  { provider: "openai", id: "gpt-5.2", name: "GPT-5.2", reasoning: true },
];
let currentModel = availableModels[0];
let thinkingLevel = "medium";
let leafId = "m4_active";

const pi = {
  events: {
    emit(ch, data) { for (const fn of [...(bus.get(ch) ?? [])]) fn(data); },
    on(ch, fn) {
      let s = bus.get(ch);
      if (!s) { s = new Set(); bus.set(ch, s); }
      s.add(fn);
      return () => s.delete(fn);
    },
  },
  on(ev, fn) {
    const arr = handlers.get(ev) ?? [];
    arr.push(fn);
    handlers.set(ev, arr);
    return () => {};
  },
  async setModel(m) {
    currentModel = m;
    for (const fn of handlers.get("model_select") ?? []) await fn({ model: m }, ctx);
    return true;
  },
  getThinkingLevel() { return thinkingLevel; },
  setThinkingLevel(lvl) {
    thinkingLevel = lvl;
    for (const fn of handlers.get("thinking_level_select") ?? []) fn({ level: lvl }, ctx);
  },
  sendUserMessage(text) {
    setTimeout(async () => {
      for (const fn of handlers.get("agent_start") ?? []) await fn({}, ctx);
      const token = "ghp_" + "1234567890123456789012345678901234567890";
      const partialText = "Reply to " + text + " secret=" + token;
      for (const fn of handlers.get("message_update") ?? []) {
        await fn({
          message: { id: "msg-e2e", role: "assistant" },
          assistantMessageEvent: {
            type: "text_end",
            contentIndex: 0,
            partial: { content: [{ type: "text", text: partialText }] },
          },
        }, ctx);
      }
      pi.events.emit("tea:turn-settled", {
        aborted: false,
        text: "Reply to " + text + " [settled]",
        hasAssistantReply: true,
      });
      for (const fn of handlers.get("agent_settled") ?? []) await fn({}, ctx);
      if (text === "TRIGGER_PLAN") {
        const res = await bridge.requestPlanReview({
          planId: "plan-e2e",
          revision: 1,
          title: "Choose Approach",
          content: "Compare A vs B",
          options: [{ label: "Option A" }, { label: "Option B" }],
          canUseTui: true,
          runTui: (sig) => new Promise((resolve) => {
            sig.addEventListener("abort", () => resolve({ kind: "close" }), { once: true });
          }),
        });
        const chosen = res.source === "external" && res.response.kind === "approve" ? res.response.selectedOptionLabel : "none";
        pi.events.emit("tea:turn-settled", {
          aborted: false,
          text: "APPROVED_OPTION=" + chosen,
          hasAssistantReply: true,
        });
      }
    }, 20);
  },
};

const ctx = {
  cwd: %q,
  hasUI: true,
  mode: "interactive",
  model: currentModel,
  abort() {},
  modelRegistry: {
    getAvailable() { return availableModels; },
  },
  sessionManager: {
    getSessionId() { return "e2e-tea-s1"; },
    getSessionFile() { return %q; },
    getCwd() { return %q; },
    getSessionName() { return "E2E Tea Session"; },
    getLeafId() { return leafId; },
  },
};

const bridge = registerInteractionBridgeExtension(pi);
registerHcBridgeExtension(pi, process.env);
for (const fn of handlers.get("session_start") ?? []) await fn({ reason: "startup" }, ctx);

setInterval(() => {}, 1000);
`,
		filepath.Join(teaDir, "dist", "extensions", "session", "interaction-bridge.js"),
		filepath.Join(teaDir, "dist", "extensions", "session", "hc-bridge", "index.js"),
		rootDir, sessionFile, rootDir,
	)
	if err := os.WriteFile(driverScript, []byte(scriptBody), 0o600); err != nil {
		t.Fatalf("write driver script: %v", err)
	}

	hcRaw := hcclient.New(hcSocket)
	teaTerm, err := hcRaw.RunTerminal(ctx, hcclient.RunParams{
		Argv:     []string{nodeBin, driverScript},
		Cwd:      rootDir,
		NoParent: true,
		Keep:     true,
		Env: map[string]string{
			"TEA_HC_BRIDGE_SOCK": bridgeSock,
		},
	})
	if err != nil {
		t.Fatalf("RunTerminal tea driver: %v", err)
	}
	teaKey := "hc:" + teaTerm.Address

	// Wait until real built @futuretea/tea hc-bridge binds over Unix socket + LOCAL_PEERCRED
	var boundSession *proto.SessionItem
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
		rawList, err := client.Request(ctx, "sessions.list", nil)
		if err == nil {
			var res struct {
				Sessions []proto.SessionItem `json:"sessions"`
			}
			_ = json.Unmarshal(rawList, &res)
			for i := range res.Sessions {
				if res.Sessions[i].ID == teaKey && res.Sessions[i].TeaBound {
					boundSession = &res.Sessions[i]
					break
				}
			}
		}
		if boundSession != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if boundSession == nil {
		out, _ := exec.Command(hcBin, "read", teaTerm.Address).CombinedOutput()
		t.Fatalf("tea hc-bridge did not bind session %s via real bridge.sock (out=%s)", teaKey, out)
	}

	// Verify active-branch Pi JSONL history excludes m3_rewound and strips thinking!
	histRaw, err := client.Request(ctx, "session.history", proto.SessionHistoryParams{SessionID: teaKey, Limit: 20})
	if err != nil {
		t.Fatalf("session.history: %v", err)
	}
	var histPage transcript.Page
	_ = json.Unmarshal(histRaw, &histPage)
	if len(histPage.Entries) != 3 || histPage.Entries[2].ID != "m4_active" || strings.Contains(histPage.Entries[1].Text, "hidden chain") {
		t.Fatalf("unexpected tree branch history: %+v", histPage)
	}

	// Verify session.models, session.set_model, session.set_thinking over E2E relay
	if _, err := client.Request(ctx, "session.models", proto.SessionIDParams{SessionID: teaKey}); err != nil {
		t.Fatalf("session.models: %v", err)
	}
	if _, err := client.Request(ctx, "session.set_model", proto.SetModelParams{
		SessionID: teaKey, Provider: "openai", ModelID: "gpt-5.2",
	}); err != nil {
		t.Fatalf("session.set_model: %v", err)
	}
	if _, err := client.Request(ctx, "session.set_thinking", proto.SetThinkingParams{
		SessionID: teaKey, Level: "high",
	}); err != nil {
		t.Fatalf("session.set_thinking: %v", err)
	}

	// Trigger prompt -> verify streaming redaction + multi-option plan approval (reject Option C, accept Option B!)
	if _, err := client.Request(ctx, "session.prompt", proto.SessionPromptParams{
		SessionID: teaKey, Text: "TRIGGER_PLAN",
	}); err != nil {
		t.Fatalf("session.prompt: %v", err)
	}

	var gotRedactedStream bool
	var planReqID string
	var gotApprovedOptionB bool
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		select {
		case ev := <-client.Events():
			switch ev.Event {
			case "chat.block_update":
				s := string(ev.Data)
				if strings.Contains(s, "1234567890123456789012345678901234567890") {
					t.Fatalf("unredacted GitHub token leaked in chat.block_update: %s", s)
				}
				if strings.Contains(s, "Reply to TRIGGER_PLAN") {
					gotRedactedStream = true
				}
			case "interaction.open":
				var openData struct {
					Payload struct {
						Request struct {
							RequestID string `json:"requestId"`
							Kind      string `json:"kind"`
						} `json:"request"`
					} `json:"payload"`
				}
				if json.Unmarshal(ev.Data, &openData) == nil && openData.Payload.Request.Kind == "plan_review" {
					planReqID = openData.Payload.Request.RequestID
					// First send invalid Option C (must be rejected fail-closed without closing plan!)
					_, _ = client.Request(ctx, "interaction.respond", proto.InteractionRespondParams{
						SessionID: teaKey,
						RequestID: planReqID,
						Response:  json.RawMessage(`{"kind":"approve","selectedOptionLabel":"Option C"}`),
					})
					// Now send valid Option B (must resolve plan with Option B!)
					if _, err := client.Request(ctx, "interaction.respond", proto.InteractionRespondParams{
						SessionID: teaKey,
						RequestID: planReqID,
						Response:  json.RawMessage(`{"kind":"approve","selectedOptionLabel":"Option B"}`),
					}); err != nil {
						t.Fatalf("interaction.respond Option B: %v", err)
					}
				}
			case "chat.settled":
				if strings.Contains(string(ev.Data), "APPROVED_OPTION=Option B") {
					gotApprovedOptionB = true
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
		if gotRedactedStream && gotApprovedOptionB {
			break
		}
	}
	if !gotRedactedStream {
		t.Fatalf("expected redacted chat.block_update stream event")
	}
	if !gotApprovedOptionB {
		t.Fatalf("expected plan approval with selectedOptionLabel=Option B (planReqID=%q)", planReqID)
	}
	// Verify tea-relay logs never contain plaintext or auth token
	if strings.Contains(relayLogs.String(), relayToken) || strings.Contains(relayLogs.String(), "TRIGGER_PLAN") {
		t.Fatalf("relay logs leaked secret or plaintext: %s", relayLogs.String())
	}
}
