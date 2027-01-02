package hostsvc_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/hostsvc"
)

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

func TestEnvConfigPermissionsPreservationAndValidation(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "config", "daemon.env")

	meta, err := hostsvc.SaveEnvConfig(envPath, hostsvc.EnvUpdate{
		RelayURL:       strPtr("wss://relay.example.com"),
		RelayAuthToken: strPtr("secret-host-token-123"),
		PreventSleep:   boolPtr(true),
		DesktopNotify:  boolPtr(false),
	})
	if err != nil {
		t.Fatalf("SaveEnvConfig initial: %v", err)
	}
	if meta.RelayURL != "wss://relay.example.com" || !meta.RelayTokenSet || !meta.PreventSleep || meta.DesktopNotify {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	info, err := os.Lstat(envPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 daemon.env, got err=%v mode=%v", err, info.Mode().Perm())
	}

	// Updating relay URL without passing RelayAuthToken MUST preserve existing token.
	meta2, err := hostsvc.SaveEnvConfig(envPath, hostsvc.EnvUpdate{
		RelayURL:      strPtr("wss://relay2.example.com"),
		DesktopNotify: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("SaveEnvConfig update: %v", err)
	}
	if !meta2.RelayTokenSet || meta2.RelayURL != "wss://relay2.example.com" || !meta2.DesktopNotify {
		t.Fatalf("expected preserved token & updated fields, got %+v", meta2)
	}

	// Explicit ClearRelayToken clears the stored secret.
	meta3, err := hostsvc.SaveEnvConfig(envPath, hostsvc.EnvUpdate{ClearRelayToken: true})
	if err != nil {
		t.Fatalf("SaveEnvConfig clear token: %v", err)
	}
	if meta3.RelayTokenSet {
		t.Fatalf("expected RelayTokenSet=false after clear")
	}

	// Reject bad URL schemes & newline/control injection.
	if _, err := hostsvc.SaveEnvConfig(envPath, hostsvc.EnvUpdate{RelayURL: strPtr("https://not-ws.example.com")}); err == nil {
		t.Fatalf("expected error for non-ws relay URL")
	}
	if _, err := hostsvc.SaveEnvConfig(envPath, hostsvc.EnvUpdate{RelayAuthToken: strPtr("tok\nEVIL=1")}); err == nil {
		t.Fatalf("expected error for newline injection in token")
	}
	if _, err := hostsvc.SaveEnvConfig(envPath, hostsvc.EnvUpdate{RelayAuthToken: strPtr(`tok"quote`)}); err == nil {
		t.Fatalf("expected error for quote in token")
	}
	if _, err := hostsvc.SaveEnvConfig(envPath, hostsvc.EnvUpdate{WebhookURL: strPtr("ftp://bad.example.com")}); err == nil {
		t.Fatalf("expected error for non-http webhook URL")
	}

	// Refuse symlink env path fail-closed.
	symPath := filepath.Join(dir, "link.env")
	_ = os.Symlink(envPath, symPath)
	if _, err := hostsvc.LoadEnvMeta(symPath); !errors.Is(err, daemon.ErrSymlinkRefused) {
		t.Fatalf("expected ErrSymlinkRefused on LoadEnvMeta, got %v", err)
	}
}

func TestReadLogsScrubsSecretsAndRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "daemon.json")
	errLogPath := filepath.Join(dir, "daemon.err.log")
	content := strings.Join([]string{
		"line1 ok bridge_sock=/tmp/tea-hc/bridge.sock",
		"dial wss://relay.example.com/ws?room=secretRoom123&k=secretKey456",
		"auth header Authorization: Bearer superSecretBearerToken",
		"env TEA_RELAY_AUTH_TOKEN=myToken789",
	}, "\n") + "\n"
	if err := os.WriteFile(errLogPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}

	out, err := hostsvc.ReadLogs(statePath, 10)
	if err != nil {
		t.Fatalf("ReadLogs: %v", err)
	}
	if !strings.Contains(out, "bridge_sock=/tmp/tea-hc/bridge.sock") {
		t.Fatalf("ReadLogs falsely redacted bridge_sock in:\n%s", out)
	}
	for _, secret := range []string{"secretRoom123", "secretKey456", "superSecretBearerToken", "myToken789"} {
		if strings.Contains(out, secret) {
			t.Fatalf("ReadLogs leaked secret %q in:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] markers in:\n%s", out)
	}

	// Symlink log file must be refused.
	symDir := t.TempDir()
	_ = os.Symlink(errLogPath, filepath.Join(symDir, "daemon.err.log"))
	if _, err := hostsvc.ReadLogs(filepath.Join(symDir, "daemon.json"), 10); !errors.Is(err, daemon.ErrSymlinkRefused) {
		t.Fatalf("expected ErrSymlinkRefused, got %v", err)
	}
}

func TestBuildCapturedPATHDeduplicates(t *testing.T) {
	p := hostsvc.BuildCapturedPATH("/opt/homebrew/bin:/custom/bin:/opt/homebrew/bin")
	if strings.Count(p, "/opt/homebrew/bin") != 1 || !strings.Contains(p, "/custom/bin") {
		t.Fatalf("unexpected captured PATH: %q", p)
	}
}

func TestRenderPlatformServiceTemplate(t *testing.T) {
	dir := t.TempDir()
	paths := hostsvc.Paths{
		HomeDir:     dir,
		EnvPath:     filepath.Join(dir, "dir with $VAR", "daemon.env"),
		StatePath:   filepath.Join(dir, "daemon.json"),
		LogPath:     filepath.Join(dir, "daemon.out.log"),
		ErrLogPath:  filepath.Join(dir, "daemon.err.log"),
		ServicePath: filepath.Join(dir, "service"),
	}
	if runtime.GOOS == "darwin" {
		plist, err := hostsvc.RenderLaunchdPlist(paths, "/usr/local/bin/tea-hc")
		if err != nil {
			t.Fatalf("RenderLaunchdPlist: %v", err)
		}
		if !strings.Contains(plist, `\$VAR`) {
			t.Fatalf("expected shell-escaped $VAR in plist:\n%s", plist)
		}
		plistPath := filepath.Join(dir, "test.plist")
		if err := os.WriteFile(plistPath, []byte(plist), 0o600); err != nil {
			t.Fatalf("write plist: %v", err)
		}
		if plutil, err := exec.LookPath("plutil"); err == nil {
			if out, err := exec.Command(plutil, "-lint", plistPath).CombinedOutput(); err != nil {
				t.Fatalf("plutil -lint failed: %v (%s)", err, out)
			}
		}
	}
}
