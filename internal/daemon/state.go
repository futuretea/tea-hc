package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

const (
	MaxScopedTokens = 8
	RoleAdmin       = "admin"
	RoleAgent       = "agent"
	RoleReadOnly    = "readonly"
)

var ErrSymlinkRefused = errors.New("daemon: refusing to read or write through symlink")

// ScopedToken stores one named, revocable, role-scoped pairing credential in daemon.json.
type ScopedToken struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	ConnectCode   string   `json:"connectCode"`
	Role          string   `json:"role"` // "readonly" | "agent" | "admin"
	AllowedRoots  []string `json:"allowedRoots,omitempty"`
	AllowExec     bool     `json:"allowExec,omitempty"`
	AllowTerminal *bool    `json:"allowTerminal,omitempty"`
	AllowWrite    *bool    `json:"allowWrite,omitempty"`
	AllowAgent    *bool    `json:"allowAgent,omitempty"`
	AllowApprove  bool     `json:"allowApprove,omitempty"`
	CreatedAt     string   `json:"createdAt"`
	ExpiresAt     string   `json:"expiresAt,omitempty"`
}

func boolPtr(v bool) *bool { return &v }

func derefBool(p *bool, fallback bool) bool {
	if p != nil {
		return *p
	}
	return fallback
}

type resolvedTokenCaps struct {
	AllowExec, AllowTerminal, AllowWrite, AllowAgent, AllowApprove bool
}

func resolveTokenCaps(role string, allowExec, allowApprove bool, allowTerminal, allowWrite, allowAgent *bool) resolvedTokenCaps {
	if role == RoleReadOnly {
		return resolvedTokenCaps{}
	}
	if role == RoleAdmin {
		return resolvedTokenCaps{true, true, true, true, true}
	}
	return resolvedTokenCaps{
		AllowExec:     allowExec,
		AllowTerminal: derefBool(allowTerminal, allowExec),
		AllowWrite:    derefBool(allowWrite, true),
		AllowAgent:    derefBool(allowAgent, true),
		AllowApprove:  allowApprove,
	}
}

// IsExpired reports whether this token has passed its ExpiresAt (fail-closed on malformed ExpiresAt).
func (t ScopedToken) IsExpired(now time.Time) bool {
	if strings.TrimSpace(t.ExpiresAt) == "" {
		return false
	}
	exp, err := time.Parse(time.RFC3339, t.ExpiresAt)
	return err != nil || !now.Before(exp)
}

// PruneExpiredTokens splits tokens into active tokens and IDs of expired tokens.
func PruneExpiredTokens(tokens []ScopedToken, now time.Time) ([]ScopedToken, []string) {
	if len(tokens) == 0 {
		return nil, nil
	}
	active := make([]ScopedToken, 0, len(tokens))
	var expiredIDs []string
	for _, t := range tokens {
		if t.IsExpired(now) {
			expiredIDs = append(expiredIDs, t.ID)
			continue
		}
		active = append(active, t)
	}
	return active, expiredIDs
}

// Summary returns the redacted public projection of a ScopedToken (no connectCode).
func (t ScopedToken) Summary(now time.Time) proto.TokenSummary {
	pol := PolicyFromScopedToken(t, false)
	return proto.TokenSummary{
		ID:            t.ID,
		Label:         t.Label,
		Role:          t.Role,
		AllowedRoots:  append([]string(nil), t.AllowedRoots...),
		AllowExec:     pol.AllowExec,
		AllowTerminal: pol.AllowTerminal,
		AllowWrite:    pol.AllowWrite,
		AllowAgent:    pol.AllowAgent,
		AllowApprove:  pol.AllowApprove,
		Capabilities:  pol.Capabilities(),
		CreatedAt:     t.CreatedAt,
		ExpiresAt:     t.ExpiresAt,
		Expired:       t.IsExpired(now),
	}
}

// State persists the host daemon identity and pairing secrets across restarts (0600).
type State struct {
	HostID      string        `json:"hostId"`
	ConnectCode string        `json:"connectCode"`
	LocalURL    string        `json:"localUrl,omitempty"`
	RelayURL    string        `json:"relayUrl,omitempty"`
	LANURL      string        `json:"lanUrl,omitempty"`
	Tokens      []ScopedToken `json:"tokens,omitempty"`
}

// DefaultStatePath returns $XDG_STATE_HOME/tea-hc/daemon.json or ~/.local/state/tea-hc/daemon.json.
func DefaultStatePath() string {
	if state := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); state != "" {
		return filepath.Join(state, "tea-hc", "daemon.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "tea-hc", "daemon.json")
}

// AtomicWriteFileNoSymlink ensures parent dir is 0700 non-symlink, target is non-symlink,
// and atomically writes data with perm via temp file + fsync + rename.
func AtomicWriteFileNoSymlink(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	if err := rejectSymlinkTarget(path); err != nil {
		return err
	}
	tmpName, err := writeTempFile(dir, data, perm)
	if err != nil {
		return err
	}
	if err := rejectSymlinkTarget(path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func ensurePrivateDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrSymlinkRefused
		}
		return os.Chmod(dir, 0o700)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

func rejectSymlinkTarget(path string) error {
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrSymlinkRefused
		}
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writeTempFile(dir string, data []byte, perm os.FileMode) (string, error) {
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	fail := func(err error) (string, error) {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Chmod(perm); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return tmpName, nil
}

// ReadFileNoSymlink reads a regular file while refusing symlinks.
func ReadFileNoSymlink(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrSymlinkRefused
	}
	return os.ReadFile(path)
}

func randomHostID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "host-" + hex.EncodeToString(b[:]), nil
}

func newEncodedConnectCode() (string, error) {
	raw, err := e2e.GenerateConnectCode()
	if err != nil {
		return "", err
	}
	return e2e.EncodeConnectCode(raw)
}

// LoadState reads an existing daemon.json without creating or modifying files.
func LoadState(path string) (State, error) {
	if path == "" {
		path = DefaultStatePath()
	}
	data, err := ReadFileNoSymlink(path)
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, err
	}
	if st.HostID == "" {
		return State{}, errors.New("daemon: invalid state file (missing hostId)")
	}
	if _, err := e2e.DecodeConnectCode(st.ConnectCode); err != nil {
		return State{}, errors.New("daemon: invalid state file (corrupt connectCode)")
	}
	return st, nil
}

// LoadOrCreateState loads daemon.json (reusing connectCode across restarts) or creates a new 0600 file.
// If daemon.json exists but is corrupt, it fails closed instead of silently rotating connectCode.
func LoadOrCreateState(path string) (State, error) {
	if path == "" {
		path = DefaultStatePath()
	}
	st, err := LoadState(path)
	if err == nil {
		return st, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return State{}, err
	}

	hostID, err := randomHostID()
	if err != nil {
		return State{}, err
	}
	code, err := newEncodedConnectCode()
	if err != nil {
		return State{}, err
	}
	st = State{
		HostID:      hostID,
		ConnectCode: code,
	}
	if err := SaveState(path, st); err != nil {
		return State{}, err
	}
	return st, nil
}

// SaveState persists daemon State atomically with mode 0600.
func SaveState(path string, st State) error {
	if path == "" {
		path = DefaultStatePath()
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return AtomicWriteFileNoSymlink(path, append(data, '\n'), 0o600)
}

// RotateStateConnectCode generates a new 32B connectCode and atomically persists daemon.json.
func RotateStateConnectCode(path string) (State, error) {
	st, err := LoadOrCreateState(path)
	if err != nil {
		return State{}, err
	}
	code, err := newEncodedConnectCode()
	if err != nil {
		return State{}, err
	}
	st.ConnectCode = code
	if err := SaveState(path, st); err != nil {
		return State{}, err
	}
	return st, nil
}

func validateTokenRole(raw string) (string, error) {
	role := strings.TrimSpace(raw)
	if role == "" {
		return RoleAgent, nil
	}
	if role != RoleReadOnly && role != RoleAgent && role != RoleAdmin {
		return "", errors.New("role must be readonly, agent, or admin")
	}
	return role, nil
}

// BuildScopedToken validates parameters and creates a new ScopedToken without saving yet.
func BuildScopedToken(p proto.TokenCreateParams, now time.Time) (ScopedToken, error) {
	label := strings.TrimSpace(p.Label)
	if label == "" {
		return ScopedToken{}, errors.New("label required")
	}
	role, err := validateTokenRole(p.Role)
	if err != nil {
		return ScopedToken{}, err
	}
	roots, err := fileops.NormalizeRoots(p.AllowedRoots)
	if err != nil {
		return ScopedToken{}, err
	}
	if role == RoleAdmin && len(roots) > 0 {
		return ScopedToken{}, errors.New("allowedRoots is not supported for admin role (use agent or readonly)")
	}
	if p.TTLSeconds < 0 {
		return ScopedToken{}, errors.New("ttlSeconds must be >= 0")
	}
	return newScopedTokenRecord(label, role, roots, p, now)
}

func newScopedTokenRecord(label, role string, roots []string, p proto.TokenCreateParams, now time.Time) (ScopedToken, error) {
	code, err := newEncodedConnectCode()
	if err != nil {
		return ScopedToken{}, err
	}
	var idBytes [6]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return ScopedToken{}, err
	}
	caps := resolveTokenCaps(role, p.AllowExec, p.AllowApprove, p.AllowTerminal, p.AllowWrite, p.AllowAgent)
	tok := ScopedToken{
		ID:            "tok-" + hex.EncodeToString(idBytes[:]),
		Label:         label,
		ConnectCode:   code,
		Role:          role,
		AllowedRoots:  roots,
		AllowExec:     caps.AllowExec,
		AllowTerminal: boolPtr(caps.AllowTerminal),
		AllowWrite:    boolPtr(caps.AllowWrite),
		AllowAgent:    boolPtr(caps.AllowAgent),
		AllowApprove:  caps.AllowApprove,
		CreatedAt:     now.UTC().Format(time.RFC3339),
	}
	if p.TTLSeconds > 0 {
		tok.ExpiresAt = now.UTC().Add(time.Duration(p.TTLSeconds) * time.Second).Format(time.RFC3339)
	}
	return tok, nil
}

// AddScopedTokenToState validates params first, prunes expired tokens, checks quota, and persists a new ScopedToken.
func AddScopedTokenToState(path string, p proto.TokenCreateParams) (ScopedToken, State, error) {
	now := time.Now()
	tok, err := BuildScopedToken(p, now)
	if err != nil {
		return ScopedToken{}, State{}, err
	}
	st, err := LoadOrCreateState(path)
	if err != nil {
		return ScopedToken{}, State{}, err
	}
	active, _ := PruneExpiredTokens(st.Tokens, now)
	if len(active) >= MaxScopedTokens {
		return ScopedToken{}, State{}, errors.New("maximum scoped tokens reached (revoke unused tokens first)")
	}
	st.Tokens = append(active, tok)
	if err := SaveState(path, st); err != nil {
		return ScopedToken{}, State{}, err
	}
	return tok, st, nil
}

// RevokeScopedTokenFromState removes tokenID from daemon.json atomically.
func RevokeScopedTokenFromState(path, tokenID string) (State, bool, error) {
	st, err := LoadState(path)
	if err != nil {
		return State{}, false, err
	}
	next := make([]ScopedToken, 0, len(st.Tokens))
	found := false
	for _, t := range st.Tokens {
		if t.ID == tokenID {
			found = true
			continue
		}
		next = append(next, t)
	}
	if !found {
		return st, false, nil
	}
	st.Tokens = next
	if err := SaveState(path, st); err != nil {
		return State{}, false, err
	}
	return st, true, nil
}
