package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

const (
	defaultRPCTimeout       = 15 * time.Second
	maxBlockingRPCTimeout   = 300 * time.Second
	blockingRPCGraceBuffer  = 5 * time.Second
	maxReadOutputBytes      = 1024 * 1024
	maxReadJSONBytes        = 1792 * 1024 // leaves 256 KiB headroom inside 2 MiB e2e.MaxFramePayload
	maxExecRawOutputBytes   = 960 * 1024
	maxExecInputBase64Bytes = 1024 * 1024
)

func rpcTimeoutFor(method string, params json.RawMessage) time.Duration {
	switch method {
	case "terminal.wait":
		var p proto.TerminalWaitParams
		_ = json.Unmarshal(params, &p)
		return clampBlockingTimeout(p.TimeoutSec, 180)
	case "terminal.send":
		var p proto.TerminalSendParams
		_ = json.Unmarshal(params, &p)
		if !p.Wait {
			return defaultRPCTimeout
		}
		return clampBlockingTimeout(p.TimeoutSec, 180)
	case "terminal.interrupt":
		var p proto.TerminalInterruptParams
		_ = json.Unmarshal(params, &p)
		return clampBlockingTimeout(p.TimeoutSec, 10)
	case "host.exec":
		var p proto.HostExecParams
		_ = json.Unmarshal(params, &p)
		return clampBlockingTimeout(p.TimeoutSec, 60)
	case "agent.ask":
		var p proto.AgentAskParams
		_ = json.Unmarshal(params, &p)
		return clampBlockingTimeout(p.TimeoutSec, 180)
	case "task.wait":
		var p proto.TaskWaitParams
		_ = json.Unmarshal(params, &p)
		return clampBlockingTimeout(p.TimeoutSec, 60)
	default:
		return defaultRPCTimeout
	}
}

func clampBlockingTimeout(requestedSec, fallbackSec float64) time.Duration {
	sec := requestedSec
	if sec <= 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		sec = fallbackSec
	}
	d := time.Duration(sec*float64(time.Second)) + blockingRPCGraceBuffer
	if d < defaultRPCTimeout {
		d = defaultRPCTimeout
	}
	if d > maxBlockingRPCTimeout {
		d = maxBlockingRPCTimeout
	}
	return d
}

func hcCallRPCError(err error) *proto.RPCError {
	if errors.Is(err, context.DeadlineExceeded) {
		return &proto.RPCError{Code: "timeout", Message: "remote operation timed out"}
	}
	return &proto.RPCError{Code: "hc_error", Message: err.Error()}
}

func resolveHCTerminalAddr(sessionID string) (string, *proto.RPCError) {
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return "", &proto.RPCError{Code: "invalid_params", Message: "sessionId required"}
	}
	if strings.HasPrefix(id, "tea:") {
		return "", &proto.RPCError{Code: "unsupported", Message: "standalone tea session has no hc terminal"}
	}
	addr := strings.TrimPrefix(id, "hc:")
	if addr == "" {
		return "", &proto.RPCError{Code: "invalid_params", Message: "hc terminal address required"}
	}
	return addr, nil
}

func optPositiveTimeout(sec float64) *float64 {
	if sec <= 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return nil
	}
	maxSec := float64(maxBlockingRPCTimeout-blockingRPCGraceBuffer) / float64(time.Second)
	if sec > maxSec {
		sec = maxSec
	}
	v := sec
	return &v
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func toProtoWaitResult(w hcclient.WaitResult) proto.TerminalWaitResult {
	return proto.TerminalWaitResult{
		Terminal: w.Terminal,
		Ended:    w.Ended,
		ExitCode: w.ExitCode,
		Signal:   w.Signal,
		Reason:   w.Reason,
		Status:   derefStr(w.Status),
		Turn:     w.Turn,
	}
}

func truncateUTF8Tail(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:], true
}

func fitReadResultJSON(res proto.TerminalReadResult, maxJSON int) proto.TerminalReadResult {
	text, truncated := truncateUTF8Tail(res.Text, maxReadOutputBytes)
	res.Text = text
	if truncated {
		res.Truncated = true
		res.Complete = false
	}
	raw, err := json.Marshal(res)
	if err == nil && len(raw) <= maxJSON {
		return res
	}
	// Shrink UTF-8 tail by binary search when JSON escaping (\n, \u001b, <, >, &) expands payload.
	lo, hi := 0, len(res.Text)
	best := ""
	for lo <= hi {
		mid := (lo + hi) / 2
		cand := res
		cand.Text, _ = truncateUTF8Tail(res.Text, mid)
		cand.Truncated = true
		cand.Complete = false
		if b, merr := json.Marshal(cand); merr == nil && len(b) <= maxJSON {
			best = cand.Text
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	res.Text = best
	res.Truncated = true
	res.Complete = false
	return res
}

func truncateBase64Pair(stdoutB64, stderrB64 string, maxCombinedRaw int) (string, string, bool, error) {
	outBytes, err := base64.StdEncoding.DecodeString(stdoutB64)
	if err != nil {
		return "", "", false, err
	}
	errBytes, err := base64.StdEncoding.DecodeString(stderrB64)
	if err != nil {
		return "", "", false, err
	}
	if len(outBytes)+len(errBytes) <= maxCombinedRaw {
		return stdoutB64, stderrB64, false, nil
	}
	errCap := min(len(errBytes), maxCombinedRaw/4)
	outCap := maxCombinedRaw - errCap
	if len(outBytes) < outCap {
		outCap = len(outBytes)
		errCap = min(len(errBytes), maxCombinedRaw-outCap)
	}
	return base64.StdEncoding.EncodeToString(outBytes[:outCap]),
		base64.StdEncoding.EncodeToString(errBytes[:errCap]),
		true, nil
}

func (d *Daemon) rpcTerminalRead(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TerminalReadParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	if p.Lines < 0 {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "lines must be >= 0"}
	}
	addr, rpcErr := resolveHCTerminalAddr(p.SessionID)
	if rpcErr != nil {
		return nil, nil, rpcErr
	}
	res, err := d.hc.ReadTerminal(ctx, hcclient.ReadParams{Terminal: addr, Lines: p.Lines})
	if err != nil {
		return nil, nil, hcCallRPCError(err)
	}
	out := fitReadResultJSON(proto.TerminalReadResult{
		Text:     res.Text,
		Complete: res.Complete,
		How:      res.How,
		Why:      derefStr(res.Why),
	}, maxReadJSONBytes)
	return out, nil, nil
}

func (d *Daemon) rpcTerminalSend(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TerminalSendParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	addr, rpcErr := resolveHCTerminalAddr(p.SessionID)
	if rpcErr != nil {
		return nil, nil, rpcErr
	}
	if p.Text == "" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "text required"}
	}
	if p.If != "" && p.If != "idle" && p.If != "working" {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "if must be idle or working"}
	}
	res, err := d.hc.SendTerminal(ctx, hcclient.SendParams{
		Terminal: addr,
		Text:     p.Text,
		Force:    p.Force,
		If:       p.If,
		Wait:     p.Wait,
		Timeout:  optPositiveTimeout(p.TimeoutSec),
	})
	if err != nil {
		return nil, nil, hcCallRPCError(err)
	}
	out := proto.TerminalSendResult{
		Started: res.Started,
		Status:  derefStr(res.Status),
		Turn:    res.Turn,
	}
	if res.Wait != nil {
		w := toProtoWaitResult(*res.Wait)
		out.Wait = &w
	}
	return out, nil, nil
}

func (d *Daemon) rpcTerminalKeys(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TerminalKeysParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	addr, rpcErr := resolveHCTerminalAddr(p.SessionID)
	if rpcErr != nil {
		return nil, nil, rpcErr
	}
	if len(p.Keys) == 0 {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: "keys required"}
	}
	res, err := d.hc.KeysTerminal(ctx, hcclient.KeysParams{Terminal: addr, Keys: p.Keys})
	if err != nil {
		return nil, nil, hcCallRPCError(err)
	}
	return proto.TerminalKeysResult{Status: derefStr(res.Status), Turn: res.Turn}, nil, nil
}

func (d *Daemon) rpcTerminalInterrupt(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TerminalInterruptParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	addr, rpcErr := resolveHCTerminalAddr(p.SessionID)
	if rpcErr != nil {
		return nil, nil, rpcErr
	}
	res, err := d.hc.InterruptTerminal(ctx, hcclient.InterruptParams{
		Terminal: addr,
		Timeout:  optPositiveTimeout(p.TimeoutSec),
	})
	if err != nil {
		return nil, nil, hcCallRPCError(err)
	}
	return proto.TerminalInterruptResult{Key: res.Key, Outcome: res.Outcome}, nil, nil
}

func (d *Daemon) rpcTerminalWait(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.TerminalWaitParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	addr, rpcErr := resolveHCTerminalAddr(p.SessionID)
	if rpcErr != nil {
		return nil, nil, rpcErr
	}
	res, err := d.hc.WaitTerminal(ctx, hcclient.WaitParams{
		Terminal: addr,
		Output:   p.Output,
		Timeout:  optPositiveTimeout(p.TimeoutSec),
	})
	if err != nil {
		return nil, nil, hcCallRPCError(err)
	}
	return toProtoWaitResult(res), nil, nil
}

func (d *Daemon) rpcHostExec(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	if d.opts.DisableExec {
		return nil, nil, &proto.RPCError{Code: "disabled", Message: "host.exec is disabled by daemon --disable-exec"}
	}
	var p proto.HostExecParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	line, rpcErr := validateHostExecParams(p)
	if rpcErr != nil {
		return nil, nil, rpcErr
	}
	res, err := d.hc.Exec(ctx, hcclient.ExecParams{
		Argv:    p.Argv,
		Line:    line,
		Cwd:     strings.TrimSpace(p.Cwd),
		Env:     p.Env,
		Input:   p.InputBase64,
		Timeout: optPositiveTimeout(p.TimeoutSec),
	})
	if err != nil {
		return nil, nil, hcCallRPCError(err)
	}
	outB64, errB64, clipped, err := truncateBase64Pair(res.Stdout, res.Stderr, maxExecRawOutputBytes)
	if err != nil {
		return nil, nil, &proto.RPCError{Code: "hc_error", Message: "invalid base64 output from hc"}
	}
	return proto.HostExecResult{
		ExitCode:     res.Code,
		Signal:       res.Signal,
		Ms:           res.Ms,
		StdoutBase64: outB64,
		StderrBase64: errB64,
		TimedOut:     res.TimedOut,
		Truncated:    res.Truncated || clipped,
	}, nil, nil
}

func validateHostExecParams(p proto.HostExecParams) (string, *proto.RPCError) {
	line := strings.TrimSpace(p.Line)
	if len(p.Argv) == 0 && line == "" {
		return "", &proto.RPCError{Code: "invalid_params", Message: "argv or line required"}
	}
	if len(p.Argv) > 0 && line != "" {
		return "", &proto.RPCError{Code: "invalid_params", Message: "argv and line are mutually exclusive"}
	}
	if len(p.InputBase64) > maxExecInputBase64Bytes {
		return "", &proto.RPCError{Code: "invalid_params", Message: "inputBase64 exceeds 1 MiB limit"}
	}
	if p.InputBase64 != "" {
		if _, err := base64.StdEncoding.DecodeString(p.InputBase64); err != nil {
			return "", &proto.RPCError{Code: "invalid_params", Message: "invalid inputBase64"}
		}
	}
	return line, nil
}
