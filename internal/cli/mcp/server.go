package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

const (
	mcpProtocolVersion  = "2024-11-05"
	maxScanLineBytes    = 2 * 1024 * 1024
	connectWaitTimeout  = 10 * time.Second
	defaultToolTimeout  = 20 * time.Second
	minMCPTimeoutSec    = 1
	maxMCPTimeoutSec    = 300
)

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Server exposes a thin newline-delimited JSON-RPC 2.0 MCP stdio interface
// over a single persistent auto-reconnecting hostclient.Client.
type Server struct {
	client         *hostclient.Client
	version        string
	secrets        []string
	defaultTimeout time.Duration
	stdin          io.Reader
	stdout         io.Writer
	stderr         io.Writer
	outMu          sync.Mutex
}

// NewServer constructs an MCP stdio server backed by profile.
func NewServer(profile hostclient.HostProfile, version string, stdin io.Reader, stdout, stderr io.Writer) *Server {
	if version == "" {
		version = "0.1.0"
	}
	secrets := collectInitialSecrets(profile)
	return &Server{
		client:         hostclient.NewClient(profile),
		version:        version,
		secrets:        secrets,
		defaultTimeout: defaultToolTimeout,
		stdin:          stdin,
		stdout:         stdout,
		stderr:         stderr,
	}
}

func collectInitialSecrets(profile hostclient.HostProfile) []string {
	var out []string
	if profile.ConnectCode != "" {
		out = append(out, profile.ConnectCode)
		if raw, err := e2e.DecodeConnectCode(profile.ConnectCode); err == nil {
			if rt, derr := e2e.DeriveRoutingToken(raw); derr == nil && rt != "" {
				out = append(out, rt)
			}
		}
	}
	return out
}

// SetSecrets appends additional secrets (e.g. raw pairing URI) to scrub from MCP errors.
func (s *Server) SetSecrets(secrets []string) {
	s.secrets = append(s.secrets, secrets...)
}

// SetTimeout configures the default per-tool RPC timeout.
func (s *Server) SetTimeout(d time.Duration) {
	if d > 0 {
		s.defaultTimeout = d
	}
}

func (s *Server) scrub(msg string) string {
	out := msg
	for _, secret := range s.secrets {
		if len(secret) >= 8 {
			out = strings.ReplaceAll(out, secret, "[REDACTED]")
		}
	}
	return out
}

func (s *Server) rpcTimeout() time.Duration {
	if s.defaultTimeout > 0 {
		return s.defaultTimeout
	}
	return defaultToolTimeout
}

// Run starts the hostclient loop and serves MCP requests until stdin EOF or ctx cancel.
func (s *Server) Run(ctx context.Context) error {
	if err := s.client.Start(ctx); err != nil {
		return err
	}
	defer s.client.Close()

	sc := bufio.NewScanner(s.stdin)
	sc.Buffer(make([]byte, 64*1024), maxScanLineBytes)
	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		s.handleLine(ctx, []byte(line))
	}
	return sc.Err()
}

func (s *Server) handleLine(ctx context.Context, line []byte) {
	var req rpcReq
	if err := json.Unmarshal(line, &req); err != nil {
		s.writeResp(rpcResp{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcErr{Code: -32700, Message: "parse error"},
		})
		return
	}
	trimmedID := bytes.TrimSpace(req.ID)
	// Ignore all JSON-RPC notifications (omitted id) without executing side effects.
	if len(trimmedID) == 0 {
		return
	}
	if bytes.Equal(trimmedID, []byte("null")) {
		s.writeResp(rpcResp{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcErr{Code: -32600, Message: "invalid request: null id not allowed"},
		})
		return
	}
	req.ID = trimmedID
	s.writeResp(s.dispatch(ctx, req))
}

func (s *Server) dispatch(ctx context.Context, req rpcReq) rpcResp {
	switch req.Method {
	case "initialize":
		return rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "tea-hc", "version": s.version},
			},
		}
	case "ping":
		return rpcResp{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResp{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": allToolDefinitions()}}
	case "tools/call":
		return s.handleToolCall(ctx, req)
	default:
		return rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcErr{Code: -32601, Message: s.scrub("method not found: " + req.Method)},
		}
	}
}

func (s *Server) handleToolCall(ctx context.Context, req rpcReq) rpcResp {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.Name) == "" {
		return rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcErr{Code: -32602, Message: "invalid tools/call params"},
		}
	}
	if err := s.waitConnected(ctx); err != nil {
		return toolTextResp(req.ID, s.scrub(err.Error()), true)
	}
	text, isErr := s.callTool(ctx, strings.TrimSpace(p.Name), p.Arguments)
	if isErr {
		text = s.scrub(text)
	}
	return toolTextResp(req.ID, text, isErr)
}

func (s *Server) waitConnected(ctx context.Context) error {
	wait := connectWaitTimeout
	if s.defaultTimeout > 0 && s.defaultTimeout < wait {
		wait = s.defaultTimeout
	}
	deadline := time.Now().Add(wait)
	for {
		st := s.client.Status()
		if st.State == "connected" {
			return nil
		}
		if st.State == "auth_failed" {
			return fmt.Errorf("authentication failed: pairing token rejected or rotated")
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("host not connected (state=%s)", st.State)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func toolTextResp(id json.RawMessage, text string, isErr bool) rpcResp {
	return rpcResp{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		},
	}
}

func (s *Server) writeResp(resp rpcResp) {
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, _ = s.stdout.Write(append(b, '\n'))
}
