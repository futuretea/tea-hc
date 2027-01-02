package tasks

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/proto"
)

// List returns tasks matching filter and access scope, newest first.
func (m *Manager) List(scope AccessScope, p proto.TaskListParams) []proto.TaskSummary {
	m.mu.Lock()
	defer m.mu.Unlock()
	wantStatus := strings.ToLower(strings.TrimSpace(p.Status))
	wantAgent := strings.ToLower(strings.TrimSpace(p.Agent))
	out := make([]proto.TaskSummary, 0, len(m.tasks))
	for _, rec := range m.tasks {
		if !canAccessRecord(rec, scope) {
			continue
		}
		if !matchesListFilter(rec.Detail.TaskSummary, p.All, wantStatus, wantAgent) {
			continue
		}
		out = append(out, rec.Detail.TaskSummary)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID > out[j].ID
	})
	limit := p.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func matchesListFilter(s proto.TaskSummary, all bool, wantStatus, wantAgent string) bool {
	if wantAgent != "" && strings.ToLower(s.Agent) != wantAgent {
		return false
	}
	if wantStatus == "active" {
		return proto.IsActiveTaskStatus(s.Status)
	}
	if wantStatus != "" {
		return s.Status == wantStatus
	}
	if !all {
		return proto.IsActiveTaskStatus(s.Status)
	}
	return true
}

// Get returns full TaskDetail for taskID if accessible to scope.
func (m *Manager) Get(taskID string, scope AccessScope) (proto.TaskDetail, error) {
	if err := ValidateTaskID(taskID); err != nil {
		return proto.TaskDetail{}, ErrNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.tasks[taskID]
	if !ok || !canAccessRecord(rec, scope) {
		return proto.TaskDetail{}, ErrNotFound
	}
	return cloneTaskDetail(rec.Detail), nil
}

// Logs returns a scrubbed slice or tail of taskID's persisted log file.
func (m *Manager) Logs(scope AccessScope, p proto.TaskLogsParams) (proto.TaskLogsResult, error) {
	if _, err := m.Get(p.TaskID, scope); err != nil {
		return proto.TaskLogsResult{}, err
	}
	return m.store.ReadLog(p.TaskID, p.Offset, p.Limit, p.TailLines)
}

// Wait blocks until taskID reaches a terminal or pending_interaction state, timeout elapses, or ctx cancels.
func (m *Manager) Wait(ctx context.Context, taskID string, scope AccessScope, timeout time.Duration) (proto.TaskWaitResult, error) {
	if err := ValidateTaskID(taskID); err != nil {
		return proto.TaskWaitResult{}, ErrNotFound
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		detail, ch, err := m.checkOrSubscribeWait(taskID, scope)
		if err != nil {
			return proto.TaskWaitResult{}, err
		}
		if ch == nil {
			return proto.TaskWaitResult{
				Task: detail,
				Done: proto.IsTerminalTaskStatus(detail.Status),
			}, nil
		}
		select {
		case <-ch:
		case <-timer.C:
			return m.buildWaitTimeoutResult(taskID, scope)
		case <-ctx.Done():
			return proto.TaskWaitResult{}, ctx.Err()
		}
	}
}

func (m *Manager) buildWaitTimeoutResult(taskID string, scope AccessScope) (proto.TaskWaitResult, error) {
	cur, err := m.Get(taskID, scope)
	if err != nil {
		return proto.TaskWaitResult{}, err
	}
	done := proto.IsTerminalTaskStatus(cur.Status)
	return proto.TaskWaitResult{
		Task:     cur,
		Done:     done,
		TimedOut: !done && cur.Status != proto.TaskStatusPendingInteraction,
	}, nil
}

func (m *Manager) checkOrSubscribeWait(taskID string, scope AccessScope) (proto.TaskDetail, chan struct{}, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.tasks[taskID]
	if !ok || !canAccessRecord(rec, scope) {
		return proto.TaskDetail{}, nil, ErrNotFound
	}
	if proto.IsTerminalTaskStatus(rec.Detail.Status) || rec.Detail.Status == proto.TaskStatusPendingInteraction {
		return cloneTaskDetail(rec.Detail), nil, nil
	}
	ch := make(chan struct{}, 1)
	m.waiters[taskID] = append(m.waiters[taskID], ch)
	return proto.TaskDetail{}, ch, nil
}

// Cancel stops a queued, running, or live pending_interaction task.
func (m *Manager) Cancel(_ context.Context, taskID string, scope AccessScope) (proto.TaskSummary, error) {
	if err := ValidateTaskID(taskID); err != nil {
		return proto.TaskSummary{}, ErrNotFound
	}
	m.mu.Lock()
	rec, ok := m.tasks[taskID]
	if !ok || !canAccessRecord(rec, scope) {
		m.mu.Unlock()
		return proto.TaskSummary{}, ErrNotFound
	}
	if rec.Detail.Status == proto.TaskStatusCanceled {
		sum := rec.Detail.TaskSummary
		m.mu.Unlock()
		return sum, nil
	}
	if proto.IsTerminalTaskStatus(rec.Detail.Status) {
		st := rec.Detail.Status
		m.mu.Unlock()
		return proto.TaskSummary{}, fmt.Errorf("%w: task already finished with status %s", ErrConflict, st)
	}
	m.userCanceled[taskID] = true
	cancelFn := m.cancels[taskID]
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Detail.Status = proto.TaskStatusCanceled
	rec.Detail.UpdatedAt = now
	rec.Detail.FinishedAt = now
	rec.Detail.PendingRequestID = ""
	rec.Detail.PendingInteraction = nil
	rec.Detail.Error = cancelErrorMessage(rec.Detail)
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.notifyWaitersLocked(taskID)
	m.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	m.emitUpsert(sum)
	return sum, nil
}

func cancelErrorMessage(d proto.TaskDetail) string {
	if d.Backend == proto.TaskBackendHerdr && d.Protocol == protocolHCOSC7501 && d.HCTerminalID == "" {
		return "task canceled before Herdr confirmed terminal address; terminal identity is uncertain, inspect Herdr (hc ls) to verify no terminal was left running"
	}
	return "task canceled"
}

// Prune deletes terminal tasks accessible to scope older than olderThan while retaining keepRecent newest.
func (m *Manager) Prune(scope AccessScope, p proto.TaskPruneParams) (proto.TaskPruneResult, error) {
	if p.OlderThanSec < 0 || p.KeepRecent < 0 {
		return proto.TaskPruneResult{}, fmt.Errorf("%w: olderThanSec and keepRecent must be >= 0", ErrInvalidParams)
	}
	cutoff := time.Now().UTC().Add(-time.Duration(p.OlderThanSec) * time.Second)
	m.mu.Lock()
	removed, remaining, err := m.pruneLocked(scope, p, cutoff)
	m.mu.Unlock()
	if err != nil {
		return proto.TaskPruneResult{}, err
	}
	for _, s := range removed {
		m.store.RemoveLog(s.ID)
		m.emitRemoved(s.ID, s.TokenID, s.Cwd)
	}
	return proto.TaskPruneResult{Removed: len(removed), Remaining: remaining}, nil
}

func (m *Manager) pruneLocked(scope AccessScope, p proto.TaskPruneParams, cutoff time.Time) ([]proto.TaskSummary, int, error) {
	candidates := m.collectPruneCandidatesLocked(scope)
	var removed []proto.TaskSummary
	for i, rec := range candidates {
		if i < p.KeepRecent {
			continue
		}
		refTime := parseTaskTime(rec.Detail.FinishedAt, rec.Detail.UpdatedAt)
		if p.OlderThanSec > 0 && refTime.After(cutoff) {
			continue
		}
		removed = append(removed, rec.Detail.TaskSummary)
		delete(m.tasks, rec.Detail.ID)
	}
	if len(removed) > 0 {
		if err := m.saveLocked(); err != nil {
			return nil, 0, err
		}
	}
	remaining := 0
	for _, rec := range m.tasks {
		if canAccessRecord(rec, scope) {
			remaining++
		}
	}
	return removed, remaining, nil
}

func (m *Manager) collectPruneCandidatesLocked(scope AccessScope) []*taskRecord {
	var list []*taskRecord
	for _, rec := range m.tasks {
		if !canAccessRecord(rec, scope) {
			continue
		}
		if !proto.IsTerminalTaskStatus(rec.Detail.Status) && rec.Detail.FinishedAt == "" {
			continue
		}
		list = append(list, rec)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Detail.UpdatedAt > list[j].Detail.UpdatedAt
	})
	return list
}

func (m *Manager) findByIdempotencyLocked(ownerTokenID, key, agent, backend, fp, legacyFP string) (proto.TaskSummary, bool, bool) {
	for _, rec := range m.tasks {
		if rec.Detail.TokenID != ownerTokenID || rec.Detail.IdempotencyKey != key {
			continue
		}
		if rec.Fingerprint == fp {
			return rec.Detail.TaskSummary, true, true
		}
		if rec.Detail.Backend == "" && backend == defaultLegacyBackendForAgent(agent) && rec.Fingerprint == legacyFP {
			return rec.Detail.TaskSummary, true, true
		}
		return rec.Detail.TaskSummary, false, true
	}
	return proto.TaskSummary{}, false, false
}

func (m *Manager) activeInFlightLocked() int {
	n := 0
	for _, rec := range m.tasks {
		if proto.IsActiveTaskStatus(rec.Detail.Status) && rec.Detail.FinishedAt == "" {
			n++
		}
	}
	return n
}

func (m *Manager) enforceRetentionLocked() []proto.TaskSummary {
	if len(m.tasks) <= MaxRetainedTasks {
		return nil
	}
	var terminal []*taskRecord
	for _, rec := range m.tasks {
		if proto.IsTerminalTaskStatus(rec.Detail.Status) || rec.Detail.FinishedAt != "" {
			terminal = append(terminal, rec)
		}
	}
	sort.Slice(terminal, func(i, j int) bool {
		return terminal[i].Detail.UpdatedAt < terminal[j].Detail.UpdatedAt
	})
	excess := len(m.tasks) - MaxRetainedTasks
	if excess > len(terminal) {
		excess = len(terminal)
	}
	removed := make([]proto.TaskSummary, 0, excess)
	for i := 0; i < excess; i++ {
		removed = append(removed, terminal[i].Detail.TaskSummary)
		delete(m.tasks, terminal[i].Detail.ID)
	}
	return removed
}

func (m *Manager) registerRunCancel(taskID string, cancel context.CancelFunc) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing || m.userCanceled[taskID] {
		return false
	}
	if rec := m.tasks[taskID]; rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		return false
	}
	m.cancels[taskID] = cancel
	return true
}

func (m *Manager) clearRunCancel(taskID string) {
	m.mu.Lock()
	delete(m.cancels, taskID)
	delete(m.userCanceled, taskID)
	m.mu.Unlock()
}

func (m *Manager) transitionRunning(taskID string) {
	m.mu.Lock()
	rec := m.tasks[taskID]
	if rec == nil || rec.Detail.Status != proto.TaskStatusQueued {
		m.mu.Unlock()
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Detail.Status = proto.TaskStatusRunning
	rec.Detail.StartedAt = now
	rec.Detail.UpdatedAt = now
	_ = m.saveLocked()
	sum := rec.Detail.TaskSummary
	m.mu.Unlock()
	m.emitUpsert(sum)
}

func (m *Manager) appendTaskLog(taskID string, data []byte) {
	if len(data) == 0 {
		return
	}
	size, err := m.store.AppendLog(taskID, data)
	if err != nil {
		return
	}
	m.mu.Lock()
	if rec := m.tasks[taskID]; rec != nil {
		rec.Detail.LogBytes = size
		rec.Detail.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	m.mu.Unlock()
}

func (m *Manager) notifyWaitersLocked(taskID string) {
	list := m.waiters[taskID]
	delete(m.waiters, taskID)
	for _, ch := range list {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (m *Manager) saveLocked() error {
	records := make([]taskRecord, 0, len(m.tasks))
	for _, rec := range m.tasks {
		records = append(records, *rec)
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].Detail.CreatedAt < records[j].Detail.CreatedAt
	})
	return m.store.Save(records)
}

func (m *Manager) emitUpsert(sum proto.TaskSummary) {
	if m.onUpsert != nil {
		m.onUpsert(sum)
	}
}

func (m *Manager) emitRemoved(taskID, tokenID, cwd string) {
	if m.onRemoved != nil {
		m.onRemoved(taskID, tokenID, cwd)
	}
}
