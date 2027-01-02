package tasks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/futuretea/tea-hc/internal/proto"
)

const (
	storeVersion     = 1
	maxTaskLogBytes  = 2 * 1024 * 1024
	defaultLogLimit  = 64 * 1024
	maxLogReadBytes  = 512 * 1024
	logTruncatedNote = "\n[tea-hc: task log truncated at 2 MiB limit]\n"
)

var (
	errSymlinkRefused = errors.New("tasks: refusing to access symlink path")
	errInvalidTaskID  = errors.New("tasks: invalid taskId")

	rePairURI   = regexp.MustCompile(`tea-hc://connect\?[^\s"'` + "`" + `]+`)
	reBearer    = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	reEnvSecret = regexp.MustCompile(`(?i)\b(TEA_RELAY_AUTH_TOKEN|TEA_HC_PAIR_URI|Authorization)\s*[:=]\s*[^\s"'` + "`" + `]+`)
	reQueryKey  = regexp.MustCompile(`\b(k|room)=[A-Za-z0-9_-]{16,}`)
)

type taskRecord struct {
	Detail      proto.TaskDetail `json:"detail"`
	Fingerprint string           `json:"fingerprint"`
}

type persistedState struct {
	Version int          `json:"version"`
	Tasks   []taskRecord `json:"tasks"`
}

type taskStore struct {
	dir     string
	logsDir string
	path    string
	logMu   sync.Mutex
}

func newTaskStore(dir string) (*taskStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("tasks: storage directory required")
	}
	logsDir := filepath.Join(dir, "logs")
	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(logsDir); err != nil {
		return nil, err
	}
	return &taskStore{
		dir:     dir,
		logsDir: logsDir,
		path:    filepath.Join(dir, "tasks.json"),
	}, nil
}

// ValidateTaskID ensures taskID is strictly "task-" followed by 12 lowercase hex chars.
func ValidateTaskID(taskID string) error {
	if len(taskID) != 17 || !strings.HasPrefix(taskID, "task-") {
		return fmt.Errorf("%w: %q", errInvalidTaskID, taskID)
	}
	for i := 5; i < len(taskID); i++ {
		c := taskID[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return fmt.Errorf("%w: %q", errInvalidTaskID, taskID)
		}
	}
	return nil
}

// ScrubLogBytes redacts pairing URIs, relay bearer tokens, and connect codes from log chunks.
func ScrubLogBytes(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	s := rePairURI.ReplaceAllString(string(raw), "[REDACTED_PAIR_URI]")
	s = reBearer.ReplaceAllString(s, "Bearer [REDACTED]")
	s = reEnvSecret.ReplaceAllString(s, "$1=[REDACTED]")
	s = reQueryKey.ReplaceAllString(s, "$1=[REDACTED]")
	return []byte(s)
}

func (s *taskStore) Load() ([]taskRecord, error) {
	data, err := readFileNoSymlink(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var st persistedState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("tasks: corrupt tasks.json: %w", err)
	}
	return st.Tasks, nil
}

func (s *taskStore) Save(records []taskRecord) error {
	payload, err := json.MarshalIndent(persistedState{
		Version: storeVersion,
		Tasks:   records,
	}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWritePrivateFile(s.path, append(payload, '\n'), 0o600)
}

func (s *taskStore) logPath(taskID string) (string, error) {
	if err := ValidateTaskID(taskID); err != nil {
		return "", err
	}
	return filepath.Join(s.logsDir, taskID+".log"), nil
}

func (s *taskStore) AppendLog(taskID string, raw []byte) (int64, error) {
	p, err := s.logPath(taskID)
	if err != nil {
		return 0, err
	}
	scrubbed := ScrubLogBytes(raw)
	if len(scrubbed) == 0 {
		return s.logSize(p), nil
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if err := ensurePrivateDir(s.logsDir); err != nil {
		return 0, err
	}
	if err := rejectSymlink(p); err != nil {
		return 0, err
	}
	curSize := s.logSize(p)
	if curSize >= maxTaskLogBytes {
		return curSize, nil
	}
	return appendRegularPrivateFile(p, curSize, fitWithinLogCap(curSize, scrubbed))
}

func appendRegularPrivateFile(path string, curSize int64, data []byte) (int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return curSize, err
	}
	fi, serr := f.Stat()
	if serr != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return curSize, errSymlinkRefused
	}
	n, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		return curSize, werr
	}
	return curSize + int64(n), cerr
}

func fitWithinLogCap(curSize int64, chunk []byte) []byte {
	rem := int64(maxTaskLogBytes) - curSize
	if int64(len(chunk)) <= rem {
		return chunk
	}
	cut := int(rem)
	for cut > 0 && !utf8.RuneStart(chunk[cut]) {
		cut--
	}
	out := make([]byte, 0, cut+len(logTruncatedNote))
	out = append(out, chunk[:cut]...)
	out = append(out, logTruncatedNote...)
	return out
}

func (s *taskStore) logSize(path string) int64 {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return 0
	}
	return info.Size()
}

func (s *taskStore) ReadLog(taskID string, offset int64, limit int, tailLines int) (proto.TaskLogsResult, error) {
	p, err := s.logPath(taskID)
	if err != nil {
		return proto.TaskLogsResult{}, err
	}
	limit = normalizeLogLimit(limit)
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return proto.TaskLogsResult{TaskID: taskID, EOF: true}, nil
		}
		return proto.TaskLogsResult{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return proto.TaskLogsResult{}, errSymlinkRefused
	}
	size := info.Size()
	if tailLines > 0 && offset <= 0 {
		return readLogTail(taskID, p, size, limit, tailLines)
	}
	return readLogSlice(taskID, p, size, offset, limit)
}

func normalizeLogLimit(limit int) int {
	if limit <= 0 {
		return defaultLogLimit
	}
	if limit > maxLogReadBytes {
		return maxLogReadBytes
	}
	return limit
}

func readLogSlice(taskID, path string, size, offset int64, limit int) (proto.TaskLogsResult, error) {
	if offset < 0 {
		offset = 0
	}
	if offset >= size {
		return proto.TaskLogsResult{TaskID: taskID, Offset: size, NextOffset: size, Size: size, EOF: true}, nil
	}
	buf, err := readRange(path, offset, limit)
	if err != nil {
		return proto.TaskLogsResult{}, err
	}
	valid := trimTrailingIncompleteUTF8(buf)
	nextOff := offset + int64(len(valid))
	return proto.TaskLogsResult{
		TaskID:     taskID,
		Content:    string(valid),
		Offset:     offset,
		NextOffset: nextOff,
		Size:       size,
		EOF:        nextOff >= size,
		Truncated:  nextOff < size,
	}, nil
}

func readLogTail(taskID, path string, size int64, limit, tailLines int) (proto.TaskLogsResult, error) {
	start := max(int64(0), size-int64(limit))
	buf, err := readRange(path, start, limit)
	if err != nil {
		return proto.TaskLogsResult{}, err
	}
	if start > 0 {
		trim := leadingIncompleteUTF8(buf)
		buf = buf[trim:]
		start += int64(trim)
	}
	sliced, delta := sliceTailLines(buf, tailLines)
	start += int64(delta)
	return proto.TaskLogsResult{
		TaskID:     taskID,
		Content:    string(sliced),
		Offset:     start,
		NextOffset: size,
		Size:       size,
		EOF:        true,
		Truncated:  start > 0,
	}, nil
}

func readRange(path string, offset int64, limit int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errSymlinkRefused
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, int64(limit)))
}

func trimTrailingIncompleteUTF8(b []byte) []byte {
	n := len(b)
	for n > 0 && !utf8.Valid(b[:n]) && len(b)-n < 4 {
		n--
	}
	return b[:n]
}

func leadingIncompleteUTF8(b []byte) int {
	i := 0
	for i < len(b) && i < 4 && !utf8.RuneStart(b[i]) {
		i++
	}
	return i
}

func sliceTailLines(buf []byte, n int) ([]byte, int) {
	if n <= 0 || len(buf) == 0 {
		return buf, 0
	}
	end := len(buf)
	if buf[end-1] == '\n' {
		end--
	}
	count := 0
	for i := end - 1; i >= 0; i-- {
		if buf[i] == '\n' {
			count++
			if count >= n {
				return buf[i+1:], i + 1
			}
		}
	}
	return buf, 0
}

func (s *taskStore) RemoveLog(taskID string) {
	p, err := s.logPath(taskID)
	if err != nil {
		return
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if rejectSymlink(p) == nil {
		_ = os.Remove(p)
	}
}

func ensurePrivateDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errSymlinkRefused
		}
		return os.Chmod(dir, 0o700)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

func rejectSymlink(path string) error {
	info, err := os.Lstat(path)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errSymlinkRefused
		}
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func readFileNoSymlink(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, errSymlinkRefused
		}
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errSymlinkRefused
	}
	return io.ReadAll(f)
}

func atomicWritePrivateFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	if err := rejectSymlink(path); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tasks-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func(e error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return e
	}
	if err := tmp.Chmod(perm); err != nil {
		return cleanup(err)
	}
	if _, err := bytes.NewReader(data).WriteTo(tmp); err != nil {
		return cleanup(err)
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := rejectSymlink(path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
