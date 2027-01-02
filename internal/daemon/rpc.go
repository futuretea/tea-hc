package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/internal/transcript"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

const maxPTYChunkSize = 32 * 1024

type rpcHandler func(ctx context.Context, cs *clientSession, params json.RawMessage) (any, func(ok bool), *proto.RPCError)

func (d *Daemon) handleRPC(cs *clientSession, req proto.Envelope) {
	start := time.Now()
	parentCtx := cs.ctx
	if parentCtx == nil {
		parentCtx = d.ctx
	}
	ctx, cancel := context.WithTimeout(parentCtx, rpcTimeoutFor(req.Method, req.Params))
	defer cancel()

	res, postSend, rpcErr, expired := d.executeRPC(ctx, cs, req)
	d.audit.Record(buildAuditEntry(cs, req.Method, req.Params, rpcErr, time.Since(start)))

	resp := buildRPCResponse(req.ID, res, rpcErr)
	ok := d.sendRPCResponse(cs, req.ID, resp)
	if postSend != nil {
		postSend(ok)
	}
	if expired {
		d.removeClientSessionIfSame(cs.id, cs)
	}
}

func (d *Daemon) executeRPC(ctx context.Context, cs *clientSession, req proto.Envelope) (any, func(bool), *proto.RPCError, bool) {
	if rpcErr := validateStrictRPCParams(req.Params); rpcErr != nil {
		return nil, nil, rpcErr, false
	}
	if rpcErr, expired := d.authorizeRPC(cs, req.Method, req.Params); rpcErr != nil {
		return nil, nil, rpcErr, expired
	}
	res, postSend, rpcErr := d.dispatchRPC(ctx, cs, req.Method, req.Params)
	return res, postSend, rpcErr, false
}

func buildRPCResponse(reqID string, res any, rpcErr *proto.RPCError) proto.Envelope {
	resp := proto.Envelope{Type: "res", ID: reqID}
	if rpcErr != nil {
		resp.Error = rpcErr
		return resp
	}
	resp.Result, _ = json.Marshal(res)
	return resp
}

func (d *Daemon) sendRPCResponse(cs *clientSession, reqID string, resp proto.Envelope) bool {
	err := cs.sendJSON(d.ctx, resp)
	if err == nil {
		return true
	}
	if errors.Is(err, e2e.ErrFrameTooLarge) {
		_ = cs.sendJSON(d.ctx, proto.Envelope{Type: "res", ID: reqID, Error: &proto.RPCError{Code: "response_too_large", Message: "response exceeded E2E frame size limit"}})
	}
	return false
}

func (d *Daemon) dispatchRPC(ctx context.Context, cs *clientSession, method string, params json.RawMessage) (any, func(ok bool), *proto.RPCError) {
	if strings.HasPrefix(method, "task.") {
		return d.dispatchTaskRPC(ctx, cs, method, params)
	}
	handlers := map[string]rpcHandler{
		"host.info":            d.rpcHostInfo,
		"host.exec":            d.rpcHostExec,
		"agent.ask":            d.rpcAgentAsk,
		"sessions.list":        d.rpcSessionsList,
		"session.create":       d.rpcSessionCreate,
		"session.kill":         d.rpcSessionKill,
		"session.rm":           d.rpcSessionRemove,
		"session.history":      d.rpcSessionHistory,
		"session.prompt":       d.rpcSessionPrompt,
		"session.abort":        d.rpcSessionAbort,
		"session.models":       d.rpcSessionModels,
		"session.set_model":    d.rpcSessionSetModel,
		"session.set_thinking": d.rpcSessionSetThinking,
		"interaction.respond":  d.rpcInteractionRespond,
		"terminal.attach":      d.rpcTerminalAttach,
		"terminal.resize":      d.rpcTerminalResize,
		"terminal.detach":      d.rpcTerminalDetach,
		"terminal.read":        d.rpcTerminalRead,
		"terminal.send":        d.rpcTerminalSend,
		"terminal.keys":        d.rpcTerminalKeys,
		"terminal.interrupt":   d.rpcTerminalInterrupt,
		"terminal.wait":        d.rpcTerminalWait,
		"file.stat":            d.rpcFileStat,
		"file.get":             d.rpcFileGet,
		"file.put":             d.rpcFilePut,
		"token.create":         d.rpcTokenCreate,
		"token.list":           d.rpcTokenList,
		"token.revoke":         d.rpcTokenRevoke,
		"audit.recent":         d.rpcAuditRecent,
	}
	h, ok := handlers[method]
	if !ok {
		return nil, nil, &proto.RPCError{Code: "method_not_found", Message: "unknown method " + method}
	}
	return h(ctx, cs, params)
}

func (d *Daemon) rpcHostInfo(_ context.Context, cs *clientSession, _ json.RawMessage) (any, func(bool), *proto.RPCError) {
	items := filterSessionsForPolicy(d.buildSessionsSnapshot(), cs.policy)
	teaCount, liveCount, finishedCount := 0, 0, 0
	for _, it := range items {
		if it.TeaBound {
			teaCount++
		}
		if it.Status == "exited" && !it.TeaBound {
			finishedCount++
		} else {
			liveCount++
		}
	}
	activeClients := 0
	if cs.policy.Role == RoleAdmin {
		d.clientsMu.RLock()
		activeClients = len(d.clients)
		d.clientsMu.RUnlock()
	}
	return proto.HostInfo{
		HostID:          d.state.HostID,
		Hostname:        d.hostname,
		HCConnected:     d.hcOnline.Load(),
		HCVersion:       d.currentHCVersion(),
		TeaCount:        teaCount,
		TerminalCount:   liveCount,
		FinishedCount:   finishedCount,
		ActiveTasks:     d.activeTaskCount(cs.policy),
		ActiveClients:   activeClients,
		Version:         d.opts.Version,
		Role:            cs.policy.Role,
		TokenID:         cs.policy.TokenID,
		Capabilities:    cs.policy.Capabilities(),
		AllowedRoots:    append([]string(nil), cs.policy.AllowedRoots...),
		AvailableAgents: d.agents.Capabilities(),
	}, nil, nil
}

func (d *Daemon) rpcSessionsList(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SessionsListParams
	if trimmed := bytes.TrimSpace(params); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &p); err != nil {
			return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
		}
	}
	items := filterSessionsForPolicy(d.buildSessionsSnapshot(), cs.policy)
	if !p.All {
		items = filterActiveSessions(items)
	}
	return map[string]any{"sessions": items}, nil, nil
}

func filterSessionsForPolicy(items []proto.SessionItem, p ClientPolicy) []proto.SessionItem {
	if len(p.AllowedRoots) == 0 {
		return items
	}
	out := make([]proto.SessionItem, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.Cwd) == "" {
			continue
		}
		if _, err := fileops.ResolvePath(it.Cwd, p.AllowedRoots); err == nil {
			out = append(out, it)
		}
	}
	return out
}

func (d *Daemon) rpcSessionCreate(ctx context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SessionCreateParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	runParams, rpcErr := buildSessionRunParams(p, d.opts.TeaBinary, d.bridge.SocketPath())
	if rpcErr != nil {
		return nil, nil, rpcErr
	}
	term, err := d.hc.RunTerminal(ctx, runParams)
	if err != nil {
		return nil, nil, &proto.RPCError{Code: "hc_error", Message: err.Error()}
	}
	d.projMu.Lock()
	d.terminals[term.Address] = term
	d.projMu.Unlock()
	d.setSessionOwner("hc:"+term.Address, cs.policy.TokenID)
	item := d.buildSingleSession("hc:" + term.Address)
	if item != nil {
		d.broadcastScopedEvent("session.upsert", item.Cwd, item)
	}
	return map[string]any{"session": item, "terminal": term}, nil, nil
}

func buildSessionRunParams(p proto.SessionCreateParams, teaBin, bridgeSock string) (hcclient.RunParams, *proto.RPCError) {
	kind := strings.TrimSpace(p.Kind)
	if kind == "" {
		kind = "tea"
	}
	if kind != "tea" && kind != "shell" {
		return hcclient.RunParams{}, &proto.RPCError{Code: "invalid_params", Message: "kind must be tea or shell"}
	}
	line := strings.TrimSpace(p.Line)
	if len(p.Argv) > 0 && line != "" {
		return hcclient.RunParams{}, &proto.RPCError{Code: "invalid_params", Message: "argv and line are mutually exclusive"}
	}
	if kind == "tea" && (len(p.Argv) > 0 || line != "") {
		return hcclient.RunParams{}, &proto.RPCError{Code: "invalid_params", Message: "argv/line only supported for kind=shell"}
	}
	runParams := hcclient.RunParams{
		Cwd:      strings.TrimSpace(p.Cwd),
		Name:     strings.TrimSpace(p.Name),
		NoParent: true,
		Keep:     true,
	}
	if kind == "tea" {
		runParams.Argv = []string{teaBin}
		runParams.Env = map[string]string{"TEA_HC_BRIDGE_SOCK": bridgeSock}
		return runParams, nil
	}
	runParams.Argv = p.Argv
	runParams.Line = line
	return runParams, nil
}

func (d *Daemon) rpcSessionKill(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SessionIDParams
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "sessionId required"}
	}
	if !strings.HasPrefix(p.SessionID, "hc:") {
		return nil, nil, &proto.RPCError{Code: "unsupported", Message: "cannot kill standalone tea session via hc"}
	}
	addr := strings.TrimPrefix(p.SessionID, "hc:")
	if err := d.hc.KillTerminal(ctx, addr); err != nil {
		return nil, nil, &proto.RPCError{Code: "hc_error", Message: err.Error()}
	}
	removed := false
	if p.Remove {
		removed = d.tryRemoveTerminal(ctx, addr)
	}
	return map[string]any{"ok": true, "removed": removed}, nil, nil
}

func (d *Daemon) rpcSessionHistory(_ context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SessionHistoryParams
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "sessionId required"}
	}
	snap, ok := d.bridge.Get(p.SessionID)
	if !ok {
		return transcript.Page{Entries: []transcript.Entry{}}, nil, nil
	}
	page, err := transcript.ReadBranchPage(snap.SessionFile, snap.LeafID, p.BeforeCursor, p.Limit)
	if err != nil {
		return nil, nil, &proto.RPCError{Code: "transcript_error", Message: err.Error()}
	}
	return page, nil, nil
}

func (d *Daemon) rpcSessionPrompt(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SessionPromptParams
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" || strings.TrimSpace(p.Text) == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "sessionId and text required"}
	}
	cmd := map[string]any{
		"type": "prompt",
		"text": p.Text,
		"origin": map[string]any{
			"channel": "tea-hc",
			"account": d.state.HostID,
			"chatId":  p.SessionID,
		},
	}
	if p.DeliverAs == "steer" || p.DeliverAs == "followUp" {
		cmd["deliverAs"] = p.DeliverAs
	}
	res, err := d.forwardTeaCommand(ctx, p.SessionID, cmd)
	return res, nil, err
}

func (d *Daemon) rpcSessionAbort(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SessionIDParams
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "sessionId required"}
	}
	res, err := d.forwardTeaCommand(ctx, p.SessionID, map[string]any{"type": "abort"})
	return res, nil, err
}

func (d *Daemon) rpcSessionModels(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SessionIDParams
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "sessionId required"}
	}
	res, err := d.forwardTeaCommand(ctx, p.SessionID, map[string]any{"type": "list_models"})
	return res, nil, err
}

func (d *Daemon) rpcSessionSetModel(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SetModelParams
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" || p.Provider == "" || p.ModelID == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "sessionId, provider, modelId required"}
	}
	res, err := d.forwardTeaCommand(ctx, p.SessionID, map[string]any{
		"type":     "set_model",
		"provider": p.Provider,
		"modelId":  p.ModelID,
	})
	return res, nil, err
}

func (d *Daemon) rpcSessionSetThinking(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.SetThinkingParams
	if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" || p.Level == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "sessionId and level required"}
	}
	res, err := d.forwardTeaCommand(ctx, p.SessionID, map[string]any{
		"type":  "set_thinking",
		"level": p.Level,
	})
	return res, nil, err
}

func (d *Daemon) rpcTerminalAttach(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TerminalAttachParams
	if err := json.Unmarshal(params, &p); err != nil || !strings.HasPrefix(p.SessionID, "hc:") {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "hc sessionId required"}
	}
	pty, term, err := d.hc.Attach(d.ctx, strings.TrimPrefix(p.SessionID, "hc:"), p.Cols, p.Rows, p.History)
	if err != nil {
		return nil, nil, &proto.RPCError{Code: "hc_error", Message: err.Error()}
	}
	cs.mu.Lock()
	if cs.closed {
		cs.mu.Unlock()
		_ = pty.Close()
		return nil, nil, &proto.RPCError{Code: "closed", Message: "client closed"}
	}
	cs.nextPTY++
	chanID := cs.nextPTY
	cs.ptys[chanID] = pty
	cs.mu.Unlock()

	readyCh := make(chan bool, 1)
	go d.pumpPTYStream(cs, chanID, pty, readyCh)
	return proto.TerminalAttachResult{
		TermChannelID: chanID,
		Cols:          term.Cols,
		Rows:          term.Rows,
	}, func(ok bool) { readyCh <- ok }, nil
}

func (d *Daemon) pumpPTYStream(cs *clientSession, chanID uint32, pty PTYHandle, readyCh <-chan bool) {
	defer func() {
		cs.mu.Lock()
		delete(cs.ptys, chanID)
		cs.mu.Unlock()
		_ = pty.Close()
	}()
	select {
	case ok := <-readyCh:
		if !ok {
			return
		}
	case <-d.ctx.Done():
		return
	}
	defer func() {
		_ = cs.sendEncrypted(d.ctx, e2e.FrameKindPTY, proto.EncodePTYFrame(chanID, proto.PTYSubClose, nil))
	}()
	for chunk := range pty.Data() {
		for offset := 0; offset < len(chunk); offset += maxPTYChunkSize {
			end := min(offset+maxPTYChunkSize, len(chunk))
			if err := cs.sendEncrypted(d.ctx, e2e.FrameKindPTY, proto.EncodePTYFrame(chanID, proto.PTYSubData, chunk[offset:end])); err != nil {
				return
			}
		}
	}
}

func (d *Daemon) rpcTerminalResize(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TerminalResizeParams
	if err := json.Unmarshal(params, &p); err != nil || p.TermChannelID == 0 {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "termChannelId required"}
	}
	cs.mu.Lock()
	pty := cs.ptys[p.TermChannelID]
	cs.mu.Unlock()
	if pty == nil {
		return nil, nil, &proto.RPCError{Code: "not_found", Message: "pty channel not attached"}
	}
	if err := pty.Resize(p.Cols, p.Rows); err != nil {
		return nil, nil, &proto.RPCError{Code: "hc_error", Message: err.Error()}
	}
	return map[string]any{"ok": true}, nil, nil
}

func (d *Daemon) rpcTerminalDetach(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TerminalDetachParams
	if err := json.Unmarshal(params, &p); err != nil || p.TermChannelID == 0 {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "termChannelId required"}
	}
	cs.mu.Lock()
	pty := cs.ptys[p.TermChannelID]
	delete(cs.ptys, p.TermChannelID)
	cs.mu.Unlock()
	if pty != nil {
		_ = pty.Close()
	}
	return map[string]any{"ok": true}, nil, nil
}

func (d *Daemon) forwardTeaCommand(ctx context.Context, sessionID string, cmd map[string]any) (any, *proto.RPCError) {
	raw, err := d.bridge.SendCommand(ctx, sessionID, cmd)
	if err != nil {
		return nil, &proto.RPCError{Code: "tea_unavailable", Message: err.Error()}
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, &proto.RPCError{Code: "tea_error", Message: err.Error()}
	}
	if okVal, exists := parsed["ok"]; exists && okVal == false {
		msg, _ := parsed["error"].(string)
		if msg == "" {
			msg = "tea command failed"
		}
		return nil, &proto.RPCError{Code: "tea_rejected", Message: msg}
	}
	return parsed, nil
}
