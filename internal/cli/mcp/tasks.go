package mcp

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/agents"
	"github.com/futuretea/tea-hc/internal/proto"
)

func (s *Server) toolAsyncAsk(ctx context.Context, p mcpAskArgs) (string, bool) {
	timeoutSec := p.TimeoutSec
	if timeoutSec <= 0 || math.IsNaN(timeoutSec) || math.IsInf(timeoutSec, 0) {
		timeoutSec = 1800
	}
	if timeoutSec < 1 {
		timeoutSec = 1
	}
	if timeoutSec > float64(agents.MaxTaskTimeoutSec) {
		timeoutSec = float64(agents.MaxTaskTimeoutSec)
	}
	rctx, cancel := context.WithTimeout(ctx, s.rpcTimeout())
	defer cancel()
	raw, err := s.client.Request(rctx, "task.create", proto.TaskCreateParams{
		Agent:          strings.ToLower(strings.TrimSpace(p.Agent)),
		Backend:        strings.ToLower(strings.TrimSpace(p.Backend)),
		Prompt:         p.Prompt,
		Cwd:            strings.TrimSpace(p.Cwd),
		SessionID:      strings.TrimSpace(p.SessionID),
		Model:          strings.TrimSpace(p.Model),
		Name:           strings.TrimSpace(p.Name),
		Keep:           p.Keep,
		TimeoutSec:     timeoutSec,
		IdempotencyKey: strings.TrimSpace(p.IdempotencyKey),
	})
	if err != nil {
		return err.Error(), true
	}
	return strings.TrimSpace(string(raw)), false
}

func (s *Server) toolTaskWait(ctx context.Context, args json.RawMessage) (string, bool) {
	var p proto.TaskWaitParams
	if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
		return "taskId required", true
	}
	p.TaskID = strings.TrimSpace(p.TaskID)
	p.TimeoutSec = clampMCPTimeoutSec(p.TimeoutSec, 60)
	rctx, cancel := context.WithTimeout(ctx, time.Duration(p.TimeoutSec*float64(time.Second))+10*time.Second)
	defer cancel()
	raw, err := s.client.Request(rctx, "task.wait", p)
	if err != nil {
		return err.Error(), true
	}
	return strings.TrimSpace(string(raw)), false
}
