package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/futuretea/tea-hc/internal/proto"
)

type teaMetaAdapter struct {
	bin string
}

func newTeaMetaAdapter(bin string) Adapter { return teaMetaAdapter{bin: bin} }
func (t teaMetaAdapter) Name() string           { return "tea" }
func (t teaMetaAdapter) Protocol() string       { return "hc-bridge" }
func (t teaMetaAdapter) SupportsSession() bool  { return true }
func (t teaMetaAdapter) SupportsApproval() bool { return true }
func (t teaMetaAdapter) Available() bool        { _, err := exec.LookPath(t.bin); return err == nil }
func (t teaMetaAdapter) Run(_ context.Context, _ proto.AgentAskParams) (proto.AgentAskResult, error) {
	return proto.AgentAskResult{}, fmt.Errorf("%w: use native hc-bridge session flow for tea", ErrInvalidRequest)
}

type cliAdapter struct {
	name     string
	bin      string
	protocol string
	buildCmd func(req proto.AgentAskParams, maxTimeoutSec int) (argv []string, stdin string, err error)
	parseOut func(stdout, stderr string) proto.AgentAskResult
}

func (c cliAdapter) Name() string           { return c.name }
func (c cliAdapter) Protocol() string       { return c.protocol }
func (c cliAdapter) SupportsSession() bool  { return true }
func (c cliAdapter) SupportsApproval() bool { return false }
func (c cliAdapter) Available() bool {
	_, err := exec.LookPath(c.bin)
	return err == nil
}

func (c cliAdapter) Run(ctx context.Context, req proto.AgentAskParams) (proto.AgentAskResult, error) {
	return c.RunWithOptions(ctx, req, RunOptions{MaxTimeoutSec: maxAdapterTimeout})
}

func (c cliAdapter) RunWithOptions(ctx context.Context, req proto.AgentAskParams, opts RunOptions) (proto.AgentAskResult, error) {
	argv, stdin, err := c.buildCmd(req, opts.MaxTimeoutSec)
	if err != nil {
		return proto.AgentAskResult{}, err
	}
	out := runBoundedCommand(ctx, c.bin, argv, req.Cwd, stdin, opts.OnOutput)
	parsed := c.parseOut(out.stdout, out.stderr)
	return finalizeOutcome(req.Agent, c.protocol, out, parsed), nil
}

func newCodexAdapter(bin string) Adapter {
	return cliAdapter{
		name:     "codex",
		bin:      bin,
		protocol: "cli-json",
		buildCmd: func(req proto.AgentAskParams, _ int) ([]string, string, error) {
			sid := strings.TrimSpace(req.SessionID)
			model := strings.TrimSpace(req.Model)
			if sid != "" {
				argv := []string{"exec", "resume", "--json", "--skip-git-repo-check"}
				if model != "" {
					argv = append(argv, "-m", model)
				}
				return append(argv, sid, "-"), req.Prompt, nil
			}
			argv := []string{"exec", "--json", "--skip-git-repo-check"}
			if cwd := strings.TrimSpace(req.Cwd); cwd != "" {
				argv = append(argv, "-C", cwd)
			}
			if model != "" {
				argv = append(argv, "-m", model)
			}
			return append(argv, "-"), req.Prompt, nil
		},
		parseOut: parseCodexJSONL,
	}
}

type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
	Error    struct {
		Message string `json:"message"`
	} `json:"error"`
	Item struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
}

func applyCodexEvent(res *proto.AgentAskResult, replies *[]string, ev codexEvent) {
	if ev.ThreadID != "" {
		res.SessionID = ev.ThreadID
	}
	if ev.Type == "item.completed" && ev.Item.Type == "agent_message" {
		if txt := strings.TrimSpace(ev.Item.Text); txt != "" {
			*replies = append(*replies, txt)
		}
	}
	if ev.Type == "error" && ev.Message != "" {
		res.Error = ev.Message
		res.Status = "error"
	}
	if ev.Type == "turn.failed" {
		res.Error = firstNonEmptyStr(ev.Error.Message, ev.Message, "codex turn failed")
		res.Status = "error"
	}
}

func parseCodexJSONL(stdout, _ string) proto.AgentAskResult {
	var res proto.AgentAskResult
	var replies []string
	parsedAny := false
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev codexEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		parsedAny = true
		applyCodexEvent(&res, &replies, ev)
	}
	if len(replies) > 0 {
		res.Reply = replies[len(replies)-1]
		res.Kept = res.SessionID != ""
	} else if !parsedAny && res.Status == "" {
		res.Status = "error"
		if strings.TrimSpace(stdout) == "" {
			res.Error = "codex exited with empty output"
		} else {
			res.Error = "unrecognized non-JSON output from codex"
		}
	}
	return res
}

func newKimiAdapter(bin string) Adapter {
	return cliAdapter{
		name:     "kimi",
		bin:      bin,
		protocol: "cli-json",
		buildCmd: func(req proto.AgentAskParams, _ int) ([]string, string, error) {
			if len(req.Prompt) > maxArgvPromptBytes {
				return nil, "", fmt.Errorf("%w: prompt exceeds %d-byte CLI argv limit for kimi", ErrInvalidRequest, maxArgvPromptBytes)
			}
			argv := []string{"--output-format", "stream-json"}
			if sid := strings.TrimSpace(req.SessionID); sid != "" {
				argv = append(argv, "-S", sid)
			}
			if model := strings.TrimSpace(req.Model); model != "" {
				argv = append(argv, "-m", model)
			}
			return append(argv, "--prompt="+req.Prompt), "", nil
		},
		parseOut: parseStreamAgentJSON,
	}
}

func newAgyAdapter(bin string) Adapter {
	return cliAdapter{
		name:     "agy",
		bin:      bin,
		protocol: "cli-json",
		buildCmd: func(req proto.AgentAskParams, maxTimeoutSec int) ([]string, string, error) {
			if len(req.Prompt) > maxArgvPromptBytes {
				return nil, "", fmt.Errorf("%w: prompt exceeds %d-byte CLI argv limit for agy", ErrInvalidRequest, maxArgvPromptBytes)
			}
			argv := []string{"--output-format", "json"}
			if sid := strings.TrimSpace(req.SessionID); sid != "" {
				argv = append(argv, "--conversation", sid)
			}
			if model := strings.TrimSpace(req.Model); model != "" {
				argv = append(argv, "--model", model)
			}
			if sec := clampTimeoutSeconds(req.TimeoutSec, maxTimeoutSec); sec > 0 {
				argv = append(argv, "--print-timeout", fmt.Sprintf("%ds", sec))
			}
			return append(argv, "--print="+req.Prompt), "", nil
		},
		parseOut: parseGenericAgentJSON,
	}
}

func newClaudeAdapter(bin string) Adapter {
	return cliAdapter{
		name:     "claude",
		bin:      bin,
		protocol: "cli-json",
		buildCmd: func(req proto.AgentAskParams, _ int) ([]string, string, error) {
			argv := []string{"-p", "--output-format", "json"}
			if sid := strings.TrimSpace(req.SessionID); sid != "" {
				argv = append(argv, "--resume", sid)
			}
			if model := strings.TrimSpace(req.Model); model != "" {
				argv = append(argv, "--model", model)
			}
			return argv, req.Prompt, nil
		},
		parseOut: parseGenericAgentJSON,
	}
}

var allowedACPXSubagents = map[string]bool{
	"codex":    true,
	"claude":   true,
	"pi":       true,
	"openclaw": true,
}

func newACPXAdapter(bin string) Adapter {
	return cliAdapter{
		name:     "acpx",
		bin:      bin,
		protocol: "acp",
		buildCmd: func(req proto.AgentAskParams, maxTimeoutSec int) ([]string, string, error) {
			sub := strings.TrimPrefix(normalizeAgentName(req.Agent), "acp:")
			if sub == "acpx" || !allowedACPXSubagents[sub] {
				return nil, "", fmt.Errorf("%w: use acp:codex, acp:claude, acp:pi, or acp:openclaw", ErrInvalidRequest)
			}
			argv := []string{"--format", "json", "--non-interactive-permissions", "fail"}
			if cwd := strings.TrimSpace(req.Cwd); cwd != "" {
				argv = append(argv, "--cwd", cwd)
			}
			if model := strings.TrimSpace(req.Model); model != "" {
				argv = append(argv, "--model", model)
			}
			if sec := clampTimeoutSeconds(req.TimeoutSec, maxTimeoutSec); sec > 0 {
				argv = append(argv, "--timeout", strconv.Itoa(sec))
			}
			argv = append(argv, sub)
			if sid := strings.TrimSpace(req.SessionID); sid != "" {
				argv = append(argv, "-s", sid, "prompt", "-f", "-")
			} else {
				argv = append(argv, "exec", "-f", "-")
			}
			return argv, req.Prompt, nil
		},
		parseOut: parseStreamAgentJSON,
	}
}

func parseGenericAgentJSON(stdout, _ string) proto.AgentAskResult {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return proto.AgentAskResult{}
	}
	var obj map[string]any
	if json.Unmarshal([]byte(trimmed), &obj) == nil {
		return extractResultFromObject(obj)
	}
	return parseStreamAgentJSON(stdout, "")
}

func extractResultFromObject(obj map[string]any) proto.AgentAskResult {
	var res proto.AgentAskResult
	res.SessionID = firstStringField(obj, "session_id", "sessionId", "conversationId", "conversation_id", "thread_id")
	res.Reply = firstStringField(obj, "result", "reply", "text", "response", "output", "message")
	applyObjectStatus(&res, obj)
	applyObjectErrors(&res, obj)
	if denials, ok := obj["permission_denials"].([]any); ok && len(denials) > 0 {
		res.Status = "pending_interaction"
		res.PendingDetail = fmt.Sprintf("agent blocked on %d permission denial(s); approve or run interactively on host", len(denials))
	}
	res.Kept = res.SessionID != ""
	return res
}

func applyObjectStatus(res *proto.AgentAskResult, obj map[string]any) {
	rawStatus := firstStringField(obj, "status")
	if rawStatus == "" {
		return
	}
	switch strings.ToLower(rawStatus) {
	case "success", "succeeded", "ok", "completed", "settled", "done":
		res.Status = "settled"
	case "error", "failed", "fail":
		res.Status = "error"
		res.Error = firstNonEmptyStr(extractNestedError(obj), firstStringField(obj, "error_message", "message", "result", "response"), "agent reported status "+rawStatus)
	case "cancelled", "canceled", "aborted":
		res.Status = "canceled"
		res.Error = firstNonEmptyStr(extractNestedError(obj), firstStringField(obj, "message", "reason"), "agent reported canceled")
	case "timeout", "timed_out", "timedout":
		res.Status = "timed_out"
		res.Error = firstNonEmptyStr(extractNestedError(obj), firstStringField(obj, "message", "reason"), "agent timed out")
	case "pending", "pending_interaction", "blocked", "needs_approval", "waiting_approval":
		res.Status = "pending_interaction"
		res.PendingDetail = firstNonEmptyStr(firstStringField(obj, "message", "detail", "reason"), "agent requires interactive approval on host")
	default:
		res.Status = "error"
		res.Error = "unrecognized agent status: " + rawStatus
	}
}

func applyObjectErrors(res *proto.AgentAskResult, obj map[string]any) {
	if res.Status == "pending_interaction" {
		return
	}
	if isErr, ok := obj["is_error"].(bool); ok && isErr {
		res.Status = "error"
		res.Error = firstNonEmptyStr(extractNestedError(obj), firstStringField(obj, "result", "response"), "agent reported error")
		return
	}
	if errMsg := extractNestedError(obj); errMsg != "" {
		res.Status = "error"
		res.Error = errMsg
	}
}

func parseStreamAgentJSON(stdout, _ string) proto.AgentAskResult {
	var res proto.AgentAskResult
	var chunks []string
	parsedAny := false
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(line), &obj) != nil {
			continue
		}
		parsedAny = true
		applyStreamEvent(&res, &chunks, obj)
	}
	if res.Reply == "" && len(chunks) > 0 {
		res.Reply = strings.TrimSpace(strings.Join(chunks, ""))
	}
	if !parsedAny && res.Status == "" {
		res.Status = "error"
		if strings.TrimSpace(stdout) == "" {
			res.Error = "agent exited with empty output"
		} else {
			res.Error = "unrecognized non-JSON output from agent"
		}
	}
	res.Kept = res.SessionID != ""
	return res
}

func applyStreamEvent(res *proto.AgentAskResult, chunks *[]string, obj map[string]any) {
	if sid := firstStringField(obj, "session_id", "sessionId", "conversationId", "conversation_id", "thread_id"); sid != "" {
		res.SessionID = sid
	}
	if txt := extractStreamText(obj); txt != "" {
		*chunks = append(*chunks, txt)
	}
	if resultText := firstStringField(obj, "result", "response"); resultText != "" {
		res.Reply = resultText
	}
	if evType := strings.ToLower(firstStringField(obj, "type")); evType == "" || evType == "result" || evType == "done" {
		applyObjectStatus(res, obj)
	}
	applyStreamError(res, obj)
}

func applyStreamError(res *proto.AgentAskResult, obj map[string]any) {
	if isErr, ok := obj["is_error"].(bool); ok && isErr {
		res.Status = "error"
		res.Error = firstNonEmptyStr(extractNestedError(obj), firstStringField(obj, "result"), "agent reported error")
		return
	}
	errMsg := extractNestedError(obj)
	if errMsg == "" {
		return
	}
	res.Error = errMsg
	if strings.Contains(strings.ToLower(errMsg), "permission") {
		res.Status = "pending_interaction"
		res.PendingDetail = errMsg
		return
	}
	res.Status = "error"
}

func extractStreamText(obj map[string]any) string {
	role := strings.ToLower(firstStringField(obj, "role"))
	if role != "" && role != "assistant" {
		return ""
	}
	if s := firstStringField(obj, "text", "delta"); s != "" {
		return s
	}
	switch c := obj["content"].(type) {
	case string:
		return c
	case []any:
		return extractContentParts(c)
	}
	return ""
}

func extractContentParts(items []any) string {
	var parts []string
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := m["type"].(string); t != "" && t != "text" {
			continue
		}
		if txt, _ := m["text"].(string); txt != "" {
			parts = append(parts, txt)
		}
	}
	return strings.Join(parts, "")
}

func extractNestedError(obj map[string]any) string {
	if s, ok := obj["error"].(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	if m, ok := obj["error"].(map[string]any); ok {
		return firstStringField(m, "message", "error")
	}
	return ""
}

func firstStringField(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
