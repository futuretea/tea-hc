package fileops

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/futuretea/tea-hc/internal/proto"
)

const (
	MaxTransferBytes = 64 * 1024 * 1024
	MaxChunkBytes    = 512 * 1024
)

var (
	ErrPathOutsideRoots = errors.New("fileops: path is outside allowedRoots")
	ErrSymlinkRefused   = errors.New("fileops: symlink refused")
	ErrInvalidPath      = errors.New("fileops: absolute path required")
	ErrNotRegular       = errors.New("fileops: regular file required")
	ErrTooLarge         = errors.New("fileops: file exceeds 64 MiB limit")
	ErrExists           = errors.New("fileops: destination already exists (set overwrite=true)")
	ErrChecksumMismatch = errors.New("fileops: sha256 mismatch")
	ErrIsDir            = errors.New("fileops: path is a directory")
)

// NormalizeRoots canonicalizes allowed root directories (resolving symlinks).
func NormalizeRoots(roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(roots))
	seen := make(map[string]struct{}, len(roots))
	for _, r := range roots {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			return nil, ErrInvalidPath
		}
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			return nil, err
		}
		realPath, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return nil, fmt.Errorf("fileops: resolve root %q: %w", r, err)
		}
		clean := filepath.Clean(realPath)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out, nil
}

// IsWithinRoots returns true if canonicalPath equals or sits under any canonical root.
func IsWithinRoots(canonicalPath string, canonicalRoots []string) bool {
	_, ok := matchContainingRoot(canonicalPath, canonicalRoots)
	return ok
}

func matchContainingRoot(canonicalPath string, canonicalRoots []string) (string, bool) {
	if len(canonicalRoots) == 0 {
		return "", true
	}
	clean := filepath.Clean(canonicalPath)
	for _, root := range canonicalRoots {
		r := filepath.Clean(root)
		if clean == r {
			return r, true
		}
		prefix := r
		if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
			prefix += string(os.PathSeparator)
		}
		if strings.HasPrefix(clean, prefix) {
			return r, true
		}
	}
	return "", false
}

// ResolvePath validates rawPath is absolute, refuses symlinks at the target,
// resolves parent symlinks, and enforces allowedRoots containment.
func ResolvePath(rawPath string, canonicalRoots []string) (string, error) {
	_, _, resolved, err := resolveWithinRoot(rawPath, canonicalRoots)
	return resolved, err
}

func resolveWithinRoot(rawPath string, canonicalRoots []string) (string, string, string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return "", "", "", ErrInvalidPath
	}
	clean := filepath.Clean(trimmed)
	if info, err := os.Lstat(clean); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", "", ErrSymlinkRefused
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", "", err
	}
	resolved, err := resolveExistingAncestor(clean)
	if err != nil {
		return "", "", "", err
	}
	rootDir, ok := matchContainingRoot(resolved, canonicalRoots)
	if !ok {
		return "", "", "", ErrPathOutsideRoots
	}
	if rootDir == "" {
		rootDir = filepath.Dir(resolved)
	}
	rel, err := filepath.Rel(rootDir, resolved)
	if err != nil {
		return "", "", "", err
	}
	return rootDir, rel, resolved, nil
}

func resolveExistingAncestor(clean string) (string, error) {
	cur := clean
	var tail []string
	for {
		info, err := os.Lstat(cur)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 && len(tail) == 0 {
				return "", ErrSymlinkRefused
			}
			realBase, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil {
				return "", rerr
			}
			for i := len(tail) - 1; i >= 0; i-- {
				realBase = filepath.Join(realBase, tail[i])
			}
			return filepath.Clean(realBase), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func mapRootOpenErr(err error) error {
	if errors.Is(err, syscall.ELOOP) || strings.Contains(err.Error(), "escapes from parent") {
		return ErrSymlinkRefused
	}
	return err
}

func openRegularInRoot(root *os.Root, rel string) (*os.File, os.FileInfo, error) {
	// O_NONBLOCK prevents blocking indefinitely if rel is swapped to a FIFO/device.
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, mapRootOpenErr(err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if st.IsDir() {
		_ = f.Close()
		return nil, nil, ErrIsDir
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrNotRegular
	}
	return f, st, nil
}

// Stat returns metadata (and SHA-256 for regular files within MaxTransferBytes).
func Stat(rawPath string, canonicalRoots []string) (proto.FileStatResult, error) {
	rootDir, rel, _, err := resolveWithinRoot(rawPath, canonicalRoots)
	if err != nil {
		return proto.FileStatResult{}, err
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return proto.FileStatResult{Exists: false}, nil
		}
		return proto.FileStatResult{}, err
	}
	defer root.Close()

	info, err := root.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return proto.FileStatResult{Exists: false}, nil
		}
		return proto.FileStatResult{}, mapRootOpenErr(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return proto.FileStatResult{}, ErrSymlinkRefused
	}
	res := proto.FileStatResult{
		Exists:  true,
		IsDir:   info.IsDir(),
		Size:    info.Size(),
		Mode:    uint32(info.Mode().Perm()),
		ModTime: info.ModTime().UTC().Format(time.RFC3339),
	}
	if info.Mode().IsRegular() && info.Size() <= MaxTransferBytes {
		sum, err := hashRegularInRoot(root, rel)
		if err != nil {
			return proto.FileStatResult{}, err
		}
		res.SHA256 = sum
	}
	return res, nil
}

func hashRegularInRoot(root *os.Root, rel string) (string, error) {
	f, st, err := openRegularInRoot(root, rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if st.Size() > MaxTransferBytes {
		return "", ErrTooLarge
	}
	return hashOpenFileSHA256(f)
}

// ReadChunk reads a bounded chunk at offset from a regular file inside canonicalRoots.
func ReadChunk(rawPath string, offset int64, length int, canonicalRoots []string) (proto.FileGetResult, error) {
	if offset < 0 {
		return proto.FileGetResult{}, fmt.Errorf("fileops: negative offset")
	}
	if length <= 0 || length > MaxChunkBytes {
		length = MaxChunkBytes
	}
	rootDir, rel, _, err := resolveWithinRoot(rawPath, canonicalRoots)
	if err != nil {
		return proto.FileGetResult{}, err
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return proto.FileGetResult{}, err
	}
	defer root.Close()

	info, err := root.Lstat(rel)
	if err != nil {
		return proto.FileGetResult{}, mapRootOpenErr(err)
	}
	if err := validateReadableInfo(info); err != nil {
		return proto.FileGetResult{}, err
	}
	return readRegularChunk(root, rel, offset, length)
}

func validateReadableInfo(info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return ErrSymlinkRefused
	}
	if info.IsDir() {
		return ErrIsDir
	}
	if !info.Mode().IsRegular() {
		return ErrNotRegular
	}
	if info.Size() > MaxTransferBytes {
		return ErrTooLarge
	}
	return nil
}

func readRegularChunk(root *os.Root, rel string, offset int64, length int) (proto.FileGetResult, error) {
	f, st, err := openRegularInRoot(root, rel)
	if err != nil {
		return proto.FileGetResult{}, err
	}
	defer f.Close()

	size := st.Size()
	if size > MaxTransferBytes {
		return proto.FileGetResult{}, ErrTooLarge
	}
	if offset > size {
		offset = size
	}
	buf := make([]byte, min(int64(length), size-offset))
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return proto.FileGetResult{}, err
	}
	buf = buf[:n]
	eof := offset+int64(n) >= size
	res := proto.FileGetResult{
		DataBase64: base64.StdEncoding.EncodeToString(buf),
		Offset:     offset,
		Size:       size,
		EOF:        eof,
	}
	if eof {
		sum, herr := hashOpenFileSHA256(f)
		if herr != nil {
			return proto.FileGetResult{}, herr
		}
		res.SHA256 = sum
	}
	return res, nil
}

func hashOpenFileSHA256(f *os.File) (string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxTransferBytes+1))
	if err != nil {
		return "", err
	}
	if n > MaxTransferBytes {
		return "", ErrTooLarge
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
