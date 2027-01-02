package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

const primaryTokenID = "primary"

// ClientPolicy binds an authenticated clientSession to its effective role and guardrails.
type ClientPolicy struct {
	TokenID       string
	Label         string
	Role          string // "admin" | "agent" | "readonly"
	AllowedRoots  []string
	AllowExec     bool
	AllowTerminal bool
	AllowWrite    bool
	AllowAgent    bool
	AllowApprove  bool
	ExpiresAt     time.Time
}

// PrimaryPolicy builds the policy for the built-in primary connectCode.
func PrimaryPolicy(disableExec bool) ClientPolicy {
	return ClientPolicy{
		TokenID:       primaryTokenID,
		Label:         "primary",
		Role:          RoleAdmin,
		AllowExec:     !disableExec,
		AllowTerminal: true,
		AllowWrite:    true,
		AllowAgent:    true,
		AllowApprove:  true,
	}
}

// PolicyFromScopedToken converts a persisted ScopedToken into a runtime ClientPolicy.
func PolicyFromScopedToken(tok ScopedToken, disableExec bool) ClientPolicy {
	var exp time.Time
	if strings.TrimSpace(tok.ExpiresAt) != "" {
		parsed, err := time.Parse(time.RFC3339, tok.ExpiresAt)
		if err != nil {
			// Fail closed: an unparseable non-empty expiresAt is treated as already expired.
			exp = time.Unix(1, 0)
		} else {
			exp = parsed
		}
	}
	caps := resolveTokenCaps(tok.Role, tok.AllowExec, tok.AllowApprove, tok.AllowTerminal, tok.AllowWrite, tok.AllowAgent)
	return ClientPolicy{
		TokenID:       tok.ID,
		Label:         tok.Label,
		Role:          tok.Role,
		AllowedRoots:  append([]string(nil), tok.AllowedRoots...),
		AllowExec:     !disableExec && caps.AllowExec,
		AllowTerminal: caps.AllowTerminal,
		AllowWrite:    caps.AllowWrite,
		AllowAgent:    caps.AllowAgent,
		AllowApprove:  caps.AllowApprove,
		ExpiresAt:     exp,
	}
}

// IsExpired reports whether this policy's TTL has elapsed.
func (p ClientPolicy) IsExpired(now time.Time) bool {
	return !p.ExpiresAt.IsZero() && !now.Before(p.ExpiresAt)
}

// AllowsCwd reports whether cwd is permitted by this policy's AllowedRoots (fail-closed if empty).
func (p ClientPolicy) AllowsCwd(cwd string) bool {
	if len(p.AllowedRoots) == 0 {
		return true
	}
	if strings.TrimSpace(cwd) == "" {
		return false
	}
	_, err := fileops.ResolvePath(cwd, p.AllowedRoots)
	return err == nil
}

// Capabilities returns the advertised capability list for host.info.
func (p ClientPolicy) Capabilities() []string {
	caps := []string{"read", "file.read"}
	if p.Role == RoleReadOnly {
		return caps
	}
	if p.AllowWrite {
		caps = append(caps, "file.write")
	}
	if p.AllowTerminal {
		caps = append(caps, "terminal")
	}
	if p.AllowAgent {
		caps = append(caps, "tea", "agent")
	}
	if p.AllowExec {
		caps = append(caps, "exec")
	}
	if p.AllowApprove {
		caps = append(caps, "approve")
	}
	if p.Role == RoleAdmin {
		caps = append(caps, "token.manage")
	}
	return caps
}

func (d *Daemon) isTokenActive(tokenID string) bool {
	if tokenID == primaryTokenID {
		return true
	}
	now := time.Now()
	d.stateMu.RLock()
	defer d.stateMu.RUnlock()
	for _, t := range d.state.Tokens {
		if t.ID == tokenID {
			return !PolicyFromScopedToken(t, d.opts.DisableExec).IsExpired(now)
		}
	}
	return false
}

func (d *Daemon) isSessionAuthorized(cs *clientSession, now time.Time) bool {
	return !cs.policy.IsExpired(now) && d.isTokenActive(cs.policy.TokenID)
}

func (d *Daemon) authorizeRPC(cs *clientSession, method string, params json.RawMessage) (*proto.RPCError, bool) {
	p := cs.policy
	if !d.isSessionAuthorized(cs, time.Now()) {
		return &proto.RPCError{Code: "token_expired", Message: "pairing token has expired or been revoked"}, true
	}
	if p.Role == RoleAdmin {
		if len(p.AllowedRoots) > 0 {
			return d.checkMethodScope(p, method, params), false
		}
		return nil, false
	}
	if rpcErr := checkMethodRole(p, method, params); rpcErr != nil {
		return rpcErr, false
	}
	return d.checkMethodScope(p, method, params), false
}

// validateStrictRPCParams rejects malformed JSON, non-ASCII top-level keys, and
// case-insensitively duplicate top-level keys so policy checks, audit logs, and
// Go's encoding/json struct decoders always observe identical parameter values.
func validateStrictRPCParams(raw json.RawMessage) *proto.RPCError {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return &proto.RPCError{Code: "invalid_params", Message: "params must be a JSON object"}
	}
	if rpcErr := scanUniqueASCIIObjectKeys(dec); rpcErr != nil {
		return rpcErr
	}
	if _, err := dec.Token(); err != io.EOF {
		return &proto.RPCError{Code: "invalid_params", Message: "unexpected trailing JSON tokens in params"}
	}
	return nil
}

func scanUniqueASCIIObjectKeys(dec *json.Decoder) *proto.RPCError {
	seen := make(map[string]struct{})
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return &proto.RPCError{Code: "invalid_params", Message: "malformed JSON params"}
		}
		key, ok := keyTok.(string)
		if !ok || !isASCII(key) {
			return &proto.RPCError{Code: "invalid_params", Message: "invalid parameter key"}
		}
		lower := strings.ToLower(key)
		if _, dup := seen[lower]; dup {
			return &proto.RPCError{Code: "invalid_params", Message: "duplicate JSON parameter key"}
		}
		seen[lower] = struct{}{}
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			return &proto.RPCError{Code: "invalid_params", Message: "malformed JSON parameter value"}
		}
	}
	if endTok, err := dec.Token(); err != nil || endTok != json.Delim('}') {
		return &proto.RPCError{Code: "invalid_params", Message: "malformed JSON object"}
	}
	return nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func checkMethodRole(p ClientPolicy, method string, params json.RawMessage) *proto.RPCError {
	switch method {
	case "host.info", "sessions.list", "terminal.read", "session.history", "file.stat", "file.get",
		"task.list", "task.status", "task.logs", "task.result", "task.wait":
		return nil
	case "token.create", "token.list", "token.revoke", "audit.recent":
		return &proto.RPCError{Code: "forbidden", Message: "admin role required for " + method}
	}
	if p.Role == RoleReadOnly {
		return &proto.RPCError{Code: "forbidden", Message: "readonly token cannot invoke " + method}
	}
	return checkAgentCapabilities(p, method, params)
}

var methodRequiredCap = map[string]string{
	"host.exec":            "exec",
	"file.put":             "write",
	"terminal.send":        "terminal",
	"terminal.keys":        "terminal",
	"terminal.interrupt":   "terminal",
	"terminal.attach":      "terminal",
	"terminal.resize":      "terminal",
	"terminal.detach":      "terminal",
	"session.prompt":       "agent",
	"session.abort":        "agent",
	"session.models":       "agent",
	"session.set_model":    "agent",
	"session.set_thinking": "agent",
	"agent.ask":            "agent",
	"task.create":          "agent",
	"task.cancel":          "agent",
	"task.prune":           "agent",
	"interaction.respond":  "approve",
}

func checkAgentCapabilities(p ClientPolicy, method string, params json.RawMessage) *proto.RPCError {
	if method == "session.create" {
		return checkSessionCreateCapability(p, params)
	}
	if method == "session.kill" || method == "session.rm" {
		if !p.AllowTerminal && !p.AllowAgent {
			return &proto.RPCError{Code: "forbidden", Message: "token does not permit " + method}
		}
		return nil
	}
	reqCap, ok := methodRequiredCap[method]
	if !ok || policyAllowsCap(p, reqCap) {
		return nil
	}
	return &proto.RPCError{Code: "forbidden", Message: "token does not permit " + method + " (" + reqCap + " disabled)"}
}

func policyAllowsCap(p ClientPolicy, capName string) bool {
	switch capName {
	case "exec":
		return p.AllowExec
	case "write":
		return p.AllowWrite
	case "terminal":
		return p.AllowTerminal
	case "agent":
		return p.AllowAgent
	case "approve":
		return p.AllowApprove
	default:
		return false
	}
}

func checkSessionCreateCapability(p ClientPolicy, params json.RawMessage) *proto.RPCError {
	kind := strings.TrimSpace(extractField(params, "kind"))
	if kind == "" {
		kind = "tea"
	}
	if kind == "shell" && !p.AllowTerminal {
		return &proto.RPCError{Code: "forbidden", Message: "token does not permit shell terminal creation (allowTerminal=false)"}
	}
	if kind == "tea" && !p.AllowAgent {
		return &proto.RPCError{Code: "forbidden", Message: "token does not permit tea agent session creation (allowAgent=false)"}
	}
	return nil
}

func (d *Daemon) checkMethodScope(p ClientPolicy, method string, params json.RawMessage) *proto.RPCError {
	switch method {
	case "session.create", "host.exec", "agent.ask":
		return checkRequiredCwd(p.AllowedRoots, extractField(params, "cwd"))
	case "task.create":
		return d.checkTaskCreateScope(p.AllowedRoots, params)
	case "session.kill", "session.rm":
		sid := extractField(params, "sessionId")
		if p.Role == RoleAgent && !d.isSessionOwnedBy(sid, p.TokenID) {
			return &proto.RPCError{Code: "forbidden", Message: "agent token can only modify terminals it created"}
		}
		return d.checkSessionCwdInRoots(p.AllowedRoots, sid)
	case "terminal.read", "terminal.send", "terminal.keys", "terminal.interrupt", "terminal.wait", "terminal.attach",
		"session.history", "session.prompt", "session.abort", "session.models", "session.set_model", "session.set_thinking",
		"interaction.respond":
		return d.checkSessionCwdInRoots(p.AllowedRoots, extractField(params, "sessionId"))
	default:
		return nil
	}
}

func (d *Daemon) checkTaskCreateScope(roots []string, params json.RawMessage) *proto.RPCError {
	cwd := extractField(params, "cwd")
	if cwd == "" {
		sid := extractField(params, "sessionId")
		agent := strings.ToLower(extractField(params, "agent"))
		isTeaTarget := agent == "tea" || ((agent == "" || agent == "auto") && (strings.HasPrefix(sid, "hc:") || strings.HasPrefix(sid, "tea:")))
		if sid != "" && isTeaTarget {
			return d.checkSessionCwdInRoots(roots, sid)
		}
	}
	return checkRequiredCwd(roots, cwd)
}

func checkRequiredCwd(roots []string, cwd string) *proto.RPCError {
	if len(roots) == 0 {
		return nil
	}
	if strings.TrimSpace(cwd) == "" {
		return &proto.RPCError{Code: "forbidden", Message: "cwd required for token restricted by allowedRoots"}
	}
	if _, err := fileops.ResolvePath(cwd, roots); err != nil {
		return &proto.RPCError{Code: "forbidden", Message: "cwd is outside token allowedRoots"}
	}
	return nil
}

func (d *Daemon) checkSessionCwdInRoots(roots []string, sessionID string) *proto.RPCError {
	if len(roots) == 0 {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return &proto.RPCError{Code: "invalid_params", Message: "sessionId required"}
	}
	if !strings.HasPrefix(sid, "hc:") && !strings.HasPrefix(sid, "tea:") {
		sid = "hc:" + sid
	}
	cwd, ok := d.lookupSessionCwd(sid)
	if !ok {
		return &proto.RPCError{Code: "forbidden", Message: "target session cwd unknown for allowedRoots check"}
	}
	if _, err := fileops.ResolvePath(cwd, roots); err != nil {
		return &proto.RPCError{Code: "forbidden", Message: "target session cwd is outside token allowedRoots"}
	}
	return nil
}

func (d *Daemon) lookupSessionCwd(sessionID string) (string, bool) {
	if snap, ok := d.bridge.Get(sessionID); ok && strings.TrimSpace(snap.Cwd) != "" {
		return snap.Cwd, true
	}
	addr := strings.TrimPrefix(sessionID, "hc:")
	d.projMu.RLock()
	defer d.projMu.RUnlock()
	if term, ok := d.terminals[addr]; ok && strings.TrimSpace(term.Cwd) != "" {
		return term.Cwd, true
	}
	var (
		matches    int
		matchedCwd string
	)
	for _, term := range d.terminals {
		if term.Name != nil && *term.Name == addr {
			matches++
			matchedCwd = strings.TrimSpace(term.Cwd)
		}
	}
	if matches == 1 && matchedCwd != "" {
		return matchedCwd, true
	}
	return "", false
}

func (d *Daemon) setSessionOwner(sessionID, tokenID string) {
	d.ownerMu.Lock()
	d.createdByToken[sessionID] = tokenID
	d.ownerMu.Unlock()
}

func (d *Daemon) clearSessionOwner(sessionID string) {
	d.ownerMu.Lock()
	delete(d.createdByToken, sessionID)
	d.ownerMu.Unlock()
}

func (d *Daemon) pruneSessionOwners(terms []hcclient.Terminal) {
	live := make(map[string]struct{}, len(terms))
	for _, t := range terms {
		live["hc:"+t.Address] = struct{}{}
	}
	d.ownerMu.Lock()
	for sid := range d.createdByToken {
		if _, ok := live[sid]; !ok {
			delete(d.createdByToken, sid)
		}
	}
	d.ownerMu.Unlock()
}

func (d *Daemon) isSessionOwnedBy(sessionID, tokenID string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid != "" && !strings.HasPrefix(sid, "hc:") && !strings.HasPrefix(sid, "tea:") {
		sid = "hc:" + sid
	}
	d.ownerMu.RLock()
	owner := d.createdByToken[sid]
	d.ownerMu.RUnlock()
	return owner != "" && owner == tokenID
}

func extractField(params json.RawMessage, key string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(params, &m) != nil {
		return ""
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			var s string
			if json.Unmarshal(v, &s) == nil {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
