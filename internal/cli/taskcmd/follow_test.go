package taskcmd_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/proto"
)

type stagedAgent struct {
	finish chan struct{}
}

func (stagedAgent) Name() string           { return "staged" }
func (stagedAgent) Protocol() string       { return "cli-json" }
func (stagedAgent) SupportsSession() bool  { return false }
func (stagedAgent) SupportsApproval() bool { return false }
func (stagedAgent) Available() bool        { return true }
func (a stagedAgent) Run(ctx context.Context, req proto.AgentAskParams) (proto.AgentAskResult, error) {
	return a.RunWithOptions(ctx, req, agents.RunOptions{OnOutput: func(string, []byte) {}})
}

func (a stagedAgent) RunWithOptions(ctx context.Context, _ proto.AgentAskParams, opts agents.RunOptions) (proto.AgentAskResult, error) {
	opts.OnOutput("stdout", []byte("working\n"))
	select {
	case <-a.finish:
		opts.OnOutput("stdout", []byte("done\n"))
		return proto.AgentAskResult{Status: "settled", Reply: "done"}, nil
	case <-ctx.Done():
		return proto.AgentAskResult{}, ctx.Err()
	}
}

type followOutput struct {
	buf   strings.Builder
	first func()
}

func (w *followOutput) Write(p []byte) (int, error) {
	if w.buf.Len() == 0 {
		w.first()
	}
	return w.buf.Write(p)
}

func TestCLITaskLogsFollowIncludesFinalWrite(t *testing.T) {
	t.Chdir(t.TempDir()) // Keep the Unix socket path short.
	agent := stagedAgent{finish: make(chan struct{})}
	d, err := daemon.New(daemon.Options{
		StatePath:      "daemon.json",
		BridgeSockPath: "bridge.sock",
		HCBackend:      stubHC{},
		AgentRegistry:  agents.NewRegistry(agent),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	run := func(stdout io.Writer, args ...string) {
		t.Helper()
		var stderr strings.Builder
		code := cli.Run(ctx, args, cli.IO{
			Stdout: stdout, Stderr: &stderr, DaemonStatePath: "daemon.json",
			ProfilesPath: "hosts.json", Env: func(string) string { return "" },
		})
		if code != cli.ExitOK {
			t.Fatalf("%v exited %d: %s", args, code, stderr.String())
		}
	}
	var id, saved strings.Builder
	run(&id, "ask", "--async", "--agent", "staged", "test")
	taskID := strings.TrimSpace(id.String())
	// Finish after the first log snapshot but before follow can check status.
	out := &followOutput{first: func() {
		close(agent.finish)
		run(io.Discard, "task", "wait", taskID)
	}}
	run(out, "task", "logs", taskID, "--follow")
	run(&saved, "task", "logs", taskID)
	if saved.String() != "working\ndone\n" || out.buf.String() != saved.String() {
		t.Fatalf("followed %q, saved %q", out.buf.String(), saved.String())
	}
}
