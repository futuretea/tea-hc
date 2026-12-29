package daemon_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/futuretea/tea-hc/internal/daemon"
)

func TestDaemonStateAtomicWriteRefusesSymlinkAndReusesOrRotatesCode(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state", "daemon.json")

	st1, err := daemon.LoadOrCreateState(statePath)
	if err != nil {
		t.Fatalf("LoadOrCreateState initial: %v", err)
	}
	if st1.HostID == "" || len(st1.ConnectCode) != 43 {
		t.Fatalf("unexpected initial state: %+v", st1)
	}
	if info, err := os.Stat(statePath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 daemon.json, got err=%v mode=%v", err, info.Mode().Perm())
	}

	// Reload across restart must reuse connectCode
	st2, err := daemon.LoadOrCreateState(statePath)
	if err != nil {
		t.Fatalf("LoadOrCreateState reload: %v", err)
	}
	if st2.ConnectCode != st1.ConnectCode || st2.HostID != st1.HostID {
		t.Fatalf("expected connectCode reused across restarts: %+v vs %+v", st1, st2)
	}

	// Rotate must produce a different valid 43-char connectCode
	st3, err := daemon.RotateStateConnectCode(statePath)
	if err != nil {
		t.Fatalf("RotateStateConnectCode: %v", err)
	}
	if st3.ConnectCode == st1.ConnectCode || len(st3.ConnectCode) != 43 {
		t.Fatalf("expected rotated connectCode, got %q", st3.ConnectCode)
	}

	// Symlink refusal
	target := filepath.Join(dir, "target.txt")
	_ = os.WriteFile(target, []byte("keep"), 0o600)
	linkPath := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := daemon.AtomicWriteFileNoSymlink(linkPath, []byte("evil"), 0o600); err == nil {
		t.Fatalf("expected symlink refusal error")
	}
	got, _ := os.ReadFile(target)
	if string(got) != "keep" {
		t.Fatalf("symlink target was modified: %q", got)
	}

	// Read-only LoadState must not create daemon.json when absent
	missingPath := filepath.Join(dir, "never-created", "daemon.json")
	if _, err := daemon.LoadState(missingPath); !os.IsNotExist(err) {
		t.Fatalf("expected os.ErrNotExist from LoadState, got %v", err)
	}
	if _, err := os.Stat(missingPath); !os.IsNotExist(err) {
		t.Fatalf("LoadState must not create missing file")
	}

	// Corrupt daemon.json must fail closed instead of silently rotating connectCode
	corruptPath := filepath.Join(dir, "corrupt.json")
	_ = os.WriteFile(corruptPath, []byte("{corrupt"), 0o600)
	if _, err := daemon.LoadOrCreateState(corruptPath); err == nil {
		t.Fatalf("expected LoadOrCreateState to fail closed on corrupt json")
	}
	if raw, _ := os.ReadFile(corruptPath); string(raw) != "{corrupt" {
		t.Fatalf("corrupt daemon.json was unexpectedly overwritten: %q", raw)
	}
}
