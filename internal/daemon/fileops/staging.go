package fileops

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/futuretea/tea-hc/internal/proto"
)

const maxConcurrentUploads = 2

type stagedUpload struct {
	mu      sync.Mutex
	id      string
	root    *os.Root
	relPath string
	relTmp  string
	file    *os.File
	written int64
	hasher  hash.Hash
	closed  bool
}

func (u *stagedUpload) closeAndRemoveLocked() {
	if u.closed {
		return
	}
	u.closed = true
	if u.file != nil {
		_ = u.file.Close()
		u.file = nil
	}
	if u.root != nil {
		_ = u.root.Remove(u.relTmp)
		_ = u.root.Close()
		u.root = nil
	}
}

// StageManager tracks in-flight chunked uploads for one clientSession and cleans up
// unfinished temporary files automatically when the client disconnects.
type StageManager struct {
	mu      sync.Mutex
	closed  bool
	pending int
	uploads map[string]*stagedUpload
}

// NewStageManager initializes an empty StageManager.
func NewStageManager() *StageManager {
	return &StageManager{uploads: make(map[string]*stagedUpload)}
}

// CloseAll closes and removes every unfinished staged temporary file and prevents new uploads.
func (m *StageManager) CloseAll() {
	m.mu.Lock()
	m.closed = true
	list := make([]*stagedUpload, 0, len(m.uploads))
	for id, u := range m.uploads {
		list = append(list, u)
		delete(m.uploads, id)
	}
	m.mu.Unlock()
	for _, u := range list {
		u.mu.Lock()
		u.closeAndRemoveLocked()
		u.mu.Unlock()
	}
}

// Put writes one chunk to a staged upload, committing atomically on Final=true.
func (m *StageManager) Put(p proto.FilePutParams, canonicalRoots []string) (proto.FilePutResult, error) {
	chunk, err := decodePutChunk(p.DataBase64)
	if err != nil {
		return proto.FilePutResult{}, err
	}
	u, err := m.getOrStartUpload(p, canonicalRoots)
	if err != nil {
		return proto.FilePutResult{}, err
	}

	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return proto.FilePutResult{}, fmt.Errorf("fileops: upload %q is closed", u.id)
	}
	if err := appendChunkLocked(u, p.Offset, chunk); err != nil {
		u.closeAndRemoveLocked()
		u.mu.Unlock()
		m.detachUpload(u.id, u)
		return proto.FilePutResult{}, err
	}
	if !p.Final {
		res := proto.FilePutResult{UploadID: u.id, BytesWritten: u.written, Final: false}
		u.mu.Unlock()
		return res, nil
	}
	res, err := commitUploadLocked(u, p.Overwrite, strings.TrimSpace(p.ExpectedSHA256))
	u.mu.Unlock()
	m.detachUpload(u.id, u)
	return res, err
}

func (m *StageManager) detachUpload(id string, target *stagedUpload) {
	m.mu.Lock()
	if m.uploads[id] == target {
		delete(m.uploads, id)
	}
	m.mu.Unlock()
}

func decodePutChunk(b64 string) ([]byte, error) {
	if len(b64) > (MaxChunkBytes*4/3)+16 {
		return nil, fmt.Errorf("fileops: chunk exceeds %d byte limit", MaxChunkBytes)
	}
	chunk, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("fileops: invalid dataBase64: %w", err)
	}
	if len(chunk) > MaxChunkBytes {
		return nil, fmt.Errorf("fileops: chunk exceeds %d byte limit", MaxChunkBytes)
	}
	return chunk, nil
}

func (m *StageManager) getOrStartUpload(p proto.FilePutParams, canonicalRoots []string) (*stagedUpload, error) {
	if strings.TrimSpace(p.UploadID) != "" {
		m.mu.Lock()
		u := m.uploads[p.UploadID]
		m.mu.Unlock()
		if u == nil {
			return nil, fmt.Errorf("fileops: unknown uploadId %q", p.UploadID)
		}
		return u, nil
	}
	if p.Offset != 0 {
		return nil, fmt.Errorf("fileops: initial upload chunk must have offset 0")
	}
	rootDir, relPath, _, err := resolveWithinRoot(p.Path, canonicalRoots)
	if err != nil {
		return nil, err
	}
	if relPath == "." || relPath == "" {
		return nil, ErrIsDir
	}
	return m.createStaged(rootDir, relPath, p.Overwrite)
}

func checkDestinationInRoot(root *os.Root, relPath string, overwrite bool) error {
	info, err := root.Lstat(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return mapRootOpenErr(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return ErrSymlinkRefused
	}
	if info.IsDir() {
		return ErrIsDir
	}
	if !overwrite {
		return ErrExists
	}
	return nil
}

func (m *StageManager) reserveSlot() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("fileops: upload manager closed")
	}
	if len(m.uploads)+m.pending >= maxConcurrentUploads {
		return fmt.Errorf("fileops: too many concurrent uploads (max %d)", maxConcurrentUploads)
	}
	m.pending++
	return nil
}

func (m *StageManager) releasePending() {
	m.mu.Lock()
	m.pending--
	m.mu.Unlock()
}

func (m *StageManager) createStaged(rootDir, relPath string, overwrite bool) (*stagedUpload, error) {
	if err := m.reserveSlot(); err != nil {
		return nil, err
	}
	u, err := openStagedFile(rootDir, relPath, overwrite)
	if err != nil {
		m.releasePending()
		return nil, err
	}

	m.mu.Lock()
	m.pending--
	if m.closed {
		m.mu.Unlock()
		u.mu.Lock()
		u.closeAndRemoveLocked()
		u.mu.Unlock()
		return nil, errors.New("fileops: upload manager closed")
	}
	m.uploads[u.id] = u
	m.mu.Unlock()
	return u, nil
}

func openStagedFile(rootDir, relPath string, overwrite bool) (*stagedUpload, error) {
	// For unrestricted admin writes where rootDir is filepath.Dir(resolved), ensure rootDir exists.
	if err := ensureStageRootDir(rootDir); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	relDir := filepath.Dir(relPath)
	if relDir != "." && relDir != "" {
		if err := root.MkdirAll(relDir, 0o755); err != nil {
			_ = root.Close()
			return nil, mapRootOpenErr(err)
		}
	}
	if err := checkDestinationInRoot(root, relPath, overwrite); err != nil {
		_ = root.Close()
		return nil, err
	}
	var idRaw [8]byte
	if _, err := rand.Read(idRaw[:]); err != nil {
		_ = root.Close()
		return nil, err
	}
	suffix := hex.EncodeToString(idRaw[:])
	relTmp := filepath.Join(relDir, ".tea-hc-put-"+suffix)
	f, err := root.OpenFile(relTmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		_ = root.Close()
		return nil, mapRootOpenErr(err)
	}
	return &stagedUpload{
		id:      "up-" + suffix,
		root:    root,
		relPath: relPath,
		relTmp:  relTmp,
		file:    f,
		hasher:  sha256.New(),
	}, nil
}

func ensureStageRootDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrSymlinkRefused
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

func appendChunkLocked(u *stagedUpload, offset int64, chunk []byte) error {
	if offset != u.written {
		return fmt.Errorf("fileops: expected offset %d, got %d", u.written, offset)
	}
	if u.written+int64(len(chunk)) > MaxTransferBytes {
		return ErrTooLarge
	}
	if len(chunk) == 0 {
		return nil
	}
	if _, err := u.file.Write(chunk); err != nil {
		return err
	}
	_, _ = u.hasher.Write(chunk)
	u.written += int64(len(chunk))
	return nil
}

func commitUploadLocked(u *stagedUpload, overwrite bool, expectedSHA string) (proto.FilePutResult, error) {
	sum := hex.EncodeToString(u.hasher.Sum(nil))
	if expectedSHA != "" && !strings.EqualFold(sum, expectedSHA) {
		u.closeAndRemoveLocked()
		return proto.FilePutResult{}, ErrChecksumMismatch
	}
	if err := checkDestinationInRoot(u.root, u.relPath, overwrite); err != nil {
		u.closeAndRemoveLocked()
		return proto.FilePutResult{}, err
	}
	if err := u.file.Sync(); err != nil {
		u.closeAndRemoveLocked()
		return proto.FilePutResult{}, err
	}
	if err := u.file.Close(); err != nil {
		u.file = nil
		u.closeAndRemoveLocked()
		return proto.FilePutResult{}, err
	}
	u.file = nil
	if err := u.root.Rename(u.relTmp, u.relPath); err != nil {
		u.closeAndRemoveLocked()
		return proto.FilePutResult{}, mapRootOpenErr(err)
	}
	_ = u.root.Close()
	u.root = nil
	u.closed = true
	return proto.FilePutResult{
		UploadID:     u.id,
		BytesWritten: u.written,
		Final:        true,
		SHA256:       sum,
	}, nil
}
