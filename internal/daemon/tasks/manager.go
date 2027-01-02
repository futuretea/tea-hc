package tasks

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/proto"
)

const (
	DefaultTaskTimeoutSec = 1800 // 30 minutes
	MinTaskTimeoutSec     = 1
	MaxActiveTasks        = 16
	MaxRetainedTasks      = 100
	defaultListLimit      = 50
	maxListLimit          = 200
)

var (
	ErrNotFound      = errors.New("task not found")
	ErrConflict      = errors.New("task conflict")
	ErrInvalidParams = errors.New("invalid task parameters")
	ErrLimitExceeded = errors.New("too many active tasks")
)

// AccessScope describes the caller's role, token identity, and root boundary.
type AccessScope struct {
	Role         string // "admin" | "agent" | "readonly"
	TokenID      string
	AllowedRoots []string
}

// Config configures the persistent async Task Manager.
type Config struct {
	Dir                         string
	Registry                    *agents.Registry
	TeaHost                     TeaHost
	HerdrHost                   HerdrHost
	AgyTrustedWorktreeRepos     []string
	AgyAutoApproveWorktreeRepos []string
	OnUpsert                    func(summary proto.TaskSummary)
	OnRemoved                   func(taskID, tokenID, cwd string)
}

// Manager persists and executes asynchronous coding-agent tasks decoupled from RPC connections.
type Manager struct {
	store                       *taskStore
	registry                    *agents.Registry
	teaHost                     TeaHost
	herdrHost                   HerdrHost
	agyTrustedWorktreeRepos     []string
	agyAutoApproveWorktreeRepos []string
	onUpsert                    func(proto.TaskSummary)
	onRemoved                   func(taskID, tokenID, cwd string)

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu           sync.Mutex
	closing      bool
	tasks        map[string]*taskRecord
	cancels      map[string]context.CancelFunc
	userCanceled map[string]bool
	waiters      map[string][]chan struct{}
	teaTasks     map[string]*teaTaskState   // teaSessionID -> active tea task
	herdrByTask  map[string]*herdrTaskState // taskID -> active herdr task
	herdrByAddr  map[string]*herdrTaskState // hcTerminalID -> active herdr task
}

// NewManager loads persisted tasks from cfg.Dir and marks any previously in-flight tasks interrupted.
func NewManager(cfg Config) (*Manager, error) {
	store, err := newTaskStore(cfg.Dir)
	if err != nil {
		return nil, err
	}
	loaded, err := store.Load()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		store:                       store,
		registry:                    cfg.Registry,
		teaHost:                     cfg.TeaHost,
		herdrHost:                   cfg.HerdrHost,
		agyTrustedWorktreeRepos:     append([]string(nil), cfg.AgyTrustedWorktreeRepos...),
		agyAutoApproveWorktreeRepos: append([]string(nil), cfg.AgyAutoApproveWorktreeRepos...),
		onUpsert:                    cfg.OnUpsert,
		onRemoved:                   cfg.OnRemoved,
		ctx:                         ctx,
		cancel:                      cancel,
		tasks:                       make(map[string]*taskRecord, len(loaded)),
		cancels:                     make(map[string]context.CancelFunc),
		userCanceled:                make(map[string]bool),
		waiters:                     make(map[string][]chan struct{}),
		teaTasks:                    make(map[string]*teaTaskState),
		herdrByTask:                 make(map[string]*herdrTaskState),
		herdrByAddr:                 make(map[string]*herdrTaskState),
	}
	if recovered := m.loadAndRecoverInterrupted(loaded); recovered {
		if err := m.saveLocked(); err != nil {
			cancel()
			return nil, err
		}
	}
	return m, nil
}

func (m *Manager) loadAndRecoverInterrupted(loaded []taskRecord) bool {
	now := time.Now().UTC().Format(time.RFC3339)
	dirty := false
	for i := range loaded {
		rec := loaded[i]
		if ValidateTaskID(rec.Detail.ID) != nil {
			continue
		}
		if proto.IsActiveTaskStatus(rec.Detail.Status) && rec.Detail.FinishedAt == "" {
			rec.Detail.Status = proto.TaskStatusInterrupted
			rec.Detail.UpdatedAt = now
			rec.Detail.FinishedAt = now
			rec.Detail.PendingRequestID = ""
			rec.Detail.PendingInteraction = nil
			if rec.Detail.HCTerminalID != "" {
				rec.Detail.Error = fmt.Sprintf("daemon restarted while task was in progress; inspect Herdr terminal hc:%s and logs before retrying", rec.Detail.HCTerminalID)
			} else {
				rec.Detail.Error = "daemon restarted while task was in progress; inspect logs/sessionId before retrying"
			}
			dirty = true
		}
		cp := rec
		m.tasks[cp.Detail.ID] = &cp
	}
	return dirty
}

// Close cancels running tasks cleanly, marks them interrupted, and persists state.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return nil
	}
	m.closing = true
	cancels := make([]context.CancelFunc, 0, len(m.cancels))
	for _, fn := range m.cancels {
		cancels = append(cancels, fn)
	}
	m.mu.Unlock()

	m.cancel()
	for _, fn := range cancels {
		fn()
	}
	m.wg.Wait()

	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339)
	changed := false
	for _, rec := range m.tasks {
		if proto.IsActiveTaskStatus(rec.Detail.Status) && rec.Detail.FinishedAt == "" {
			rec.Detail.Status = proto.TaskStatusInterrupted
			rec.Detail.UpdatedAt = now
			rec.Detail.FinishedAt = now
			rec.Detail.Error = "daemon shut down while task was in progress"
			changed = true
		}
	}
	if changed {
		return m.saveLocked()
	}
	return nil
}

// ActiveCount returns the number of currently active tasks visible to scope.
func (m *Manager) ActiveCount(scope AccessScope) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, rec := range m.tasks {
		if canAccessRecord(rec, scope) && proto.IsActiveTaskStatus(rec.Detail.Status) && rec.Detail.FinishedAt == "" {
			n++
		}
	}
	return n
}

// Create validates req, enforces idempotency and concurrency limits, persists the task, and starts execution.
func (m *Manager) Create(ownerTokenID string, req proto.TaskCreateParams) (proto.TaskCreateResult, error) {
	norm, protocol, err := m.prepareCreate(req)
	if err != nil {
		return proto.TaskCreateResult{}, err
	}
	fp := computeTaskFingerprint(norm)

	m.mu.Lock()
	if existing, dedup, err := m.checkCreatePreconditionsLocked(ownerTokenID, norm, fp); err != nil || dedup {
		m.mu.Unlock()
		if err != nil {
			return proto.TaskCreateResult{}, err
		}
		return proto.TaskCreateResult{Task: existing, Deduplicated: true}, nil
	}
	rec, err := newTaskRecord(ownerTokenID, norm, protocol, fp)
	if err != nil {
		m.mu.Unlock()
		return proto.TaskCreateResult{}, err
	}
	m.tasks[rec.Detail.ID] = rec
	pruned := m.enforceRetentionLocked()
	if err := m.saveLocked(); err != nil {
		delete(m.tasks, rec.Detail.ID)
		m.mu.Unlock()
		return proto.TaskCreateResult{}, err
	}
	summary := rec.Detail.TaskSummary
	m.wg.Add(1)
	m.mu.Unlock()

	for _, rem := range pruned {
		m.store.RemoveLog(rem.ID)
		m.emitRemoved(rem.ID, rem.TokenID, rem.Cwd)
	}
	m.emitUpsert(summary)
	go m.executeTask(rec.Detail.ID, ownerTokenID, norm)
	return proto.TaskCreateResult{Task: summary}, nil
}

func (m *Manager) checkCreatePreconditionsLocked(ownerTokenID string, norm proto.TaskCreateParams, fp string) (proto.TaskSummary, bool, error) {
	if m.closing {
		return proto.TaskSummary{}, false, errors.New("daemon is shutting down")
	}
	if norm.IdempotencyKey != "" {
		legacyFP := computeLegacyTaskFingerprint(norm)
		if existing, match, found := m.findByIdempotencyLocked(ownerTokenID, norm.IdempotencyKey, norm.Agent, norm.Backend, fp, legacyFP); found {
			if !match {
				return proto.TaskSummary{}, false, fmt.Errorf("%w: idempotencyKey %q already used with different task parameters", ErrConflict, norm.IdempotencyKey)
			}
			return existing, true, nil
		}
	}
	if m.activeInFlightLocked() >= MaxActiveTasks {
		return proto.TaskSummary{}, false, fmt.Errorf("%w: max %d concurrent tasks reached", ErrLimitExceeded, MaxActiveTasks)
	}
	if norm.Agent == "tea" && norm.SessionID != "" && m.hasActiveTeaTaskLocked(norm.SessionID) {
		return proto.TaskSummary{}, false, fmt.Errorf("%w: tea session %s already has an active async task", ErrConflict, norm.SessionID)
	}
	return proto.TaskSummary{}, false, nil
}

func (m *Manager) prepareCreate(req proto.TaskCreateParams) (proto.TaskCreateParams, string, error) {
	req.Prompt = strings.TrimSpace(req.Prompt)
	req.Cwd = strings.TrimSpace(req.Cwd)
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.Model = strings.TrimSpace(req.Model)
	req.Name = strings.TrimSpace(req.Name)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	backend, err := normalizeRequestedBackend(req.Backend)
	if err != nil {
		return proto.TaskCreateParams{}, "", err
	}
	req.Backend = backend
	if err := validateCreateFields(req); err != nil {
		return proto.TaskCreateParams{}, "", err
	}
	req.TimeoutSec = normalizeTaskTimeoutSec(req.TimeoutSec)
	agentName, resolvedBackend, protocol, err := m.resolveAgentForTask(req)
	if err != nil {
		return proto.TaskCreateParams{}, "", err
	}
	req.Agent, req.Backend = agentName, resolvedBackend
	if err := m.normalizeTeaCreateParams(&req); err != nil {
		return proto.TaskCreateParams{}, "", err
	}
	return req, protocol, nil
}

func (m *Manager) normalizeTeaCreateParams(req *proto.TaskCreateParams) error {
	if req.Agent != "tea" {
		return nil
	}
	req.SessionID = normalizeTeaSessionID(req.SessionID)
	if req.SessionID != "" && (req.Cwd != "" || req.Name != "") {
		return fmt.Errorf("%w: sessionId cannot be combined with cwd or name for tea", ErrInvalidParams)
	}
	if req.SessionID != "" && req.Cwd == "" && m.teaHost != nil {
		req.Cwd = strings.TrimSpace(m.teaHost.SessionCwd(req.SessionID))
	}
	return nil
}

func validateCreateFields(req proto.TaskCreateParams) error {
	if err := agents.ValidateRequest(proto.AgentAskParams{
		Agent:     req.Agent,
		Prompt:    req.Prompt,
		Cwd:       req.Cwd,
		SessionID: req.SessionID,
		Model:     req.Model,
	}); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidParams, err)
	}
	if err := validateTaskName(req.Name); err != nil {
		return err
	}
	if len(req.IdempotencyKey) > 128 || strings.ContainsAny(req.IdempotencyKey, "\x00\r\n") {
		return fmt.Errorf("%w: invalid idempotencyKey", ErrInvalidParams)
	}
	return nil
}

func normalizeTaskTimeoutSec(raw float64) float64 {
	if raw <= 0 || math.IsNaN(raw) || math.IsInf(raw, 0) {
		return DefaultTaskTimeoutSec
	}
	if raw < MinTaskTimeoutSec {
		return MinTaskTimeoutSec
	}
	if raw > float64(agents.MaxTaskTimeoutSec) {
		return float64(agents.MaxTaskTimeoutSec)
	}
	return raw
}

func computeTaskFingerprint(req proto.TaskCreateParams) string {
	h := sha256.New()
	fields := []string{req.Agent, req.Backend, req.Prompt, req.Cwd, req.SessionID, req.Model, req.Name, fmt.Sprintf("%t", req.Keep)}
	for _, f := range fields {
		_, _ = h.Write([]byte(f))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func newTaskRecord(ownerTokenID string, req proto.TaskCreateParams, protocol, fp string) (*taskRecord, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	nativeSID := ""
	if req.Agent != "tea" {
		nativeSID = req.SessionID
	}
	return &taskRecord{
		Fingerprint: fp,
		Detail: proto.TaskDetail{
			TaskSummary: proto.TaskSummary{
				ID:                "task-" + hex.EncodeToString(b[:]),
				Agent:             req.Agent,
				Backend:           req.Backend,
				Protocol:          protocol,
				Status:            proto.TaskStatusQueued,
				Cwd:               req.Cwd,
				Model:             req.Model,
				SessionID:         req.SessionID,
				NativeSessionID:   nativeSID,
				ApprovalSupported: req.Agent == "tea",
				SessionSupported:  true,
				CancelSupported:   true,
				Keep:              req.Keep,
				TimeoutSec:        req.TimeoutSec,
				TokenID:           ownerTokenID,
				IdempotencyKey:    req.IdempotencyKey,
				CreatedAt:         now,
				UpdatedAt:         now,
			},
		},
	}, nil
}

func (m *Manager) executeTask(taskID, ownerTokenID string, req proto.TaskCreateParams) {
	defer m.wg.Done()
	if req.Agent == "tea" {
		m.runTeaTask(taskID, ownerTokenID, req)
		return
	}
	if req.Backend == proto.TaskBackendHerdr {
		m.runHerdrTask(taskID, ownerTokenID, req)
		return
	}
	m.runAdapterTask(taskID, req)
}

func (m *Manager) runAdapterTask(taskID string, req proto.TaskCreateParams) {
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
	res, err := m.registry.RunWithOptions(runCtx, proto.AgentAskParams{
		Agent:      req.Agent,
		Prompt:     req.Prompt,
		Cwd:        req.Cwd,
		SessionID:  req.SessionID,
		Model:      req.Model,
		TimeoutSec: req.TimeoutSec,
	}, agents.RunOptions{
		MaxTimeoutSec: agents.MaxTaskTimeoutSec,
		OnOutput: func(stream string, chunk []byte) {
			m.appendTaskLog(taskID, formatLogChunk(stream, chunk))
		},
	})
	m.finishAdapterTask(taskID, res, err)
}

func (m *Manager) finishAdapterTask(taskID string, res proto.AgentAskResult, runErr error) {
	m.mu.Lock()
	rec := m.tasks[taskID]
	if rec == nil || proto.IsTerminalTaskStatus(rec.Detail.Status) {
		m.mu.Unlock()
		return
	}
	userCanceled := m.userCanceled[taskID]
	closing := m.closing
	now := time.Now().UTC().Format(time.RFC3339)
	applyAdapterOutcome(&rec.Detail, res, runErr, userCanceled, closing, now)
	_ = m.saveLocked()
	summary := rec.Detail.TaskSummary
	m.notifyWaitersLocked(taskID)
	m.mu.Unlock()
	m.emitUpsert(summary)
}
