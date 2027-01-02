package hcclient_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
)

func filteredEnv(overrides ...string) []string {
	skip := map[string]bool{
		"HC_SOCKET":       true,
		"HC_SESSION":      true,
		"XDG_STATE_HOME":  true,
		"XDG_RUNTIME_DIR": true,
		"XDG_CONFIG_HOME": true,
	}
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if skip[k] {
			continue
		}
		out = append(out, kv)
	}
	return append(out, overrides...)
}

func TestRealHerdrCoreContract(t *testing.T) {
	hcBin, err := exec.LookPath("hc")
	if err != nil {
		t.Skip("hc binary not installed in PATH")
	}

	dir := shortTempDir(t)
	xdgState := filepath.Join(dir, "s")
	xdgRuntime := filepath.Join(dir, "r")
	xdgConfig := filepath.Join(dir, "c")
	for _, d := range []string{xdgState, xdgRuntime, xdgConfig} {
		_ = os.MkdirAll(d, 0o700)
	}
	session := "ct"
	sock := hcclient.ResolveSocketPath(map[string]string{
		"HC_SESSION":      session,
		"XDG_STATE_HOME":  xdgState,
		"XDG_RUNTIME_DIR": xdgRuntime,
		"HOME":            dir,
	}, runtime.GOOS)
	env := filteredEnv(
		"HC_SESSION="+session,
		"HC_SOCKET="+sock,
		"XDG_STATE_HOME="+xdgState,
		"XDG_RUNTIME_DIR="+xdgRuntime,
		"XDG_CONFIG_HOME="+xdgConfig,
	)
	runHC := func(args ...string) (string, error) {
		cmd := exec.Command(hcBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Start an isolated herdr-core instance via a trivial exec and ensure it is stopped on cleanup.
	if out, err := runHC("exec", "--", "true"); err != nil {
		t.Skipf("unable to start isolated herdr-core (%v): %s", err, strings.TrimSpace(out))
	}
	t.Cleanup(func() {
		_, _ = runHC("server", "stop")
	})

	client := hcclient.New(sock)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. server.status
	st, err := client.ServerStatus(ctx)
	if err != nil || st.Version == "" || st.PID <= 0 {
		t.Fatalf("ServerStatus failed: st=%+v err=%v", st, err)
	}

	// 2. machine.exec
	execRes, err := client.Exec(ctx, hcclient.ExecParams{Argv: []string{"echo", "contract-ok"}, Cwd: dir})
	if err != nil || execRes.Code == nil || *execRes.Code != 0 {
		t.Fatalf("Exec failed: res=%+v err=%v", execRes, err)
	}

	// 3. events.subscribe + live created -> title -> finished -> removed lifecycle
	_, _, eventsCh, closeSub, err := client.Subscribe(ctx)
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	defer closeSub()

	term, err := client.RunTerminal(ctx, hcclient.RunParams{
		Argv:     []string{"sh", "-c", `printf '\033]0;hc-contract-title\007'; echo CONTRACT_LINE; sleep 5`},
		Cwd:      dir,
		NoParent: true,
		Keep:     true,
	})
	if err != nil || term.Address == "" {
		t.Fatalf("RunTerminal failed: term=%+v err=%v", term, err)
	}

	// Collect events asynchronously while driving kill + rm.
	gotCreated := false
	gotTitle := false
	gotFinished := false
	gotRemoved := false
	waitEvent := func(cond func() bool, label string) {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for !cond() {
			select {
			case ev, ok := <-eventsCh:
				if !ok {
					t.Fatalf("subscribe channel closed while waiting for %s", label)
				}
				if ev.Address != term.Address && (ev.Terminal == nil || ev.Terminal.Address != term.Address) {
					continue
				}
				switch ev.Kind {
				case "created":
					if ev.Terminal != nil && ev.Terminal.Address == term.Address {
						gotCreated = true
					}
				case "title":
					if term.ApplyEventDelta(ev.Kind, ev.Data) && term.Title == "hc-contract-title" {
						gotTitle = true
					}
				case "finished":
					if term.ApplyEventDelta(ev.Kind, ev.Data) && term.State == "finished" {
						gotFinished = true
					}
				case "removed":
					gotRemoved = true
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s event on %s (created=%v title=%v finished=%v removed=%v)",
					label, term.Address, gotCreated, gotTitle, gotFinished, gotRemoved)
			}
		}
	}

	waitEvent(func() bool { return gotCreated && gotTitle }, "created+title")

	readRes, err := client.ReadTerminal(ctx, hcclient.ReadParams{Terminal: term.Address, Lines: 20})
	if err != nil || !strings.Contains(readRes.Text, "CONTRACT_LINE") {
		t.Fatalf("ReadTerminal failed: res=%+v err=%v", readRes, err)
	}

	if err := client.KillTerminal(ctx, term.Address); err != nil {
		t.Fatalf("KillTerminal failed: %v", err)
	}
	waitEvent(func() bool { return gotFinished }, "finished")

	if err := client.RemoveTerminal(ctx, term.Address); err != nil {
		t.Fatalf("RemoveTerminal failed: %v", err)
	}
	waitEvent(func() bool { return gotRemoved }, "removed")
}

func TestRealHerdrCoreOSC7501AndLabelsContract(t *testing.T) {
	hcBin, err := exec.LookPath("hc")
	if err != nil {
		t.Skip("hc binary not installed in PATH")
	}

	dir := shortTempDir(t)
	xdgState := filepath.Join(dir, "s")
	xdgRuntime := filepath.Join(dir, "r")
	xdgConfig := filepath.Join(dir, "c")
	for _, d := range []string{xdgState, xdgRuntime, xdgConfig} {
		_ = os.MkdirAll(d, 0o700)
	}
	session := "o7"
	sock := hcclient.ResolveSocketPath(map[string]string{
		"HC_SESSION":      session,
		"XDG_STATE_HOME":  xdgState,
		"XDG_RUNTIME_DIR": xdgRuntime,
		"HOME":            dir,
	}, runtime.GOOS)
	env := filteredEnv(
		"HC_SESSION="+session,
		"HC_SOCKET="+sock,
		"XDG_STATE_HOME="+xdgState,
		"XDG_RUNTIME_DIR="+xdgRuntime,
		"XDG_CONFIG_HOME="+xdgConfig,
	)
	runHC := func(args ...string) (string, error) {
		cmd := exec.Command(hcBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := runHC("exec", "--", "true"); err != nil {
		t.Skipf("unable to start isolated herdr-core (%v): %s", err, strings.TrimSpace(out))
	}
	t.Cleanup(func() {
		_, _ = runHC("server", "stop")
	})

	client := hcclient.New(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, _, eventsCh, closeSub, err := client.Subscribe(ctx)
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	defer closeSub()

	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	script := fmt.Sprintf(
		"printf '\\033]7501;state=working:app=agy:title=%s:msg=%s\\033\\\\'\n"+
			"sleep 0.1\n"+
			"printf '\\033]7501;state=blocked:kind=permission:app=agy:title=%s:msg=%s\\033\\\\'\n"+
			"sleep 0.1\n"+
			"printf '\\033]7501;state=working:app=agy:title=%s:msg=%s\\033\\\\'\n"+
			"sleep 0.1\n"+
			"printf '\\033]7501;state=done:app=agy:title=%s:msg=%s\\033\\\\'\n"+
			"sleep 2\n",
		b64("Fix auth"), b64("Scanning"),
		b64("Workspace trust"), b64("Trust repo?"),
		b64("Fix auth"), b64("Running tests"),
		b64("Fix auth"), b64("All checks passed"),
	)
	term, err := client.RunTerminal(ctx, hcclient.RunParams{
		Argv:     []string{"/bin/sh", "-c", script},
		Cwd:      dir,
		NoParent: true,
		NoNotify: true,
		Keep:     true,
		Labels:   map[string]string{"tea_hc.task_id": "task-abcdef012345", "tea_hc.agent": "agy"},
	})
	if err != nil || term.Address == "" {
		t.Fatalf("RunTerminal failed: term=%+v err=%v", term, err)
	}
	t.Cleanup(func() {
		_ = client.KillTerminal(context.Background(), term.Address)
	})

	sawBlocked := false
	sawDone := false
	deadline := time.After(6 * time.Second)
	for !(sawBlocked && sawDone) {
		select {
		case ev, ok := <-eventsCh:
			if !ok {
				t.Fatalf("eventsCh closed early")
			}
			if ev.Address != term.Address && (ev.Terminal == nil || ev.Terminal.Address != term.Address) {
				continue
			}
			if ev.Kind == "created" && ev.Terminal != nil {
				term = *ev.Terminal
				continue
			}
			if term.ApplyEventDelta(ev.Kind, ev.Data) {
				if st := term.ParsedStatus(); st != nil {
					if st.State == "blocked" && st.Kind == "permission" && st.Msg == "Trust repo?" {
						sawBlocked = true
					}
					if st.State == "done" && st.Msg == "All checks passed" && term.Reported {
						sawDone = true
					}
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for OSC 7501 blocked+done (blocked=%v done=%v term=%+v)", sawBlocked, sawDone, term)
		}
	}
	gotTerm, err := client.GetTerminal(ctx, term.Address)
	if err != nil || gotTerm.Labels["tea_hc.task_id"] != "task-abcdef012345" || !gotTerm.Reported || gotTerm.Turn < 2 {
		t.Fatalf("unexpected GetTerminal after OSC 7501 run: got=%+v err=%v", gotTerm, err)
	}
}
