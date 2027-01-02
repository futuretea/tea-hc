package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-hc/internal/proto"
)

func (d *Daemon) rpcAgentAsk(ctx context.Context, _ *clientSession, params json.RawMessage) (any, func(bool), *proto.RPCError) {
	var p proto.AgentAskParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
	}
	runCtx := ctx
	if p.TimeoutSec > 0 && !math.IsNaN(p.TimeoutSec) && !math.IsInf(p.TimeoutSec, 0) {
		maxSec := float64(maxBlockingRPCTimeout-blockingRPCGraceBuffer) / float64(time.Second)
		sec := min(p.TimeoutSec, maxSec)
		p.TimeoutSec = sec
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(sec*float64(time.Second)))
		defer cancel()
	} else {
		p.TimeoutSec = 0
	}
	res, err := d.agents.Run(runCtx, p)
	if err != nil {
		switch {
		case errors.Is(err, agents.ErrInvalidRequest), errors.Is(err, agents.ErrUnknownAgent):
			return nil, nil, &proto.RPCError{Code: "invalid_params", Message: err.Error()}
		case errors.Is(err, agents.ErrAgentUnavailable):
			return nil, nil, &proto.RPCError{Code: "agent_unavailable", Message: err.Error()}
		default:
			return nil, nil, &proto.RPCError{Code: "agent_error", Message: err.Error()}
		}
	}
	return res, nil, nil
}

func buildAuditEntry(cs *clientSession, method string, params json.RawMessage, rpcErr *proto.RPCError, elapsed time.Duration) audit.Entry {
	entry := audit.Entry{
		ClientID:   cs.id,
		TokenID:    cs.policy.TokenID,
		Role:       cs.policy.Role,
		Method:     method,
		SessionID:  extractField(params, "sessionId"),
		Path:       extractField(params, "path"),
		Cwd:        extractField(params, "cwd"),
		Command:    extractRedactedCommand(method, params),
		OK:         rpcErr == nil,
		DurationMs: elapsed.Milliseconds(),
	}
	if rpcErr != nil {
		entry.ErrorCode = rpcErr.Code
	}
	return entry
}

func extractRedactedCommand(method string, params json.RawMessage) string {
	if method == "agent.ask" {
		agent := strings.TrimSpace(extractField(params, "agent"))
		if agent == "" {
			agent = "auto"
		}
		return "agent:" + agent
	}
	if method != "host.exec" && method != "session.create" {
		return ""
	}
	var p struct {
		Argv []string `json:"argv"`
		Line string   `json:"line"`
		Kind string   `json:"kind"`
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	if len(p.Argv) > 0 && strings.TrimSpace(p.Argv[0]) != "" {
		return filepath.Base(strings.TrimSpace(p.Argv[0]))
	}
	if strings.TrimSpace(p.Line) != "" {
		return "shell-line"
	}
	return strings.TrimSpace(p.Kind)
}
