package daemon_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/proto"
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

func TestOfflineTokenExpiryQuotaRecovery(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "daemon.json")
	for i := range daemon.MaxScopedTokens {
		if _, _, err := daemon.AddScopedTokenToState(statePath, proto.TokenCreateParams{
			Label:      "ttl-" + string(rune('a'+i)),
			Role:       daemon.RoleAgent,
			TTLSeconds: 60,
		}); err != nil {
			t.Fatalf("AddScopedTokenToState[%d]: %v", i, err)
		}
	}
	// While all 8 are active, creating a 9th must fail.
	if _, _, err := daemon.AddScopedTokenToState(statePath, proto.TokenCreateParams{
		Label: "overflow",
		Role:  daemon.RoleAgent,
	}); err == nil {
		t.Fatalf("expected 9th active token to fail while 8 are unexpired")
	}

	// Simulate elapsed time in persisted state instead of racing the second-granularity
	// expiry timestamp against the filesystem writes above.
	beforeExpiry, err := daemon.LoadState(statePath)
	if err != nil || len(beforeExpiry.Tokens) != daemon.MaxScopedTokens {
		t.Fatalf("expected full token quota before expiry: err=%v, count=%d", err, len(beforeExpiry.Tokens))
	}
	expiredAt := time.Now().UTC().Add(-time.Second).Format(time.RFC3339)
	for i := range beforeExpiry.Tokens {
		beforeExpiry.Tokens[i].ExpiresAt = expiredAt
	}
	if err := daemon.SaveState(statePath, beforeExpiry); err != nil {
		t.Fatalf("persist expired token fixture: %v", err)
	}
	// Creating a 9th must prune expired tokens and succeed.
	tok9, st, err := daemon.AddScopedTokenToState(statePath, proto.TokenCreateParams{
		Label:      "after-expiry",
		Role:       daemon.RoleAgent,
		TTLSeconds: 60,
	})
	if err != nil {
		t.Fatalf("expected 9th token after TTL expiry to succeed, got: %v", err)
	}
	if len(st.Tokens) != 1 || st.Tokens[0].ID != tok9.ID {
		t.Fatalf("expected only 1 active token persisted after pruning expired ones, got %d", len(st.Tokens))
	}
	reloaded, err := daemon.LoadState(statePath)
	if err != nil || len(reloaded.Tokens) != 1 || reloaded.Tokens[0].ID != tok9.ID {
		t.Fatalf("persisted daemon.json mismatch after expiry pruning: err=%v count=%d", err, len(reloaded.Tokens))
	}
}
