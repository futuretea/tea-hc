package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/cli/mcp"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/hostclient"
)

type mcpFakeHC struct{}

func (mcpFakeHC) ListTerminals(_ context.Context) ([]hcclient.Terminal, error) { return nil, nil }
func (mcpFakeHC) RunTerminal(_ context.Context, p hcclient.RunParams) (hcclient.Terminal, error) {
	return hcclient.Terminal{Address: "t1", Title: "sh", Cwd: p.Cwd}, nil
}
func (mcpFakeHC) KillTerminal(_ context.Context, _ string) error   { return nil }
func (mcpFakeHC) RemoveTerminal(_ context.Context, _ string) error { return nil }
func (mcpFakeHC) ServerStatus(_ context.Context) (hcclient.ServerStatusResult, error) {
	return hcclient.ServerStatusResult{Version: "0.1.23"}, nil
}
func (mcpFakeHC) Subscribe(ctx context.Context) ([]hcclient.Terminal, uint64, <-chan hcclient.EventNotification, func() error, error) {
	ch := make(chan hcclient.EventNotification)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return nil, 1, ch, func() error { return nil }, nil
}
func (mcpFakeHC) Attach(_ context.Context, _ string, _, _ uint16, _ int) (daemon.PTYHandle, hcclient.Terminal, error) {
	return nil, hcclient.Terminal{}, nil
}
func (mcpFakeHC) ReadTerminal(_ context.Context, _ hcclient.ReadParams) (hcclient.ReadResult, error) {
	return hcclient.ReadResult{Text: "ok\n", Complete: true, How: "screen"}, nil
}
func (mcpFakeHC) SendTerminal(_ context.Context, _ hcclient.SendParams) (hcclient.SendResult, error) {
	return hcclient.SendResult{Turn: 1}, nil
}
func (mcpFakeHC) KeysTerminal(_ context.Context, _ hcclient.KeysParams) (hcclient.KeysResult, error) {
	return hcclient.KeysResult{Turn: 1}, nil
}
func (mcpFakeHC) InterruptTerminal(_ context.Context, _ hcclient.InterruptParams) (hcclient.InterruptResult, error) {
	return hcclient.InterruptResult{Key: "ctrl+c", Outcome: "stopped"}, nil
}
func (mcpFakeHC) WaitTerminal(_ context.Context, p hcclient.WaitParams) (hcclient.WaitResult, error) {
	code := 0
	return hcclient.WaitResult{Terminal: p.Terminal, Ended: true, ExitCode: &code, Reason: "exit", Turn: 1}, nil
}
func (mcpFakeHC) Exec(_ context.Context, _ hcclient.ExecParams) (hcclient.ExecResult, error) {
	code := 0
	return hcclient.ExecResult{Code: &code, Ms: 5, Stdout: base64.StdEncoding.EncodeToString([]byte("mcp-ok\n"))}, nil
}

func TestMCPStdioServerLifecycleAndTools(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "thc-mcp-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(dir)

	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      mcpFakeHC{},
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	targetPath := filepath.Join(dir, "note.txt")
	writeArgs, _ := json.Marshal(map[string]any{"path": targetPath, "content": "hello from mcp"})
	readArgs, _ := json.Marshal(map[string]any{"path": targetPath})

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"host_info","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"exec","arguments":{"argv":["echo","mcp-ok"]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"file_write","arguments":` + string(writeArgs) + `}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"file_read","arguments":` + string(readArgs) + `}}`,
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	srv := mcp.NewServer(hostclient.HostProfile{
		ID:          "local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}, "0.2.0", strings.NewReader(input), &stdout, &stderr)

	if err := srv.Run(ctx); err != nil {
		t.Fatalf("mcp.Run: %v (stderr=%s)", err, stderr.String())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 JSON-RPC responses (notification produces none), got %d:\n%s", len(lines), stdout.String())
	}
	if !strings.Contains(lines[0], `"protocolVersion":"2024-11-05"`) {
		t.Fatalf("unexpected initialize response: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"file_read"`) || !strings.Contains(lines[1], `"ask"`) || strings.Contains(lines[1], `"interaction_approve"`) {
		t.Fatalf("unexpected tools/list response: %s", lines[1])
	}
	if !strings.Contains(lines[2], `"role\":\"admin\"`) {
		t.Fatalf("expected role admin in host_info response: %s", lines[2])
	}
	if !strings.Contains(lines[3], `mcp-ok`) {
		t.Fatalf("expected exec stdout in response: %s", lines[3])
	}
	if !strings.Contains(lines[5], `hello from mcp`) {
		t.Fatalf("expected written content from file_read: %s", lines[5])
	}

	// P2-11: Id-less tools/call notification must NOT execute side effects, null id returns -32600,
	// and secrets must be scrubbed from errors.
	blockedPath := filepath.Join(dir, "should-not-exist.txt")
	notifWriteArgs, _ := json.Marshal(map[string]any{"path": blockedPath, "content": "nope"})
	secretVal := "super-secret-pairing-token-12345"
	regInput := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"file_write","arguments":` + string(notifWriteArgs) + `}}`,
		`{"jsonrpc":"2.0","id":null,"method":"tools/call","params":{"name":"file_write","arguments":` + string(notifWriteArgs) + `}}`,
		`{"jsonrpc":"2.0","id":7,"method":"unknown/` + secretVal + `"}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"terminal_wait","arguments":{"sessionId":"hc:t1","timeoutSec":999999}}}`,
	}, "\n") + "\n"

	var regOut, regErr bytes.Buffer
	srv2 := mcp.NewServer(hostclient.HostProfile{
		ID:          "local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}, "0.2.0", strings.NewReader(regInput), &regOut, &regErr)
	srv2.SetSecrets([]string{secretVal})
	if err := srv2.Run(ctx); err != nil {
		t.Fatalf("mcp.Run regression: %v", err)
	}
	if _, err := os.Stat(blockedPath); !os.IsNotExist(err) {
		t.Fatalf("id-less or null-id tools/call notification executed side effect and created %s", blockedPath)
	}
	regLines := strings.Split(strings.TrimSpace(regOut.String()), "\n")
	if len(regLines) != 3 {
		t.Fatalf("expected 3 responses (null-id err, unknown method err, wait ok), got %d:\n%s", len(regLines), regOut.String())
	}
	if !strings.Contains(regLines[0], `-32600`) {
		t.Fatalf("expected -32600 for null id, got %s", regLines[0])
	}
	if strings.Contains(regLines[1], secretVal) || !strings.Contains(regLines[1], "[REDACTED]") {
		t.Fatalf("expected secret scrubbed from MCP error, got %s", regLines[1])
	}
	if !strings.Contains(regLines[2], `\"ended\":true`) || !strings.Contains(regLines[2], `"isError":false`) {
		t.Fatalf("expected clamped terminal_wait to succeed, got %s", regLines[2])
	}
}

func TestMCPAsyncTaskTools(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "thc-mcptask-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(dir)

	binDir := filepath.Join(dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte("#!/bin/sh\nprintf '{\"conversation_id\":\"mc1\",\"status\":\"SUCCESS\",\"response\":\"mcp async done\"}\\n'\n"), 0o755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      mcpFakeHC{},
		AgentRegistry:  agents.DefaultRegistry("nonexistent-tea"),
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer d.Close()

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ask","arguments":{"agent":"agy","prompt":"do async","async":true,"timeoutSec":1800,"idempotencyKey":"m1"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"task_list","arguments":{"all":true}}}`,
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	srv := mcp.NewServer(hostclient.HostProfile{
		ID:          "local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}, "0.4.0", strings.NewReader(input), &stdout, &stderr)
	if err := srv.Run(ctx); err != nil {
		t.Fatalf("mcp.Run: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses, got %d: %s", len(lines), stdout.String())
	}
	if !strings.Contains(lines[0], `"task_wait"`) || !strings.Contains(lines[0], `"task_cancel"`) {
		t.Fatalf("expected task_* tools in tools/list: %s", lines[0])
	}
	if !strings.Contains(lines[1], `task-`) || !strings.Contains(lines[1], `"isError":false`) {
		t.Fatalf("expected async ask to return taskId: %s", lines[1])
	}
	if !strings.Contains(lines[2], `task-`) {
		t.Fatalf("expected task_list to include created task: %s", lines[2])
	}
}
