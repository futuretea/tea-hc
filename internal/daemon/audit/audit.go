package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	DefaultMaxBytes = 10 * 1024 * 1024
	DefaultBackups  = 3
)

var (
	ErrSymlinkRefused = errors.New("audit: refusing symlink path")
	ErrNonRegularFile = errors.New("audit: refusing non-regular audit log file")
)

// Entry records a single redacted remote RPC invocation (never includes secrets or payloads).
type Entry struct {
	TS         string `json:"ts"`
	ClientID   string `json:"clientId"`
	TokenID    string `json:"tokenId"`
	Role       string `json:"role"`
	Method     string `json:"method"`
	SessionID  string `json:"sessionId,omitempty"`
	Path       string `json:"path,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Command    string `json:"command,omitempty"`
	OK         bool   `json:"ok"`
	ErrorCode  string `json:"errorCode,omitempty"`
	DurationMs int64  `json:"ms"`
}

// Logger persists structured audit records.
type Logger interface {
	Record(e Entry)
	Close() error
}

// NoopLogger discards audit entries.
type NoopLogger struct{}

func (NoopLogger) Record(Entry) {}
func (NoopLogger) Close() error { return nil }

// DefaultLogPath returns $XDG_STATE_HOME/tea-hc/audit.jsonl or ~/.local/state/tea-hc/audit.jsonl.
func DefaultLogPath() string {
	if state := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); state != "" {
		return filepath.Join(state, "tea-hc", "audit.jsonl")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "tea-hc", "audit.jsonl")
}

// FileLogger writes 0600 symlink-safe JSONL audit entries with size-based rotation.
type FileLogger struct {
	path       string
	maxBytes   int64
	maxBackups int

	mu     sync.Mutex
	closed bool
	file   *os.File
	size   int64
}

// NewFileLogger opens or creates a 0600 audit log file with size rotation.
func NewFileLogger(path string, maxBytes int64, maxBackups int) (*FileLogger, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultLogPath()
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if maxBackups <= 0 {
		maxBackups = DefaultBackups
	}
	fl := &FileLogger{
		path:       path,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
	}
	if err := fl.openLocked(); err != nil {
		return nil, err
	}
	return fl, nil
}

// Record appends one JSONL audit entry, rotating if needed.
func (l *FileLogger) Record(e Entry) {
	if e.TS == "" {
		e.TS = time.Now().UTC().Format(time.RFC3339Nano)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	raw = append(raw, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	l.writeLocked(raw)
}

func (l *FileLogger) writeLocked(raw []byte) {
	if l.closed {
		return
	}
	if l.file == nil && l.openLocked() != nil {
		return
	}
	if l.size+int64(len(raw)) > l.maxBytes && l.size > 0 {
		if l.rotateLocked() != nil {
			return
		}
	}
	if l.file == nil {
		return
	}
	if n, err := l.file.Write(raw); err == nil {
		l.size += int64(n)
	}
}

// Close flushes and closes the audit log file permanently.
func (l *FileLogger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

func (l *FileLogger) openLocked() error {
	dir := filepath.Dir(l.path)
	if err := ensureAuditDir(dir); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	f, size, err := openRegularAuditFile(root, filepath.Base(l.path))
	if err != nil {
		return err
	}
	l.file = f
	l.size = size
	return nil
}

func openRegularAuditFile(root *os.Root, base string) (*os.File, int64, error) {
	if info, err := root.Lstat(base); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, 0, ErrSymlinkRefused
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, 0, err
	}
	f, err := root.OpenFile(base, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || strings.Contains(err.Error(), "escapes from parent") {
			return nil, 0, ErrSymlinkRefused
		}
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, ErrNonRegularFile
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

func (l *FileLogger) rotateLocked() error {
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	dir := filepath.Dir(l.path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	base := filepath.Base(l.path)
	for i := l.maxBackups; i >= 1; i-- {
		dst := fmt.Sprintf("%s.%d", base, i)
		src := base
		if i > 1 {
			src = fmt.Sprintf("%s.%d", base, i-1)
		}
		if err := rotateStepInRoot(root, src, dst); err != nil {
			return err
		}
	}
	l.size = 0
	return l.openLocked()
}

func rotateStepInRoot(root *os.Root, src, dst string) error {
	srcInfo, err := root.Lstat(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if srcInfo.Mode()&os.ModeSymlink != 0 {
		return ErrSymlinkRefused
	}
	if dstInfo, err := root.Lstat(dst); err == nil {
		if dstInfo.Mode()&os.ModeSymlink != 0 {
			return ErrSymlinkRefused
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return root.Rename(src, dst)
}

func ensureAuditDir(dir string) error {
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
