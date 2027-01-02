package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

type cliTestHC struct {
	mu       sync.Mutex
	terms    []hcclient.Terminal
	lastRun  hcclient.RunParams
	lastKeys []string
	lastExec hcclient.ExecParams
	execCode int
}

func (f *cliTestHC) ListTerminals(_ context.Context) ([]hcclient.Terminal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hcclient.Terminal(nil), f.terms...), nil
}

func (f *cliTestHC) RunTerminal(_ context.Context, p hcclient.RunParams) (hcclient.Terminal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastRun = p
	addr := p.Name
	if addr == "" {
		addr = "t2"
	}
	t := hcclient.Terminal{Address: addr, Title: "cmd", Cwd: p.Cwd, Cols: 80, Rows: 24}
	f.terms = append(f.terms, t)
	return t, nil
}

func (f *cliTestHC) KillTerminal(_ context.Context, _ string) error   { return nil }
func (f *cliTestHC) RemoveTerminal(_ context.Context, _ string) error { return nil }
func (f *cliTestHC) ServerStatus(_ context.Context) (hcclient.ServerStatusResult, error) {
	return hcclient.ServerStatusResult{Version: "0.1.23"}, nil
}

func (f *cliTestHC) Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error) {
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

func (f *cliTestHC) Attach(_ context.Context, _ string, _, _ uint16, _ int) (daemon.PTYHandle, hcclient.Terminal, error) {
	return nil, hcclient.Terminal{}, nil
}

func (f *cliTestHC) ReadTerminal(_ context.Context, p hcclient.ReadParams) (hcclient.ReadResult, error) {
	return hcclient.ReadResult{Text: "line1\nline2\n", Complete: true, How: "screen"}, nil
}

func (f *cliTestHC) SendTerminal(_ context.Context, p hcclient.SendParams) (hcclient.SendResult, error) {
	started := true
	st := "idle"
	res := hcclient.SendResult{Started: &started, Status: &st, Turn: 2}
	if p.Wait {
		res.Wait = &hcclient.WaitResult{Terminal: p.Terminal, Ended: false, Reason: "status", Status: &st, Turn: 2}
	}
	return res, nil
}

func (f *cliTestHC) KeysTerminal(_ context.Context, p hcclient.KeysParams) (hcclient.KeysResult, error) {
	f.mu.Lock()
	f.lastKeys = append([]string(nil), p.Keys...)
	f.mu.Unlock()
	st := "idle"
	return hcclient.KeysResult{Status: &st, Turn: 3}, nil
}

func (f *cliTestHC) InterruptTerminal(_ context.Context, _ hcclient.InterruptParams) (hcclient.InterruptResult, error) {
	return hcclient.InterruptResult{Key: "ctrl+c", Outcome: "stopped"}, nil
}

func (f *cliTestHC) WaitTerminal(_ context.Context, p hcclient.WaitParams) (hcclient.WaitResult, error) {
	code := 0
	return hcclient.WaitResult{Terminal: p.Terminal, Ended: true, ExitCode: &code, Reason: "exit", Turn: 4}, nil
}

func (f *cliTestHC) Exec(_ context.Context, p hcclient.ExecParams) (hcclient.ExecResult, error) {
	f.mu.Lock()
	f.lastExec = p
	code := f.execCode
	f.mu.Unlock()
	return hcclient.ExecResult{
		Code:   &code,
		Ms:     9,
		Stdout: base64.StdEncoding.EncodeToString([]byte("out-data\n")),
		Stderr: base64.StdEncoding.EncodeToString([]byte("err-data\n")),
	}, nil
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "thc-cli-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func startTestDaemon(t *testing.T, hc *cliTestHC) (*daemon.Daemon, string) {
	t.Helper()
	dir := shortTempDir(t)
	statePath := filepath.Join(dir, "daemon.json")
	bridgeSock := filepath.Join(dir, "bridge.sock")
	d, err := daemon.New(daemon.Options{
		StatePath:      statePath,
		BridgeSockPath: bridgeSock,
		HCBackend:      hc,
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.Start(ctx); err != nil {
		cancel()
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	return d, statePath
}

func runCLI(args []string, ioCfg cli.IO) (int, string, string) {
	var out, errBuf bytes.Buffer
	ioCfg.Stdout = &out
	ioCfg.Stderr = &errBuf
	if ioCfg.Env == nil {
		ioCfg.Env = func(string) string { return "" }
	}
	code := cli.Run(context.Background(), args, ioCfg)
	return code, out.String(), errBuf.String()
}

func TestCLIHerdrOnlyFlowExecAndGuardrails(t *testing.T) {
	hc := &cliTestHC{
		terms: []hcclient.Terminal{{Address: "work", Title: "bash", Cwd: "/repo", Cols: 80, Rows: 24}},
	}
	_, statePath := startTestDaemon(t, hc)
	profilesPath := filepath.Join(t.TempDir(), "hosts.json")
	baseIO := cli.IO{DaemonStatePath: statePath, ProfilesPath: profilesPath, BuildVariant: "headless"}

	// 1. version & --skill
	if code, out, _ := runCLI([]string{"version", "--json"}, baseIO); code != 0 || !strings.Contains(out, `"headless"`) {
		t.Fatalf("version failed: code=%d out=%q", code, out)
	}
	if code, out, _ := runCLI([]string{"--skill"}, baseIO); code != 0 || !strings.Contains(out, "TEA_HC_PAIR_URI") {
		t.Fatalf("--skill failed: code=%d out=%q", code, out)
	}

	// 2. info --json (herdr-only: teaCount=0, hcConnected=true)
	code, out, errStr := runCLI([]string{"info", "--json"}, baseIO)
	if code != 0 || !strings.Contains(out, `"hcConnected":true`) || !strings.Contains(out, `"teaCount":0`) {
		t.Fatalf("info failed: code=%d out=%q err=%q", code, out, errStr)
	}

	// 3. ls
	code, out, errStr = runCLI([]string{"ls"}, baseIO)
	if code != 0 || !strings.Contains(out, "hc:work") {
		t.Fatalf("ls failed: code=%d out=%q err=%q", code, out, errStr)
	}

	// 4. exec propagates exact exit code and separates stdout/stderr
	hc.execCode = 7
	ioWithIn := baseIO
	ioWithIn.Stdin = strings.NewReader("payload")
	code, out, errStr = runCLI([]string{"exec", "--cwd", "/repo", "--stdin", "--", "sh", "-c", "exit 7"}, ioWithIn)
	if code != 7 || out != "out-data\n" || errStr != "err-data\n" {
		t.Fatalf("exec mismatch: code=%d out=%q err=%q", code, out, errStr)
	}
	if hc.lastExec.Input != base64.StdEncoding.EncodeToString([]byte("payload")) {
		t.Fatalf("expected stdin forwarded in base64, got %q", hc.lastExec.Input)
	}

	// 5. new + read + send + keys + interrupt + wait + kill guardrails
	code, out, errStr = runCLI([]string{"new", "--name", "build", "--cwd", "/repo", "--", "go", "test", "./..."}, baseIO)
	if code != 0 || strings.TrimSpace(out) != "hc:build" {
		t.Fatalf("new failed: code=%d out=%q err=%q", code, out, errStr)
	}
	if code, out, _ := runCLI([]string{"read", "hc:build", "--lines", "50"}, baseIO); code != 0 || out != "line1\nline2\n" {
		t.Fatalf("read failed: code=%d out=%q", code, out)
	}
	if code, _, errStr := runCLI([]string{"send", "hc:build", "echo hi", "--wait"}, baseIO); code != 0 {
		t.Fatalf("send failed: code=%d err=%q", code, errStr)
	}
	if code, _, errStr := runCLI([]string{"keys", "hc:build", "ctrl+c"}, baseIO); code != 0 || len(hc.lastKeys) != 1 || hc.lastKeys[0] != "ctrl+c" {
		t.Fatalf("keys failed: code=%d err=%q keys=%v", code, errStr, hc.lastKeys)
	}
	if code, out, _ := runCLI([]string{"interrupt", "hc:build"}, baseIO); code != 0 || !strings.Contains(out, "stopped") {
		t.Fatalf("interrupt failed: code=%d out=%q", code, out)
	}
	if code, out, _ := runCLI([]string{"wait", "hc:build", "--json"}, baseIO); code != 0 || !strings.Contains(out, `"ended":true`) {
		t.Fatalf("wait failed: code=%d out=%q", code, out)
	}
	// kill without --yes must fail with ExitUsage (2).
	if code, _, _ := runCLI([]string{"kill", "hc:build"}, baseIO); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage without --yes, got %d", code)
	}
	if code, _, errStr := runCLI([]string{"kill", "hc:build", "--yes"}, baseIO); code != 0 {
		t.Fatalf("kill --yes failed: code=%d err=%q", code, errStr)
	}
}

func TestCLIEphemeralSecretRedactionAndHostStore(t *testing.T) {
	hc := &cliTestHC{}
	d, _ := startTestDaemon(t, hc)
	wrongCode, _ := e2e.GenerateConnectCode()
	wrongEncoded, _ := e2e.EncodeConnectCode(wrongCode)
	badURI, _ := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    "wss://relay.example.com",
		LANURL:      d.LocalURL(),
		ConnectCode: wrongCode,
	})

	// Ephemeral env var with wrong connectCode must exit ExitAuth (3) and NEVER print secret URI or connectCode!
	profilesPath := filepath.Join(t.TempDir(), "hosts.json")
	ephemeralIO := cli.IO{
		ProfilesPath:    profilesPath,
		DaemonStatePath: filepath.Join(t.TempDir(), "nonexistent.json"),
		Env: func(k string) string {
			if k == "TEA_HC_PAIR_URI" {
				return badURI
			}
			return ""
		},
	}
	code, out, errStr := runCLI([]string{"info"}, ephemeralIO)
	if code != cli.ExitAuth {
		t.Fatalf("expected ExitAuth (3), got %d (out=%q err=%q)", code, out, errStr)
	}
	if strings.Contains(out+errStr, wrongEncoded) || strings.Contains(out+errStr, badURI) {
		t.Fatalf("secret leaked in CLI output! out=%q err=%q", out, errStr)
	}

	// host add --uri-stdin saves redacted profile, hosts lists it without connectCode, host rm requires --yes.
	addIO := cli.IO{
		ProfilesPath:    profilesPath,
		DaemonStatePath: filepath.Join(t.TempDir(), "nonexistent.json"),
		Stdin:           strings.NewReader(badURI + "\n"),
	}
	code, out, errStr = runCLI([]string{"host", "add", "devbox", "--uri-stdin"}, addIO)
	if code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "remote-") {
		t.Fatalf("host add failed: code=%d out=%q err=%q", code, out, errStr)
	}
	hostID := strings.TrimSpace(out)

	code, out, _ = runCLI([]string{"hosts", "--json"}, addIO)
	if code != 0 || !strings.Contains(out, hostID) || strings.Contains(out, wrongEncoded) {
		t.Fatalf("hosts --json failed or leaked secret: code=%d out=%q", code, out)
	}
	if code, _, _ := runCLI([]string{"host", "rm", hostID}, addIO); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for host rm without --yes, got %d", code)
	}
	if code, _, errStr := runCLI([]string{"host", "rm", hostID, "--yes"}, addIO); code != 0 {
		t.Fatalf("host rm --yes failed: code=%d err=%q", code, errStr)
	}
}

func TestCLITeaSendWaitPendingInteractionAndRespondGuardrail(t *testing.T) {
	hc := &cliTestHC{
		terms: []hcclient.Terminal{{Address: "t7", Title: "tea", Cwd: "/repo", Cols: 80, Rows: 24}},
	}
	d, statePath := startTestDaemon(t, hc)

	teaConn, err := net.Dial("unix", d.BridgeSocketPath())
	if err != nil {
		t.Fatalf("dial bridge.sock: %v", err)
	}
	defer teaConn.Close()
	_, _ = teaConn.Write([]byte(`{"type":"hello","protocol":1,"hcTerminalId":"t7","pid":99,"cwd":"/repo","sessionId":"s1","leafId":"l1"}` + "\n"))

	go func() {
		sc := bufio.NewScanner(teaConn)
		for sc.Scan() {
			var cmd struct {
				ID        string          `json:"id"`
				Type      string          `json:"type"`
				RequestID string          `json:"requestId"`
				Response  json.RawMessage `json:"response"`
			}
			if json.Unmarshal(sc.Bytes(), &cmd) != nil {
				continue
			}
			switch cmd.Type {
			case "prompt":
				res, _ := json.Marshal(map[string]any{"type": "cmd_result", "id": cmd.ID, "ok": true})
				_, _ = teaConn.Write(append(res, '\n'))
				time.Sleep(30 * time.Millisecond)
				_, _ = teaConn.Write([]byte(`{"type":"interaction_open","request":{"kind":"confirm","requestId":"req-42","title":"Confirm","message":"Run deploy?"}}` + "\n"))
			case "interaction_respond":
				var body struct {
					Kind string `json:"kind"`
				}
				_ = json.Unmarshal(cmd.Response, &body)
				if (cmd.RequestID == "req-42" && body.Kind == "approved") || (cmd.RequestID == "req-43" && body.Kind == "denied") {
					closed, _ := json.Marshal(map[string]any{"type": "interaction_closed", "requestId": cmd.RequestID, "reason": "resolved_by_external"})
					_, _ = teaConn.Write(append(closed, '\n'))
					if cmd.RequestID == "req-42" {
						_, _ = teaConn.Write([]byte(`{"type":"interaction_open","request":{"kind":"confirm","requestId":"req-43","title":"Confirm 2","message":"Delete?"}}` + "\n"))
					}
				}
				res, _ := json.Marshal(map[string]any{"type": "cmd_result", "id": cmd.ID, "ok": true})
				_, _ = teaConn.Write(append(res, '\n'))
			default:
				res, _ := json.Marshal(map[string]any{"type": "cmd_result", "id": cmd.ID, "ok": true})
				_, _ = teaConn.Write(append(res, '\n'))
			}
		}
	}()
	time.Sleep(60 * time.Millisecond)

	ioCfg := cli.IO{DaemonStatePath: statePath, ProfilesPath: filepath.Join(t.TempDir(), "hosts.json")}
	// Verify JSON mode returns pending_interaction + requestId.
	code, out, errStr := runCLI([]string{"send", "hc:t7", "deploy now", "--wait", "--json"}, ioCfg)
	if code != cli.ExitPendingOrTimeout || !strings.Contains(out, `"pending_interaction"`) || !strings.Contains(out, `"requestId":"req-42"`) {
		t.Fatalf("expected ExitPendingOrTimeout with req-42, got code=%d out=%q err=%q", code, out, errStr)
	}
	// Verify plain mode also extracts nested payload.request.requestId on stderr.
	code, _, errStr = runCLI([]string{"send", "hc:t7", "deploy now", "--wait"}, ioCfg)
	if code != cli.ExitPendingOrTimeout || !strings.Contains(errStr, "tea-hc respond hc:t7 req-42") {
		t.Fatalf("expected plain pending interaction hint with req-42, got code=%d err=%q", code, errStr)
	}

	// Approve without --allow-approve must be refused with ExitUsage (2).
	if code, _, _ := runCLI([]string{"respond", "hc:t7", "req-42", "--approve"}, ioCfg); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for --approve without --allow-approve, got %d", code)
	}
	// Approve with --allow-approve sends {"kind":"approved"} and verifies resolved_by_external.
	if code, out, errStr := runCLI([]string{"respond", "hc:t7", "req-42", "--approve", "--allow-approve", "--json"}, ioCfg); code != 0 || !strings.Contains(out, `"resolved_by_external"`) {
		t.Fatalf("respond --approve --allow-approve failed: code=%d out=%q err=%q", code, out, errStr)
	}
	// Deny on req-43 sends {"kind":"denied"} and verifies resolved_by_external without --allow-approve.
	if code, _, errStr := runCLI([]string{"respond", "hc:t7", "req-43", "--deny"}, ioCfg); code != 0 {
		t.Fatalf("respond --deny failed: code=%d err=%q", code, errStr)
	}
}

func TestCLIFlagParsingAndEdgeCases(t *testing.T) {
	hc := &cliTestHC{
		terms: []hcclient.Terminal{{Address: "work", Title: "bash", Cwd: "/repo", Cols: 80, Rows: 24}},
	}
	_, statePath := startTestDaemon(t, hc)
	ioCfg := cli.IO{DaemonStatePath: statePath, ProfilesPath: filepath.Join(t.TempDir(), "hosts.json")}

	// 1. Subcommand value matching global flag name (--output --json) must NOT be stolen as global --json!
	code, out, errStr := runCLI([]string{"wait", "hc:work", "--output", "--json"}, ioCfg)
	if code != 0 || strings.HasPrefix(strings.TrimSpace(out), "{") {
		t.Fatalf("expected plain wait output with --output=--json, got code=%d out=%q err=%q", code, out, errStr)
	}

	// 2. Explicit --host overrides TEA_HC_PAIR_URI env var.
	ioWithEnv := ioCfg
	ioWithEnv.Env = func(k string) string {
		if k == "TEA_HC_PAIR_URI" {
			return "tea-hc://connect?u=wss://unused.invalid&k=deadbeef"
		}
		return ""
	}
	if code, out, errStr := runCLI([]string{"info", "--host", "local", "--json"}, ioWithEnv); code != 0 || !strings.Contains(out, `"hcConnected":true`) {
		t.Fatalf("expected explicit --host local to override TEA_HC_PAIR_URI, got code=%d out=%q err=%q", code, out, errStr)
	}

	// 3. Negative --lines, unknown flags, and keys with "--" work as contracted.
	if code, _, _ := runCLI([]string{"read", "hc:work", "--lines", "-5"}, ioCfg); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for negative --lines, got %d", code)
	}
	if code, _, _ := runCLI([]string{"info", "--unknown-flag"}, ioCfg); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for unknown flag on info, got %d", code)
	}
	if code, _, _ := runCLI([]string{"host", "add", "--help"}, ioCfg); code != cli.ExitOK {
		t.Fatalf("expected ExitOK for host add --help, got %d", code)
	}
	if code, _, errStr := runCLI([]string{"keys", "hc:work", "--", "ctrl+c"}, ioCfg); code != 0 || len(hc.lastKeys) != 1 || hc.lastKeys[0] != "ctrl+c" {
		t.Fatalf("expected keys with -- to strip separator, got code=%d err=%q keys=%v", code, errStr, hc.lastKeys)
	}
}

func TestCLITokenAndCopyRoundTrip(t *testing.T) {
	hc := &cliTestHC{}
	_, statePath := startTestDaemon(t, hc)
	workDir := t.TempDir()
	ioCfg := cli.IO{DaemonStatePath: statePath, ProfilesPath: filepath.Join(t.TempDir(), "hosts.json")}

	// 1. Create scoped token, list redacted, and revoke with --yes.
	code, out, errStr := runCLI([]string{"token", "create", "--label", "chatgpt", "--role", "agent", "--root", workDir, "--no-exec", "--ttl", "1h", "--json"}, ioCfg)
	if code != 0 || !strings.Contains(out, `"label":"chatgpt"`) || !strings.Contains(out, `"allowExec":false`) {
		t.Fatalf("token create failed: code=%d out=%q err=%q", code, out, errStr)
	}
	var created struct {
		Token struct {
			ID string `json:"id"`
		} `json:"token"`
	}
	_ = json.Unmarshal([]byte(out), &created)
	if created.Token.ID == "" {
		t.Fatalf("missing token id: %s", out)
	}
	code, out, _ = runCLI([]string{"token", "ls", "--json"}, ioCfg)
	if code != 0 || !strings.Contains(out, created.Token.ID) || strings.Contains(out, "connectCode") {
		t.Fatalf("token ls failed or leaked secret: code=%d out=%q", code, out)
	}
	if code, _, _ := runCLI([]string{"token", "revoke", created.Token.ID}, ioCfg); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for token revoke without --yes, got %d", code)
	}
	if code, _, errStr := runCLI([]string{"token", "revoke", created.Token.ID, "--yes"}, ioCfg); code != 0 {
		t.Fatalf("token revoke --yes failed: code=%d err=%q", code, errStr)
	}

	// 2. cp upload + download round-trip with SHA-256 verification and overwrite guard.
	srcFile := filepath.Join(t.TempDir(), "local.txt")
	dstRemote := filepath.Join(workDir, "remote.txt")
	dstLocal := filepath.Join(t.TempDir(), "downloaded.txt")
	_ = os.WriteFile(srcFile, []byte("hello-cp-phase2\n"), 0o600)

	if code, out, errStr := runCLI([]string{"cp", srcFile, ":" + dstRemote, "--json"}, ioCfg); code != 0 || !strings.Contains(out, `"direction":"upload"`) {
		t.Fatalf("cp upload failed: code=%d out=%q err=%q", code, out, errStr)
	}
	if code, _, _ := runCLI([]string{"cp", srcFile, ":" + dstRemote}, ioCfg); code != cli.ExitError {
		t.Fatalf("expected error on duplicate remote upload without --overwrite, got %d", code)
	}
	if code, out, errStr := runCLI([]string{"cp", ":" + dstRemote, dstLocal, "--json"}, ioCfg); code != 0 || !strings.Contains(out, `"direction":"download"`) {
		t.Fatalf("cp download failed: code=%d out=%q err=%q", code, out, errStr)
	}
	got, err := os.ReadFile(dstLocal)
	if err != nil || string(got) != "hello-cp-phase2\n" {
		t.Fatalf("downloaded file mismatch: err=%v got=%q", err, got)
	}

	// P1-10: Explicit --host on token commands must NOT fall back to local daemon.json.
	if code, _, errStr := runCLI([]string{"--host", "nonexistent-prod", "token", "ls"}, ioCfg); code != cli.ExitUsage || !strings.Contains(errStr, "not found") {
		t.Fatalf("expected ExitUsage for --host nonexistent-prod token ls, got code=%d err=%q", code, errStr)
	}
	if code, _, _ := runCLI([]string{"--host", "local", "token", "ls", "--state", statePath}, ioCfg); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage when combining --host and --state, got %d", code)
	}
	if code, out, errStr := runCLI([]string{"--host", "local", "token", "ls", "--json"}, ioCfg); code != 0 || !strings.Contains(out, `"tokens"`) {
		t.Fatalf("expected explicit --host local token ls to work over RPC, got code=%d out=%q err=%q", code, out, errStr)
	}

	// P2-13: Local FIFO upload must fail immediately with ExitUsage without blocking.
	fifoSrc := filepath.Join(t.TempDir(), "local.fifo")
	if err := syscall.Mkfifo(fifoSrc, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	if code, _, _ := runCLI([]string{"cp", fifoSrc, ":" + filepath.Join(workDir, "from-fifo.txt")}, ioCfg); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for FIFO upload, got %d", code)
	}
}

func TestCLIAgentDXPromptHostUpsertAndAsk(t *testing.T) {
	// 1. host add <alias>: idempotent for same URI, refuses conflict without --overwrite, replaces with --overwrite.
	profilesPath := filepath.Join(t.TempDir(), "hosts.json")
	code1, _ := e2e.GenerateConnectCode()
	code2, _ := e2e.GenerateConnectCode()
	uri1, _ := e2e.FormatPairingURI(e2e.PairingURI{RelayURL: "wss://relay1.example.com", ConnectCode: code1})
	uri2, _ := e2e.FormatPairingURI(e2e.PairingURI{RelayURL: "wss://relay2.example.com", ConnectCode: code2})
	noDaemon := filepath.Join(t.TempDir(), "none.json")

	add1 := cli.IO{ProfilesPath: profilesPath, DaemonStatePath: noDaemon, Stdin: strings.NewReader(uri1)}
	c, id1, errStr := runCLI([]string{"host", "add", "dev-mac", "--uri-stdin"}, add1)
	if c != 0 {
		t.Fatalf("host add 1 failed: code=%d err=%q", c, errStr)
	}
	// Reserved name "local" is rejected.
	addLocal := cli.IO{ProfilesPath: profilesPath, DaemonStatePath: noDaemon, Stdin: strings.NewReader(uri1)}
	if c, _, _ := runCLI([]string{"host", "add", "local", "--uri-stdin"}, addLocal); c != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for reserved alias local, got %d", c)
	}
	// Exact same URI under same alias is an idempotent no-op.
	addSame := cli.IO{ProfilesPath: profilesPath, DaemonStatePath: noDaemon, Stdin: strings.NewReader(uri1)}
	c, idSame, errStr := runCLI([]string{"host", "add", "DEV-MAC", "--uri-stdin"}, addSame)
	if c != 0 || strings.TrimSpace(id1) != strings.TrimSpace(idSame) {
		t.Fatalf("expected idempotent no-op for same URI, got id1=%q idSame=%q code=%d err=%q", id1, idSame, c, errStr)
	}
	// Different URI under same alias MUST fail without --overwrite.
	addConflict := cli.IO{ProfilesPath: profilesPath, DaemonStatePath: noDaemon, Stdin: strings.NewReader(uri2)}
	if c, _, errStr := runCLI([]string{"host", "add", "DEV-MAC", "--uri-stdin"}, addConflict); c != cli.ExitUsage || !strings.Contains(errStr, "--overwrite") {
		t.Fatalf("expected ExitUsage conflict warning, got code=%d err=%q", c, errStr)
	}
	// Explicit --overwrite replaces in-place preserving ID.
	addOverwrite := cli.IO{ProfilesPath: profilesPath, DaemonStatePath: noDaemon, Stdin: strings.NewReader(uri2)}
	c, id2, errStr := runCLI([]string{"host", "add", "DEV-MAC", "--overwrite", "--uri-stdin"}, addOverwrite)
	if c != 0 || strings.TrimSpace(id1) != strings.TrimSpace(id2) {
		t.Fatalf("expected --overwrite to preserve ID, got id1=%q id2=%q code=%d err=%q", id1, id2, c, errStr)
	}
	_, hostsOut, _ := runCLI([]string{"hosts", "--json"}, addOverwrite)
	if strings.Contains(hostsOut, "relay1.example.com") || !strings.Contains(hostsOut, "relay2.example.com") {
		t.Fatalf("expected updated relay2 URL only, got %s", hostsOut)
	}

	// 2. token create --prompt fails closed without relayUrl, succeeds with custom --host-name and version check.
	stateDir := t.TempDir()
	offlineState := filepath.Join(stateDir, "daemon.json")
	st, err := daemon.LoadOrCreateState(offlineState)
	if err != nil {
		t.Fatalf("LoadOrCreateState: %v", err)
	}
	ioNoRelay := cli.IO{DaemonStatePath: offlineState, ProfilesPath: profilesPath, Version: "0.4.0"}
	if c, _, _ := runCLI([]string{"token", "create", "--label", "cg", "--prompt"}, ioNoRelay); c == 0 {
		t.Fatalf("expected --prompt without relayUrl to fail")
	}
	st.RelayURL = "wss://relay.example.com"
	if err := daemon.SaveState(offlineState, st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	workDir := t.TempDir()
	c, promptOut, errStr := runCLI([]string{"token", "create", "--label", "cg", "--host-name", "My-Work-Mac.local", "--root", workDir, "--ttl", "1h", "--prompt"}, ioNoRelay)
	if c != 0 ||
		!strings.Contains(promptOut, "MIN_VER='0.4.0'") ||
		!strings.Contains(promptOut, "tea-hc host add 'my-work-mac' --uri-stdin") ||
		!strings.Contains(promptOut, "tea-hc --host 'my-work-mac' doctor --json") ||
		!strings.Contains(promptOut, "tea-hc --host 'my-work-mac' info --json") ||
		!strings.Contains(promptOut, "tea-hc --skill") {
		t.Fatalf("token create --prompt mismatch: code=%d out=%q err=%q", c, promptOut, errStr)
	}

	// 3. tea-hc ask: single connection create -> wait teaBound -> prompt -> chat.settled -> auto-kill (and --keep / interaction.open retention).
	hc := &cliTestHC{
		terms: []hcclient.Terminal{{Address: "t7", Title: "tea", Cwd: workDir, Cols: 80, Rows: 24}},
	}
	d, statePath := startTestDaemon(t, hc)
	ioCfg := cli.IO{DaemonStatePath: statePath, ProfilesPath: profilesPath}

	teaConn, err := net.Dial("unix", d.BridgeSocketPath())
	if err != nil {
		t.Fatalf("dial bridge.sock: %v", err)
	}
	defer teaConn.Close()
	_, _ = teaConn.Write([]byte(`{"type":"hello","protocol":1,"hcTerminalId":"t7","pid":99,"cwd":"` + workDir + `","sessionId":"s-ask","leafId":"l1"}` + "\n"))

	go func() {
		sc := bufio.NewScanner(teaConn)
		for sc.Scan() {
			var cmd struct {
				ID   string `json:"id"`
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(sc.Bytes(), &cmd) != nil {
				continue
			}
			res, _ := json.Marshal(map[string]any{"type": "cmd_result", "id": cmd.ID, "ok": true})
			_, _ = teaConn.Write(append(res, '\n'))
			if cmd.Type == "prompt" {
				time.Sleep(25 * time.Millisecond)
				if strings.Contains(cmd.Text, "NEED_APPROVAL") {
					_, _ = teaConn.Write([]byte(`{"type":"interaction_open","request":{"kind":"confirm","requestId":"req-ask","title":"Approve","message":"ok?"}}` + "\n"))
				} else if strings.Contains(cmd.Text, "FAIL_TURN") {
					_, _ = teaConn.Write([]byte(`{"type":"turn_settled","leafId":"l2","aborted":true,"hasAssistantReply":false,"error":"model quota exceeded"}` + "\n"))
				} else {
					_, _ = teaConn.Write([]byte(`{"type":"turn_settled","leafId":"l2","text":"ASK_REPLY_OK"}` + "\n"))
				}
			}
		}
	}()
	time.Sleep(60 * time.Millisecond)

	// Reusing --session hc:t7 returns reply text cleanly without killing.
	c, out, errStr := runCLI([]string{"ask", "--session", "hc:t7", "say hi"}, ioCfg)
	if c != 0 || strings.TrimSpace(out) != "ASK_REPLY_OK" {
		t.Fatalf("ask --session failed: code=%d out=%q err=%q", c, out, errStr)
	}
	// JSON mode returns structured settled JSON.
	c, out, errStr = runCLI([]string{"ask", "--session", "hc:t7", "--json", "say hi"}, ioCfg)
	if c != 0 || !strings.Contains(out, `"reply":"ASK_REPLY_OK"`) || !strings.Contains(out, `"kept":true`) {
		t.Fatalf("ask --json failed: code=%d out=%q err=%q", c, out, errStr)
	}
	// Failed/aborted turn MUST return non-zero ExitError in BOTH plain and --json modes without leaking stale reply!
	c, out, errStr = runCLI([]string{"ask", "--session", "hc:t7", "--json", "FAIL_TURN"}, ioCfg)
	if c != cli.ExitError || !strings.Contains(out, `"model quota exceeded"`) || strings.Contains(out, "ASK_REPLY_OK") {
		t.Fatalf("expected ExitError on failed turn without stale reply: code=%d out=%q err=%q", c, out, errStr)
	}
	// Pending interaction returns exit code 4 (ExitPendingOrTimeout).
	c, out, _ = runCLI([]string{"ask", "--session", "hc:t7", "--json", "NEED_APPROVAL"}, ioCfg)
	if c != cli.ExitPendingOrTimeout || !strings.Contains(out, `"pending_interaction"`) || !strings.Contains(out, `"req-ask"`) {
		t.Fatalf("ask pending interaction mismatch: code=%d out=%q", c, out)
	}
	// Conflicting flags (--session + --cwd) fail with ExitUsage.
	if c, _, _ := runCLI([]string{"ask", "--session", "hc:t7", "--cwd", workDir, "hi"}, ioCfg); c != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for --session + --cwd, got %d", c)
	}
}

func TestVersionHelpAndTokenRoleValidationExitUsage(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "daemon.json")
	ioCfg := cli.IO{DaemonStatePath: statePath, ProfilesPath: filepath.Join(dir, "hosts.json")}

	if c, out, _ := runCLI([]string{"version", "--help"}, ioCfg); c != cli.ExitOK || !strings.Contains(out, "tea-hc version") {
		t.Fatalf("version --help: code=%d out=%q", c, out)
	}
	if c, out, _ := runCLI([]string{"help", "pair"}, ioCfg); c != cli.ExitOK || !strings.Contains(out, "tea-hc pair") {
		t.Fatalf("help pair: code=%d out=%q", c, out)
	}

	// Invalid --role must return ExitUsage (2) and MUST NOT create daemon.json.
	if c, _, errOut := runCLI([]string{"token", "create", "--label", "bad", "--role", "superuser", "--state", statePath}, ioCfg); c != cli.ExitUsage || !strings.Contains(errOut, "invalid --role") {
		t.Fatalf("expected ExitUsage for bad role, got code=%d err=%q", c, errOut)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("invalid token create must not create daemon.json, stat err=%v", err)
	}
	if c, _, _ := runCLI([]string{"token", "create", "--label", "bad-admin", "--role", "admin", "--root", "/tmp", "--state", statePath}, ioCfg); c != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for --role admin + --root, got %d", c)
	}
}
