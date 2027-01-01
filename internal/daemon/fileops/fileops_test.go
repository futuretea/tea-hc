package fileops_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/proto"
)

func TestFileOpsChunkedPutGetStatAndContainment(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "work")
	outside := filepath.Join(base, "secret")
	_ = os.MkdirAll(allowed, 0o700)
	_ = os.MkdirAll(outside, 0o700)
	_ = os.WriteFile(filepath.Join(outside, "key.txt"), []byte("topsecret"), 0o600)

	roots, err := fileops.NormalizeRoots([]string{allowed})
	if err != nil {
		t.Fatalf("NormalizeRoots: %v", err)
	}

	// Path traversal and symlink escape must be refused.
	if _, err := fileops.Stat(filepath.Join(allowed, "..", "secret", "key.txt"), roots); !errors.Is(err, fileops.ErrPathOutsideRoots) {
		t.Fatalf("expected ErrPathOutsideRoots, got %v", err)
	}
	escapeLink := filepath.Join(allowed, "escape.txt")
	_ = os.Symlink(filepath.Join(outside, "key.txt"), escapeLink)
	if _, err := fileops.Stat(escapeLink, roots); !errors.Is(err, fileops.ErrSymlinkRefused) {
		t.Fatalf("expected ErrSymlinkRefused, got %v", err)
	}

	// Multi-chunk upload (> 1 MiB) with SHA-256 verification.
	payload := bytes.Repeat([]byte("hello-phase2-chunk\n"), 60000)
	sumBytes := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sumBytes[:])
	target := filepath.Join(allowed, "sub", "data.bin")

	sm := fileops.NewStageManager()
	defer sm.CloseAll()

	var uploadID string
	for off := 0; off < len(payload); off += fileops.MaxChunkBytes {
		end := min(off+fileops.MaxChunkBytes, len(payload))
		isFinal := end == len(payload)
		res, err := sm.Put(proto.FilePutParams{
			UploadID:       uploadID,
			Path:           target,
			Offset:         int64(off),
			DataBase64:     base64.StdEncoding.EncodeToString(payload[off:end]),
			Final:          isFinal,
			ExpectedSHA256: wantSHA,
		}, roots)
		if err != nil {
			t.Fatalf("Put offset=%d: %v", off, err)
		}
		uploadID = res.UploadID
		if isFinal && (!res.Final || res.SHA256 != wantSHA) {
			t.Fatalf("unexpected final Put result: %+v", res)
		}
	}

	// Second Put without overwrite must fail with ErrExists.
	if _, err := sm.Put(proto.FilePutParams{
		Path:       target,
		DataBase64: base64.StdEncoding.EncodeToString([]byte("x")),
		Final:      true,
	}, roots); !errors.Is(err, fileops.ErrExists) {
		t.Fatalf("expected ErrExists without overwrite, got %v", err)
	}

	// Stat & chunked ReadChunk round-trip.
	st, err := fileops.Stat(target, roots)
	if err != nil || !st.Exists || st.Size != int64(len(payload)) || st.SHA256 != wantSHA {
		t.Fatalf("Stat mismatch: %+v err=%v", st, err)
	}
	var rebuilt bytes.Buffer
	var off int64
	var gotSHA string
	for {
		chunk, err := fileops.ReadChunk(target, off, fileops.MaxChunkBytes, roots)
		if err != nil {
			t.Fatalf("ReadChunk offset=%d: %v", off, err)
		}
		b, _ := base64.StdEncoding.DecodeString(chunk.DataBase64)
		rebuilt.Write(b)
		off += int64(len(b))
		if chunk.EOF {
			gotSHA = chunk.SHA256
			break
		}
	}
	if !bytes.Equal(rebuilt.Bytes(), payload) || gotSHA != wantSHA {
		t.Fatalf("ReadChunk round-trip mismatch: len=%d sha=%s", rebuilt.Len(), gotSHA)
	}

	// Unfinished upload temp file is cleaned up on CloseAll.
	abortedTarget := filepath.Join(allowed, "aborted.bin")
	if _, err := sm.Put(proto.FilePutParams{
		Path:       abortedTarget,
		DataBase64: base64.StdEncoding.EncodeToString([]byte("partial")),
		Final:      false,
	}, roots); err != nil {
		t.Fatalf("partial Put: %v", err)
	}
	sm.CloseAll()
	entries, _ := os.ReadDir(allowed)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == "" && e.Name()[0] == '.' {
			t.Fatalf("leaked temp file after CloseAll: %s", e.Name())
		}
	}
}

func TestFileOpsSecurityRegressions(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "work")
	_ = os.MkdirAll(allowed, 0o700)
	roots, err := fileops.NormalizeRoots([]string{allowed})
	if err != nil {
		t.Fatalf("NormalizeRoots: %v", err)
	}

	// P2-13: Whitespace-only root entry must fail closed instead of silently becoming unrestricted.
	if _, err := fileops.NormalizeRoots([]string{"   "}); !errors.Is(err, fileops.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for blank root, got %v", err)
	}

	// P1-7: FIFO inside allowedRoots must be rejected immediately without blocking.
	fifoPath := filepath.Join(allowed, "pipe.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	if _, err := fileops.ReadChunk(fifoPath, 0, 64, roots); !errors.Is(err, fileops.ErrNotRegular) {
		t.Fatalf("expected ErrNotRegular on FIFO, got %v", err)
	}

	// P0-4: Concurrent Put + CloseAll must be race-free, enforce cap, and leak zero temp files.
	sm := fileops.NewStageManager()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			target := filepath.Join(allowed, "race-"+string(rune('a'+idx))+".bin")
			res, err := sm.Put(proto.FilePutParams{
				Path:       target,
				DataBase64: base64.StdEncoding.EncodeToString([]byte("part1")),
				Final:      false,
			}, roots)
			if err == nil {
				_, _ = sm.Put(proto.FilePutParams{
					UploadID:   res.UploadID,
					Path:       target,
					Offset:     5,
					DataBase64: base64.StdEncoding.EncodeToString([]byte("part2")),
					Final:      false,
				}, roots)
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		sm.CloseAll()
	}()
	wg.Wait()
	sm.CloseAll()

	// After CloseAll, no new uploads can start and no temp files remain.
	if _, err := sm.Put(proto.FilePutParams{
		Path:       filepath.Join(allowed, "after-close.bin"),
		DataBase64: base64.StdEncoding.EncodeToString([]byte("x")),
		Final:      true,
	}, roots); err == nil {
		t.Fatalf("expected Put after CloseAll to fail")
	}
	entries, _ := os.ReadDir(allowed)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tea-hc-put-") {
			t.Fatalf("leaked temp file after concurrent CloseAll: %s", e.Name())
		}
	}
}
