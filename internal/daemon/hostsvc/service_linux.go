//go:build linux

package hostsvc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
)

const systemdUnitName = "tea-hc-daemon.service"

func platformSupported() bool { return true }

func platformServicePath(home string) string {
	if cfg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); cfg != "" {
		return filepath.Join(cfg, "systemd", "user", systemdUnitName)
	}
	return filepath.Join(home, ".config", "systemd", "user", systemdUnitName)
}

// RenderSystemdUnit renders a hardened systemd --user unit file for tea-hc daemon.
func RenderSystemdUnit(paths Paths, binPath string) (string, error) {
	for k, v := range map[string]string{
		"binaryPath": binPath,
		"envPath":    paths.EnvPath,
		"statePath":  paths.StatePath,
		"logPath":    paths.LogPath,
		"errLogPath": paths.ErrLogPath,
	} {
		if err := validateEnvValue(k, v); err != nil {
			return "", err
		}
	}
	esc := func(s string) string {
		r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`)
		return r.Replace(s)
	}
	execStart := fmt.Sprintf(`"%s" daemon`, esc(binPath))
	if paths.StatePath != "" && paths.StatePath != daemon.DefaultStatePath() {
		execStart += fmt.Sprintf(` --state "%s"`, esc(paths.StatePath))
	}
	escPct := func(s string) string {
		return strings.ReplaceAll(s, "%", "%%")
	}
	return fmt.Sprintf(`[Unit]
Description=tea-hc host daemon (E2E bridge for herdr and tea)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
EnvironmentFile=-"%s"
ExecStart=%s
Restart=on-failure
RestartSec=3
StandardOutput=append:%s
StandardError=append:%s

[Install]
WantedBy=default.target
`, esc(paths.EnvPath), execStart, escPct(paths.LogPath), escPct(paths.ErrLogPath)), nil
}

func currentUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return strings.TrimSpace(os.Getenv("USER"))
}

func checkLinuxLinger() (checked, enabled bool, hint string) {
	uname := currentUsername()
	if uname == "" {
		return false, false, ""
	}
	lingerPath := filepath.Join("/var/lib/systemd/linger", uname)
	if _, err := os.Stat(lingerPath); err == nil {
		return true, true, ""
	}
	return true, false, fmt.Sprintf("enable linger so daemon stays online after SSH logout: sudo loginctl enable-linger %s", uname)
}

func parseSystemdShowOutput(text string) (active bool, pid int) {
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		if k == "ActiveState" && v == "active" {
			active = true
		}
		if k == "MainPID" {
			if parsed, perr := strconv.Atoi(v); perr == nil && parsed > 0 {
				pid = parsed
			}
		}
	}
	return active, pid
}

func populatePlatformStatus(paths Paths, st *ServiceStatus) {
	if _, err := os.Lstat(paths.ServicePath); err == nil {
		st.Installed = true
	}
	st.LingerChecked, st.LingerEnabled, st.LingerHint = checkLinuxLinger()

	out, err := exec.Command("systemctl", "--user", "show", systemdUnitName, "-p", "ActiveState", "-p", "MainPID").CombinedOutput()
	if err != nil {
		return
	}
	active, pid := parseSystemdShowOutput(string(out))
	st.PID = pid
	st.Running = active && pid > 0
}

func platformInstall(paths Paths, binPath string) error {
	if err := os.MkdirAll(filepath.Dir(paths.LogPath), 0o700); err != nil {
		return err
	}
	unit, err := RenderSystemdUnit(paths, binPath)
	if err != nil {
		return err
	}
	if err := daemon.AtomicWriteFileNoSymlink(paths.ServicePath, []byte(unit), 0o644); err != nil {
		return err
	}
	if out, err := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("systemctl", "--user", "enable", "--now", systemdUnitName).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl enable --now: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("systemctl", "--user", "restart", systemdUnitName).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl restart: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	// Best-effort unprivileged linger enable (no-op if polkit requires sudo).
	if uname := currentUsername(); uname != "" {
		_ = exec.Command("loginctl", "enable-linger", uname).Run()
	}
	time.Sleep(300 * time.Millisecond)
	return nil
}

func platformStart(paths Paths) error {
	if _, err := os.Lstat(paths.ServicePath); err != nil {
		return errors.New("hostsvc: service not installed; run 'tea-hc daemon install' first")
	}
	if out, err := exec.Command("systemctl", "--user", "start", systemdUnitName).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl start: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func platformStop(_ Paths) error {
	if out, err := exec.Command("systemctl", "--user", "stop", systemdUnitName).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl stop: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func platformRestart(paths Paths) error {
	if _, err := os.Lstat(paths.ServicePath); err != nil {
		return errors.New("hostsvc: service not installed; run 'tea-hc daemon install' first")
	}
	if out, err := exec.Command("systemctl", "--user", "restart", systemdUnitName).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl restart: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func platformUninstall(paths Paths) error {
	_ = exec.Command("systemctl", "--user", "disable", "--now", systemdUnitName).Run()
	if info, err := os.Lstat(paths.ServicePath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return daemon.ErrSymlinkRefused
		}
		if err := os.Remove(paths.ServicePath); err != nil {
			return err
		}
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	return nil
}
