package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/internal/transcript"
)

func normalizeMCPSessionID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" || strings.HasPrefix(id, "hc:") || strings.HasPrefix(id, "tea:") {
		return id
	}
	return "hc:" + id
}

type mcpAskArgs struct {
	Prompt         string  `json:"prompt"`
	Agent          string  `json:"agent"`
	Backend        string  `json:"backend"`
	Model          string  `json:"model"`
	Cwd            string  `json:"cwd"`
	SessionID      string  `json:"sessionId"`
	Name           string  `json:"name"`
	Keep           bool    `json:"keep"`
	Async          bool    `json:"async"`
	IdempotencyKey string  `json:"idempotencyKey"`
	TimeoutSec     float64 `json:"timeoutSec"`
}

func (s *Server) toolAsk(ctx context.Context, args json.RawMessage) (string, bool) {
	var p mcpAskArgs
	if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.Prompt) == "" {
		return "prompt required", true
	}
	if p.Async {
		return s.toolAsyncAsk(ctx, p)
	}
	if b := strings.ToLower(strings.TrimSpace(p.Backend)); b != "" && b != "auto" {
		return "backend requires async=true", true
	}
	agentName, errMsg := s.resolveSyncMCPAgent(ctx, p)
	if errMsg != "" {
		return errMsg, true
	}
	if agentName != "tea" {
		return s.toolAdapterAsk(ctx, agentName, p)
	}
	return s.toolTeaAsk(ctx, p)
}

func (s *Server) resolveSyncMCPAgent(ctx context.Context, p mcpAskArgs) (string, string) {
	agentName := strings.ToLower(strings.TrimSpace(p.Agent))
	if agentName != "" && agentName != "auto" {
		return agentName, ""
	}
	sid := strings.TrimSpace(p.SessionID)
	if sid == "" {
		return s.resolveMCPAutoAgent(ctx), ""
	}
	if strings.HasPrefix(sid, "hc:") || strings.HasPrefix(sid, "tea:") {
		return "tea", ""
	}
	return "", `agent is required when resuming a non-tea sessionId (e.g. agent="codex")`
}

func (s *Server) resolveMCPAutoAgent(ctx context.Context) string {
	rctx, cancel := context.WithTimeout(ctx, s.rpcTimeout())
	defer cancel()
	raw, err := s.client.Request(rctx, "host.info", nil)
	if err != nil {
		return "tea"
	}
	var info proto.HostInfo
	if json.Unmarshal(raw, &info) != nil {
		return "tea"
	}
	return pickMCPAutoAgent(info)
}

func pickMCPAutoAgent(info proto.HostInfo) string {
	if info.HCConnected && hasAvailableAgent(info.AvailableAgents, "tea") {
		return "tea"
	}
	for _, a := range info.AvailableAgents {
		if a.Available && a.Name != "tea" && a.Name != "acpx" {
			return a.Name
		}
	}
	return "tea"
}

func hasAvailableAgent(list []proto.AgentCapability, name string) bool {
	for _, a := range list {
		if a.Name == name && a.Available {
			return true
		}
	}
	return false
}

func (s *Server) toolAdapterAsk(ctx context.Context, agentName string, p mcpAskArgs) (string, bool) {
	waitSec := clampMCPTimeoutSec(p.TimeoutSec, 180)
	rctx, cancel := context.WithTimeout(ctx, time.Duration(waitSec*float64(time.Second))+5*time.Second)
	defer cancel()
	raw, err := s.client.Request(rctx, "agent.ask", proto.AgentAskParams{
		Agent:      agentName,
		Prompt:     p.Prompt,
		Cwd:        strings.TrimSpace(p.Cwd),
		SessionID:  strings.TrimSpace(p.SessionID),
		Model:      strings.TrimSpace(p.Model),
		TimeoutSec: waitSec,
	})
	if err != nil {
		return err.Error(), true
	}
	var res proto.AgentAskResult
	if json.Unmarshal(raw, &res) != nil {
		return strings.TrimSpace(string(raw)), false
	}
	isErr := res.Status == "error" || res.Status == "canceled" || res.Status == "timed_out"
	return strings.TrimSpace(string(raw)), isErr
}

func (s *Server) toolTeaAsk(ctx context.Context, p mcpAskArgs) (string, bool) {
	sid := normalizeMCPSessionID(p.SessionID)
	created := false
	if sid == "" {
		var errMsg string
		sid, errMsg = s.createAndWaitTeaSession(ctx, strings.TrimSpace(p.Cwd), strings.TrimSpace(p.Name))
		if errMsg != "" {
			return errMsg, true
		}
		created = true
	}
	keepAlive := p.Keep || !created
	defer func() {
		if created && !keepAlive {
			kctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = s.client.Request(kctx, "session.kill", proto.SessionIDParams{SessionID: sid, Remove: true})
			cancel()
		}
	}()

	s.drainEvents()
	pctx, cancel := context.WithTimeout(ctx, s.rpcTimeout())
	_, err := s.client.Request(pctx, "session.prompt", proto.SessionPromptParams{SessionID: sid, Text: p.Prompt})
	cancel()
	if err != nil {
		return err.Error(), true
	}
	waitSec := clampMCPTimeoutSec(p.TimeoutSec, 180)
	return s.waitForMCPAskResult(ctx, sid, &keepAlive, time.Duration(waitSec*float64(time.Second)))
}

func (s *Server) createAndWaitTeaSession(ctx context.Context, cwd, name string) (string, string) {
	cctx, cancel := context.WithTimeout(ctx, s.rpcTimeout())
	raw, err := s.client.Request(cctx, "session.create", proto.SessionCreateParams{Kind: "tea", Cwd: cwd, Name: name})
	cancel()
	if err != nil {
		return "", err.Error()
	}
	var res struct {
		Session *proto.SessionItem `json:"session"`
	}
	if json.Unmarshal(raw, &res) != nil || res.Session == nil || res.Session.ID == "" {
		return "", "unexpected session.create response"
	}
	sid := res.Session.ID
	if errMsg := s.pollTeaBound(ctx, sid, 25*time.Second); errMsg == "" {
		return sid, ""
	} else {
		kctx, kcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = s.client.Request(kctx, "session.kill", proto.SessionIDParams{SessionID: sid, Remove: true})
		kcancel()
		return "", errMsg
	}
}

func (s *Server) pollTeaBound(ctx context.Context, sid string, budget time.Duration) string {
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		rem := time.Until(deadline)
		lctx, lcancel := context.WithTimeout(ctx, min(rem, s.rpcTimeout()))
		listRaw, lerr := s.client.Request(lctx, "sessions.list", proto.SessionsListParams{All: true})
		lcancel()
		if lerr == nil {
			bound, exited := inspectMCPSessionBind(listRaw, sid)
			if bound {
				return ""
			}
			if exited {
				return "tea session exited before binding to hc-bridge"
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err().Error()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return "tea session did not bind to hc-bridge in time"
}

func inspectMCPSessionBind(raw json.RawMessage, sid string) (bound, exited bool) {
	var list struct {
		Sessions []proto.SessionItem `json:"sessions"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return false, false
	}
	for _, item := range list.Sessions {
		if item.ID == sid {
			return item.TeaBound, item.Status == "exited"
		}
	}
	return false, false
}

func (s *Server) drainEvents() {
	for {
		select {
		case _, ok := <-s.client.Events():
			if !ok {
				return
			}
		default:
			return
		}
	}
}

func (s *Server) waitForMCPAskResult(ctx context.Context, sid string, keepAlive *bool, waitDur time.Duration) (string, bool) {
	wctx, cancel := context.WithTimeout(ctx, waitDur)
	defer cancel()
	for {
		select {
		case ev, ok := <-s.client.Events():
			if !ok {
				return "connection closed while waiting for tea", true
			}
			if out, isErr, done := s.handleMCPAskEvent(ctx, sid, keepAlive, ev.Event, ev.Data); done {
				return out, isErr
			}
		case <-wctx.Done():
			return "timed out waiting for tea turn to settle", true
		}
	}
}

func isMCPSessionLost(data json.RawMessage, sid string) bool {
	var item proto.SessionItem
	if json.Unmarshal(data, &item) != nil || item.ID != sid {
		return false
	}
	return !item.TeaBound || item.Status == "exited"
}

func (s *Server) handleMCPAskEvent(ctx context.Context, sid string, keepAlive *bool, eventName string, data json.RawMessage) (string, bool, bool) {
	if eventName == "session.upsert" {
		if isMCPSessionLost(data, sid) {
			return "tea session disconnected or exited before turn settled", true, true
		}
		return "", false, false
	}
	var meta struct {
		SessionID string `json:"sessionId"`
		Payload   struct {
			Text              string `json:"text"`
			Error             string `json:"error"`
			Aborted           bool   `json:"aborted"`
			HasAssistantReply *bool  `json:"hasAssistantReply"`
			Request           struct {
				RequestID string `json:"requestId"`
			} `json:"request"`
		} `json:"payload"`
	}
	if json.Unmarshal(data, &meta) != nil || meta.SessionID != sid {
		return "", false, false
	}
	switch eventName {
	case "session.removed":
		return "tea session exited before turn settled", true, true
	case "interaction.open":
		*keepAlive = true
		b, _ := json.Marshal(map[string]any{
			"status":      "pending_interaction",
			"sessionId":   sid,
			"requestId":   meta.Payload.Request.RequestID,
			"kept":        true,
			"interaction": data,
		})
		return string(b), false, true
	case "chat.settled":
		return s.formatMCPSettled(ctx, sid, *keepAlive, meta.Payload.Text, meta.Payload.Error, meta.Payload.Aborted, meta.Payload.HasAssistantReply)
	default:
		return "", false, false
	}
}

func (s *Server) formatMCPSettled(ctx context.Context, sid string, kept bool, rawText, rawErr string, aborted bool, hasReply *bool) (string, bool, bool) {
	reply := strings.TrimSpace(rawText)
	errText := strings.TrimSpace(rawErr)
	if reply == "" && errText == "" && !aborted && (hasReply == nil || *hasReply) {
		reply = s.fetchLatestAssistantText(ctx, sid)
	}
	failed := errText != "" || (aborted && reply == "")
	out := map[string]any{
		"status":    "settled",
		"sessionId": sid,
		"kept":      kept,
		"reply":     reply,
	}
	if aborted {
		out["aborted"] = true
	}
	if errText != "" {
		out["error"] = errText
	}
	b, _ := json.Marshal(out)
	return string(b), failed, true
}

func (s *Server) fetchLatestAssistantText(ctx context.Context, sid string) string {
	hctx, cancel := context.WithTimeout(ctx, s.rpcTimeout())
	defer cancel()
	raw, err := s.client.Request(hctx, "session.history", proto.SessionHistoryParams{SessionID: sid, Limit: 10})
	if err != nil {
		return ""
	}
	var page transcript.Page
	if json.Unmarshal(raw, &page) != nil {
		return ""
	}
	for i := len(page.Entries) - 1; i >= 0; i-- {
		if page.Entries[i].Role == "assistant" && strings.TrimSpace(page.Entries[i].Text) != "" {
			return strings.TrimSpace(page.Entries[i].Text)
		}
	}
	return ""
}
