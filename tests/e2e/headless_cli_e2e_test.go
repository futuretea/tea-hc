package e2e_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHeadlessCLIHerdrOnlyViaRelayE2E(t *testing.T) {
	if os.Getenv("TEA_HC_E2E") != "1" {
		t.Skip("set TEA_HC_E2E=1 to run full cross-repo headless CLI E2E test")
	}
	hcBin, err := exec.LookPath("hc")
	if err != nil {
		t.Fatalf("hc binary required for E2E test: %v", err)
	}

	rootDir, err := os.MkdirTemp("/tmp", "thc-hl-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rootDir) })

	hcSession := "hl"
	xdgState := filepath.Join(rootDir, "s")
	xdgConfig := filepath.Join(rootDir, "c")
	xdgRuntime := filepath.Join(rootDir, "r")
	hcSocket := filepath.Join(xdgState, "herdr-core", hcSession, hcSession+".sock")
	bridgeSock := filepath.Join(rootDir, "b.sock")
	daemonState := filepath.Join(rootDir, "daemon.json")
	for _, d := range []string{xdgState, xdgConfig, xdgRuntime} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", d, err)
		}
	}
	isolatedEnv := append(os.Environ(),
		"HC_SESSION="+hcSession,
		"XDG_STATE_HOME="+xdgState,
		"XDG_CONFIG_HOME="+xdgConfig,
		"XDG_RUNTIME_DIR="+xdgRuntime,
		"HC_SOCKET="+hcSocket,
	)

	// 1. Build real tea-relay and headless static tea-hc binary.
	relayDir, _ := filepath.Abs(filepath.Join("..", "..", "..", "tea-relay"))
	teaHCDir, _ := filepath.Abs(filepath.Join("..", ".."))
	relayBin := filepath.Join(rootDir, "tea-relay")
	headlessBin := filepath.Join(rootDir, "tea-hc-headless")

	buildRelay := exec.Command("go", "build", "-o", relayBin, "./cmd/tea-relay")
	buildRelay.Dir = relayDir
	if out, err := buildRelay.CombinedOutput(); err != nil {
		t.Fatalf("build tea-relay: %v\n%s", err, out)
	}
	buildHeadless := exec.Command("go", "build", "-tags", "headless", "-o", headlessBin, "./cmd/tea-hc")
	buildHeadless.Dir = teaHCDir
	buildHeadless.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := buildHeadless.CombinedOutput(); err != nil {
		t.Fatalf("build headless tea-hc: %v\n%s", err, out)
	}

	// 2. Start real tea-relay.
	relayAddr := freeLoopbackAddr(t)
	relayToken := "hl-e2e-token"
	relayCmd := exec.Command(relayBin, "-addr", relayAddr, "-token", relayToken)
	if err := relayCmd.Start(); err != nil {
		t.Fatalf("start tea-relay: %v", err)
	}
	t.Cleanup(func() {
		_ = relayCmd.Process.Kill()
		_, _ = relayCmd.Process.Wait()
	})
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		if resp, err := http.Get("http://" + relayAddr + "/healthz"); err == nil && resp.StatusCode == http.StatusOK {
			resp.Body.Close()
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// 3. Boot isolated herdr-core (NO tea installed or running!).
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

	// 4. Start headless tea-hc daemon connected to relay with audit log enabled.
	relayWS := "ws://" + relayAddr
	auditPath := filepath.Join(rootDir, "audit.jsonl")
	daemonCmd := exec.Command(headlessBin, "daemon",
		"-state", daemonState,
		"-bridge-sock", bridgeSock,
		"-hc-sock", hcSocket,
		"-audit-log", auditPath,
		"-relay", relayWS,
		"-relay-token", relayToken,
	)
	var daemonLogs syncBuffer
	daemonCmd.Stdout = &daemonLogs
	daemonCmd.Stderr = &daemonLogs
	if err := daemonCmd.Start(); err != nil {
		t.Fatalf("start headless daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = daemonCmd.Process.Kill()
		_, _ = daemonCmd.Process.Wait()
	})

	// Wait until daemon writes daemon.json and connects to relay.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if _, err := os.Stat(daemonState); err == nil {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	pairOut, err := exec.Command(headlessBin, "pair", "-state", daemonState).Output()
	if err != nil {
		t.Fatalf("tea-hc pair failed: %v\ndaemon logs:\n%s", err, daemonLogs.String())
	}
	pairURI := strings.TrimSpace(string(pairOut))

	// Ephemeral container env: ONLY PATH + TEA_HC_PAIR_URI + empty XDG_CONFIG_HOME/XDG_STATE_HOME!
	emptyHome := filepath.Join(rootDir, "ephemeral-home")
	_ = os.MkdirAll(emptyHome, 0o700)
	clientEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + emptyHome,
		"XDG_CONFIG_HOME=" + filepath.Join(emptyHome, "cfg"),
		"XDG_STATE_HOME=" + filepath.Join(emptyHome, "state"),
		"TEA_HC_PAIR_URI=" + pairURI,
	}

	runClient := func(args ...string) (int, string, string) {
		cmd := exec.Command(headlessBin, args...)
		cmd.Env = clientEnv
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				t.Fatalf("run %v: %v", args, err)
			}
		}
		return code, stdout.String(), stderr.String()
	}

	// 5. info --json (retry briefly until daemon finishes registering on relay + connecting hc)
	var info map[string]any
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
		code, out, _ := runClient("info", "--json")
		if code == 0 && json.Unmarshal([]byte(out), &info) == nil && info["hcConnected"] == true {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if info["hcConnected"] != true || info["transport"] != "relay" || info["teaCount"] != float64(0) {
		t.Fatalf("unexpected herdr-only info: %+v\ndaemon logs:\n%s", info, daemonLogs.String())
	}

	// 6. One-shot exec propagates stdout, stderr, and non-zero exit code 3.
	code, out, errStr := runClient("exec", "--", "/bin/sh", "-c", "echo hello-from-inner; echo warn-err >&2; exit 3")
	if code != 3 || out != "hello-from-inner\n" || errStr != "warn-err\n" {
		t.Fatalf("exec mismatch: code=%d out=%q err=%q", code, out, errStr)
	}

	// 7. Create persistent terminal via herdr, wait for completion, read screen, then kill.
	code, out, errStr = runClient("new", "--name", "demo", "--", "/bin/sh", "-c", "echo terminal-ok; sleep 0.2")
	termID := strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(termID, "hc:") {
		t.Fatalf("new failed: code=%d out=%q err=%q", code, out, errStr)
	}
	code, out, errStr = runClient("wait", termID, "--timeout", "15s", "--json")
	if code != 0 || !strings.Contains(out, `"ended":true`) {
		t.Fatalf("wait failed: code=%d out=%q err=%q", code, out, errStr)
	}
	code, out, errStr = runClient("read", "hc:demo", "--lines", "20")
	if code != 0 || !strings.Contains(out, "terminal-ok") {
		t.Fatalf("read failed: code=%d out=%q err=%q", code, out, errStr)
	}
	code, _, errStr = runClient("kill", termID, "--yes")
	if code != 0 {
		t.Fatalf("kill failed: code=%d err=%q", code, errStr)
	}

	// 8. Phase 2 E2E over real tea-relay: issue a live scoped agent token (--root sandbox --no-exec),
	// connect over relay with ONLY the scoped URI, verify exec denied, cp inside sandbox succeeds,
	// cp outside sandbox denied, audit log records without secrets, and live revoke blocks reconnect!
	sandboxDir := filepath.Join(rootDir, "sandbox")
	_ = os.MkdirAll(sandboxDir, 0o700)
	tokCmd := exec.Command(headlessBin, "token", "create",
		"--state", daemonState,
		"--label", "e2e-agent",
		"--role", "agent",
		"--root", sandboxDir,
		"--no-exec",
		"--ttl", "1h",
		"--json",
	)
	tokOut, err := tokCmd.Output()
	if err != nil {
		t.Fatalf("token create failed: %v", err)
	}
	var tokRes struct {
		Token struct {
			ID string `json:"id"`
		} `json:"token"`
		PairingURI string `json:"pairingUri"`
	}
	if err := json.Unmarshal(tokOut, &tokRes); err != nil || tokRes.PairingURI == "" {
		t.Fatalf("unexpected token create JSON: %s", tokOut)
	}

	scopedEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + emptyHome,
		"XDG_CONFIG_HOME=" + filepath.Join(emptyHome, "cfg"),
		"XDG_STATE_HOME=" + filepath.Join(emptyHome, "state"),
		"TEA_HC_PAIR_URI=" + tokRes.PairingURI,
	}
	runScoped := func(args ...string) (int, string, string) {
		cmd := exec.Command(headlessBin, args...)
		cmd.Env = scopedEnv
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				t.Fatalf("runScoped %v: %v", args, err)
			}
		}
		return code, stdout.String(), stderr.String()
	}

	// Wait briefly for the live-created scoped token room to register on tea-relay.
	var scopedInfo map[string]any
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		c, o, _ := runScoped("info", "--json")
		if c == 0 && json.Unmarshal([]byte(o), &scopedInfo) == nil && scopedInfo["role"] == "agent" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if scopedInfo["role"] != "agent" {
		t.Fatalf("scoped token did not connect over relay: %+v", scopedInfo)
	}

	// exec must be forbidden for --no-exec agent token.
	if c, _, e := runScoped("exec", "--cwd", sandboxDir, "--", "/bin/echo", "nope"); c == 0 || !strings.Contains(e, "permission denied") {
		t.Fatalf("expected forbidden exec for --no-exec agent token, got code=%d err=%q", c, e)
	}

	// cp upload + download inside sandboxDir succeeds; outside sandboxDir is forbidden.
	localSrc := filepath.Join(rootDir, "src.txt")
	localDst := filepath.Join(rootDir, "dst.txt")
	remoteTarget := filepath.Join(sandboxDir, "hello.txt")
	_ = os.WriteFile(localSrc, []byte("phase2-e2e-payload\n"), 0o600)
	if c, _, e := runScoped("cp", localSrc, ":"+remoteTarget); c != 0 {
		t.Fatalf("scoped cp upload failed: code=%d err=%q", c, e)
	}
	if c, _, e := runScoped("cp", ":"+remoteTarget, localDst); c != 0 {
		t.Fatalf("scoped cp download failed: code=%d err=%q", c, e)
	}
	gotPayload, _ := os.ReadFile(localDst)
	if string(gotPayload) != "phase2-e2e-payload\n" {
		t.Fatalf("scoped cp payload mismatch: %q", gotPayload)
	}
	if c, _, e := runScoped("cp", ":"+daemonState, filepath.Join(rootDir, "stolen.json")); c == 0 || !strings.Contains(e, "permission denied") {
		t.Fatalf("expected forbidden cp outside allowedRoots, got code=%d err=%q", c, e)
	}

	// Live revoke immediately blocks further scoped connections over relay.
	if out, err := exec.Command(headlessBin, "token", "revoke", "--state", daemonState, tokRes.Token.ID, "--yes").CombinedOutput(); err != nil {
		t.Fatalf("token revoke failed: %v\n%s", err, out)
	}
	time.Sleep(150 * time.Millisecond)
	if c, _, _ := runScoped("info", "--json"); c == 0 {
		t.Fatalf("expected revoked scoped token to fail")
	}

	// Audit log exists with 0600 permissions, contains entries, and leaks no secrets.
	if infoStat, err := os.Lstat(auditPath); err != nil || infoStat.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 audit log, got err=%v stat=%v", err, infoStat)
	}
	auditRaw, _ := os.ReadFile(auditPath)
	if !strings.Contains(string(auditRaw), `"method":"file.put"`) || strings.Contains(string(auditRaw), tokRes.PairingURI) {
		t.Fatalf("audit log verification failed: %s", auditRaw)
	}
}
