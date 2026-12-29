package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	defaultPageLimit  = 50
	maxPageLimit      = 200
	maxLineBytes      = 8 * 1024 * 1024
	maxEntryTextBytes = 64 * 1024
	maxPageBytes      = 1024 * 1024
)

// ToolCall summarizes an assistant tool invocation inside a transcript entry.
type ToolCall struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Entry represents one displayable entry along the active Pi session branch.
type Entry struct {
	ID         string          `json:"id"`
	ParentID   *string         `json:"parentId,omitempty"`
	Type       string          `json:"type"`
	Timestamp  string          `json:"timestamp,omitempty"`
	Role       string          `json:"role,omitempty"`
	Text       string          `json:"text,omitempty"`
	ToolCalls  []ToolCall      `json:"toolCalls,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	ToolName   string          `json:"toolName,omitempty"`
	IsError    bool            `json:"isError,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	Raw        json.RawMessage `json:"-"`
}

// Page holds a chronological slice of active-branch entries with cursor pagination.
type Page struct {
	Entries    []Entry `json:"entries"`
	NextCursor string  `json:"nextCursor,omitempty"`
	HasMore    bool    `json:"hasMore"`
	LeafID     string  `json:"leafId,omitempty"`
}

type rawSessionEntry struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	ParentID  *string         `json:"parentId"`
	Timestamp string          `json:"timestamp"`
	Summary   string          `json:"summary"`
	Message   json.RawMessage `json:"message"`
}

// ReadBranchPage reads a Pi tree-structured JSONL file, traces the active branch backward
// from leafID (via parentId), strips thinking blocks, and returns up to limit entries ending
// before beforeCursor (or at the leaf when beforeCursor is empty).
func ReadBranchPage(sessionFile, leafID, beforeCursor string, limit int) (Page, error) {
	if strings.TrimSpace(sessionFile) == "" {
		return Page{}, nil
	}
	limit = clampPageLimit(limit)

	byID, lastID, err := scanSessionEntries(sessionFile)
	if err != nil || lastID == "" {
		return Page{}, err
	}

	activeLeaf := resolveActiveLeaf(byID, leafID, lastID)
	if activeLeaf == "" {
		return Page{}, nil
	}

	branch := traceActiveBranch(byID, activeLeaf)
	return sliceBranchPage(branch, activeLeaf, beforeCursor, limit), nil
}

func clampPageLimit(limit int) int {
	if limit <= 0 {
		return defaultPageLimit
	}
	if limit > maxPageLimit {
		return maxPageLimit
	}
	return limit
}

func scanSessionEntries(sessionFile string) (map[string]rawSessionEntry, string, error) {
	f, err := os.Open(sessionFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", nil
		}
		return nil, "", err
	}
	defer f.Close()

	byID := make(map[string]rawSessionEntry)
	var lastID string

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec rawSessionEntry
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.Type == "session" || rec.ID == "" {
			continue
		}
		byID[rec.ID] = rec
		lastID = rec.ID
	}
	if err := sc.Err(); err != nil {
		return nil, "", err
	}
	return byID, lastID, nil
}

func resolveActiveLeaf(byID map[string]rawSessionEntry, leafID, lastID string) string {
	activeLeaf := strings.TrimSpace(leafID)
	if activeLeaf == "" || !hasEntry(byID, activeLeaf) {
		return lastID
	}
	return activeLeaf
}

func traceActiveBranch(byID map[string]rawSessionEntry, activeLeaf string) []Entry {
	var reverseChain []rawSessionEntry
	visited := make(map[string]struct{}, 64)
	cur := activeLeaf
	for cur != "" {
		if _, seen := visited[cur]; seen {
			break
		}
		rec, ok := byID[cur]
		if !ok {
			break
		}
		visited[cur] = struct{}{}
		reverseChain = append(reverseChain, rec)
		if rec.ParentID == nil {
			break
		}
		cur = *rec.ParentID
	}

	branch := make([]Entry, 0, len(reverseChain))
	for i := len(reverseChain) - 1; i >= 0; i-- {
		if entry, ok := toDisplayEntry(reverseChain[i]); ok {
			branch = append(branch, entry)
		}
	}
	return branch
}

func sliceBranchPage(branch []Entry, activeLeaf, beforeCursor string, limit int) Page {
	end := len(branch)
	if cursor := strings.TrimSpace(beforeCursor); cursor != "" {
		for i, e := range branch {
			if e.ID == cursor {
				end = i
				break
			}
		}
	}
	minStart := max(0, end-limit)
	// Walk backward from end enforcing maxPageBytes so JSON responses stay well under E2E's 2 MiB frame limit.
	start := end
	usedBytes := 256
	for i := end - 1; i >= minStart; i-- {
		est := estimateEntryBytes(branch[i])
		if start < end && usedBytes+est > maxPageBytes {
			break
		}
		usedBytes += est
		start = i
	}
	slice := branch[start:end]
	page := Page{
		Entries: slice,
		HasMore: start > 0,
		LeafID:  activeLeaf,
	}
	if len(slice) > 0 && page.HasMore {
		page.NextCursor = slice[0].ID
	}
	return page
}

func estimateEntryBytes(e Entry) int {
	// Account for JSON field names and potential escaping overhead (~2x worst case for quotes/newlines).
	n := 256 + len(e.ID) + len(e.Timestamp) + len(e.Role) + len(e.ToolCallID) + len(e.ToolName)
	n += len(e.Text)*2 + len(e.Summary)*2
	for _, tc := range e.ToolCalls {
		n += 48 + len(tc.ID) + len(tc.Name)
	}
	return n
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const suffix = "\n...[truncated]"
	cut := maxBytes - len(suffix)
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

func hasEntry(m map[string]rawSessionEntry, id string) bool {
	_, ok := m[id]
	return ok
}

func toDisplayEntry(rec rawSessionEntry) (Entry, bool) {
	switch rec.Type {
	case "compaction", "branch_summary":
		return Entry{
			ID:        rec.ID,
			ParentID:  rec.ParentID,
			Type:      rec.Type,
			Timestamp: rec.Timestamp,
			Summary:   truncateUTF8(rec.Summary, maxEntryTextBytes),
		}, true
	case "message":
		if len(rec.Message) == 0 {
			return Entry{}, false
		}
		var msg struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"toolCallId"`
			ToolName   string          `json:"toolName"`
			IsError    bool            `json:"isError"`
		}
		if err := json.Unmarshal(rec.Message, &msg); err != nil {
			return Entry{}, false
		}
		text, toolCalls := extractContent(msg.Content)
		return Entry{
			ID:         rec.ID,
			ParentID:   rec.ParentID,
			Type:       "message",
			Timestamp:  rec.Timestamp,
			Role:       msg.Role,
			Text:       truncateUTF8(text, maxEntryTextBytes),
			ToolCalls:  toolCalls,
			ToolCallID: msg.ToolCallID,
			ToolName:   msg.ToolName,
			IsError:    msg.IsError,
		}, true
	default:
		return Entry{}, false
	}
}

func extractContent(raw json.RawMessage) (string, []ToolCall) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", nil
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s, nil
		}
		return "", nil
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(trimmed, &blocks); err != nil {
		return "", nil
	}
	var parts []string
	var tools []ToolCall
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		case "toolCall":
			tools = append(tools, ToolCall{ID: b.ID, Name: b.Name})
		// Explicitly omit "thinking" blocks per CONTRACT.md §17.
		}
	}
	return strings.Join(parts, "\n"), tools
}
