package cli_test

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

func startFakeHealthzServer(t *testing.T, status int, okVal bool) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": okVal, "rooms": 1, "clients": 2})
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func startFakeHCSocket(t *testing.T) string {
	t.Helper()
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "hc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen hc mock: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID uint64 `json:"id"`
				}
				_ = json.Unmarshal(line, &req)
				resp, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"terminals": []hcclient.Terminal{{Address: "t1", Title: "sh", Cwd: "/tmp"}}},
				})
				_, _ = c.Write(append(resp, '\n'))
			}(conn)
		}
	}()
	return sock
}

func TestDoctorHostModePassAndFail(t *testing.T) {
	hc := &cliTestHC{
		terms: []hcclient.Terminal{{Address: "work", Title: "bash", Cwd: "/repo", Cols: 80, Rows: 24}},
	}
	_, statePath := startTestDaemon(t, hc)
	hcSock := startFakeHCSocket(t)
	relayWS := startFakeHealthzServer(t, http.StatusOK, true)

	ioCfg := cli.IO{
		DaemonStatePath: statePath,
		ProfilesPath:    filepath.Join(t.TempDir(), "hosts.json"),
	}
	code, out, errStr := runCLI([]string{"doctor", "--hc-sock", hcSock, "--relay", relayWS, "--json"}, ioCfg)
	if code != cli.ExitOK {
		t.Fatalf("expected host doctor PASS, got code=%d out=%q err=%q", code, out, errStr)
	}
	var report struct {
		Mode string `json:"mode"`
		OK   bool   `json:"ok"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil || report.Mode != "host" || !report.OK {
		t.Fatalf("unexpected doctor JSON: %q err=%v", out, err)
	}

	// Unreachable hc socket must fail host doctor with exit code 1.
	badSock := filepath.Join(shortTempDir(t), "missing.sock")
	code, out, _ = runCLI([]string{"doctor", "--hc-sock", badSock}, ioCfg)
	if code != cli.ExitError || !strings.Contains(out, "[FAIL] herdr_socket") {
		t.Fatalf("expected host doctor FAIL on missing hc socket, got code=%d out=%q", code, out)
	}

	// Symlink daemon.json must be refused.
	symPath := filepath.Join(t.TempDir(), "daemon-link.json")
	_ = os.Symlink(statePath, symPath)
	code, out, _ = runCLI([]string{"doctor", "--state", symPath, "--hc-sock", hcSock}, ioCfg)
	if code != cli.ExitError || !strings.Contains(out, "symlink") {
		t.Fatalf("expected symlink refusal, got code=%d out=%q", code, out)
	}
}

func TestDoctorClientModePassAuthFailAndRedaction(t *testing.T) {
	hc := &cliTestHC{
		terms: []hcclient.Terminal{{Address: "work", Title: "bash", Cwd: "/repo", Cols: 80, Rows: 24}},
	}
	d, _ := startTestDaemon(t, hc)
	relayWS := startFakeHealthzServer(t, http.StatusOK, true)

	goodCode, _ := e2e.DecodeConnectCode(d.StateSnapshot().ConnectCode)
	goodURI, _ := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    relayWS,
		LANURL:      d.LocalURL(),
		ConnectCode: goodCode,
	})
	goodIO := cli.IO{
		DaemonStatePath: filepath.Join(t.TempDir(), "none.json"),
		ProfilesPath:    filepath.Join(t.TempDir(), "hosts.json"),
		Env: func(k string) string {
			if k == "TEA_HC_PAIR_URI" {
				return goodURI
			}
			return ""
		},
	}
	code, out, errStr := runCLI([]string{"doctor", "--json"}, goodIO)
	if code != cli.ExitOK || !strings.Contains(out, `"mode":"client"`) || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("expected client doctor PASS, got code=%d out=%q err=%q", code, out, errStr)
	}
	if strings.Contains(out+errStr, d.StateSnapshot().ConnectCode) || strings.Contains(out+errStr, goodURI) {
		t.Fatalf("client doctor leaked secret: out=%q err=%q", out, errStr)
	}

	// Wrong connectCode must exit ExitAuth (3) and never leak secret.
	wrongCode, _ := e2e.GenerateConnectCode()
	wrongEncoded, _ := e2e.EncodeConnectCode(wrongCode)
	badURI, _ := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    relayWS,
		LANURL:      d.LocalURL(),
		ConnectCode: wrongCode,
	})
	badIO := goodIO
	badIO.Env = func(k string) string {
		if k == "TEA_HC_PAIR_URI" {
			return badURI
		}
		return ""
	}
	code, out, errStr = runCLI([]string{"doctor"}, badIO)
	if code != cli.ExitAuth {
		t.Fatalf("expected ExitAuth (3), got code=%d out=%q err=%q", code, out, errStr)
	}
	if strings.Contains(out+errStr, wrongEncoded) || strings.Contains(out+errStr, badURI) {
		t.Fatalf("client doctor auth failure leaked secret: out=%q err=%q", out, errStr)
	}
}

func TestDoctorAutoClientModeAndMultiHost(t *testing.T) {
	hc := &cliTestHC{
		terms: []hcclient.Terminal{{Address: "work", Title: "bash", Cwd: "/repo", Cols: 80, Rows: 24}},
	}
	d, _ := startTestDaemon(t, hc)
	relayWS := startFakeHealthzServer(t, http.StatusOK, true)
	goodCode, _ := e2e.DecodeConnectCode(d.StateSnapshot().ConnectCode)
	uri1, _ := e2e.FormatPairingURI(e2e.PairingURI{RelayURL: relayWS, LANURL: d.LocalURL(), ConnectCode: goodCode})
	code2, _ := e2e.GenerateConnectCode()
	uri2, _ := e2e.FormatPairingURI(e2e.PairingURI{RelayURL: relayWS, ConnectCode: code2})

	profilesPath := filepath.Join(t.TempDir(), "hosts.json")
	noDaemon := filepath.Join(t.TempDir(), "nonexistent-daemon.json")
	baseIO := cli.IO{DaemonStatePath: noDaemon, ProfilesPath: profilesPath}

	// Add 1 remote host: pure client machine with no daemon.json should auto-run client doctor!
	add1 := baseIO
	add1.Stdin = strings.NewReader(uri1)
	if c, _, errStr := runCLI([]string{"host", "add", "dev-mac", "--uri-stdin"}, add1); c != 0 {
		t.Fatalf("host add dev-mac: code=%d err=%q", c, errStr)
	}
	code, out, errStr := runCLI([]string{"doctor", "--json"}, baseIO)
	if code != cli.ExitOK || !strings.Contains(out, `"mode":"client"`) || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("expected auto client doctor PASS for single saved host, got code=%d out=%q err=%q", code, out, errStr)
	}

	// Add 2nd remote host: doctor without --host must stay in client mode and list aliases (ExitUsage).
	add2 := baseIO
	add2.Stdin = strings.NewReader(uri2)
	if c, _, errStr := runCLI([]string{"host", "add", "gpu-box", "--uri-stdin"}, add2); c != 0 {
		t.Fatalf("host add gpu-box: code=%d err=%q", c, errStr)
	}
	code, out, _ = runCLI([]string{"doctor", "--json"}, baseIO)
	if code != cli.ExitUsage || !strings.Contains(out, `"mode":"client"`) || !strings.Contains(out, "dev-mac") || !strings.Contains(out, "gpu-box") {
		t.Fatalf("expected multi-host client doctor ExitUsage listing aliases, got code=%d out=%q", code, out)
	}

	// Explicit --local forces host mode even when remote hosts are saved.
	code, out, _ = runCLI([]string{"doctor", "--local", "--hc-sock", filepath.Join(t.TempDir(), "none.sock"), "--json"}, baseIO)
	if !strings.Contains(out, `"mode":"host"`) {
		t.Fatalf("expected --local to force host doctor mode, got code=%d out=%q", code, out)
	}
}
