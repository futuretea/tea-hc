package tasks

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/proto"
)

const (
	maxTaskReplyBytes          = 256 * 1024
	maxTaskErrorBytes          = 4 * 1024
	maxPendingInteractionBytes = 64 * 1024
)

func truncateUTF8Prefix(s string, maxBytes int, suffix string) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

func canAccessRecord(rec *taskRecord, scope AccessScope) bool {
	if rec == nil {
		return false
	}
	if scope.Role == "agent" && rec.Detail.TokenID != scope.TokenID {
		return false
	}
	if len(scope.AllowedRoots) > 0 {
		if strings.TrimSpace(rec.Detail.Cwd) == "" {
			return false
		}
		if _, err := fileops.ResolvePath(rec.Detail.Cwd, scope.AllowedRoots); err != nil {
			return false
		}
	}
	return true
}

func cloneTaskDetail(d proto.TaskDetail) proto.TaskDetail {
	if len(d.PendingInteraction) > 0 {
		d.PendingInteraction = append(json.RawMessage(nil), d.PendingInteraction...)
	}
	return d
}

func formatLogChunk(stream string, chunk []byte) []byte {
	if stream == "stderr" {
		return append([]byte("[stderr] "), chunk...)
	}
	return chunk
}

func parseTaskTime(primary, fallback string) time.Time {
	if t, err := time.Parse(time.RFC3339, primary); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, fallback); err == nil {
		return t
	}
	return time.Time{}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func applyAdapterOutcome(d *proto.TaskDetail, res proto.AgentAskResult, runErr error, userCanceled, closing bool, now string) {
	d.UpdatedAt = now
	d.FinishedAt = now
	if res.SessionID != "" {
		d.SessionID = res.SessionID
	}
	d.ExitCode = res.ExitCode
	d.Reply = res.Reply
	d.PendingDetail = res.PendingDetail
	if userCanceled {
		d.Status = proto.TaskStatusCanceled
		d.Error = "task canceled"
		return
	}
	if closing {
		d.Status = proto.TaskStatusInterrupted
		d.Error = "daemon shut down while task was in progress"
		return
	}
	if runErr != nil {
		d.Status = proto.TaskStatusFailed
		d.Error = runErr.Error()
		return
	}
	d.Status, d.Error = mapAgentAskStatus(res)
}

func mapAgentAskStatus(res proto.AgentAskResult) (string, string) {
	switch res.Status {
	case "settled":
		if strings.TrimSpace(res.Reply) == "" {
			return proto.TaskStatusFailed, "agent returned empty reply"
		}
		return proto.TaskStatusSucceeded, ""
	case "pending_interaction":
		return proto.TaskStatusPendingInteraction, res.Error
	case "timed_out":
		return proto.TaskStatusTimedOut, firstNonEmpty(res.Error, "agent task timed out")
	case "canceled":
		return proto.TaskStatusCanceled, firstNonEmpty(res.Error, "agent task canceled")
	default:
		return proto.TaskStatusFailed, firstNonEmpty(res.Error, "agent task failed")
	}
}
