package hcclient_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
)

func startFakeUnaryHC(t *testing.T, handler func(method string, params json.RawMessage) (any, time.Duration)) string {
	t.Helper()
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "hc-unary.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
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
					ID     uint64          `json:"id"`
					Method string          `json:"method"`
					Params json.RawMessage `json:"params"`
				}
				if json.Unmarshal(line, &req) != nil {
					return
				}
				res, delay := handler(req.Method, req.Params)
				if delay > 0 {
					time.Sleep(delay)
				}
				raw, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  res,
				})
				_, _ = c.Write(append(raw, '\n'))
			}(conn)
		}
	}()
	return sock
}

func TestAgentUnaryRPCsAndCancel(t *testing.T) {
	sock := startFakeUnaryHC(t, func(method string, _ json.RawMessage) (any, time.Duration) {
		switch method {
		case "terminal.read":
			return map[string]any{"text": "hello screen\n", "complete": true, "how": "screen"}, 0
		case "terminal.send":
			started := true
			status := "working"
			return map[string]any{"started": &started, "status": &status, "turn": 3}, 0
		case "terminal.keys":
			status := "idle"
			return map[string]any{"status": &status, "turn": 4}, 0
		case "terminal.interrupt":
			return map[string]any{"key": "ctrl+c", "outcome": "stopped"}, 0
		case "terminal.wait":
			code := 0
			return map[string]any{"terminal": "t1", "ended": true, "exit_code": &code, "reason": "exit", "turn": 5}, 0
		case "machine.exec":
			code := 0
			return map[string]any{
				"code":      &code,
				"ms":        12,
				"stdout":    base64.StdEncoding.EncodeToString([]byte("ok\n")),
				"stderr":    "",
				"timed_out": false,
				"truncated": false,
			}, 0
		default:
			return map[string]any{}, 0
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c := hcclient.New(sock)

	rd, err := c.ReadTerminal(ctx, hcclient.ReadParams{Terminal: "t1", Lines: 20})
	if err != nil || rd.Text != "hello screen\n" || !rd.Complete || rd.How != "screen" {
		t.Fatalf("ReadTerminal unexpected: %+v err=%v", rd, err)
	}
	sr, err := c.SendTerminal(ctx, hcclient.SendParams{Terminal: "t1", Text: "ls"})
	if err != nil || sr.Turn != 3 || sr.Started == nil || !*sr.Started {
		t.Fatalf("SendTerminal unexpected: %+v err=%v", sr, err)
	}
	kr, err := c.KeysTerminal(ctx, hcclient.KeysParams{Terminal: "t1", Keys: []string{"ctrl+c"}})
	if err != nil || kr.Turn != 4 || kr.Status == nil || *kr.Status != "idle" {
		t.Fatalf("KeysTerminal unexpected: %+v err=%v", kr, err)
	}
	ir, err := c.InterruptTerminal(ctx, hcclient.InterruptParams{Terminal: "t1"})
	if err != nil || ir.Outcome != "stopped" {
		t.Fatalf("InterruptTerminal unexpected: %+v err=%v", ir, err)
	}
	wr, err := c.WaitTerminal(ctx, hcclient.WaitParams{Terminal: "t1"})
	if err != nil || !wr.Ended || wr.ExitCode == nil || *wr.ExitCode != 0 {
		t.Fatalf("WaitTerminal unexpected: %+v err=%v", wr, err)
	}
	er, err := c.Exec(ctx, hcclient.ExecParams{Argv: []string{"echo", "ok"}})
	if err != nil || er.Code == nil || *er.Code != 0 || er.Stdout == "" {
		t.Fatalf("Exec unexpected: %+v err=%v", er, err)
	}

	// Verify context cancellation aborts slow unary call immediately.
	slowSock := startFakeUnaryHC(t, func(_ string, _ json.RawMessage) (any, time.Duration) {
		return map[string]any{}, 2 * time.Second
	})
	slowC := hcclient.New(slowSock)
	cctx, ccancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer ccancel()
	start := time.Now()
	_, err = slowC.WaitTerminal(cctx, hcclient.WaitParams{Terminal: "t1"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("expected prompt cancellation, took %v", time.Since(start))
	}
}
