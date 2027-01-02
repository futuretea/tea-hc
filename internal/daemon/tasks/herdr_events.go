package tasks

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

type herdrPendingPayload struct {
	Source            string `json:"source"`
	HCTerminalID      string `json:"hcTerminalId"`
	TerminalSessionID string `json:"terminalSessionId"`
	Kind              string `json:"kind,omitempty"`
	App               string `json:"app,omitempty"`
	Title             string `json:"title,omitempty"`
	Msg               string `json:"msg,omitempty"`
	StatusMs          uint64 `json:"statusMs,omitempty"`
	Turn              uint64 `json:"turn"`
	ApprovalSupported bool   `json:"approvalSupported"`
	Resolution        string `json:"resolution"`
	ActionHint        string `json:"actionHint"`
}

// OnHerdrEvent forwards live herdr-core terminal events to any matching active Herdr task.
func (m *Manager) OnHerdrEvent(ev hcclient.EventNotification, term hcclient.Terminal, hasTerm bool) {
	st := m.routeHerdrEvent(ev, term, hasTerm)
	if st == nil {
		return
	}
	m.applyHerdrEvent(st, ev, term, hasTerm)
}

func (m *Manager) applyHerdrEvent(st *herdrTaskState, ev hcclient.EventNotification, term hcclient.Terminal, hasTerm bool) {
	switch ev.Kind {
	case "status", "turn":
		if hasTerm {
			m.handleHerdrStatusUpdate(st, term)
		}
	case "finished":
		m.handleHerdrEnded(st, "finished", term.ExitCode)
	case "removed":
		m.handleHerdrEnded(st, "removed", term.ExitCode)
	case "lost":
		m.handleHerdrEnded(st, "lost", nil)
	}
}

// OnHerdrSnapshot reconciles active Herdr tasks after an hc reconnect or missed-event snapshot.
func (m *Manager) OnHerdrSnapshot(terms []hcclient.Terminal) {
	byAddr := make(map[string]hcclient.Terminal, len(terms))
	for _, t := range terms {
		if addr := strings.TrimSpace(t.Address); addr != "" {
			byAddr[addr] = t
		}
	}
	bound := m.collectSnapshotTargets(terms, byAddr)
	for _, st := range bound {
		term, exists := byAddr[st.addr]
		if !exists {
			m.handleHerdrEnded(st, "removed", nil)
			continue
		}
		m.reconcileHerdrTerminal(st, term)
	}
}

func (m *Manager) collectSnapshotTargets(terms []hcclient.Terminal, byAddr map[string]hcclient.Terminal) []*herdrTaskState {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range terms {
		addr := strings.TrimSpace(t.Address)
		if addr == "" {
			continue
		}
		if st := m.herdrByAddr[addr]; st != nil {
			if st.replaying {
				st.bufferEarlyLocked(addr, earlyHerdrEvent{term: t, hasTerm: true, isSnap: true})
			}
			continue
		}
		m.bufferUnboundSnapshotLocked(addr, t)
	}
	bound := make([]*herdrTaskState, 0, len(m.herdrByAddr))
	for addr, st := range m.herdrByAddr {
		if !st.replaying {
			bound = append(bound, st)
			continue
		}
		if _, exists := byAddr[addr]; !exists {
			st.bufferEarlyLocked(addr, earlyHerdrEvent{ev: hcclient.EventNotification{Kind: "removed", Address: addr}})
		}
	}
	return bound
}

func (m *Manager) bufferUnboundSnapshotLocked(addr string, t hcclient.Terminal) {
	tid := strings.TrimSpace(t.Labels["tea_hc.task_id"])
	if tid == "" {
		return
	}
	if st := m.herdrByTask[tid]; st != nil && !st.bound {
		st.bufferEarlyLocked(addr, earlyHerdrEvent{term: t, hasTerm: true, isSnap: true})
	}
}

func resolveHerdrEventAddr(ev hcclient.EventNotification, term hcclient.Terminal, hasTerm bool) string {
	if addr := strings.TrimSpace(ev.Address); addr != "" {
		return addr
	}
	if hasTerm {
		return strings.TrimSpace(term.Address)
	}
	return ""
}

func (m *Manager) routeHerdrEvent(ev hcclient.EventNotification, term hcclient.Terminal, hasTerm bool) *herdrTaskState {
	addr := resolveHerdrEventAddr(ev, term, hasTerm)
	if addr == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if st := m.herdrByAddr[addr]; st != nil {
		if st.replaying {
			st.bufferEarlyLocked(addr, earlyHerdrEvent{ev: ev, term: term, hasTerm: hasTerm})
			return nil
		}
		return st
	}
	if !hasTerm {
		return nil
	}
	tid := strings.TrimSpace(term.Labels["tea_hc.task_id"])
	if st := m.herdrByTask[tid]; st != nil && !st.bound {
		st.bufferEarlyLocked(addr, earlyHerdrEvent{ev: ev, term: term, hasTerm: hasTerm})
	}
	return nil
}

func (m *Manager) reconcileHerdrTerminal(st *herdrTaskState, term hcclient.Terminal) {
	if term.State == "finished" || term.ExitCode != nil || term.Signal != nil || term.FinishedMs != nil {
		m.handleHerdrEnded(st, "finished", term.ExitCode)
		return
	}
	if term.State == "lost" {
		m.handleHerdrEnded(st, "lost", nil)
		return
	}
	if term.Reported {
		m.handleHerdrStatusUpdate(st, term)
	}
}

func herdrStatusKey(state string, parsed *hcclient.HCStatus, statusMs *uint64) string {
	var ms uint64
	if statusMs != nil {
		ms = *statusMs
	}
	return fmt.Sprintf("%s|%s|%s|%s|%d", state, parsed.Kind, parsed.Title, parsed.Msg, ms)
}

func (m *Manager) acceptHerdrStatus(st *herdrTaskState, term hcclient.Terminal, parsed *hcclient.HCStatus) (string, bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st.sawReported = true
	rec := m.tasks[st.taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) || parsed == nil {
		return "", false, false
	}
	state := strings.ToLower(strings.TrimSpace(parsed.State))
	key := herdrStatusKey(state, parsed, term.StatusMs)
	duplicate := st.lastStatusKey == key
	st.lastStatusKey = key
	return state, duplicate, true
}

func (m *Manager) handleHerdrStatusUpdate(st *herdrTaskState, term hcclient.Terminal) {
	if !term.Reported {
		return
	}
	parsed := term.ParsedStatus()
	state, duplicate, ok := m.acceptHerdrStatus(st, term, parsed)
	if !ok {
		return
	}
	if !duplicate {
		m.logHerdrStatus(st.taskID, state, parsed)
	}
	switch state {
	case "working":
		m.handleHerdrWorking(st)
	case "blocked":
		if !duplicate {
			m.handleHerdrBlocked(st, term, parsed)
		}
	case "done":
		m.handleHerdrDone(st, term, parsed)
	case "idle":
		m.handleHerdrIdle(st)
	case "error":
		msg := firstNonEmpty(parsed.Msg, parsed.Title, "agent reported OSC 7501 error")
		m.finishHerdrTerminalFailure(st.taskID, msg, nil)
		st.closeDone()
	}
}

func (m *Manager) logHerdrStatus(taskID, state string, st *hcclient.HCStatus) {
	tag := state
	if state == "blocked" && strings.TrimSpace(st.Kind) != "" {
		tag = "blocked:" + strings.TrimSpace(st.Kind)
	}
	detail := joinHerdrDetail(st.Title, st.Msg)
	line := fmt.Sprintf("[hc 7501 %s] %s\n", tag, detail)
	if detail == "" {
		line = fmt.Sprintf("[hc 7501 %s]\n", tag)
	}
	m.appendTaskLog(taskID, []byte(line))
}

func joinHerdrDetail(title, msg string) string {
	t := strings.TrimSpace(title)
	s := strings.TrimSpace(msg)
	if t != "" && s != "" && t != s {
		return t + ": " + s
	}
	return firstNonEmpty(s, t)
}

func (m *Manager) handleHerdrWorking(st *herdrTaskState) {
	m.mu.Lock()
	st.sawWorking = true
	st.lastState = "working"
	rec := m.tasks[st.taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		m.mu.Unlock()
		return
	}
	changed := rec.Detail.Status != proto.TaskStatusRunning || rec.Detail.PendingDetail != "" || len(rec.Detail.PendingInteraction) > 0
	rec.Detail.Status = proto.TaskStatusRunning
	rec.Detail.PendingRequestID = ""
	rec.Detail.PendingDetail = ""
	rec.Detail.PendingInteraction = nil
	if changed {
		rec.Detail.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_ = m.saveLocked()
	}
	sum := rec.Detail.TaskSummary
	m.mu.Unlock()
	if changed {
		m.emitUpsert(sum)
	}
}

func (m *Manager) handleHerdrBlocked(st *herdrTaskState, term hcclient.Terminal, parsed *hcclient.HCStatus) {
	m.mu.Lock()
	addr := st.addr
	m.mu.Unlock()
	if addr == "" {
		addr = strings.TrimSpace(term.Address)
	}
	var statusMs uint64
	if term.StatusMs != nil {
		statusMs = *term.StatusMs
	}
	detail := firstNonEmpty(joinHerdrDetail(parsed.Title, parsed.Msg), parsed.Kind, "agent blocked in Herdr terminal hc:"+addr)
	payload, _ := json.Marshal(herdrPendingPayload{
		Source:            protocolHCOSC7501,
		HCTerminalID:      addr,
		TerminalSessionID: "hc:" + addr,
		Kind:              strings.TrimSpace(parsed.Kind),
		App:               strings.TrimSpace(parsed.App),
		Title:             strings.TrimSpace(parsed.Title),
		Msg:               strings.TrimSpace(parsed.Msg),
		StatusMs:          statusMs,
		Turn:              term.Turn,
		ApprovalSupported: false,
		Resolution:        "human_in_herdr",
		ActionHint:        fmt.Sprintf("Inspect and respond directly in Herdr Desktop (hc attach %s) or an authorized terminal session.", addr),
	})

	m.mu.Lock()
	rec := m.tasks[st.taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		m.mu.Unlock()
		return
	}
	st.lastState = "blocked"
	rec.Detail.Status = proto.TaskStatusPendingInteraction
	rec.Detail.PendingRequestID = ""
	rec.Detail.PendingDetail = truncateUTF8Prefix(detail, maxTaskErrorBytes, "...")
	rec.Detail.PendingInteraction = payload
	rec.Detail.Keep = true
	rec.Detail.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(st.taskID)
	m.mu.Unlock()
	m.emitUpsert(sum)
}

func (m *Manager) handleHerdrIdle(st *herdrTaskState) {
	m.mu.Lock()
	st.lastState = "idle"
	rec := m.tasks[st.taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		m.mu.Unlock()
		return
	}
	// OSC 7501 idle alone is neither success nor conclusive failure, even after working:
	// interactive agents may emit transient idle before reporting structured done.
	changed := clearPendingForIdleLocked(&rec.Detail)
	if changed {
		_ = m.saveLocked()
	}
	sum := rec.Detail.TaskSummary
	m.mu.Unlock()
	if changed {
		m.emitUpsert(sum)
	}
}

func clearPendingForIdleLocked(d *proto.TaskDetail) bool {
	if d.Status != proto.TaskStatusPendingInteraction {
		return false
	}
	d.Status = proto.TaskStatusRunning
	d.PendingRequestID = ""
	d.PendingDetail = ""
	d.PendingInteraction = nil
	d.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return true
}

func (m *Manager) handleHerdrDone(st *herdrTaskState, term hcclient.Terminal, parsed *hcclient.HCStatus) {
	m.mu.Lock()
	if !term.Reported || (!st.sawWorking && term.Turn <= st.startTurn) {
		m.mu.Unlock()
		return
	}
	st.lastState = "done"
	rec := m.tasks[st.taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		m.mu.Unlock()
		st.closeDone()
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Detail.Status = proto.TaskStatusSucceeded
	rec.Detail.Error = ""
	rec.Detail.PendingRequestID = ""
	rec.Detail.PendingDetail = ""
	rec.Detail.PendingInteraction = nil
	rec.Detail.Reply = truncateUTF8Prefix(strings.TrimSpace(parsed.Msg), maxTaskReplyBytes, "\n...[truncated]")
	rec.Detail.Keep = true
	rec.Detail.UpdatedAt = now
	rec.Detail.FinishedAt = now
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(st.taskID)
	m.mu.Unlock()
	m.emitUpsert(sum)
	st.closeDone()
}

func (m *Manager) handleHerdrEnded(st *herdrTaskState, reason string, exitCode *int) {
	m.mu.Lock()
	addr := st.addr
	sawReported := st.sawReported
	sawWorking := st.sawWorking
	lastState := st.lastState
	m.mu.Unlock()

	var msg string
	switch {
	case reason == "lost":
		msg = fmt.Sprintf("herdr terminal hc:%s was lost before reporting structured done status", addr)
	case reason == "removed":
		msg = fmt.Sprintf("herdr terminal hc:%s was removed without reporting structured done status", addr)
	case !sawReported:
		msg = fmt.Sprintf("herdr terminal hc:%s exited without reporting any structured OSC 7501 status", addr)
	case !sawWorking:
		msg = fmt.Sprintf("herdr terminal hc:%s exited before reporting work start", addr)
	case lastState == "idle":
		msg = fmt.Sprintf("herdr terminal hc:%s exited after returning to idle without reporting structured done status", addr)
	default:
		msg = fmt.Sprintf("herdr terminal hc:%s exited without reporting structured done status", addr)
	}
	m.finishHerdrTerminalFailure(st.taskID, msg, exitCode)
	st.closeDone()
}

func (m *Manager) finishHerdrTerminalFailure(taskID, errMsg string, exitCode *int) {
	m.mu.Lock()
	rec := m.tasks[taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		m.mu.Unlock()
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Detail.UpdatedAt = now
	rec.Detail.FinishedAt = now
	rec.Detail.PendingRequestID = ""
	rec.Detail.PendingInteraction = nil
	if exitCode != nil {
		rec.Detail.ExitCode = *exitCode
	}
	switch {
	case m.userCanceled[taskID]:
		rec.Detail.Status = proto.TaskStatusCanceled
		rec.Detail.Error = "task canceled"
	case m.closing:
		rec.Detail.Status = proto.TaskStatusInterrupted
		rec.Detail.Error = herdrShutdownError(rec.Detail.HCTerminalID)
	default:
		rec.Detail.Status = proto.TaskStatusFailed
		rec.Detail.Error = truncateUTF8Prefix(errMsg, maxTaskErrorBytes, "...")
	}
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(taskID)
	m.mu.Unlock()
	m.emitUpsert(sum)
}
