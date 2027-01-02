package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

const (
	protocolHCOSC7501       = "hc-osc7501"
	maxHerdrArgvPromptBytes = 96 * 1024
	maxEarlyHerdrAddrs      = 16
	maxEarlyHerdrEvents     = 32
)

// HerdrHost abstracts daemon-side herdr-core terminal operations for Herdr-backed tasks.
type HerdrHost interface {
	HerdrAvailable() bool
	CreateHerdrTerminal(ctx context.Context, params hcclient.RunParams, ownerTokenID string) (hcclient.Terminal, error)
	InterruptHerdrTerminal(ctx context.Context, addr string) (hcclient.InterruptResult, error)
	KillHerdrTerminal(ctx context.Context, addr string, remove bool) error
}

type earlyHerdrEvent struct {
	ev      hcclient.EventNotification
	term    hcclient.Terminal
	hasTerm bool
	isSnap  bool
}

type herdrTaskState struct {
	taskID        string
	addr          string
	bound         bool
	replaying     bool
	startTurn     uint64
	sawReported   bool
	sawWorking    bool
	lastState     string
	lastStatusKey string
	earlyByAddr   map[string][]earlyHerdrEvent
	doneCh        chan struct{}
	closeOnce     sync.Once
}

func (s *herdrTaskState) closeDone() {
	s.closeOnce.Do(func() { close(s.doneCh) })
}

func (s *herdrTaskState) bufferEarlyLocked(addr string, item earlyHerdrEvent) {
	if s.earlyByAddr == nil {
		s.earlyByAddr = make(map[string][]earlyHerdrEvent)
	}
	list, exists := s.earlyByAddr[addr]
	if !exists && len(s.earlyByAddr) >= maxEarlyHerdrAddrs {
		return
	}
	if len(list) >= maxEarlyHerdrEvents {
		return
	}
	s.earlyByAddr[addr] = append(list, item)
}

func buildHerdrAgentRunParams(taskID string, req proto.TaskCreateParams, trustedCwd, settingsJSON string, autoApprove bool) (hcclient.RunParams, error) {
	if req.Agent != "agy" {
		return hcclient.RunParams{}, fmt.Errorf("%w: backend=herdr is not yet supported for %s (supported: tea, agy); use backend=cli-json", ErrInvalidParams, req.Agent)
	}
	if len(req.Prompt) > maxHerdrArgvPromptBytes {
		return hcclient.RunParams{}, fmt.Errorf("%w: prompt exceeds %d-byte CLI argv limit for agy", ErrInvalidParams, maxHerdrArgvPromptBytes)
	}
	argv := []string{"agy"}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		argv = append(argv, "--conversation", sid)
	}
	if model := strings.TrimSpace(req.Model); model != "" {
		argv = append(argv, "--model", model)
	}
	cwd := strings.TrimSpace(req.Cwd)
	if trustedCwd != "" && settingsJSON != "" {
		argv = append(argv, "--settings", settingsJSON)
		cwd = trustedCwd
		if autoApprove && strings.TrimSpace(req.SessionID) == "" {
			argv = append(argv, "--dangerously-skip-permissions")
		}
	}
	argv = append(argv, "--prompt-interactive="+req.Prompt)
	labels := map[string]string{
		"tea_hc.task_id": taskID,
		"tea_hc.agent":   req.Agent,
		"tea_hc.backend": proto.TaskBackendHerdr,
	}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		labels["tea_hc.native_session_id"] = sid
	}
	return hcclient.RunParams{
		Argv:     argv,
		Name:     strings.TrimSpace(req.Name),
		Cwd:      cwd,
		NoParent: true,
		NoNotify: true,
		Keep:     true,
		Labels:   labels,
	}, nil
}

func (m *Manager) agyHerdrLaunchPolicy(ctx context.Context, req proto.TaskCreateParams) (string, string, bool) {
	if req.Agent != "agy" || req.Backend != proto.TaskBackendHerdr {
		return "", "", false
	}
	cwd, repoRoot, settings, ok := resolveAgyHerdrWorktree(ctx, req.Cwd, m.agyTrustedWorktreeRepos)
	if !ok {
		return "", "", false
	}
	// Require separate owner enrollment, a linked worktree and a fresh conversation.
	autoApprove := cwd != repoRoot && strings.TrimSpace(req.SessionID) == "" &&
		isEnrolledRepoRoot(repoRoot, m.agyAutoApproveWorktreeRepos)
	return cwd, settings, autoApprove
}

func (m *Manager) runHerdrTask(taskID, ownerTokenID string, req proto.TaskCreateParams) {
	timeout := time.Duration(req.TimeoutSec * float64(time.Second))
	runCtx, cancel := context.WithTimeout(m.ctx, timeout)
	if !m.registerRunCancel(taskID, cancel) {
		cancel()
		return
	}
	defer func() {
		cancel()
		m.clearRunCancel(taskID)
	}()

	m.transitionRunning(taskID)
	trustedCwd, settingsJSON, autoApprove := m.agyHerdrLaunchPolicy(runCtx, req)
	runParams, err := buildHerdrAgentRunParams(taskID, req, trustedCwd, settingsJSON, autoApprove)
	if err != nil {
		m.finishHerdrTerminalFailure(taskID, err.Error(), nil)
		return
	}

	st := &herdrTaskState{taskID: taskID, doneCh: make(chan struct{})}
	m.registerHerdrTask(st)
	defer m.unregisterHerdrTask(st)

	term, err := m.herdrHost.CreateHerdrTerminal(runCtx, runParams, ownerTokenID)
	if err != nil {
		m.finishUnconfirmedHerdrCreate(st, err)
		return
	}
	m.bindHerdrTerminal(st, term)

	select {
	case <-st.doneCh:
		m.cleanupIfCanceledAfterDone(st)
	case <-runCtx.Done():
		m.handleHerdrContextDone(st, req.Keep)
	}
}

func (m *Manager) finishUnconfirmedHerdrCreate(st *herdrTaskState, createErr error) {
	m.mu.Lock()
	m.detachHerdrStateLocked(st)
	userCanceled := m.userCanceled[st.taskID]
	closing := m.closing
	upsert := m.applyUnconfirmedCreateLocked(st.taskID, createErr, userCanceled, closing)
	m.mu.Unlock()
	if upsert != nil {
		m.emitUpsert(*upsert)
	}
}

func (m *Manager) applyUnconfirmedCreateLocked(taskID string, createErr error, userCanceled, closing bool) *proto.TaskSummary {
	rec := m.tasks[taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Detail.UpdatedAt = now
	rec.Detail.FinishedAt = now
	rec.Detail.PendingRequestID = ""
	rec.Detail.PendingInteraction = nil
	rec.Detail.Status, rec.Detail.Error = unconfirmedCreateOutcome(createErr, userCanceled, closing)
	if m.store != nil {
		_ = m.saveLocked()
	}
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(taskID)
	return &sum
}

func unconfirmedCreateOutcome(createErr error, userCanceled, closing bool) (string, string) {
	switch {
	case userCanceled:
		return proto.TaskStatusCanceled, "task canceled before Herdr confirmed terminal address; terminal identity is uncertain, inspect Herdr (hc ls) to verify no terminal was left running"
	case closing:
		return proto.TaskStatusInterrupted, "daemon shut down before Herdr confirmed terminal address; terminal identity is uncertain, inspect Herdr (hc ls) before retrying"
	case errors.Is(createErr, context.DeadlineExceeded):
		return proto.TaskStatusTimedOut, "herdr terminal creation timed out before confirming terminal address; terminal identity is uncertain, inspect Herdr (hc ls) before retrying"
	default:
		msg := fmt.Sprintf("herdr terminal creation failed before confirming terminal address (%v); terminal identity is uncertain, inspect Herdr (hc ls) to verify whether a terminal was started", createErr)
		return proto.TaskStatusFailed, truncateUTF8Prefix(msg, maxTaskErrorBytes, "...")
	}
}

func (m *Manager) cleanupIfCanceledAfterDone(st *herdrTaskState) {
	m.mu.Lock()
	addr := st.addr
	userCanceled := m.userCanceled[st.taskID]
	closing := m.closing
	m.mu.Unlock()
	if userCanceled && addr != "" && m.herdrHost != nil && !closing {
		m.stopHerdrTerminal(addr, false)
	}
}

func (m *Manager) registerHerdrTask(st *herdrTaskState) {
	m.mu.Lock()
	m.herdrByTask[st.taskID] = st
	m.mu.Unlock()
}

func (m *Manager) unregisterHerdrTask(st *herdrTaskState) {
	m.mu.Lock()
	m.detachHerdrStateLocked(st)
	m.mu.Unlock()
}

func (m *Manager) recordHerdrTerminalLocked(st *herdrTaskState, addr string) *proto.TaskSummary {
	st.addr = addr
	st.bound = true
	if m.herdrByTask[st.taskID] == st {
		delete(m.herdrByTask, st.taskID)
	}
	m.herdrByAddr[addr] = st
	rec := m.tasks[st.taskID]
	if rec == nil || rec.Detail.HCTerminalID != "" {
		return nil
	}
	rec.Detail.HCTerminalID = addr
	if !proto.IsTerminalTaskStatus(rec.Detail.Status) {
		rec.Detail.Keep = true
	}
	rec.Detail.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	return &sum
}

func (m *Manager) detachHerdrStateLocked(st *herdrTaskState) string {
	addr := st.addr
	if m.herdrByTask[st.taskID] == st {
		delete(m.herdrByTask, st.taskID)
	}
	if addr != "" && m.herdrByAddr[addr] == st {
		delete(m.herdrByAddr, addr)
	}
	st.replaying = false
	st.earlyByAddr = nil
	return addr
}

func (m *Manager) emitHerdrBound(taskID, addr string, upsert *proto.TaskSummary) {
	if upsert == nil {
		return
	}
	m.emitUpsert(*upsert)
	m.appendTaskLog(taskID, []byte(fmt.Sprintf("[herdr terminal] hc:%s (agent=%s)\n", addr, upsert.Agent)))
}

func (m *Manager) bindHerdrTerminal(st *herdrTaskState, term hcclient.Terminal) {
	addr := strings.TrimSpace(term.Address)
	if addr == "" {
		m.finishHerdrTerminalFailure(st.taskID, "herdr returned empty terminal address", nil)
		st.closeDone()
		return
	}
	m.mu.Lock()
	if m.herdrByTask[st.taskID] != st {
		m.mu.Unlock()
		return
	}
	early := st.earlyByAddr[addr]
	st.earlyByAddr = nil
	if len(early) > 0 {
		st.earlyByAddr = map[string][]earlyHerdrEvent{addr: early}
		st.replaying = true
	}
	upsert := m.recordHerdrTerminalLocked(st, addr)
	m.mu.Unlock()

	m.emitHerdrBound(st.taskID, addr, upsert)
	replayedEffective := m.drainEarlyHerdrEvents(st, addr)
	if !replayedEffective {
		m.reconcileHerdrTerminal(st, term)
	}
}

func (m *Manager) drainEarlyHerdrEvents(st *herdrTaskState, addr string) bool {
	effective := false
	for {
		item, ok := m.popEarlyHerdrEvent(st, addr)
		if !ok {
			return effective
		}
		if item.isSnap || item.ev.Kind != "created" || item.term.Reported || item.term.State != "live" {
			effective = true
		}
		m.replayEarlyHerdrEvent(st, item)
	}
}

func (m *Manager) popEarlyHerdrEvent(st *herdrTaskState, addr string) (earlyHerdrEvent, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !st.replaying {
		return earlyHerdrEvent{}, false
	}
	list := st.earlyByAddr[addr]
	if len(list) == 0 {
		st.replaying = false
		st.earlyByAddr = nil
		return earlyHerdrEvent{}, false
	}
	item := list[0]
	if len(list) == 1 {
		delete(st.earlyByAddr, addr)
	} else {
		st.earlyByAddr[addr] = list[1:]
	}
	return item, true
}

func (m *Manager) replayEarlyHerdrEvent(st *herdrTaskState, item earlyHerdrEvent) {
	if item.isSnap || item.ev.Kind == "created" {
		m.reconcileHerdrTerminal(st, item.term)
		return
	}
	m.applyHerdrEvent(st, item.ev, item.term, item.hasTerm)
}

func (m *Manager) handleHerdrContextDone(st *herdrTaskState, reqKeep bool) {
	m.mu.Lock()
	addr := m.detachHerdrStateLocked(st)
	userCanceled := m.userCanceled[st.taskID]
	closing := m.closing
	timeoutMsg := herdrTimeoutError(addr, st.sawWorking, st.lastState)
	upsert := m.finalizeHerdrContextDoneLocked(st.taskID, userCanceled, closing, timeoutMsg)
	m.mu.Unlock()

	if upsert != nil {
		m.emitUpsert(*upsert)
	}
	if addr != "" && m.herdrHost != nil && !closing {
		m.stopHerdrTerminal(addr, reqKeep && !userCanceled)
	}
}

func (m *Manager) finalizeHerdrContextDoneLocked(taskID string, userCanceled, closing bool, timeoutMsg string) *proto.TaskSummary {
	rec := m.tasks[taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		return nil
	}
	applyHerdrContextDoneLocked(&rec.Detail, userCanceled, closing, timeoutMsg)
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(taskID)
	return &sum
}

func applyHerdrContextDoneLocked(d *proto.TaskDetail, userCanceled, closing bool, timeoutMsg string) {
	now := time.Now().UTC().Format(time.RFC3339)
	d.UpdatedAt = now
	d.FinishedAt = now
	d.PendingRequestID = ""
	d.PendingInteraction = nil
	switch {
	case userCanceled:
		d.Status = proto.TaskStatusCanceled
		d.Error = "task canceled"
	case closing:
		d.Status = proto.TaskStatusInterrupted
		d.Error = herdrShutdownError(d.HCTerminalID)
	default:
		d.Status = proto.TaskStatusTimedOut
		d.Error = timeoutMsg
	}
}

func herdrTimeoutError(hcTermID string, sawWorking bool, lastState string) string {
	var base string
	switch {
	case sawWorking && lastState == "idle":
		base = "herdr task timed out after agent returned to idle without reporting structured OSC 7501 done signal"
	case lastState == "blocked":
		base = "herdr task timed out while blocked awaiting interaction"
	default:
		base = "herdr task timed out before verified OSC 7501 done signal"
	}
	if hcTermID != "" {
		return fmt.Sprintf("%s; inspect Herdr terminal hc:%s", base, hcTermID)
	}
	return base
}

func herdrShutdownError(hcTermID string) string {
	if hcTermID != "" {
		return fmt.Sprintf("daemon shut down while task was in progress; inspect Herdr terminal hc:%s before retrying", hcTermID)
	}
	return "daemon shut down while task was in progress"
}

func (m *Manager) stopHerdrTerminal(addr string, keepAfterInterrupt bool) {
	ictx, icancel := context.WithTimeout(context.Background(), 3*time.Second)
	res, ierr := m.herdrHost.InterruptHerdrTerminal(ictx, addr)
	icancel()
	stopped := ierr == nil && (res.Outcome == "stopped" || res.Outcome == "exited")
	if !keepAfterInterrupt || !stopped {
		kctx, kcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = m.herdrHost.KillHerdrTerminal(kctx, addr, false)
		kcancel()
	}
}
