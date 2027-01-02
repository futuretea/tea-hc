package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/futuretea/tea-hc/internal/proto"
)

// TeaHost abstracts daemon-side native tea hc-bridge session operations without circular imports.
type TeaHost interface {
	TeaAvailable() bool
	SessionCwd(sessionID string) string
	NativeSessionID(sessionID string) string
	CreateAndBindTeaSession(ctx context.Context, cwd, name, ownerTokenID string) (string, error)
	PromptTeaSession(ctx context.Context, sessionID, text string) error
	AbortTeaSession(ctx context.Context, sessionID string) error
	KillTeaSession(ctx context.Context, sessionID string, remove bool) error
	LatestTeaAssistantText(sessionID string) string
}

type teaTaskState struct {
	taskID    string
	sessionID string
	doneCh    chan struct{}
	closeOnce sync.Once
}

func (s *teaTaskState) closeDone() {
	s.closeOnce.Do(func() { close(s.doneCh) })
}

func normalizeTeaSessionID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" || strings.HasPrefix(id, "hc:") || strings.HasPrefix(id, "tea:") {
		return id
	}
	return "hc:" + id
}

func (m *Manager) runTeaTask(taskID, ownerTokenID string, req proto.TaskCreateParams) {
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
	sid, created, err := m.prepareTeaSession(runCtx, taskID, ownerTokenID, req)
	if err != nil {
		m.finishTeaFailure(taskID, err.Error())
		return
	}

	state := &teaTaskState{taskID: taskID, sessionID: sid, doneCh: make(chan struct{})}
	if !m.registerTeaTask(sid, state) {
		m.cleanupEphemeralTea(sid, created, req.Keep)
		m.finishTeaFailure(taskID, fmt.Sprintf("tea session %s already has an active async task", sid))
		return
	}
	defer m.unregisterTeaTask(sid, state)

	if err := m.teaHost.PromptTeaSession(runCtx, sid, req.Prompt); err != nil {
		m.cleanupEphemeralTea(sid, created, req.Keep)
		m.finishTeaFailure(taskID, err.Error())
		return
	}

	select {
	case <-state.doneCh:
		m.cleanupEphemeralTea(sid, created, m.shouldKeepTeaSession(taskID, req.Keep))
	case <-runCtx.Done():
		m.handleTeaContextDone(taskID, sid, created, m.shouldKeepTeaSession(taskID, req.Keep))
	}
}

func (m *Manager) prepareTeaSession(ctx context.Context, taskID, ownerTokenID string, req proto.TaskCreateParams) (string, bool, error) {
	sid := req.SessionID
	created := false
	if sid == "" {
		var err error
		sid, err = m.teaHost.CreateAndBindTeaSession(ctx, req.Cwd, req.Name, ownerTokenID)
		if err != nil {
			return "", false, err
		}
		created = true
	}
	nativeSID := ""
	if m.teaHost != nil {
		nativeSID = strings.TrimSpace(m.teaHost.NativeSessionID(sid))
	}
	hcTermID := strings.TrimPrefix(sid, "hc:")
	if !strings.HasPrefix(sid, "hc:") {
		hcTermID = ""
	}
	m.mu.Lock()
	if rec := m.tasks[taskID]; rec != nil {
		rec.Detail.SessionID = sid
		rec.Detail.TeaSessionID = sid
		rec.Detail.HCTerminalID = hcTermID
		if nativeSID != "" {
			rec.Detail.NativeSessionID = nativeSID
		}
		rec.Detail.Keep = req.Keep || !created
		rec.Detail.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_ = m.saveLocked()
		sum := rec.Detail.TaskSummary
		m.mu.Unlock()
		m.emitUpsert(sum)
		return sid, created, nil
	}
	m.mu.Unlock()
	return sid, created, nil
}

func (m *Manager) registerTeaTask(sid string, st *teaTaskState) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing := m.teaTasks[sid]; existing != nil && existing.taskID != st.taskID {
		return false
	}
	m.teaTasks[sid] = st
	return true
}

func (m *Manager) hasActiveTeaTaskLocked(sid string) bool {
	if m.teaTasks[sid] != nil {
		return true
	}
	for _, rec := range m.tasks {
		if rec.Detail.Agent == "tea" && rec.Detail.FinishedAt == "" && proto.IsActiveTaskStatus(rec.Detail.Status) {
			if rec.Detail.TeaSessionID == sid || rec.Detail.SessionID == sid {
				return true
			}
		}
	}
	return false
}

func (m *Manager) unregisterTeaTask(sid string, st *teaTaskState) {
	m.mu.Lock()
	if m.teaTasks[sid] == st {
		delete(m.teaTasks, sid)
	}
	m.mu.Unlock()
}

func (m *Manager) shouldKeepTeaSession(taskID string, reqKeep bool) bool {
	if reqKeep {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec := m.tasks[taskID]; rec != nil {
		return rec.Detail.Keep
	}
	return false
}

func (m *Manager) cleanupEphemeralTea(sid string, created, keep bool) {
	if !created || keep || m.teaHost == nil {
		return
	}
	kctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = m.teaHost.KillTeaSession(kctx, sid, true)
}

func (m *Manager) handleTeaContextDone(taskID, sid string, created, keep bool) {
	actx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = m.teaHost.AbortTeaSession(actx, sid)
	cancel()
	m.cleanupEphemeralTea(sid, created, keep)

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
	switch {
	case m.userCanceled[taskID]:
		rec.Detail.Status = proto.TaskStatusCanceled
		rec.Detail.Error = "task canceled"
	case m.closing:
		rec.Detail.Status = proto.TaskStatusInterrupted
		rec.Detail.Error = "daemon shut down while task was in progress"
	default:
		rec.Detail.Status = proto.TaskStatusTimedOut
		rec.Detail.Error = "tea task timed out before turn settled"
	}
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(taskID)
	m.mu.Unlock()
	m.emitUpsert(sum)
}

func (m *Manager) finishTeaFailure(taskID, errMsg string) {
	m.mu.Lock()
	rec := m.tasks[taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		m.mu.Unlock()
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Detail.UpdatedAt = now
	rec.Detail.FinishedAt = now
	switch {
	case m.userCanceled[taskID]:
		rec.Detail.Status = proto.TaskStatusCanceled
		rec.Detail.Error = "task canceled"
	case m.closing:
		rec.Detail.Status = proto.TaskStatusInterrupted
		rec.Detail.Error = "daemon shut down while task was in progress"
	default:
		rec.Detail.Status = proto.TaskStatusFailed
		rec.Detail.Error = errMsg
	}
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(taskID)
	m.mu.Unlock()
	m.emitUpsert(sum)
}

// OnTeaEvent forwards live hc-bridge session events to any matching active tea task.
func (m *Manager) OnTeaEvent(sessionID, evType string, payload json.RawMessage) {
	m.mu.Lock()
	st := m.teaTasks[sessionID]
	m.mu.Unlock()
	if st == nil {
		return
	}
	switch evType {
	case "tool_event":
		m.appendTeaToolLog(st.taskID, payload)
	case "interaction_open":
		m.handleTeaInteractionOpen(st.taskID, payload)
	case "interaction_closed":
		m.handleTeaInteractionClosed(st.taskID, payload)
	case "turn_settled":
		m.handleTeaTurnSettled(st, payload)
	}
}

// OnTeaDisconnected fails an active tea task if its backing tea session exits or unbinds unexpectedly.
func (m *Manager) OnTeaDisconnected(sessionID string) {
	m.mu.Lock()
	st := m.teaTasks[sessionID]
	m.mu.Unlock()
	if st == nil {
		return
	}
	m.finishTeaFailure(st.taskID, "tea session disconnected or exited before turn settled")
	st.closeDone()
}

func (m *Manager) appendTeaToolLog(taskID string, payload json.RawMessage) {
	var p struct {
		ToolName string `json:"toolName"`
		Phase    string `json:"phase"`
		Summary  string `json:"summary"`
	}
	if json.Unmarshal(payload, &p) != nil || p.ToolName == "" {
		return
	}
	line := fmt.Sprintf("[tea tool:%s %s] %s\n", p.ToolName, p.Phase, strings.TrimSpace(p.Summary))
	m.appendTaskLog(taskID, []byte(line))
}

func (m *Manager) handleTeaInteractionOpen(taskID string, payload json.RawMessage) {
	var p struct {
		Request struct {
			RequestID string `json:"requestId"`
			Kind      string `json:"kind"`
			Title     string `json:"title"`
			Message   string `json:"message"`
		} `json:"request"`
	}
	_ = json.Unmarshal(payload, &p)
	detail := firstNonEmpty(p.Request.Title, p.Request.Message, p.Request.Kind, "pending interaction")
	m.appendTaskLog(taskID, []byte(fmt.Sprintf("[tea interaction.open %s] %s\n", p.Request.RequestID, detail)))

	m.mu.Lock()
	rec := m.tasks[taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		m.mu.Unlock()
		return
	}
	rec.Detail.Status = proto.TaskStatusPendingInteraction
	rec.Detail.PendingRequestID = p.Request.RequestID
	rec.Detail.PendingDetail = truncateUTF8Prefix(detail, maxTaskErrorBytes, "...")
	if len(payload) <= maxPendingInteractionBytes {
		rec.Detail.PendingInteraction = append(json.RawMessage(nil), payload...)
	} else {
		rec.Detail.PendingInteraction = nil
	}
	rec.Detail.Keep = true
	rec.Detail.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(taskID)
	m.mu.Unlock()
	m.emitUpsert(sum)
}

func (m *Manager) handleTeaInteractionClosed(taskID string, payload json.RawMessage) {
	var p struct {
		RequestID string `json:"requestId"`
		Reason    string `json:"reason"`
	}
	_ = json.Unmarshal(payload, &p)
	m.appendTaskLog(taskID, []byte(fmt.Sprintf("[tea interaction.closed %s] %s\n", p.RequestID, p.Reason)))

	m.mu.Lock()
	rec := m.tasks[taskID]
	if rec == nil || rec.Detail.Status != proto.TaskStatusPendingInteraction {
		m.mu.Unlock()
		return
	}
	rec.Detail.Status = proto.TaskStatusRunning
	rec.Detail.PendingRequestID = ""
	rec.Detail.PendingDetail = ""
	rec.Detail.PendingInteraction = nil
	rec.Detail.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.mu.Unlock()
	m.emitUpsert(sum)
}

type teaSettledPayload struct {
	Text              string `json:"text"`
	Error             string `json:"error"`
	Aborted           bool   `json:"aborted"`
	HasAssistantReply *bool  `json:"hasAssistantReply"`
}

func (m *Manager) handleTeaTurnSettled(st *teaTaskState, payload json.RawMessage) {
	var p teaSettledPayload
	_ = json.Unmarshal(payload, &p)
	reply := m.resolveTeaSettledReply(st.sessionID, p)
	if reply != "" {
		m.appendTaskLog(st.taskID, []byte(reply+"\n"))
	}

	m.mu.Lock()
	rec := m.tasks[st.taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		m.mu.Unlock()
		st.closeDone()
		return
	}
	applyTeaSettledDetail(&rec.Detail, reply, strings.TrimSpace(p.Error), p.Aborted, m.userCanceled[st.taskID])
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(st.taskID)
	m.mu.Unlock()
	m.emitUpsert(sum)
	st.closeDone()
}

func (m *Manager) resolveTeaSettledReply(sessionID string, p teaSettledPayload) string {
	reply := strings.TrimSpace(p.Text)
	if reply != "" || strings.TrimSpace(p.Error) != "" || p.Aborted || m.teaHost == nil {
		return reply
	}
	if p.HasAssistantReply != nil && !*p.HasAssistantReply {
		return ""
	}
	return strings.TrimSpace(m.teaHost.LatestTeaAssistantText(sessionID))
}

func applyTeaSettledDetail(d *proto.TaskDetail, reply, errText string, aborted, userCanceled bool) {
	now := time.Now().UTC().Format(time.RFC3339)
	d.UpdatedAt = now
	d.FinishedAt = now
	d.PendingRequestID = ""
	d.PendingDetail = ""
	d.PendingInteraction = nil
	d.Reply = truncateUTF8Prefix(reply, maxTaskReplyBytes, "\n...[truncated]")
	switch {
	case userCanceled:
		d.Status, d.Error = proto.TaskStatusCanceled, "task canceled"
	case errText != "":
		d.Status, d.Error = proto.TaskStatusFailed, truncateUTF8Prefix(errText, maxTaskErrorBytes, "...")
	case aborted && reply == "":
		d.Status, d.Error = proto.TaskStatusCanceled, "tea turn aborted before producing a reply"
	case reply == "":
		d.Status, d.Error = proto.TaskStatusFailed, "tea turn settled with empty reply"
	default:
		d.Status, d.Error = proto.TaskStatusSucceeded, ""
	}
}
