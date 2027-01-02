package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/proto"
)

type toolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strProp(desc string) map[string]any  { return map[string]any{"type": "string", "description": desc} }
func intProp(desc string) map[string]any  { return map[string]any{"type": "integer", "description": desc} }
func numProp(desc string) map[string]any  { return map[string]any{"type": "number", "description": desc} }
func boolProp(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }

func toolDefinitions() []toolSpec {
	strArr := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	}
	return []toolSpec{
		{Name: "host_info", Description: "Inspect remote host status, role, capabilities, and hc/tea counts.", InputSchema: objSchema(map[string]any{})},
		{Name: "sessions_list", Description: "List active herdr terminals and tea sessions (set all=true to include finished terminals).", InputSchema: objSchema(map[string]any{
			"all": boolProp("Include finished/exited terminals"),
		})},
		{Name: "exec", Description: "Run a one-shot command on the remote host via hc machine.exec.", InputSchema: objSchema(map[string]any{
			"argv": strArr("Command argv"), "line": strProp("Shell command line"), "cwd": strProp("Working directory"), "timeoutSec": numProp("Timeout in seconds"),
		})},
		{Name: "ask", Description: "Delegate a coding task to a remote agent (default auto; set async=true for persistent long-running tasks up to 6h).", InputSchema: objSchema(map[string]any{
			"prompt": strProp("Task prompt for remote agent"), "agent": strProp("Target agent: auto (default), tea, codex, kimi, agy, claude, or acp:<name>"), "backend": strProp("Optional execution backend for async=true: auto (default), herdr (live Herdr terminal for tea/agy), or cli-json (headless)"), "model": strProp("Optional model ID override for CLI/ACP adapters"), "cwd": strProp("Working directory"), "sessionId": strProp("Optional existing session/thread ID to reuse"), "name": strProp("Optional terminal name"), "keep": boolProp("Keep newly created terminal/session alive after turn settles"), "async": boolProp("Submit as a persistent async task and return taskId immediately"), "idempotencyKey": strProp("Optional idempotency key for async submission"), "timeoutSec": numProp("Timeout seconds (1..300 sync, 1..21600 when async=true, default 1800 async)"),
		}, "prompt")},
		{Name: "terminal_new", Description: "Start a persistent herdr terminal or tea session.", InputSchema: objSchema(map[string]any{
			"kind": strProp("shell or tea"), "cwd": strProp("Working directory"), "name": strProp("Optional name"), "argv": strArr("Command argv"), "line": strProp("Shell line"),
		})},
		{Name: "terminal_read", Description: "Read clean screen or scrollback text from a terminal.", InputSchema: objSchema(map[string]any{
			"sessionId": strProp("Terminal ID e.g. hc:t1"), "lines": intProp("Optional scrollback lines"),
		}, "sessionId")},
		{Name: "terminal_send", Description: "Send text input to a terminal.", InputSchema: objSchema(map[string]any{
			"sessionId": strProp("Terminal ID"), "text": strProp("Text to send"), "wait": boolProp("Wait for turn settle"), "timeoutSec": numProp("Wait timeout seconds"), "force": boolProp("Force send"),
		}, "sessionId", "text")},
		{Name: "terminal_wait", Description: "Wait for terminal exit, idle status, or output substring.", InputSchema: objSchema(map[string]any{
			"sessionId": strProp("Terminal ID"), "output": strProp("Substring to wait for"), "timeoutSec": numProp("Timeout seconds"),
		}, "sessionId")},
		{Name: "terminal_keys", Description: "Send named keys (enter, esc, tab, ctrl+c) to a terminal.", InputSchema: objSchema(map[string]any{
			"sessionId": strProp("Terminal ID"), "keys": strArr("Named keys"),
		}, "sessionId", "keys")},
		{Name: "terminal_interrupt", Description: "Interrupt a running terminal process.", InputSchema: objSchema(map[string]any{
			"sessionId": strProp("Terminal ID"), "timeoutSec": numProp("Timeout seconds"),
		}, "sessionId")},
		{Name: "terminal_kill", Description: "Terminate a remote hc terminal (set remove=true to also delete the finished record).", InputSchema: objSchema(map[string]any{
			"sessionId": strProp("Terminal ID"), "remove": boolProp("Also remove finished terminal record"),
		}, "sessionId")},
		{Name: "terminal_rm", Description: "Remove a finished remote hc terminal record.", InputSchema: objSchema(map[string]any{
			"sessionId": strProp("Finished terminal ID"),
		}, "sessionId")},
		{Name: "session_history", Description: "Read structured tea session transcript entries.", InputSchema: objSchema(map[string]any{
			"sessionId": strProp("Session ID"), "limit": intProp("Max entries"), "beforeCursor": strProp("Pagination cursor"),
		}, "sessionId")},
		{Name: "file_stat", Description: "Check metadata and SHA-256 of a remote path.", InputSchema: objSchema(map[string]any{
			"path": strProp("Absolute remote path"),
		}, "path")},
		{Name: "file_read", Description: "Read a remote UTF-8 file (up to 512 KiB).", InputSchema: objSchema(map[string]any{
			"path": strProp("Absolute remote path"),
		}, "path")},
		{Name: "file_write", Description: "Write a remote UTF-8 file atomically (up to 512 KiB).", InputSchema: objSchema(map[string]any{
			"path": strProp("Absolute remote path"), "content": strProp("UTF-8 content"), "overwrite": boolProp("Overwrite if file exists"),
		}, "path", "content")},
	}
}

func allToolDefinitions() []toolSpec {
	return append(toolDefinitions(), taskToolDefinitions()...)
}

func taskToolDefinitions() []toolSpec {
	return []toolSpec{
		{Name: "task_list", Description: "List persistent async coding-agent tasks on the remote host.", InputSchema: objSchema(map[string]any{
			"all": boolProp("Include terminal tasks (default active only)"), "status": strProp("Optional status filter"), "agent": strProp("Optional agent filter"), "limit": intProp("Maximum tasks to return"),
		})},
		{Name: "task_status", Description: "Inspect metadata and status of a persistent async task.", InputSchema: objSchema(map[string]any{
			"taskId": strProp("Task ID (e.g. task-...)"),
		}, "taskId")},
		{Name: "task_logs", Description: "Read scrubbed incremental or trailing logs of a persistent async task.", InputSchema: objSchema(map[string]any{
			"taskId": strProp("Task ID"), "offset": intProp("Byte offset"), "limit": intProp("Max bytes"), "tailLines": intProp("Trailing lines to read"),
		}, "taskId")},
		{Name: "task_wait", Description: "Wait up to timeoutSec (1..300) for an async task to reach terminal or pending_interaction state.", InputSchema: objSchema(map[string]any{
			"taskId": strProp("Task ID"), "timeoutSec": numProp("Wait chunk timeout in seconds (default 60, max 300)"),
		}, "taskId")},
		{Name: "task_result", Description: "Fetch the final result, reply, error, and sessionId of a persistent async task.", InputSchema: objSchema(map[string]any{
			"taskId": strProp("Task ID"),
		}, "taskId")},
		{Name: "task_cancel", Description: "Cancel an active persistent async task.", InputSchema: objSchema(map[string]any{
			"taskId": strProp("Task ID"),
		}, "taskId")},
		{Name: "task_prune", Description: "Prune old terminal async tasks and their persisted log files.", InputSchema: objSchema(map[string]any{
			"olderThanSec": intProp("Only delete tasks older than N seconds"), "keepRecent": intProp("Retain at least N newest terminal tasks"),
		})},
	}
}

type toolHandler func(ctx context.Context, args json.RawMessage) (string, bool)

func clampMCPTimeoutSec(requested, fallback float64) float64 {
	if requested <= 0 || math.IsNaN(requested) || math.IsInf(requested, 0) {
		return fallback
	}
	if requested < minMCPTimeoutSec {
		return minMCPTimeoutSec
	}
	if requested > maxMCPTimeoutSec {
		return maxMCPTimeoutSec
	}
	return requested
}

func (s *Server) toolHandlers() map[string]toolHandler {
	t := s.rpcTimeout()
	return map[string]toolHandler{
		"host_info":          func(ctx context.Context, _ json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "host.info", nil, t) },
		"sessions_list":      func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "sessions.list", a, t) },
		"exec":               s.toolExec,
		"ask":                s.toolAsk,
		"task_list":          func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "task.list", a, t) },
		"task_status":        func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "task.status", a, t) },
		"task_logs":          func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "task.logs", a, t) },
		"task_wait":          s.toolTaskWait,
		"task_result":        func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "task.result", a, t) },
		"task_cancel":        func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "task.cancel", a, t) },
		"task_prune":         func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "task.prune", a, t) },
		"terminal_new":       func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "session.create", a, t) },
		"terminal_read":      func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "terminal.read", a, t) },
		"terminal_send":      s.toolTerminalSend,
		"terminal_wait":      s.toolTerminalWait,
		"terminal_keys":      func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "terminal.keys", a, t) },
		"terminal_interrupt": func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "terminal.interrupt", a, max(t, 25*time.Second)) },
		"terminal_kill":      func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "session.kill", a, t) },
		"terminal_rm":        func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "session.rm", a, t) },
		"session_history":    func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "session.history", a, t) },
		"file_stat":          func(ctx context.Context, a json.RawMessage) (string, bool) { return s.forwardRaw(ctx, "file.stat", a, t) },
		"file_read":          s.toolFileRead,
		"file_write":         s.toolFileWrite,
	}
}

func (s *Server) callTool(ctx context.Context, name string, args json.RawMessage) (string, bool) {
	h, ok := s.toolHandlers()[name]
	if !ok {
		return "unknown tool: " + name, true
	}
	return h(ctx, args)
}

func (s *Server) forwardRaw(ctx context.Context, method string, rawArgs json.RawMessage, timeout time.Duration) (string, bool) {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var params any
	if len(rawArgs) > 0 {
		params = rawArgs
	}
	raw, err := s.client.Request(rctx, method, params)
	if err != nil {
		return err.Error(), true
	}
	return strings.TrimSpace(string(raw)), false
}

func (s *Server) toolExec(ctx context.Context, args json.RawMessage) (string, bool) {
	var p proto.HostExecParams
	if err := json.Unmarshal(args, &p); err != nil {
		return "invalid exec args: " + err.Error(), true
	}
	p.TimeoutSec = clampMCPTimeoutSec(p.TimeoutSec, 60)
	rctx, cancel := context.WithTimeout(ctx, time.Duration(p.TimeoutSec*float64(time.Second))+5*time.Second)
	defer cancel()
	raw, err := s.client.Request(rctx, "host.exec", p)
	if err != nil {
		return err.Error(), true
	}
	var res proto.HostExecResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return "invalid host.exec response", true
	}
	outB, _ := base64.StdEncoding.DecodeString(res.StdoutBase64)
	errB, _ := base64.StdEncoding.DecodeString(res.StderrBase64)
	b, _ := json.Marshal(map[string]any{
		"exitCode":  res.ExitCode,
		"signal":    res.Signal,
		"ms":        res.Ms,
		"stdout":    string(outB),
		"stderr":    string(errB),
		"timedOut":  res.TimedOut,
		"truncated": res.Truncated,
	})
	return string(b), false
}

func (s *Server) toolTerminalSend(ctx context.Context, args json.RawMessage) (string, bool) {
	var p proto.TerminalSendParams
	if err := json.Unmarshal(args, &p); err != nil {
		return "invalid terminal_send args: " + err.Error(), true
	}
	timeout := s.rpcTimeout()
	if p.Wait {
		p.TimeoutSec = clampMCPTimeoutSec(p.TimeoutSec, 180)
		timeout = time.Duration(p.TimeoutSec*float64(time.Second)) + 5*time.Second
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := s.client.Request(rctx, "terminal.send", p)
	if err != nil {
		return err.Error(), true
	}
	return strings.TrimSpace(string(raw)), false
}

func (s *Server) toolTerminalWait(ctx context.Context, args json.RawMessage) (string, bool) {
	var p proto.TerminalWaitParams
	if err := json.Unmarshal(args, &p); err != nil {
		return "invalid terminal_wait args: " + err.Error(), true
	}
	p.TimeoutSec = clampMCPTimeoutSec(p.TimeoutSec, 180)
	rctx, cancel := context.WithTimeout(ctx, time.Duration(p.TimeoutSec*float64(time.Second))+5*time.Second)
	defer cancel()
	raw, err := s.client.Request(rctx, "terminal.wait", p)
	if err != nil {
		return err.Error(), true
	}
	return strings.TrimSpace(string(raw)), false
}

func (s *Server) toolFileRead(ctx context.Context, args json.RawMessage) (string, bool) {
	var p struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.Path) == "" {
		return "path required", true
	}
	rctx, cancel := context.WithTimeout(ctx, s.rpcTimeout())
	defer cancel()
	raw, err := s.client.Request(rctx, "file.get", proto.FileGetParams{
		Path:   strings.TrimSpace(p.Path),
		Offset: 0,
		Length: fileops.MaxChunkBytes,
	})
	if err != nil {
		return err.Error(), true
	}
	var res proto.FileGetResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return "invalid file.get response", true
	}
	b, err := base64.StdEncoding.DecodeString(res.DataBase64)
	if err != nil {
		return "invalid base64 chunk", true
	}
	out, _ := json.Marshal(map[string]any{
		"path":    p.Path,
		"size":    res.Size,
		"eof":     res.EOF,
		"sha256":  res.SHA256,
		"content": string(b),
	})
	return string(out), false
}

func (s *Server) toolFileWrite(ctx context.Context, args json.RawMessage) (string, bool) {
	var p struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.Path) == "" {
		return "path and content required", true
	}
	if len(p.Content) > fileops.MaxChunkBytes {
		return fmt.Sprintf("content exceeds %d byte MCP inline limit; use 'tea-hc cp' for larger files", fileops.MaxChunkBytes), true
	}
	sum := sha256.Sum256([]byte(p.Content))
	rctx, cancel := context.WithTimeout(ctx, s.rpcTimeout())
	defer cancel()
	raw, err := s.client.Request(rctx, "file.put", proto.FilePutParams{
		Path:           strings.TrimSpace(p.Path),
		Offset:         0,
		DataBase64:     base64.StdEncoding.EncodeToString([]byte(p.Content)),
		Final:          true,
		Overwrite:      p.Overwrite,
		ExpectedSHA256: hex.EncodeToString(sum[:]),
	})
	if err != nil {
		return err.Error(), true
	}
	return strings.TrimSpace(string(raw)), false
}
