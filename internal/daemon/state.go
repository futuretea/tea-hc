package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/futuretea/tea-relay/pkg/e2e"
)

var ErrSymlinkRefused = errors.New("daemon: refusing to read or write through symlink")

// State persists the host daemon identity and pairing secret across restarts (0600).
type State struct {
	HostID      string `json:"hostId"`
	ConnectCode string `json:"connectCode"`
	LocalURL    string `json:"localUrl,omitempty"`
	RelayURL    string `json:"relayUrl,omitempty"`
	LANURL      string `json:"lanUrl,omitempty"`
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
