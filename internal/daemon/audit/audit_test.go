package audit_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/futuretea/tea-hc/internal/daemon/audit"
)

func TestFileLoggerPermissionsRotationAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "state", "audit.jsonl")
	l, err := audit.NewFileLogger(logPath, 260, 2)
	if err != nil {
		t.Fatalf("NewFileLogger: %v", err)
	}

	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.Record(audit.Entry{
				ClientID: "relay-1",
				TokenID:  "tok-1",
				Role:     "agent",
				Method:   "host.exec",
				Cwd:      "/srv/work",
				Command:  "git",
				OK:       true,
				DurationMs: 15,
			})
		}()
	}
	wg.Wait()
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	info, err := os.Lstat(logPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 audit log, got err=%v mode=%v", err, info.Mode().Perm())
	}
	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated audit.jsonl.1, got %v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 {
		t.Fatalf("expected JSONL lines in audit.jsonl")
	}
	var parsed audit.Entry
	if err := json.Unmarshal([]byte(lines[0]), &parsed); err != nil {
		t.Fatalf("invalid JSONL entry: %v", err)
	}
	if parsed.TokenID != "tok-1" || parsed.Method != "host.exec" || parsed.TS == "" {
		t.Fatalf("unexpected audit entry: %+v", parsed)
	}

	// Refuse symlink targets fail-closed.
	symPath := filepath.Join(dir, "audit-link.jsonl")
	_ = os.Symlink(logPath, symPath)
	if _, err := audit.NewFileLogger(symPath, 1024, 2); !errors.Is(err, audit.ErrSymlinkRefused) {
		t.Fatalf("expected ErrSymlinkRefused, got %v", err)
	}

	// P1-9: Record after Close must NOT reopen or recreate the audit file.
	_ = os.Remove(logPath)
	l.Record(audit.Entry{ClientID: "c2", TokenID: "tok-2", Role: "agent", Method: "host.info", OK: true})
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected Record after Close not to recreate audit.jsonl, got err=%v", err)
	}
}
