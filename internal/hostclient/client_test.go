package hostclient_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/futuretea/tea-hc/internal/hostclient"
)

func TestHostProfileAtomicWriteRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg", "hosts.json")
	store := hostclient.NewProfileStore(path)

	in := []hostclient.HostProfile{{
		ID:          "h1",
		Name:        "Mac",
		RelayURL:    "wss://relay.example.com",
		ConnectCode: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}}
	if err := store.Save(in); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 hosts.json, got err=%v mode=%v", err, info.Mode().Perm())
	}
	loaded, err := store.Load()
	if err != nil || len(loaded) != 1 || loaded[0].ID != "h1" {
		t.Fatalf("Load mismatch: loaded=%+v err=%v", loaded, err)
	}

	target := filepath.Join(dir, "secret.txt")
	_ = os.WriteFile(target, []byte("untouched"), 0o600)
	sym := filepath.Join(dir, "sym-hosts.json")
	_ = os.Symlink(target, sym)
	if err := hostclient.NewProfileStore(sym).Save(in); err == nil {
		t.Fatalf("expected symlink save to fail")
	}
	if b, _ := os.ReadFile(target); string(b) != "untouched" {
		t.Fatalf("symlink target modified: %q", b)
	}
}
