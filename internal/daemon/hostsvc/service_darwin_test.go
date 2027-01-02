//go:build darwin

package hostsvc_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/futuretea/tea-hc/internal/daemon/hostsvc"
)

func TestRenderLaunchdPlistEscapingAndLint(t *testing.T) {
	dir := t.TempDir()
	paths := hostsvc.Paths{
		HomeDir:     dir,
		EnvPath:     filepath.Join(dir, "dir with $VAR", "daemon.env"),
		StatePath:   filepath.Join(dir, "daemon.json"),
		LogPath:     filepath.Join(dir, "daemon.out.log"),
		ErrLogPath:  filepath.Join(dir, "daemon.err.log"),
		ServicePath: filepath.Join(dir, "service"),
	}
	plist, err := hostsvc.RenderLaunchdPlist(paths, "/usr/local/bin/tea-hc")
	if err != nil {
		t.Fatalf("RenderLaunchdPlist: %v", err)
	}
	if !strings.Contains(plist, `\$VAR`) {
		t.Fatalf("expected shell-escaped $VAR in plist:\n%s", plist)
	}
	if !strings.Contains(plist, "TEA_HC_AGY_TRUSTED_WORKTREE_REPOS") {
		t.Fatalf("expected launchd env allowlist to include TEA_HC_AGY_TRUSTED_WORKTREE_REPOS:\n%s", plist)
	}
	if !strings.Contains(plist, "TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS") {
		t.Fatal("launchd owner auto-approval repo setting missing")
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
