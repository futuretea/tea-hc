//go:build darwin

package hostsvc

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
)

const launchdLabel = "com.futuretea.tea-hc.daemon"

var launchdPIDRe = regexp.MustCompile(`(?m)^\s*pid\s*=\s*(\d+)`)

func platformSupported() bool { return true }

func platformServicePath(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist")
}

func launchdDomain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

func launchdServiceTarget() string {
	return launchdDomain() + "/" + launchdLabel
}

// RenderLaunchdPlist renders a valid macOS LaunchAgent plist for tea-hc daemon.
func RenderLaunchdPlist(paths Paths, binPath string) (string, error) {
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
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	stateArg := ""
	if paths.StatePath != "" && paths.StatePath != daemon.DefaultStatePath() {
		stateArg = ` --state "` + shellDoubleQuote(paths.StatePath) + `"`
	}
	shCmd := `env_file="` + shellDoubleQuote(paths.EnvPath) + `"; if [ -f "$env_file" ] && [ ! -L "$env_file" ]; then while IFS= read -r line || [ -n "$line" ]; do case "$line" in ""|\#*) continue ;; esac; key="${line%%=*}"; val="${line#*=}"; case "$key" in TEA_RELAY_URL|TEA_RELAY_AUTH_TOKEN|TEA_HC_NOTIFY_WEBHOOK|TEA_HC_PREVENT_SLEEP|TEA_HC_NO_DESKTOP_NOTIFY|TEA_HC_AGY_TRUSTED_WORKTREE_REPOS|TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS|HC_SOCKET|HC_SESSION|PATH) export "$key=$val" ;; esac; done < "$env_file"; fi; exec "` + shellDoubleQuote(binPath) + `" daemon` + stateArg
	defaultPath := BuildCapturedPATH("")

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%s</string>
  </dict>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/sh</string>
    <string>-c</string>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, esc(launchdLabel), esc(defaultPath), esc(shCmd), esc(paths.LogPath), esc(paths.ErrLogPath)), nil
}

func shellDoubleQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`")
	return r.Replace(s)
}

func populatePlatformStatus(paths Paths, st *ServiceStatus) {
	if _, err := os.Lstat(paths.ServicePath); err == nil {
		st.Installed = true
	}
	out, err := exec.Command("launchctl", "print", launchdServiceTarget()).CombinedOutput()
	if err != nil {
		return
	}
	text := string(out)
	if m := launchdPIDRe.FindStringSubmatch(text); len(m) == 2 {
		if pid, perr := strconv.Atoi(m[1]); perr == nil && pid > 0 {
			st.Running = true
			st.PID = pid
		}
	}
}

func platformInstall(paths Paths, binPath string) error {
	if err := os.MkdirAll(filepath.Dir(paths.LogPath), 0o700); err != nil {
		return err
	}
	plist, err := RenderLaunchdPlist(paths, binPath)
	if err != nil {
		return err
	}
	if err := daemon.AtomicWriteFileNoSymlink(paths.ServicePath, []byte(plist), 0o644); err != nil {
		return err
	}
	_ = exec.Command("launchctl", "bootout", launchdServiceTarget()).Run()
	if out, err := exec.Command("launchctl", "bootstrap", launchdDomain(), paths.ServicePath).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	time.Sleep(400 * time.Millisecond)
	return nil
}

func platformStart(paths Paths) error {
	if _, err := os.Lstat(paths.ServicePath); err != nil {
		return errors.New("hostsvc: service not installed; run 'tea-hc daemon install' first")
	}
	if exec.Command("launchctl", "print", launchdServiceTarget()).Run() == nil {
		return platformRestart(paths)
	}
	if out, err := exec.Command("launchctl", "bootstrap", launchdDomain(), paths.ServicePath).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	time.Sleep(400 * time.Millisecond)
	return nil
}

func platformStop(_ Paths) error {
	out, err := exec.Command("launchctl", "bootout", launchdServiceTarget()).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "Could not find service") && !strings.Contains(string(out), "No such process") {
		return fmt.Errorf("launchctl bootout: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func platformRestart(paths Paths) error {
	if _, err := os.Lstat(paths.ServicePath); err != nil {
		return errors.New("hostsvc: service not installed; run 'tea-hc daemon install' first")
	}
	if out, err := exec.Command("launchctl", "kickstart", "-k", launchdServiceTarget()).CombinedOutput(); err != nil {
		if bErr := platformStart(paths); bErr != nil {
			return fmt.Errorf("launchctl kickstart: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}
	time.Sleep(400 * time.Millisecond)
	return nil
}

func platformUninstall(paths Paths) error {
	_ = platformStop(paths)
	if info, err := os.Lstat(paths.ServicePath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return daemon.ErrSymlinkRefused
		}
		if err := os.Remove(paths.ServicePath); err != nil {
			return err
		}
	}
	return nil
}
