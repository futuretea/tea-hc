package hostsvc

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
)

const (
	maxLogReadBytes = 64 * 1024
	defaultLogLines = 50
)

var secretLogPattern = regexp.MustCompile(`(?i)((?:\b|[?&])room=|(?:\b|[?&])k=|TEA_RELAY_AUTH_TOKEN=|Bearer\s+)[^\s&"'` + "`" + `]+`)

// ServiceStatus describes the host machine's background tea-hc daemon installation and runtime state.
type ServiceStatus struct {
	Platform      string `json:"platform"`
	Supported     bool   `json:"supported"`
	Installed     bool   `json:"installed"`
	Running       bool   `json:"running"`
	PID           int    `json:"pid,omitempty"`
	BinaryPath    string `json:"binaryPath,omitempty"`
	ServicePath   string `json:"servicePath,omitempty"`
	EnvPath       string `json:"envPath,omitempty"`
	StatePath     string `json:"statePath,omitempty"`
	AuditLogPath  string `json:"auditLogPath,omitempty"`
	LogPath       string `json:"logPath,omitempty"`
	ErrLogPath    string `json:"errLogPath,omitempty"`
	LocalURL      string `json:"localUrl,omitempty"`
	RelayURL      string `json:"relayUrl,omitempty"`
	RelayTokenSet bool   `json:"relayTokenSet"`
	WebhookURL    string `json:"webhookUrl,omitempty"`
	WebhookSet    bool   `json:"webhookSet"`
	PreventSleep  bool   `json:"preventSleep"`
	DesktopNotify bool   `json:"desktopNotify"`
	HCInstalled   bool   `json:"hcInstalled"`
	HCPath        string `json:"hcPath,omitempty"`
	LingerChecked bool   `json:"lingerChecked,omitempty"`
	LingerEnabled bool   `json:"lingerEnabled,omitempty"`
	LingerHint    string `json:"lingerHint,omitempty"`
}

// InstallOptions configures installing or updating the background daemon service.
type InstallOptions struct {
	BinaryPath string
	EnvPath    string
	StatePath  string
	Env        EnvUpdate
}

// Paths bundles resolved host file locations for the local daemon service.
type Paths struct {
	HomeDir      string
	EnvPath      string
	StatePath    string
	AuditLogPath string
	LogPath      string
	ErrLogPath   string
	ServicePath  string
}

// DefaultPaths resolves standard state, config, log, and OS service file paths.
func DefaultPaths(envPath, statePath string) Paths {
	home, _ := os.UserHomeDir()
	if strings.TrimSpace(statePath) == "" {
		statePath = daemon.DefaultStatePath()
	}
	if strings.TrimSpace(envPath) == "" {
		envPath = DefaultEnvPath()
	}
	stateDir := filepath.Dir(statePath)
	return Paths{
		HomeDir:      home,
		EnvPath:      envPath,
		StatePath:    statePath,
		AuditLogPath: audit.DefaultLogPath(),
		LogPath:      filepath.Join(stateDir, "daemon.out.log"),
		ErrLogPath:   filepath.Join(stateDir, "daemon.err.log"),
		ServicePath:  platformServicePath(home),
	}
}

// ResolveBinaryPath resolves the current tea-hc binary path (falling back to ~/.local/bin/tea-hc).
func ResolveBinaryPath(override string) string {
	if strings.TrimSpace(override) != "" {
		if abs, err := filepath.Abs(strings.TrimSpace(override)); err == nil {
			return abs
		}
		return strings.TrimSpace(override)
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil {
			return realExe
		}
		return exe
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "bin", "tea-hc")
}

// BuildCapturedPATH ensures ~/.local/bin, standard system bins, and the current user's PATH
// (including nvm/homebrew) are merged without duplicates.
func BuildCapturedPATH(current string) string {
	home, _ := os.UserHomeDir()
	var parts []string
	seen := make(map[string]bool)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		parts = append(parts, p)
	}
	add(filepath.Join(home, ".local", "bin"))
	for _, seg := range filepath.SplitList(current) {
		add(seg)
	}
	for _, fallback := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin"} {
		add(fallback)
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

// Status returns combined OS service state, daemon.env metadata, and hc presence.
func Status(envPath, statePath string) (ServiceStatus, error) {
	paths := DefaultPaths(envPath, statePath)
	meta, err := LoadEnvMeta(paths.EnvPath)
	if err != nil {
		return ServiceStatus{}, err
	}
	st := ServiceStatus{
		Platform:      runtime.GOOS,
		Supported:     platformSupported(),
		BinaryPath:    ResolveBinaryPath(""),
		ServicePath:   paths.ServicePath,
		EnvPath:       paths.EnvPath,
		StatePath:     paths.StatePath,
		AuditLogPath:  paths.AuditLogPath,
		LogPath:       paths.LogPath,
		ErrLogPath:    paths.ErrLogPath,
		RelayURL:      meta.RelayURL,
		RelayTokenSet: meta.RelayTokenSet,
		WebhookURL:    meta.WebhookURL,
		WebhookSet:    meta.WebhookSet,
		PreventSleep:  meta.PreventSleep,
		DesktopNotify: meta.DesktopNotify,
	}
	if hcBin, lerr := exec.LookPath("hc"); lerr == nil {
		st.HCInstalled = true
		st.HCPath = hcBin
	}
	if dState, serr := daemon.LoadState(paths.StatePath); serr == nil {
		st.LocalURL = dState.LocalURL
		if st.RelayURL == "" {
			st.RelayURL = dState.RelayURL
		}
	}
	populatePlatformStatus(paths, &st)
	return st, nil
}

// Install saves 0600 daemon.env, installs the OS service definition, and starts/restarts it.
func Install(opts InstallOptions) (ServiceStatus, error) {
	if !platformSupported() {
		return ServiceStatus{}, errors.New("hostsvc: background service management is supported on macOS (launchd) and Linux (systemd --user)")
	}
	paths := DefaultPaths(opts.EnvPath, opts.StatePath)
	if opts.Env.Path == nil {
		captured := BuildCapturedPATH(os.Getenv("PATH"))
		opts.Env.Path = &captured
	}
	if _, err := SaveEnvConfig(paths.EnvPath, opts.Env); err != nil {
		return ServiceStatus{}, err
	}
	binPath := ResolveBinaryPath(opts.BinaryPath)
	if err := platformInstall(paths, binPath); err != nil {
		return ServiceStatus{}, err
	}
	return Status(paths.EnvPath, paths.StatePath)
}

// Start starts an installed background daemon service.
func Start(envPath, statePath string) (ServiceStatus, error) {
	paths := DefaultPaths(envPath, statePath)
	if err := platformStart(paths); err != nil {
		return ServiceStatus{}, err
	}
	return Status(paths.EnvPath, paths.StatePath)
}

// Stop stops the running background daemon service.
func Stop(envPath, statePath string) (ServiceStatus, error) {
	paths := DefaultPaths(envPath, statePath)
	if err := platformStop(paths); err != nil {
		return ServiceStatus{}, err
	}
	return Status(paths.EnvPath, paths.StatePath)
}

// Restart restarts the installed background daemon service cleanly.
func Restart(envPath, statePath string) (ServiceStatus, error) {
	paths := DefaultPaths(envPath, statePath)
	if err := platformRestart(paths); err != nil {
		return ServiceStatus{}, err
	}
	return Status(paths.EnvPath, paths.StatePath)
}

// Uninstall stops and removes the OS service unit, optionally purging daemon.env.
func Uninstall(envPath, statePath string, purgeEnv bool) error {
	paths := DefaultPaths(envPath, statePath)
	if err := platformUninstall(paths); err != nil {
		return err
	}
	if purgeEnv {
		if info, err := os.Lstat(paths.EnvPath); err == nil && info.Mode()&os.ModeSymlink == 0 {
			_ = os.Remove(paths.EnvPath)
		}
	}
	return nil
}

// ScrubLogSecrets masks any sensitive query parameters or auth tokens in log lines.
func ScrubLogSecrets(raw string) string {
	return secretLogPattern.ReplaceAllString(raw, "${1}[REDACTED]")
}

// ReadLogs returns the redacted last maxLines of the daemon stderr/stdout log.
func ReadLogs(statePath string, maxLines int) (string, error) {
	if maxLines <= 0 {
		maxLines = defaultLogLines
	}
	if maxLines > 500 {
		maxLines = 500
	}
	paths := DefaultPaths("", statePath)
	raw, err := readTailNoSymlink(paths.ErrLogPath, maxLogReadBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	scrubbed := ScrubLogSecrets(string(raw))
	lines := strings.Split(strings.TrimRight(scrubbed, "\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n"), nil
}

func openRegularNoSymlink(path string) (*os.File, os.FileInfo, error) {
	dir := filepath.Dir(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	base := filepath.Base(path)
	if info, err := root.Lstat(base); err != nil {
		return nil, nil, err
	} else if info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, daemon.ErrSymlinkRefused
	}
	f, err := root.OpenFile(base, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || strings.Contains(err.Error(), "escapes from parent") {
			return nil, nil, daemon.ErrSymlinkRefused
		}
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errors.New("hostsvc: log path is not a regular file")
	}
	return f, st, nil
}

// FollowLogs streams newly appended redacted daemon stderr log chunks until ctx is canceled.
func FollowLogs(ctx context.Context, statePath string, onChunk func(string)) error {
	paths := DefaultPaths("", statePath)
	var offset int64
	if f, st, err := openRegularNoSymlink(paths.ErrLogPath); err == nil {
		offset = st.Size()
		_ = f.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			next, chunk, err := readLogDeltaNoSymlink(paths.ErrLogPath, offset)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			offset = next
			if chunk != "" {
				onChunk(chunk)
			}
		}
	}
}

func readLogDeltaNoSymlink(path string, offset int64) (int64, string, error) {
	f, st, err := openRegularNoSymlink(path)
	if err != nil {
		return offset, "", err
	}
	defer f.Close()
	if st.Size() < offset {
		offset = 0
	}
	if st.Size() == offset {
		return offset, "", nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return offset, "", err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxLogReadBytes))
	if err != nil {
		return offset, "", err
	}
	return offset + int64(len(raw)), ScrubLogSecrets(string(raw)), nil
}

func readTailNoSymlink(path string, maxBytes int64) ([]byte, error) {
	f, info, err := openRegularNoSymlink(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info.Size() > maxBytes {
		if _, err := f.Seek(info.Size()-maxBytes, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}
