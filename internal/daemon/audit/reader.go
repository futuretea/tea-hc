package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	defaultReadLimit  = 50
	maxReadLimit      = 200
	maxTailReadBytes  = 2 * 1024 * 1024
	followPollLatency = 300 * time.Millisecond
)

// ReadOptions filters audit entries returned by ReadRecent or Follow.
type ReadOptions struct {
	Limit      int
	TokenID    string
	Method     string
	OnlyErrors bool
}

func (o ReadOptions) matches(e Entry) bool {
	if o.OnlyErrors && e.OK {
		return false
	}
	if o.TokenID != "" && e.TokenID != o.TokenID {
		return false
	}
	if o.Method != "" && e.Method != o.Method {
		return false
	}
	return true
}

func normalizeReadLimit(limit int) int {
	if limit <= 0 {
		return defaultReadLimit
	}
	if limit > maxReadLimit {
		return maxReadLimit
	}
	return limit
}

// ReadRecent returns up to Limit matching audit entries from the tail of path (oldest to newest).
func ReadRecent(path string, opts ReadOptions) ([]Entry, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultLogPath()
	}
	raw, partialHead, err := readAuditTail(path, maxTailReadBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Entry{}, nil
		}
		return nil, err
	}
	return parseAuditEntries(raw, partialHead, opts), nil
}

func openAuditReadOnly(path string) (*os.File, os.FileInfo, error) {
	dir := filepath.Dir(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	base := filepath.Base(path)
	if info, err := root.Lstat(base); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, nil, ErrSymlinkRefused
		}
	} else {
		return nil, nil, err
	}
	f, err := root.OpenFile(base, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) || strings.Contains(err.Error(), "escapes from parent") {
			return nil, nil, ErrSymlinkRefused
		}
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrNonRegularFile
	}
	return f, st, nil
}

func readAuditTail(path string, maxBytes int64) ([]byte, bool, error) {
	f, st, err := openAuditReadOnly(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	partial := false
	if st.Size() > maxBytes {
		if _, err := f.Seek(st.Size()-maxBytes, io.SeekStart); err != nil {
			return nil, false, err
		}
		partial = true
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	return data, partial, err
}

func parseAuditEntries(raw []byte, dropFirstLine bool, opts ReadOptions) []Entry {
	if dropFirstLine {
		if idx := bytes.IndexByte(raw, '\n'); idx >= 0 {
			raw = raw[idx+1:]
		}
	}
	limit := normalizeReadLimit(opts.Limit)
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 16*1024), 512*1024)
	out := make([]Entry, 0, min(limit, 64))
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e Entry
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		if opts.matches(e) {
			out = append(out, e)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// Follow emits newly appended matching audit entries until ctx is canceled (handling rotation).
func Follow(ctx context.Context, path string, opts ReadOptions, onEntry func(Entry)) error {
	if strings.TrimSpace(path) == "" {
		path = DefaultLogPath()
	}
	var offset int64
	if f, st, err := openAuditReadOnly(path); err == nil {
		offset = st.Size()
		_ = f.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ticker := time.NewTicker(followPollLatency)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			nextOffset, err := pollAuditGrowth(path, offset, opts, onEntry)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			offset = nextOffset
		}
	}
}

func pollAuditGrowth(path string, offset int64, opts ReadOptions, onEntry func(Entry)) (int64, error) {
	f, st, err := openAuditReadOnly(path)
	if err != nil {
		return offset, err
	}
	defer f.Close()
	if st.Size() < offset {
		// File rotated or truncated.
		offset = 0
	}
	if st.Size() == offset {
		return offset, nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return offset, err
	}
	chunk, err := io.ReadAll(io.LimitReader(f, maxTailReadBytes))
	if err != nil {
		return offset, err
	}
	lastNL := bytes.LastIndexByte(chunk, '\n')
	if lastNL < 0 {
		return offset, nil
	}
	complete := chunk[:lastNL+1]
	for _, e := range parseAuditEntries(complete, false, ReadOptions{
		Limit:      maxReadLimit,
		TokenID:    opts.TokenID,
		Method:     opts.Method,
		OnlyErrors: opts.OnlyErrors,
	}) {
		onEntry(e)
	}
	return offset + int64(len(complete)), nil
}
