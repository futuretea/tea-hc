package transcript_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/futuretea/tea-hc/internal/transcript"
)

func TestTranscriptFollowsActiveLeafBranchAndPaginates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")

	// Branching Pi JSONL:
	// e1 (user) -> e2 (assistant with thinking + text) -> e3_abandoned (user on rewound branch)
	//                                                   -> e4_active (user after /rewind) -> e5_active (assistant)
	lines := `{"type":"session","version":3,"id":"sess-1","timestamp":"2026-01-01T00:00:00Z","cwd":"/repo"}
{"type":"message","id":"e1","parentId":null,"timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"first question"}}
{"type":"message","id":"e2","parentId":"e1","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"secret thoughts"},{"type":"text","text":"first answer"}]}}
{"type":"message","id":"e3_old","parentId":"e2","timestamp":"2026-01-01T00:00:03Z","message":{"role":"user","content":"abandoned branch msg"}}
{"type":"message","id":"e4_new","parentId":"e2","timestamp":"2026-01-01T00:00:04Z","message":{"role":"user","content":"rewound branch question"}}
{"type":"message","id":"e5_new","parentId":"e4_new","timestamp":"2026-01-01T00:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"rewound branch answer"},{"type":"toolCall","id":"tc1","name":"bash"}]}}
`
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Page 1 (limit 2 from leaf e5_new): should return [e4_new, e5_new], HasMore=true, NextCursor="e4_new"
	p1, err := transcript.ReadBranchPage(path, "e5_new", "", 2)
	if err != nil {
		t.Fatalf("ReadBranchPage p1: %v", err)
	}
	if len(p1.Entries) != 2 || p1.Entries[0].ID != "e4_new" || p1.Entries[1].ID != "e5_new" || !p1.HasMore || p1.NextCursor != "e4_new" {
		t.Fatalf("unexpected page 1: %+v", p1)
	}
	if len(p1.Entries[1].ToolCalls) != 1 || p1.Entries[1].ToolCalls[0].Name != "bash" {
		t.Fatalf("expected bash tool call on e5_new, got %+v", p1.Entries[1].ToolCalls)
	}

	// Page 2 (beforeCursor="e4_new", limit 5): should return [e1, e2] WITHOUT e3_old and WITHOUT thinking text!
	p2, err := transcript.ReadBranchPage(path, "e5_new", p1.NextCursor, 5)
	if err != nil {
		t.Fatalf("ReadBranchPage p2: %v", err)
	}
	if len(p2.Entries) != 2 || p2.Entries[0].ID != "e1" || p2.Entries[1].ID != "e2" || p2.HasMore {
		t.Fatalf("unexpected page 2 (must exclude e3_old): %+v", p2)
	}
	if p2.Entries[1].Text != "first answer" {
		t.Fatalf("expected thinking stripped and only text 'first answer', got %q", p2.Entries[1].Text)
	}

	// Missing / unpersisted file returns empty page cleanly without error
	empty, err := transcript.ReadBranchPage(filepath.Join(dir, "missing.jsonl"), "", "", 20)
	if err != nil || len(empty.Entries) != 0 || empty.HasMore {
		t.Fatalf("expected clean empty page for missing file, got page=%+v err=%v", empty, err)
	}
}

func TestTranscriptBoundsEntryAndPageSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.jsonl")

	var sb strings.Builder
	sb.WriteString(`{"type":"session","version":3,"id":"huge","timestamp":"2026-01-01T00:00:00Z","cwd":"/repo"}` + "\n")
	// 30 entries each with 90 KiB of multibyte CJK text (~2.7 MiB raw) must be truncated
	// per entry (UTF-8 safe) and split across pages staying well under E2E's 2 MiB limit.
	hugeText := strings.Repeat("你好世界", 8000) // 96 KB UTF-8
	var prev string
	for i := 1; i <= 30; i++ {
		id := fmt.Sprintf("m%d", i)
		parentJSON := "null"
		if prev != "" {
			parentJSON = fmt.Sprintf("%q", prev)
		}
		textJSON, _ := json.Marshal(hugeText)
		sb.WriteString(fmt.Sprintf(`{"type":"message","id":%q,"parentId":%s,"timestamp":"2026-01-01T00:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":%s}]}}`+"\n", id, parentJSON, textJSON))
		prev = id
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	p1, err := transcript.ReadBranchPage(path, prev, "", 200)
	if err != nil {
		t.Fatalf("ReadBranchPage: %v", err)
	}
	if !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("expected byte-budget pagination HasMore=true, got %+v", p1)
	}
	marshaled, err := json.Marshal(p1)
	if err != nil {
		t.Fatalf("Marshal page: %v", err)
	}
	if len(marshaled) >= 1500*1024 {
		t.Fatalf("marshaled page too large (%d bytes), risks E2E 2 MiB frame limit", len(marshaled))
	}
	for _, e := range p1.Entries {
		if len(e.Text) > 64*1024 {
			t.Fatalf("entry %s exceeded 64 KiB cap (%d bytes)", e.ID, len(e.Text))
		}
		if !utf8.ValidString(e.Text) {
			t.Fatalf("entry %s truncation broke UTF-8 validity", e.ID)
		}
		if !strings.HasSuffix(e.Text, "...[truncated]") {
			t.Fatalf("expected truncated suffix on entry %s", e.ID)
		}
	}
}
