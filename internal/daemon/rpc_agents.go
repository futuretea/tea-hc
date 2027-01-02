package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/notify"
	"github.com/futuretea/tea-hc/internal/proto"
)

func (d *Daemon) rpcAgentAsk(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.AgentAskParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	runCtx := ctx
	if p.TimeoutSec > 0 && !math.IsNaN(p.TimeoutSec) && !math.IsInf(p.TimeoutSec, 0) {
		maxSec := float64(maxBlockingRPCTimeout-blockingRPCGraceBuffer) / float64(time.Second)
		sec := min(p.TimeoutSec, maxSec)
		p.TimeoutSec = sec
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(sec*float64(time.Second)))
		defer cancel()
	} else {
		p.TimeoutSec = 0
	}
	res, err := d.agents.Run(runCtx, p)
	if err != nil {
		switch {
		case errors.Is(err, agents.ErrInvalidRequest), errors.Is(err, agents.ErrUnknownAgent):
			return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
		case errors.Is(err, agents.ErrAgentUnavailable):
			return nil, nil, &proto.RPCError{Code: "agent_unavailable", Message: err.Error()}
		default:
			return nil, nil, &proto.RPCError{Code: "agent_error", Message: err.Error()}
		}
	}
	return res, nil, nil
}

func buildAuditEntry(cs *clientSession, method string, params json.RawMessage, rpcErr *proto.RPCError, elapsed time.Duration) audit.Entry {
	entry := audit.Entry{
		ClientID:   cs.id,
		TokenID:    cs.policy.TokenID,
		Role:       cs.policy.Role,
		Method:     method,
		SessionID:  extractField(params, "sessionId"),
		Path:       extractField(params, "path"),
		Cwd:        extractField(params, "cwd"),
		Command:    extractRedactedCommand(method, params),
		OK:         rpcErr == nil,
		DurationMs: elapsed.Milliseconds(),
	}
	if rpcErr != nil {
		entry.ErrorCode = rpcErr.Code
	}
	return entry
}

func extractRedactedCommand(method string, params json.RawMessage) string {
	if cmd, ok := extractAgentOrTaskCommand(method, params); ok {
		return cmd
	}
	if method != "host.exec" && method != "session.create" {
		return ""
	}
	var p struct {
		Argv []string `json:"argv"`
		Line string   `json:"line"`
		Kind string   `json:"kind"`
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	if len(p.Argv) > 0 && strings.TrimSpace(p.Argv[0]) != "" {
		return filepath.Base(strings.TrimSpace(p.Argv[0]))
	}
	if strings.TrimSpace(p.Line) != "" {
		return "shell-line"
	}
	return strings.TrimSpace(p.Kind)
}

func extractAgentOrTaskCommand(method string, params json.RawMessage) (string, bool) {
	if method == "agent.ask" {
		return "agent:" + defaultStr(strings.TrimSpace(extractField(params, "agent")), "auto"), true
	}
	if method == "task.create" {
		return "task:" + defaultStr(strings.TrimSpace(extractField(params, "agent")), "auto"), true
	}
	if strings.HasPrefix(method, "task.") {
		return extractField(params, "taskId"), true
	}
	return "", false
}

func (d *Daemon) rpcSessionRemove(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SessionIDParams
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "sessionId required"}
	}
	if !strings.HasPrefix(p.SessionID, "hc:") {
		return nil, nil, &proto.RPCError{Code: "unsupported", Message: "cannot remove standalone tea session via hc"}
	}
	addr := strings.TrimPrefix(p.SessionID, "hc:")
	if err := d.hc.RemoveTerminal(ctx, addr); err != nil {
		return nil, nil, &proto.RPCError{Code: "hc_error", Message: err.Error()}
	}
	d.applyHCTerminalRemoved(hcclient.EventNotification{Kind: "removed", Address: addr})
	return map[string]any{"ok": true, "sessionId": p.SessionID}, nil, nil
}

func (d *Daemon) tryRemoveTerminal(ctx context.Context, addr string) bool {
	for attempt := range 4 {
		if err := d.hc.RemoveTerminal(ctx, addr); err == nil {
			d.applyHCTerminalRemoved(hcclient.EventNotification{Kind: "removed", Address: addr})
			return true
		}
		if attempt == 3 || ctx.Err() != nil {
			return false
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	return false
}

func filterActiveSessions(items []proto.SessionItem) []proto.SessionItem {
	out := make([]proto.SessionItem, 0, len(items))
	for _, it := range items {
		if it.Status == "exited" && !it.TeaBound {
			continue
		}
		out = append(out, it)
	}
	return out
}

func toProtoTerminalStatus(st *hcclient.HCStatus) *proto.TerminalStatus {
	if st == nil {
		return nil
	}
	return &proto.TerminalStatus{
		State:    st.State,
		Kind:     st.Kind,
		App:      st.App,
		Title:    st.Title,
		Msg:      st.Msg,
		Progress: st.Progress,
	}
}

func normalizeHCStatusState(st *proto.TerminalStatus) string {
	if st == nil {
		return "idle"
	}
	switch strings.ToLower(strings.TrimSpace(st.State)) {
	case "working", "running":
		return "running"
	case "blocked":
		return "blocked"
	default:
		return "idle"
	}
}

func isHCStatusBlocked(st *hcclient.HCStatus) bool {
	return st != nil && strings.EqualFold(strings.TrimSpace(st.State), "blocked")
}

func (d *Daemon) notifyHCTerminalBlocked(sessionID string, st *hcclient.HCStatus) {
	if _, hasTea := d.bridge.Get(sessionID); hasTea || st == nil {
		return
	}
	title := st.Title
	if title == "" {
		title = st.Kind
	}
	if title == "" {
		title = "terminal blocked"
	}
	d.dispatchNotifyAsync(notify.Event{
		Kind:      "interaction.open",
		SessionID: sessionID,
		Title:     title,
		Summary:   st.Msg,
		Timestamp: time.Now().UTC(),
	})
}

func extractSettledSummary(raw json.RawMessage) string {
	var p struct {
		Text  string `json:"text"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &p)
	s := p.Text
	if p.Error != "" {
		s = p.Error
	}
	runes := []rune(s)
	if len(runes) > 200 {
		s = string(runes[:200])
	}
	return s
}

func extractInteractionMeta(raw json.RawMessage) (string, string) {
	var p struct {
		Request struct {
			RequestID string `json:"requestId"`
			Title     string `json:"title"`
			Kind      string `json:"kind"`
		} `json:"request"`
	}
	_ = json.Unmarshal(raw, &p)
	title := p.Request.Title
	if title == "" {
		title = p.Request.Kind
	}
	return p.Request.RequestID, title
}

func extractInteractionClosedMeta(raw json.RawMessage) (string, string) {
	var p struct {
		RequestID string `json:"requestId"`
		Reason    string `json:"reason"`
	}
	_ = json.Unmarshal(raw, &p)
	return p.RequestID, p.Reason
}
