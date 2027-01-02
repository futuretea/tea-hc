package tasks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/futuretea/tea-hc/internal/daemon/agents"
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
		d.NativeSessionID = res.SessionID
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

func normalizeRequestedBackend(raw string) (string, error) {
	b := strings.ToLower(strings.TrimSpace(raw))
	switch b {
	case "", proto.TaskBackendAuto, proto.TaskBackendHerdr, proto.TaskBackendCLIJSON, proto.TaskBackendACP:
		return b, nil
	default:
		return "", fmt.Errorf("%w: unsupported backend %q (supported: auto, herdr, cli-json)", ErrInvalidParams, raw)
	}
}

func validateTaskName(raw string) error {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil
	}
	if strings.HasPrefix(v, "-") || strings.ContainsAny(v, "\x00\r\n") {
		return fmt.Errorf("%w: invalid name", ErrInvalidParams)
	}
	return nil
}

func resolveBackendForAgent(agent, reqBackend, adapterProtocol string, herdrReady bool, promptLen int) (string, string, error) {
	if agent == "tea" {
		return resolveFixedBackend(reqBackend, proto.TaskBackendHerdr, "hc-bridge", "tea")
	}
	if strings.HasPrefix(agent, "acp:") || adapterProtocol == "acp" {
		return resolveFixedBackend(reqBackend, proto.TaskBackendACP, "acp", agent)
	}
	if reqBackend == proto.TaskBackendHerdr {
		return resolveHerdrBackendForCLI(agent, herdrReady, promptLen)
	}
	return resolveFixedBackend(reqBackend, proto.TaskBackendCLIJSON, adapterProtocol, agent)
}

func resolveFixedBackend(reqBackend, allowedBackend, protocol, agent string) (string, string, error) {
	if reqBackend != "" && reqBackend != proto.TaskBackendAuto && reqBackend != allowedBackend {
		return "", "", fmt.Errorf("%w: %s only supports backend=%s", ErrInvalidParams, agent, allowedBackend)
	}
	return allowedBackend, protocol, nil
}

func resolveHerdrBackendForCLI(agent string, herdrReady bool, promptLen int) (string, string, error) {
	if agent != "agy" {
		return "", "", fmt.Errorf("%w: backend=herdr is not yet supported for %s (supported: tea, agy); use backend=cli-json", ErrInvalidParams, agent)
	}
	if !herdrReady {
		return "", "", fmt.Errorf("%w: herdr (hc) is not connected on host", agents.ErrAgentUnavailable)
	}
	if promptLen > maxHerdrArgvPromptBytes {
		return "", "", fmt.Errorf("%w: prompt exceeds %d-byte CLI argv limit for agy", ErrInvalidParams, maxHerdrArgvPromptBytes)
	}
	return proto.TaskBackendHerdr, protocolHCOSC7501, nil
}

func (m *Manager) herdrReady() bool {
	return m.herdrHost != nil && m.herdrHost.HerdrAvailable()
}

func (m *Manager) resolveAgentForTask(req proto.TaskCreateParams) (string, string, string, error) {
	raw := strings.ToLower(strings.TrimSpace(req.Agent))
	if raw == "" || raw == "auto" {
		return m.resolveAutoAgentForTask(req)
	}
	if raw == "tea" {
		if m.teaHost == nil || !m.teaHost.TeaAvailable() {
			return "", "", "", fmt.Errorf("%w: tea is not available on host", agents.ErrAgentUnavailable)
		}
		b, p, err := resolveBackendForAgent("tea", req.Backend, "hc-bridge", m.herdrReady(), len(req.Prompt))
		return "tea", b, p, err
	}
	if m.registry == nil {
		return "", "", "", fmt.Errorf("%w: agent registry unavailable", agents.ErrAgentUnavailable)
	}
	adapter, resolved, err := m.registry.Resolve(raw)
	if err != nil {
		return "", "", "", err
	}
	if !adapter.Available() {
		return "", "", "", fmt.Errorf("%w: %s is not installed in host PATH", agents.ErrAgentUnavailable, adapter.Name())
	}
	b, p, err := resolveBackendForAgent(resolved, req.Backend, adapter.Protocol(), m.herdrReady(), len(req.Prompt))
	return resolved, b, p, err
}

func allowsTeaAuto(backend string) bool {
	return backend == "" || backend == proto.TaskBackendAuto || backend == proto.TaskBackendHerdr
}

func (m *Manager) resolveAutoAgentForTask(req proto.TaskCreateParams) (string, string, string, error) {
	if req.SessionID != "" {
		return m.resolveAutoSessionTarget(req)
	}
	if req.Backend == proto.TaskBackendACP {
		return "", "", "", fmt.Errorf("%w: agent is required for backend=acp (e.g. agent=\"acp:codex\")", ErrInvalidParams)
	}
	if allowsTeaAuto(req.Backend) && m.teaHost != nil && m.teaHost.TeaAvailable() {
		return "tea", proto.TaskBackendHerdr, "hc-bridge", nil
	}
	if req.Backend == proto.TaskBackendHerdr {
		return m.resolveAutoHerdrAgent(req)
	}
	if m.registry == nil {
		return "", "", "", fmt.Errorf("%w: no coding agent available", agents.ErrAgentUnavailable)
	}
	adapter, resolved, err := m.registry.Resolve("auto")
	if err != nil {
		return "", "", "", err
	}
	b, p, err := resolveBackendForAgent(resolved, req.Backend, adapter.Protocol(), m.herdrReady(), len(req.Prompt))
	return resolved, b, p, err
}

func (m *Manager) resolveAutoSessionTarget(req proto.TaskCreateParams) (string, string, string, error) {
	if strings.HasPrefix(req.SessionID, "hc:") || strings.HasPrefix(req.SessionID, "tea:") {
		return m.resolveAgentForTask(proto.TaskCreateParams{Agent: "tea", Backend: req.Backend, Prompt: req.Prompt})
	}
	return "", "", "", fmt.Errorf("%w: agent is required when resuming a non-tea sessionId", ErrInvalidParams)
}

func computeLegacyTaskFingerprint(req proto.TaskCreateParams) string {
	h := sha256.New()
	fields := []string{req.Agent, req.Prompt, req.Cwd, req.SessionID, req.Model, req.Name, fmt.Sprintf("%t", req.Keep)}
	for _, f := range fields {
		_, _ = h.Write([]byte(f))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func defaultLegacyBackendForAgent(agent string) string {
	if agent == "tea" {
		return proto.TaskBackendHerdr
	}
	if strings.HasPrefix(agent, "acp:") {
		return proto.TaskBackendACP
	}
	return proto.TaskBackendCLIJSON
}

func (m *Manager) resolveAutoHerdrAgent(req proto.TaskCreateParams) (string, string, string, error) {
	if m.registry != nil && m.herdrReady() {
		if adapter, resolved, err := m.registry.Resolve("agy"); err == nil && adapter.Available() {
			b, p, rerr := resolveBackendForAgent(resolved, proto.TaskBackendHerdr, adapter.Protocol(), true, len(req.Prompt))
			return resolved, b, p, rerr
		}
	}
	return "", "", "", fmt.Errorf("%w: no Herdr-capable coding agent available (requires hc + tea or agy)", agents.ErrAgentUnavailable)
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
