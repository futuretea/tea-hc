package taskcmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

type stubHC struct{}

func (stubHC) ListTerminals(context.Context) ([]hcclient.Terminal, error)           { return nil, nil }
func (stubHC) RunTerminal(context.Context, hcclient.RunParams) (hcclient.Terminal, error) { return hcclient.Terminal{}, nil }
func (stubHC) KillTerminal(context.Context, string) error                           { return nil }
func (stubHC) RemoveTerminal(context.Context, string) error                         { return nil }
func (stubHC) ServerStatus(context.Context) (hcclient.ServerStatusResult, error)    { return hcclient.ServerStatusResult{Version: "0.1.23"}, nil }
func (stubHC) Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error) {
	ch := make(chan hcclient.EventNotification)
	go func() { <-ctx.Done(); close(ch) }()
	return nil, 1, ch, func() error { return nil }, nil
}
func (stubHC) Attach(context.Context, string, uint16, uint16, int) (daemon.PTYHandle, hcclient.Terminal, error) { return nil, hcclient.Terminal{}, nil }
func (stubHC) ReadTerminal(context.Context, hcclient.ReadParams) (hcclient.ReadResult, error) { return hcclient.ReadResult{}, nil }
func (stubHC) SendTerminal(context.Context, hcclient.SendParams) (hcclient.SendResult, error) { return hcclient.SendResult{}, nil }
func (stubHC) KeysTerminal(context.Context, hcclient.KeysParams) (hcclient.KeysResult, error) { return hcclient.KeysResult{}, nil }
func (stubHC) InterruptTerminal(context.Context, hcclient.InterruptParams) (hcclient.InterruptResult, error) { return hcclient.InterruptResult{}, nil }
func (stubHC) WaitTerminal(context.Context, hcclient.WaitParams) (hcclient.WaitResult, error) { return hcclient.WaitResult{}, nil }
func (stubHC) Exec(context.Context, hcclient.ExecParams) (hcclient.ExecResult, error)         { return hcclient.ExecResult{}, nil }

func TestCLIAskAsyncAndTaskSubcommands(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "thc-taskcli-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(dir)

	binDir := filepath.Join(dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	script := "#!/bin/sh\nset -eu\necho \"working step 1\" >&2\nsleep 0.15\nprintf '{\"conversation_id\":\"conv-cli\",\"status\":\"SUCCESS\",\"response\":\"cli async ok\"}\\n'\n"
	if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	statePath := filepath.Join(dir, "daemon.json")
	d, err := daemon.New(daemon.Options{
		StatePath:      statePath,
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      stubHC{},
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

	runCLI := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := cli.Run(ctx, args, cli.IO{
			Stdout:          &out,
			Stderr:          &errBuf,
			ProfilesPath:    filepath.Join(dir, "hosts.json"),
			DaemonStatePath: statePath,
			Env:             func(string) string { return "" },
		})
		return code, out.String(), errBuf.String()
	}

	// 1. ask --async returns immediately with taskId and deduplicates with --idempotency-key.
	code, out, errOut := runCLI("ask", "--agent", "agy", "--async", "--timeout", "10m", "--idempotency-key", "k1", "--json", "run test")
	if code != cli.ExitOK {
		t.Fatalf("ask --async failed (%d): %s %s", code, out, errOut)
	}
	var created proto.TaskCreateResult
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.Task.ID == "" || created.Task.TimeoutSec != 600 {
		t.Fatalf("unexpected create json: %s", out)
	}

	// 2. task wait blocks until succeeded and exits 0.
	code, out, errOut = runCLI("task", "wait", created.Task.ID, "--timeout", "10s", "--json")
	if code != cli.ExitOK {
		t.Fatalf("task wait failed (%d): %s %s", code, out, errOut)
	}
	var waited proto.TaskWaitResult
	if err := json.Unmarshal([]byte(out), &waited); err != nil || !waited.Done || waited.Task.Status != proto.TaskStatusSucceeded || waited.Task.Reply != "cli async ok" {
		t.Fatalf("unexpected wait json: %s", out)
	}

	// 3. task logs & task result & task ls & ls --all --json.
	code, out, _ = runCLI("task", "logs", created.Task.ID)
	if code != cli.ExitOK || !strings.Contains(out, "working step 1") {
		t.Fatalf("unexpected task logs (%d): %q", code, out)
	}
	code, out, _ = runCLI("task", "result", created.Task.ID)
	if code != cli.ExitOK || strings.TrimSpace(out) != "cli async ok" {
		t.Fatalf("unexpected task result (%d): %q", code, out)
	}
	code, out, _ = runCLI("ls", "--all", "--json")
	if code != cli.ExitOK || !strings.Contains(out, created.Task.ID) {
		t.Fatalf("expected ls --all --json to include task %s, got (%d): %s", created.Task.ID, code, out)
	}

	// 4. task prune requires --yes, then deletes terminal task.
	if code, _, _ = runCLI("task", "prune"); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for prune without --yes, got %d", code)
	}
	code, out, errOut = runCLI("task", "prune", "--yes", "--json")
	if code != cli.ExitOK || !strings.Contains(out, `"removed":1`) {
		t.Fatalf("expected prune removed=1, got (%d): %s %s", code, out, errOut)
	}

	// 5. --backend requires --async, and explicit --backend cli-json works and prints backend/nativeSessionId in task status.
	if code, _, _ = runCLI("ask", "--agent", "agy", "--backend", "herdr", "sync nope"); code != cli.ExitUsage {
		t.Fatalf("expected ExitUsage for --backend without --async, got %d", code)
	}
	code, out, errOut = runCLI("ask", "--agent", "agy", "--backend", "cli-json", "--async", "--json", "explicit headless")
	if code != cli.ExitOK || !strings.Contains(out, `"backend":"cli-json"`) {
		t.Fatalf("expected explicit --backend cli-json to succeed, got (%d): %s %s", code, out, errOut)
	}
	var c2 proto.TaskCreateResult
	_ = json.Unmarshal([]byte(out), &c2)
	code, _, errOut = runCLI("task", "wait", c2.Task.ID, "--timeout", "10s", "--json")
	if code != cli.ExitOK {
		t.Fatalf("wait c2 failed (%d): %s", code, errOut)
	}
	code, out, _ = runCLI("task", "status", c2.Task.ID)
	if code != cli.ExitOK || !strings.Contains(out, "backend: cli-json") || !strings.Contains(out, "nativeSessionId: conv-cli") {
		t.Fatalf("expected task status to show backend & nativeSessionId, got (%d):\n%s", code, out)
	}
}
