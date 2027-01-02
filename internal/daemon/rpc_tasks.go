package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/daemon/tasks"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/internal/transcript"
)

const teaBindPollWait = 25 * time.Second

func (d *Daemon) initTasks() error {
	dir := filepath.Join(filepath.Dir(d.opts.StatePath), "tasks")
	mgr, err := tasks.NewManager(tasks.Config{
		Dir:                         dir,
		Registry:                    d.agents,
		TeaHost:                     daemonTeaHost{d: d},
		HerdrHost:                   daemonHerdrHost{d: d},
		AgyTrustedWorktreeRepos:     d.opts.AgyTrustedWorktreeRepos,
		AgyAutoApproveWorktreeRepos: d.opts.AgyAutoApproveWorktreeRepos,
		OnUpsert: func(sum proto.TaskSummary) {
			d.broadcastTaskEvent("task.upsert", sum.TokenID, sum.Cwd, sum)
		},
		OnRemoved: func(taskID, tokenID, cwd string) {
			d.broadcastTaskEvent("task.removed", tokenID, cwd, map[string]any{"taskId": taskID})
		},
	})
	if err != nil {
		return err
	}
	d.tasks = mgr
	return nil
}

func taskAccessScope(p ClientPolicy) tasks.AccessScope {
	return tasks.AccessScope{
		Role:         p.Role,
		TokenID:      p.TokenID,
		AllowedRoots: p.AllowedRoots,
	}
}

func (d *Daemon) activeTaskCount(p ClientPolicy) int {
	if d.tasks == nil {
		return 0
	}
	return d.tasks.ActiveCount(taskAccessScope(p))
}

func (d *Daemon) dispatchTaskRPC(ctx context.Context, cs *clientSession, method string, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	if d.tasks == nil {
		return nil, nil, &proto.RPCError{Code: "unavailable", Message: "task manager not initialized"}
	}
	handlers := map[string]rpcHandler{
		"task.create": d.rpcTaskCreate,
		"task.list":   d.rpcTaskList,
		"task.status": d.rpcTaskStatus,
		"task.logs":   d.rpcTaskLogs,
		"task.wait":   d.rpcTaskWait,
		"task.result": d.rpcTaskResult,
		"task.cancel": d.rpcTaskCancel,
		"task.prune":  d.rpcTaskPrune,
	}
	h, ok := handlers[method]
	if !ok {
		return nil, nil, &proto.RPCError{Code: "method_not_found", Message: "unknown method " + method}
	}
	return h(ctx, cs, params)
}

func mapTaskErr(err error) *proto.RPCError {
	switch {
	case errors.Is(err, tasks.ErrNotFound):
		return &proto.RPCError{Code: "not_found", Message: err.Error()}
	case errors.Is(err, tasks.ErrConflict):
		return &proto.RPCError{Code: "conflict", Message: err.Error()}
	case errors.Is(err, tasks.ErrInvalidParams), errors.Is(err, agents.ErrInvalidRequest), errors.Is(err, agents.ErrUnknownAgent):
		return &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	case errors.Is(err, agents.ErrAgentUnavailable):
		return &proto.RPCError{Code: "agent_unavailable", Message: err.Error()}
	case errors.Is(err, tasks.ErrLimitExceeded):
		return &proto.RPCError{Code: "resource_exhausted", Message: err.Error()}
	default:
		return &proto.RPCError{Code: "task_error", Message: err.Error()}
	}
}

func (d *Daemon) rpcTaskCreate(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TaskCreateParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	res, err := d.tasks.Create(cs.policy.TokenID, p)
	if err != nil {
		return nil, nil, mapTaskErr(err)
	}
	return res, nil, nil
}

func (d *Daemon) rpcTaskList(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TaskListParams
	if trimmed := bytes.TrimSpace(params); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &p); err != nil {
			return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
		}
	}
	list := d.tasks.List(taskAccessScope(cs.policy), p)
	return proto.TaskListResult{Tasks: list}, nil, nil
}

func (d *Daemon) rpcTaskStatus(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TaskIDParams
	if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "taskId required"}
	}
	detail, err := d.tasks.Get(strings.TrimSpace(p.TaskID), taskAccessScope(cs.policy))
	if err != nil {
		return nil, nil, mapTaskErr(err)
	}
	return detail, nil, nil
}

func (d *Daemon) rpcTaskResult(ctx context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	return d.rpcTaskStatus(ctx, cs, params)
}

func (d *Daemon) rpcTaskLogs(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TaskLogsParams
	if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "taskId required"}
	}
	p.TaskID = strings.TrimSpace(p.TaskID)
	res, err := d.tasks.Logs(taskAccessScope(cs.policy), p)
	if err != nil {
		return nil, nil, mapTaskErr(err)
	}
	return res, nil, nil
}

func (d *Daemon) rpcTaskWait(ctx context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TaskWaitParams
	if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "taskId required"}
	}
	waitSec := p.TimeoutSec
	if waitSec <= 0 || math.IsNaN(waitSec) || math.IsInf(waitSec, 0) {
		waitSec = 60
	}
	maxSec := float64(maxBlockingRPCTimeout-blockingRPCGraceBuffer) / float64(time.Second)
	if waitSec > maxSec {
		waitSec = maxSec
	}
	res, err := d.tasks.Wait(ctx, strings.TrimSpace(p.TaskID), taskAccessScope(cs.policy), time.Duration(waitSec*float64(time.Second)))
	if err != nil {
		return nil, nil, mapTaskErr(err)
	}
	return res, nil, nil
}

func (d *Daemon) rpcTaskCancel(ctx context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TaskIDParams
	if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "taskId required"}
	}
	sum, err := d.tasks.Cancel(ctx, strings.TrimSpace(p.TaskID), taskAccessScope(cs.policy))
	if err != nil {
		return nil, nil, mapTaskErr(err)
	}
	return map[string]any{"ok": true, "task": sum}, nil, nil
}

func (d *Daemon) rpcTaskPrune(_ context.Context, cs *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TaskPruneParams
	if trimmed := bytes.TrimSpace(params); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &p); err != nil {
			return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
		}
	}
	res, err := d.tasks.Prune(taskAccessScope(cs.policy), p)
	if err != nil {
		return nil, nil, mapTaskErr(err)
	}
	return res, nil, nil
}

func (d *Daemon) broadcastTaskEvent(eventName, ownerTokenID, cwd string, data any) {
	if d.ctx == nil {
		return
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	env := proto.Envelope{
		Type:  "evt",
		Event: eventName,
		Seq:   d.eventSeq.Add(1),
		Data:  raw,
	}
	now := time.Now()
	for _, cs := range d.snapshotClients() {
		if !d.isSessionAuthorized(cs, now) {
			d.removeClientSessionIfSame(cs.id, cs)
			continue
		}
		if cs.policy.Role == RoleAgent && cs.policy.TokenID != ownerTokenID {
			continue
		}
		if !cs.policy.AllowsCwd(cwd) {
			continue
		}
		_ = cs.sendJSON(d.ctx, env)
	}
}

func normalizeMaybeHCSession(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" || strings.HasPrefix(id, "hc:") || strings.HasPrefix(id, "tea:") {
		return id
	}
	return "hc:" + id
}

type daemonTeaHost struct {
	d *Daemon
}

func (h daemonTeaHost) SessionCwd(sessionID string) string {
	cwd, _ := h.d.lookupSessionCwd(normalizeMaybeHCSession(sessionID))
	return cwd
}

func (h daemonTeaHost) NativeSessionID(sessionID string) string {
	snap, ok := h.d.bridge.Get(normalizeMaybeHCSession(sessionID))
	if !ok {
		return ""
	}
	return strings.TrimSpace(snap.SessionID)
}

func (h daemonTeaHost) TeaAvailable() bool {
	if !h.d.hcOnline.Load() {
		return false
	}
	for _, c := range h.d.agents.Capabilities() {
		if c.Name == "tea" && c.Available {
			return true
		}
	}
	return false
}

func (h daemonTeaHost) CreateAndBindTeaSession(ctx context.Context, cwd, name, ownerTokenID string) (string, error) {
	runParams := hcclient.RunParams{
		Cwd:      strings.TrimSpace(cwd),
		Name:     strings.TrimSpace(name),
		NoParent: true,
		Keep:     true,
		Argv:     []string{h.d.opts.TeaBinary},
		Env:      map[string]string{"TEA_HC_BRIDGE_SOCK": h.d.bridge.SocketPath()},
	}
	term, err := h.d.hc.RunTerminal(ctx, runParams)
	if err != nil {
		return "", err
	}
	sid := "hc:" + term.Address
	h.d.projMu.Lock()
	h.d.terminals[term.Address] = term
	h.d.projMu.Unlock()
	h.d.setSessionOwner(sid, ownerTokenID)
	if item := h.d.buildSingleSession(sid); item != nil {
		h.d.broadcastScopedEvent("session.upsert", item.Cwd, item)
	}
	if err := h.waitTeaBound(ctx, sid, term.Address); err != nil {
		kctx, kcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = h.KillTeaSession(kctx, sid, true)
		kcancel()
		return "", err
	}
	return sid, nil
}

func (h daemonTeaHost) waitTeaBound(ctx context.Context, sid, addr string) error {
	deadline := time.Now().Add(teaBindPollWait)
	for time.Now().Before(deadline) {
		if _, ok := h.d.bridge.Get(sid); ok {
			return nil
		}
		h.d.projMu.RLock()
		term, exists := h.d.terminals[addr]
		h.d.projMu.RUnlock()
		if exists && (term.State == "finished" || term.State == "lost" || term.ExitCode != nil) {
			return fmt.Errorf("tea session %s exited before binding to hc-bridge", sid)
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return fmt.Errorf("tea session %s did not bind to hc-bridge within %s", sid, teaBindPollWait)
}

func (h daemonTeaHost) PromptTeaSession(ctx context.Context, sessionID, text string) error {
	_, rpcErr := h.d.forwardTeaCommand(ctx, sessionID, map[string]any{
		"type": "prompt",
		"text": text,
		"origin": map[string]any{
			"channel": "tea-hc",
			"account": h.d.state.HostID,
			"chatId":  sessionID,
		},
	})
	if rpcErr != nil {
		return errors.New(rpcErr.Message)
	}
	return nil
}

func (h daemonTeaHost) AbortTeaSession(ctx context.Context, sessionID string) error {
	_, rpcErr := h.d.forwardTeaCommand(ctx, sessionID, map[string]any{"type": "abort"})
	if rpcErr != nil {
		return errors.New(rpcErr.Message)
	}
	return nil
}

func (h daemonTeaHost) KillTeaSession(ctx context.Context, sessionID string, remove bool) error {
	if !strings.HasPrefix(sessionID, "hc:") {
		return nil
	}
	addr := strings.TrimPrefix(sessionID, "hc:")
	if err := h.d.hc.KillTerminal(ctx, addr); err != nil {
		return err
	}
	if remove {
		h.d.tryRemoveTerminal(ctx, addr)
	}
	return nil
}

func (h daemonTeaHost) LatestTeaAssistantText(sessionID string) string {
	snap, ok := h.d.bridge.Get(sessionID)
	if !ok {
		return ""
	}
	page, err := transcript.ReadBranchPage(snap.SessionFile, snap.LeafID, "", 10)
	if err != nil {
		return ""
	}
	for i := len(page.Entries) - 1; i >= 0; i-- {
		if page.Entries[i].Role == "assistant" && strings.TrimSpace(page.Entries[i].Text) != "" {
			return strings.TrimSpace(page.Entries[i].Text)
		}
	}
	return ""
}

type daemonHerdrHost struct {
	d *Daemon
}

func (h daemonHerdrHost) HerdrAvailable() bool {
	return h.d.hcOnline.Load()
}

func (h daemonHerdrHost) CreateHerdrTerminal(ctx context.Context, params hcclient.RunParams, ownerTokenID string) (hcclient.Terminal, error) {
	term, err := h.d.hc.RunTerminal(ctx, params)
	if err != nil {
		return hcclient.Terminal{}, err
	}
	sid := "hc:" + term.Address
	h.d.projMu.Lock()
	if cur, exists := h.d.terminals[term.Address]; exists {
		if !cur.Reported && term.Reported {
			h.d.terminals[term.Address] = term
		} else {
			term = cur
		}
	} else {
		h.d.terminals[term.Address] = term
	}
	h.d.projMu.Unlock()
	h.d.setSessionOwner(sid, ownerTokenID)
	if item := h.d.buildSingleSession(sid); item != nil {
		h.d.broadcastScopedEvent("session.upsert", item.Cwd, item)
	}
	return term, nil
}

func (h daemonHerdrHost) InterruptHerdrTerminal(ctx context.Context, addr string) (hcclient.InterruptResult, error) {
	timeout := 3.0
	return h.d.hc.InterruptTerminal(ctx, hcclient.InterruptParams{Terminal: addr, Timeout: &timeout})
}

func (h daemonHerdrHost) KillHerdrTerminal(ctx context.Context, addr string, remove bool) error {
	if err := h.d.hc.KillTerminal(ctx, addr); err != nil {
		return err
	}
	if remove {
		h.d.tryRemoveTerminal(ctx, addr)
	}
	return nil
}

func (d *Daemon) availableAgentCaps() []proto.AgentCapability {
	caps := d.agents.Capabilities()
	if d.hcOnline.Load() {
		return caps
	}
	for i := range caps {
		if caps[i].Name == "tea" || len(caps[i].SupportedBackends) == 0 {
			continue
		}
		filtered := make([]string, 0, len(caps[i].SupportedBackends))
		for _, b := range caps[i].SupportedBackends {
			if b != proto.TaskBackendHerdr {
				filtered = append(filtered, b)
			}
		}
		caps[i].SupportedBackends = filtered
	}
	return caps
}
