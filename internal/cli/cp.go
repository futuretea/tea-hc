package cli

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/futuretea/tea-hc/internal/daemon/fileops"
	"github.com/futuretea/tea-hc/internal/proto"
)

func cmdCopy(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["cp"])
		return ExitOK
	}
	src, dst, overwrite, code := parseCopyArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	if strings.HasPrefix(dst, ":") {
		return uploadFile(ctx, tc, g, src, strings.TrimPrefix(dst, ":"), overwrite, stdio)
	}
	return downloadFile(ctx, tc, g, strings.TrimPrefix(src, ":"), dst, overwrite, stdio)
}

func parseCopyArgs(g *globalOpts, args []string, stdio IO) (string, string, bool, int) {
	fs := newSubFlagSet("cp", g, stdio.Stderr)
	overwrite := fs.Bool("overwrite", false, "overwrite destination file if it exists")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return "", "", false, ExitUsage
	}
	if len(pos) != 2 {
		fmt.Fprintln(stdio.Stderr, "tea-hc cp: usage: tea-hc cp <local> :<remote> or tea-hc cp :<remote> <local>")
		return "", "", false, ExitUsage
	}
	src, dst := strings.TrimSpace(pos[0]), strings.TrimSpace(pos[1])
	srcRemote := strings.HasPrefix(src, ":")
	dstRemote := strings.HasPrefix(dst, ":")
	if srcRemote == dstRemote {
		fmt.Fprintln(stdio.Stderr, "tea-hc cp: exactly one of <src> or <dst> must start with ':' to denote the remote path")
		return "", "", false, ExitUsage
	}
	return src, dst, *overwrite, ExitOK
}

func uploadFile(ctx context.Context, tc *targetConn, g globalOpts, localPath, remotePath string, overwrite bool, stdio IO) int {
	data, sum, code := readLocalFileForUpload(localPath, stdio)
	if code != ExitOK {
		return code
	}
	var (
		uploadID string
		lastRes  proto.FilePutResult
	)
	for off := 0; off <= len(data); off += fileops.MaxChunkBytes {
		end := min(off+fileops.MaxChunkBytes, len(data))
		final := end == len(data)
		rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
		raw, err := tc.client.Request(rctx, "file.put", proto.FilePutParams{
			UploadID:       uploadID,
			Path:           remotePath,
			Offset:         int64(off),
			DataBase64:     base64.StdEncoding.EncodeToString(data[off:end]),
			Final:          final,
			Overwrite:      overwrite,
			ExpectedSHA256: sum,
		})
		cancel()
		if err != nil {
			return reportRPCError(stdio.Stderr, err, tc.secrets)
		}
		if err := json.Unmarshal(raw, &lastRes); err != nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc cp: invalid file.put response: %v\n", err)
			return ExitError
		}
		uploadID = lastRes.UploadID
		if final {
			break
		}
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{
			"direction": "upload",
			"src":       localPath,
			"dst":       remotePath,
			"bytes":     lastRes.BytesWritten,
			"sha256":    lastRes.SHA256,
		})
	}
	fmt.Fprintf(stdio.Stdout, "uploaded %d bytes -> :%s (sha256=%s)\n", lastRes.BytesWritten, remotePath, lastRes.SHA256)
	return ExitOK
}

func readLocalFileForUpload(localPath string, stdio IO) ([]byte, string, int) {
	f, err := os.OpenFile(localPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			fmt.Fprintln(stdio.Stderr, "tea-hc cp: source must be a regular non-symlink file")
			return nil, "", ExitUsage
		}
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: %v\n", err)
		return nil, "", ExitError
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: %v\n", err)
		return nil, "", ExitError
	}
	if !info.Mode().IsRegular() {
		fmt.Fprintln(stdio.Stderr, "tea-hc cp: source must be a regular non-symlink file")
		return nil, "", ExitUsage
	}
	if info.Size() > fileops.MaxTransferBytes {
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: file exceeds %d byte limit\n", fileops.MaxTransferBytes)
		return nil, "", ExitUsage
	}
	data, err := io.ReadAll(io.LimitReader(f, fileops.MaxTransferBytes+1))
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: %v\n", err)
		return nil, "", ExitError
	}
	if len(data) > fileops.MaxTransferBytes {
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: file exceeds %d byte limit\n", fileops.MaxTransferBytes)
		return nil, "", ExitUsage
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]), ExitOK
}

func downloadFile(ctx context.Context, tc *targetConn, g globalOpts, remotePath, localPath string, overwrite bool, stdio IO) int {
	if code := checkLocalDownloadDest(localPath, overwrite, stdio); code != ExitOK {
		return code
	}
	dir := filepath.Dir(localPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: mkdir %s: %v\n", dir, err)
		return ExitError
	}
	tmp, err := os.CreateTemp(dir, ".tea-hc-cp-*")
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: temp file: %v\n", err)
		return ExitError
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}

	written, gotSHA, remoteSHA, code := streamRemoteToTemp(ctx, tc, g, remotePath, tmp, stdio)
	if code != ExitOK {
		cleanup()
		return code
	}
	if remoteSHA != "" && !strings.EqualFold(gotSHA, remoteSHA) {
		cleanup()
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: sha256 mismatch (local=%s remote=%s)\n", gotSHA, remoteSHA)
		return ExitError
	}
	if err := commitTempDownload(tmp, tmpName, localPath); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: commit %s: %v\n", localPath, err)
		return ExitError
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{
			"direction": "download",
			"src":       remotePath,
			"dst":       localPath,
			"bytes":     written,
			"sha256":    gotSHA,
		})
	}
	fmt.Fprintf(stdio.Stdout, "downloaded %d bytes -> %s (sha256=%s)\n", written, localPath, gotSHA)
	return ExitOK
}

func checkLocalDownloadDest(localPath string, overwrite bool, stdio IO) int {
	info, err := os.Lstat(localPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ExitOK
		}
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: %v\n", err)
		return ExitError
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		fmt.Fprintln(stdio.Stderr, "tea-hc cp: refusing to overwrite directory or symlink")
		return ExitUsage
	}
	if !overwrite {
		fmt.Fprintf(stdio.Stderr, "tea-hc cp: destination %q exists (pass --overwrite)\n", localPath)
		return ExitUsage
	}
	return ExitOK
}

func streamRemoteToTemp(ctx context.Context, tc *targetConn, g globalOpts, remotePath string, tmp *os.File, stdio IO) (int64, string, string, int) {
	hasher := sha256.New()
	var offset int64
	for {
		rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
		raw, err := tc.client.Request(rctx, "file.get", proto.FileGetParams{
			Path:   remotePath,
			Offset: offset,
			Length: fileops.MaxChunkBytes,
		})
		cancel()
		if err != nil {
			return 0, "", "", reportRPCError(stdio.Stderr, err, tc.secrets)
		}
		var chunk proto.FileGetResult
		if err := json.Unmarshal(raw, &chunk); err != nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc cp: invalid file.get response: %v\n", err)
			return 0, "", "", ExitError
		}
		b, derr := base64.StdEncoding.DecodeString(chunk.DataBase64)
		if derr != nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc cp: invalid chunk base64: %v\n", derr)
			return 0, "", "", ExitError
		}
		if offset+int64(len(b)) > fileops.MaxTransferBytes {
			fmt.Fprintln(stdio.Stderr, "tea-hc cp: remote stream exceeded 64 MiB limit")
			return 0, "", "", ExitError
		}
		if _, err := io.MultiWriter(tmp, hasher).Write(b); err != nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc cp: write temp file: %v\n", err)
			return 0, "", "", ExitError
		}
		offset += int64(len(b))
		if chunk.EOF {
			return offset, hex.EncodeToString(hasher.Sum(nil)), chunk.SHA256, ExitOK
		}
		if len(b) == 0 {
			fmt.Fprintln(stdio.Stderr, "tea-hc cp: unexpected empty chunk before EOF")
			return 0, "", "", ExitError
		}
	}
}

func commitTempDownload(tmp *os.File, tmpName, localPath string) error {
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, localPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
