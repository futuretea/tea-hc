//go:build linux

package hostsvc_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/futuretea/tea-hc/internal/daemon/hostsvc"
)

func TestRenderSystemdUnitEscaping(t *testing.T) {
	dir := t.TempDir()
	paths := hostsvc.Paths{
		HomeDir:     dir,
		EnvPath:     filepath.Join(dir, "100%safe", "daemon.env"),
		StatePath:   filepath.Join(dir, "daemon.json"),
		LogPath:     filepath.Join(dir, "100%out.log"),
		ErrLogPath:  filepath.Join(dir, "100%err.log"),
		ServicePath: filepath.Join(dir, "tea-hc-daemon.service"),
	}
	unit, err := hostsvc.RenderSystemdUnit(paths, "/usr/local/bin/tea-hc")
	if err != nil {
		t.Fatalf("RenderSystemdUnit: %v", err)
	}
	if !strings.Contains(unit, "100%%safe") || !strings.Contains(unit, "100%%out.log") || !strings.Contains(unit, "100%%err.log") {
		t.Fatalf("expected escaped %% specifiers in systemd unit:\n%s", unit)
	}
}
