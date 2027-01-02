package agents

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/futuretea/tea-hc/internal/proto"
)

const (
	maxCapturedBytes   = 1024 * 1024
	maxReplyBytes      = 256 * 1024
	maxErrorBytes      = 4 * 1024
	maxArgvPromptBytes = 96 * 1024
	maxAdapterTimeout  = 295
	MaxTaskTimeoutSec  = 21600 // 6 hours for persistent async tasks
	cmdWaitDelay       = 3 * time.Second
)

// RunOptions customizes execution for long-running async tasks.
type RunOptions struct {
	MaxTimeoutSec int
	OnOutput      func(stream string, chunk []byte)
}

// StreamingAdapter is implemented by adapters that support custom timeout caps and live output callbacks.
type StreamingAdapter interface {
	RunWithOptions(ctx context.Context, req proto.AgentAskParams, opts RunOptions) (proto.AgentAskResult, error)
}

var (
	ErrUnknownAgent     = errors.New("unknown agent")
	ErrAgentUnavailable = errors.New("agent binary not found on host")
	ErrInvalidRequest   = errors.New("invalid agent request")
)

// Adapter executes a structured non-interactive turn against one coding agent backend.
type Adapter interface {
	Name() string
	Protocol() string
	SupportsSession() bool
	SupportsApproval() bool
	Available() bool
	Run(ctx context.Context, req proto.AgentAskParams) (proto.AgentAskResult, error)
}

// Registry holds ordered coding-agent adapters available to the host daemon.
type Registry struct {
	mu       sync.RWMutex
	order    []string
	adapters map[string]Adapter
}

// NewRegistry builds an empty adapter registry and registers any supplied adapters.
func NewRegistry(adapters ...Adapter) *Registry {
	r := &Registry{adapters: make(map[string]Adapter)}
	for _, a := range adapters {
		r.Register(a)
	}
	return r
}

// DefaultRegistry registers built-in adapters for tea, codex, kimi, agy, claude, and acpx.
func DefaultRegistry(teaBinary string) *Registry {
	if strings.TrimSpace(teaBinary) == "" {
		teaBinary = "tea"
	}
	return NewRegistry(
		newTeaMetaAdapter(teaBinary),
		newCodexAdapter("codex"),
		newKimiAdapter("kimi"),
		newAgyAdapter("agy"),
		newClaudeAdapter("claude"),
		newACPXAdapter("acpx"),
	)
}

// Register adds or replaces an adapter by normalized lowercase name.
func (r *Registry) Register(a Adapter) {
	if a == nil {
		return
	}
	name := normalizeAgentName(a.Name())
	if name == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.adapters[name]; !exists {
		r.order = append(r.order, name)
	}
	r.adapters[name] = a
}

// Capabilities returns the ordered availability summary advertised via host.info.
func (r *Registry) Capabilities() []proto.AgentCapability {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]proto.AgentCapability, 0, len(r.order))
	for _, name := range r.order {
		a := r.adapters[name]
		defBackend, supported := adapterBackends(a.Name(), a.Protocol())
		out = append(out, proto.AgentCapability{
			Name:              a.Name(),
			Available:         a.Available(),
			Protocol:          a.Protocol(),
			DefaultBackend:    defBackend,
			SupportedBackends: supported,
			SupportsSession:   a.SupportsSession(),
			SupportsApproval:  a.SupportsApproval(),
		})
	}
	return out
}

func adapterBackends(name, protocol string) (string, []string) {
	switch name {
	case "tea":
		return proto.TaskBackendHerdr, []string{proto.TaskBackendHerdr}
	case "agy":
		return proto.TaskBackendCLIJSON, []string{proto.TaskBackendCLIJSON, proto.TaskBackendHerdr}
	}
	if protocol == "acp" {
		return proto.TaskBackendACP, []string{proto.TaskBackendACP}
	}
	return proto.TaskBackendCLIJSON, []string{proto.TaskBackendCLIJSON}
}

// SupportedNames returns all registered adapter names in deterministic order.
func (r *Registry) SupportedNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.order...)
}

// Resolve looks up a concrete adapter by name (including acp:<subagent> via acpx).
func (r *Registry) Resolve(rawName string) (Adapter, string, error) {
	name := normalizeAgentName(rawName)
	if name == "" || name == "auto" {
		return r.resolveFirstNonTea()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if a, ok := r.adapters[name]; ok {
		return a, name, nil
	}
	if strings.HasPrefix(name, "acp:") {
		if a, ok := r.adapters["acpx"]; ok {
			return a, name, nil
		}
	}
	return nil, "", fmt.Errorf("%w %q (supported: %s)", ErrUnknownAgent, rawName, strings.Join(r.order, ", "))
}

func (r *Registry) resolveFirstNonTea() (Adapter, string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, name := range r.order {
		if name == "tea" || name == "acpx" {
			continue
		}
		if a := r.adapters[name]; a.Available() {
			return a, name, nil
		}
	}
	return nil, "", fmt.Errorf("%w: no non-interactive coding agent CLI found in PATH", ErrAgentUnavailable)
}

// Run validates req, resolves the adapter, checks availability, and executes the turn.
func (r *Registry) Run(ctx context.Context, req proto.AgentAskParams) (proto.AgentAskResult, error) {
	return r.RunWithOptions(ctx, req, RunOptions{MaxTimeoutSec: maxAdapterTimeout})
}

// RunWithOptions validates req, resolves the adapter, and executes with optional streaming output and timeout cap.
func (r *Registry) RunWithOptions(ctx context.Context, req proto.AgentAskParams, opts RunOptions) (proto.AgentAskResult, error) {
	if err := ValidateRequest(req); err != nil {
		return proto.AgentAskResult{}, err
	}
	adapter, resolvedName, err := r.Resolve(req.Agent)
	if err != nil {
		return proto.AgentAskResult{}, err
	}
	if !adapter.Available() {
		return proto.AgentAskResult{}, fmt.Errorf("%w: %s is not installed in host PATH", ErrAgentUnavailable, adapter.Name())
	}
	req.Agent = resolvedName
	if opts.MaxTimeoutSec <= 0 {
		opts.MaxTimeoutSec = maxAdapterTimeout
	}
	if opts.MaxTimeoutSec > MaxTaskTimeoutSec {
		opts.MaxTimeoutSec = MaxTaskTimeoutSec
	}
	var res proto.AgentAskResult
	if sa, ok := adapter.(StreamingAdapter); ok {
		res, err = sa.RunWithOptions(ctx, req, opts)
	} else {
		res, err = adapter.Run(ctx, req)
	}
	if err != nil {
		return proto.AgentAskResult{}, err
	}
	res.Reply = truncateUTF8Prefix(res.Reply, maxReplyBytes, "\n...[truncated]")
	res.Error = truncateUTF8Prefix(res.Error, maxErrorBytes, "...")
	res.PendingDetail = truncateUTF8Prefix(res.PendingDetail, maxErrorBytes, "...")
	return res, nil
}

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

func clampTimeoutSeconds(raw float64, maxSec int) int {
	if maxSec <= 0 {
		maxSec = maxAdapterTimeout
	}
	if raw <= 0 || math.IsNaN(raw) || math.IsInf(raw, 0) {
		return 0
	}
	if raw >= float64(maxSec) {
		return maxSec
	}
	sec := int(math.Ceil(raw))
	if sec < 1 {
		return 1
	}
	return sec
}

// ValidateRequest rejects empty prompts and flag-like or multiline session/model values.
func ValidateRequest(req proto.AgentAskParams) error {
	if strings.TrimSpace(req.Prompt) == "" {
		return fmt.Errorf("%w: prompt required", ErrInvalidRequest)
	}
	if strings.HasPrefix(strings.TrimSpace(req.Cwd), "-") {
		return fmt.Errorf("%w: cwd must not start with '-'", ErrInvalidRequest)
	}
	if err := validateSafeToken("sessionId", req.SessionID); err != nil {
		return err
	}
	if err := validateSafeToken("model", req.Model); err != nil {
		return err
	}
	return nil
}

func validateSafeToken(field, val string) error {
	v := strings.TrimSpace(val)
	if v == "" {
		return nil
	}
	if strings.HasPrefix(v, "-") {
		return fmt.Errorf("%w: %s must not start with '-'", ErrInvalidRequest, field)
	}
	if strings.ContainsAny(v, "\x00\r\n \t") {
		return fmt.Errorf("%w: %s contains invalid whitespace or control characters", ErrInvalidRequest, field)
	}
	return nil
}

func normalizeAgentName(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

type boundedBuffer struct {
	limit int
	buf   bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

type callbackWriter struct {
	mu     *sync.Mutex
	stream string
	cb     func(stream string, chunk []byte)
}

func (w callbackWriter) Write(p []byte) (int, error) {
	if len(p) > 0 && w.cb != nil {
		cp := make([]byte, len(p))
		copy(cp, p)
		w.mu.Lock()
		w.cb(w.stream, cp)
		w.mu.Unlock()
	}
	return len(p), nil
}

type cmdOutput struct {
	stdout   string
	stderr   string
	exitCode int
	err      error
}

func runBoundedCommand(ctx context.Context, bin string, argv []string, cwd, stdinText string, onOutput func(string, []byte)) cmdOutput {
	cmd := exec.CommandContext(ctx, bin, argv...)
	configureProcGroup(cmd)
	cmd.Cancel = func() error {
		killProcGroup(cmd)
		return nil
	}
	cmd.WaitDelay = cmdWaitDelay
	if strings.TrimSpace(cwd) != "" {
		cmd.Dir = strings.TrimSpace(cwd)
	}
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	} else {
		cmd.Stdin = bytes.NewReader(nil)
	}
	outBuf := &boundedBuffer{limit: maxCapturedBytes}
	errBuf := &boundedBuffer{limit: maxCapturedBytes}
	if onOutput != nil {
		var cbMu sync.Mutex
		cmd.Stdout = io.MultiWriter(outBuf, callbackWriter{mu: &cbMu, stream: "stdout", cb: onOutput})
		cmd.Stderr = io.MultiWriter(errBuf, callbackWriter{mu: &cbMu, stream: "stderr", cb: onOutput})
	} else {
		cmd.Stdout = outBuf
		cmd.Stderr = errBuf
	}

	waitErr := cmd.Run()
	if ctx.Err() != nil {
		return cmdOutput{
			stdout:   outBuf.buf.String(),
			stderr:   errBuf.buf.String(),
			exitCode: -1,
			err:      ctx.Err(),
		}
	}
	exitCode := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}
	return cmdOutput{
		stdout:   outBuf.buf.String(),
		stderr:   errBuf.buf.String(),
		exitCode: exitCode,
		err:      waitErr,
	}
}

func finalizeOutcome(agent, protocol string, out cmdOutput, parsed proto.AgentAskResult) proto.AgentAskResult {
	parsed.Agent = agent
	parsed.Protocol = protocol
	parsed.ApprovalSupported = false
	parsed.ExitCode = out.exitCode
	if out.err != nil {
		return finalizeErrorOutcome(parsed, out)
	}
	if parsed.Status == "" {
		if parsed.Error != "" {
			parsed.Status = "error"
		} else if strings.TrimSpace(parsed.Reply) == "" {
			parsed.Status = "error"
			parsed.Error = firstLineOrFallback(strings.TrimSpace(out.stderr), "agent exited 0 with empty or unrecognized output")
		} else {
			parsed.Status = "settled"
		}
	}
	if parsed.Status == "settled" && strings.TrimSpace(parsed.Reply) == "" {
		parsed.Status = "error"
		parsed.Error = firstLineOrFallback(strings.TrimSpace(out.stderr), "agent reported success with empty reply")
	}
	return parsed
}

func finalizeErrorOutcome(res proto.AgentAskResult, out cmdOutput) proto.AgentAskResult {
	if errors.Is(out.err, context.DeadlineExceeded) {
		res.Status = "timed_out"
		res.Error = "agent timed out before completing turn"
		return res
	}
	if errors.Is(out.err, context.Canceled) {
		res.Status = "canceled"
		res.Error = "agent turn canceled"
		return res
	}
	if res.Status == "pending_interaction" {
		return res
	}
	res.Status = "error"
	if res.Error == "" {
		res.Error = firstLineOrFallback(strings.TrimSpace(out.stderr), out.err.Error())
	}
	return res
}

func firstLineOrFallback(text, fallback string) string {
	if text == "" {
		return fallback
	}
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		text = strings.TrimSpace(text[:idx])
	}
	if len(text) > 300 {
		return text[:300]
	}
	return text
}

var _ io.Writer = (*boundedBuffer)(nil)
