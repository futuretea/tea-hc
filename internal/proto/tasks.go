package proto

import "encoding/json"

// Unified task lifecycle states across all coding agent adapters.
const (
	TaskStatusQueued             = "queued"
	TaskStatusRunning            = "running"
	TaskStatusPendingInteraction = "pending_interaction"
	TaskStatusSucceeded          = "succeeded"
	TaskStatusFailed             = "failed"
	TaskStatusCanceled           = "canceled"
	TaskStatusTimedOut           = "timed_out"
	TaskStatusInterrupted        = "interrupted"
)

// Explicit execution backends distinguishing where a task runs from its signaling protocol.
const (
	TaskBackendAuto    = "auto"
	TaskBackendHerdr   = "herdr"
	TaskBackendCLIJSON = "cli-json"
	TaskBackendACP     = "acp"
)

// IsTerminalTaskStatus reports whether a task state is final.
func IsTerminalTaskStatus(status string) bool {
	switch status {
	case TaskStatusSucceeded, TaskStatusFailed, TaskStatusCanceled, TaskStatusTimedOut, TaskStatusInterrupted:
		return true
	default:
		return false
	}
}

// IsActiveTaskStatus reports whether a task is still in progress or awaiting approval.
func IsActiveTaskStatus(status string) bool {
	return status == TaskStatusQueued || status == TaskStatusRunning || status == TaskStatusPendingInteraction
}

// TaskSummary is the redacted metadata projection returned by task.list, task.status, and task.upsert events.
type TaskSummary struct {
	ID                string  `json:"id"`
	Agent             string  `json:"agent"`
	Backend           string  `json:"backend,omitempty"`
	Protocol          string  `json:"protocol,omitempty"`
	Status            string  `json:"status"`
	Cwd               string  `json:"cwd,omitempty"`
	Model             string  `json:"model,omitempty"`
	SessionID         string  `json:"sessionId,omitempty"`
	NativeSessionID   string  `json:"nativeSessionId,omitempty"`
	HCTerminalID      string  `json:"hcTerminalId,omitempty"`
	TeaSessionID      string  `json:"teaSessionId,omitempty"`
	PendingRequestID  string  `json:"pendingRequestId,omitempty"`
	PendingDetail     string  `json:"pendingDetail,omitempty"`
	ApprovalSupported bool    `json:"approvalSupported"`
	SessionSupported  bool    `json:"sessionSupported"`
	CancelSupported   bool    `json:"cancelSupported"`
	Keep              bool    `json:"keep,omitempty"`
	TimeoutSec        float64 `json:"timeoutSec"`
	ExitCode          int     `json:"exitCode,omitempty"`
	Error             string  `json:"error,omitempty"`
	TokenID           string  `json:"tokenId,omitempty"`
	IdempotencyKey    string  `json:"idempotencyKey,omitempty"`
	CreatedAt         string  `json:"createdAt"`
	StartedAt         string  `json:"startedAt,omitempty"`
	UpdatedAt         string  `json:"updatedAt"`
	FinishedAt        string  `json:"finishedAt,omitempty"`
	LogBytes          int64   `json:"logBytes"`
}

// TaskDetail extends TaskSummary with the final reply and any pending interaction payload.
type TaskDetail struct {
	TaskSummary
	Reply              string          `json:"reply,omitempty"`
	PendingInteraction json.RawMessage `json:"pendingInteraction,omitempty"`
}

// TaskCreateParams submits a persistent asynchronous coding-agent task to the host daemon.
type TaskCreateParams struct {
	Agent          string  `json:"agent,omitempty"`
	Backend        string  `json:"backend,omitempty"`
	Prompt         string  `json:"prompt"`
	Cwd            string  `json:"cwd,omitempty"`
	SessionID      string  `json:"sessionId,omitempty"`
	Model          string  `json:"model,omitempty"`
	Name           string  `json:"name,omitempty"`
	Keep           bool    `json:"keep,omitempty"`
	TimeoutSec     float64 `json:"timeoutSec,omitempty"`
	IdempotencyKey string  `json:"idempotencyKey,omitempty"`
}

// TaskCreateResult returns the created (or idempotently matched) task summary.
type TaskCreateResult struct {
	Task         TaskSummary `json:"task"`
	Deduplicated bool        `json:"deduplicated,omitempty"`
}

// TaskListParams filters tasks returned by task.list.
type TaskListParams struct {
	All    bool   `json:"all,omitempty"`
	Status string `json:"status,omitempty"`
	Agent  string `json:"agent,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// TaskListResult wraps task summaries from task.list.
type TaskListResult struct {
	Tasks []TaskSummary `json:"tasks"`
}

// TaskIDParams addresses a single task by ID.
type TaskIDParams struct {
	TaskID string `json:"taskId"`
}

// TaskLogsParams requests a byte-offset slice or trailing lines of a task's scrubbed log.
type TaskLogsParams struct {
	TaskID    string `json:"taskId"`
	Offset    int64  `json:"offset,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	TailLines int    `json:"tailLines,omitempty"`
}

// TaskLogsResult returns a bounded UTF-8 slice of a task's persisted log output.
type TaskLogsResult struct {
	TaskID     string `json:"taskId"`
	Content    string `json:"content"`
	Offset     int64  `json:"offset"`
	NextOffset int64  `json:"nextOffset"`
	Size       int64  `json:"size"`
	EOF        bool   `json:"eof"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// TaskWaitParams blocks up to TimeoutSec until a task reaches a terminal or pending_interaction state.
type TaskWaitParams struct {
	TaskID     string  `json:"taskId"`
	TimeoutSec float64 `json:"timeoutSec,omitempty"`
}

// TaskWaitResult reports the current task detail when task.wait returns.
type TaskWaitResult struct {
	Task     TaskDetail `json:"task"`
	Done     bool       `json:"done"`
	TimedOut bool       `json:"timedOut,omitempty"`
}

// TaskPruneParams removes old terminal tasks and their persisted log files.
type TaskPruneParams struct {
	OlderThanSec int64 `json:"olderThanSec,omitempty"`
	KeepRecent   int   `json:"keepRecent,omitempty"`
}

// TaskPruneResult reports how many terminal tasks were pruned.
type TaskPruneResult struct {
	Removed   int `json:"removed"`
	Remaining int `json:"remaining"`
}
