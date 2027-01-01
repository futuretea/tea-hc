package daemon_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

type customHCBackend struct {
	fakeHCBackend
	readFn func(ctx context.Context, p hcclient.ReadParams) (hcclient.ReadResult, error)
	waitFn func(ctx context.Context, p hcclient.WaitParams) (hcclient.WaitResult, error)
	execFn func(ctx context.Context, p hcclient.ExecParams) (hcclient.ExecResult, error)
}

func (c *customHCBackend) ReadTerminal(ctx context.Context, p hcclient.ReadParams) (hcclient.ReadResult, error) {
	if c.readFn != nil {
		return c.readFn(ctx, p)
	}
	return c.fakeHCBackend.ReadTerminal(ctx, p)
}

func (c *customHCBackend) WaitTerminal(ctx context.Context, p hcclient.WaitParams) (hcclient.WaitResult, error) {
	if c.waitFn != nil {
		return c.waitFn(ctx, p)
	}
	return c.fakeHCBackend.WaitTerminal(ctx, p)
}

func (c *customHCBackend) Exec(ctx context.Context, p hcclient.ExecParams) (hcclient.ExecResult, error) {
	if c.execFn != nil {
		return c.execFn(ctx, p)
	}
	return c.fakeHCBackend.Exec(ctx, p)
}

func TestDaemonTerminalRPCsTruncationDisableExecAndClientCancel(t *testing.T) {
	dir := shortTempDir(t)
	waitCanceled := make(chan struct{}, 1)

	hc := &customHCBackend{
		readFn: func(_ context.Context, _ hcclient.ReadParams) (hcclient.ReadResult, error) {
			// > 1 MiB heavy JSON-escaped multi-byte + ANSI ESC + HTML chars (6x expansion!)
			// to verify JSON-size-bounded UTF-8 tail truncation never triggers response_too_large.
			big := strings.Repeat("\x1b[31m<你>&\"好\n", 90000)
			return hcclient.ReadResult{Text: big, Complete: true, How: "history"}, nil
		},
		waitFn: func(ctx context.Context, _ hcclient.WaitParams) (hcclient.WaitResult, error) {
			<-ctx.Done()
			select {
			case waitCanceled <- struct{}{}:
			default:
			}
			return hcclient.WaitResult{}, ctx.Err()
		},
		execFn: func(_ context.Context, _ hcclient.ExecParams) (hcclient.ExecResult, error) {
			code := 0
			outRaw := make([]byte, 1200*1024)
			for i := range outRaw {
				outRaw[i] = 'A'
			}
			return hcclient.ExecResult{
				Code:   &code,
				Ms:     42,
				Stdout: base64.StdEncoding.EncodeToString(outRaw),
				Stderr: base64.StdEncoding.EncodeToString([]byte("warn\n")),
			}, nil
		},
	}

	d, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir, "daemon.json"),
		BridgeSockPath: filepath.Join(dir, "bridge.sock"),
		HCBackend:      hc,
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

	profile := hostclient.HostProfile{
		ID:          "local",
		Name:        "Local",
		LocalURL:    d.LocalURL(),
		ConnectCode: d.StateSnapshot().ConnectCode,
		IsLocal:     true,
	}
	client, _, err := hostclient.DialOneShot(ctx, profile, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("DialOneShot: %v", err)
	}

	// 1. terminal.read truncates >1 MiB UTF-8 cleanly without hitting response_too_large.
	rawRead, err := client.Request(ctx, "terminal.read", proto.TerminalReadParams{SessionID: "hc:t1", Lines: 200})
	if err != nil {
		t.Fatalf("terminal.read: %v", err)
	}
	var readRes proto.TerminalReadResult
	if err := json.Unmarshal(rawRead, &readRes); err != nil {
		t.Fatalf("unmarshal read: %v", err)
	}
	if !readRes.Truncated || readRes.Complete || !utf8.ValidString(readRes.Text) || len(readRes.Text) > 1024*1024 {
		t.Fatalf("unexpected truncated read result: len=%d truncated=%v complete=%v validUTF8=%v",
			len(readRes.Text), readRes.Truncated, readRes.Complete, utf8.ValidString(readRes.Text))
	}

	// 2. host.exec truncates oversized output cleanly under 2 MiB E2E frame cap.
	rawExec, err := client.Request(ctx, "host.exec", proto.HostExecParams{Argv: []string{"echo", "big"}})
	if err != nil {
		t.Fatalf("host.exec: %v", err)
	}
	var execRes proto.HostExecResult
	if err := json.Unmarshal(rawExec, &execRes); err != nil {
		t.Fatalf("unmarshal exec: %v", err)
	}
	if !execRes.Truncated || execRes.ExitCode == nil || *execRes.ExitCode != 0 {
		t.Fatalf("unexpected exec result: truncated=%v code=%v", execRes.Truncated, execRes.ExitCode)
	}

	// 3. session.create supports shell with name + argv and rejects argv+line.
	if _, err := client.Request(ctx, "session.create", proto.SessionCreateParams{
		Kind: "shell",
		Name: "tests",
		Argv: []string{"go", "test", "./..."},
	}); err != nil {
		t.Fatalf("session.create shell argv: %v", err)
	}
	if _, err := client.Request(ctx, "session.create", proto.SessionCreateParams{
		Kind: "shell",
		Argv: []string{"echo"},
		Line: "echo hi",
	}); err == nil {
		t.Fatalf("expected error for mutually exclusive argv+line")
	}

	// 4. Client disconnect immediately cancels in-flight terminal.wait on daemon.
	go func() {
		_, _ = client.Request(ctx, "terminal.wait", proto.TerminalWaitParams{SessionID: "hc:t1", TimeoutSec: 60})
	}()
	time.Sleep(80 * time.Millisecond)
	_ = client.Close()
	select {
	case <-waitCanceled:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected client close to cancel in-flight terminal.wait")
	}

	// 5. DisableExec rejects host.exec with RPC code "disabled".
	dir2 := shortTempDir(t)
	d2, err := daemon.New(daemon.Options{
		StatePath:      filepath.Join(dir2, "daemon.json"),
		BridgeSockPath: filepath.Join(dir2, "bridge.sock"),
		HCBackend:      hc,
		DisableExec:    true,
	})
	if err != nil {
		t.Fatalf("daemon.New d2: %v", err)
	}
	if err := d2.Start(ctx); err != nil {
		t.Fatalf("daemon.Start d2: %v", err)
	}
	defer d2.Close()

	c2, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "local2",
		LocalURL:    d2.LocalURL(),
		ConnectCode: d2.StateSnapshot().ConnectCode,
	}, hostclient.ClientOptions{})
	if err != nil {
		t.Fatalf("DialOneShot d2: %v", err)
	}
	defer c2.Close()
	_, err = c2.Request(ctx, "host.exec", proto.HostExecParams{Argv: []string{"echo", "hi"}})
	var rpcErr *hostclient.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != "disabled" {
		t.Fatalf("expected RPCError disabled, got %v", err)
	}
}
