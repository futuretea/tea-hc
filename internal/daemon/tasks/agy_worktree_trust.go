package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	maxGitMetaFileBytes       = 4096
	maxGitWorktreeOutputBytes = 1024 * 1024
	gitPlumbingTimeout        = 2 * time.Second
)

type agySessionTrustSettings struct {
	TrustedWorkspaces []string `json:"trustedWorkspaces"`
}

// resolveAgyHerdrTrustSettings returns the canonical cwd and session-only Agy
// --settings JSON value iff rawCwd is verified to be either an owner-enrolled
// non-bare main Git repository root or a genuine registered linked worktree of
// one. Symlink/path substitution (including relative symlink/../ traversal),
// forged .git files, ambiguity, bare repos, or missing/failing git fail closed
// so Agy falls back to its normal interactive workspace trust prompt.
func resolveAgyHerdrTrustSettings(ctx context.Context, rawCwd string, enrolledRepos []string) (string, string, bool) {
	cwd, _, settings, ok := resolveAgyHerdrWorktree(ctx, rawCwd, enrolledRepos)
	return cwd, settings, ok
}

// resolveAgyHerdrWorktree returns the verified canonical repository identity from
// the same authoritative membership check, so startup policy need not guess it.
func resolveAgyHerdrWorktree(ctx context.Context, rawCwd string, enrolledRepos []string) (string, string, string, bool) {
	if len(enrolledRepos) == 0 {
		return "", "", "", false
	}
	canonicalCwd, ok := canonicalStrictDir(rawCwd)
	if !ok {
		return "", "", "", false
	}
	repoRoot, expectedGitDir, ok := resolveCandidateRepoAndGitDir(canonicalCwd)
	if !ok || !isEnrolledRepoRoot(repoRoot, enrolledRepos) {
		return "", "", "", false
	}
	if !verifyAuthoritativeGitMembership(ctx, repoRoot, canonicalCwd, expectedGitDir) {
		return "", "", "", false
	}
	settingsJSON, ok := marshalAgyTrustedWorkspaceSettings(canonicalCwd)
	if !ok {
		return "", "", "", false
	}
	return canonicalCwd, repoRoot, settingsJSON, true
}

func marshalAgyTrustedWorkspaceSettings(canonicalCwd string) (string, bool) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(agySessionTrustSettings{TrustedWorkspaces: []string{canonicalCwd}}); err != nil {
		return "", false
	}
	return strings.TrimSuffix(buf.String(), "\n"), true
}

func cleanExactAbsPath(raw string) (string, bool) {
	if strings.ContainsAny(raw, "\x00\r\n") {
		return "", false
	}
	p := strings.TrimSpace(raw)
	if !filepath.IsAbs(p) {
		return "", false
	}
	trimmed := trimSingleTrailingSep(p)
	if filepath.Clean(trimmed) != trimmed {
		return "", false
	}
	return trimmed, true
}

func trimSingleTrailingSep(p string) string {
	if len(p) > 1 && strings.HasSuffix(p, string(os.PathSeparator)) {
		return strings.TrimSuffix(p, string(os.PathSeparator))
	}
	return p
}

func verifyCanonicalTarget(clean string, wantDir bool) (string, bool) {
	info, err := os.Lstat(clean)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	typeOK := info.Mode().IsRegular()
	if wantDir {
		typeOK = info.IsDir()
	}
	if !typeOK {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || resolved != clean {
		return "", false
	}
	return clean, true
}

func canonicalStrictDir(raw string) (string, bool) {
	clean, ok := cleanExactAbsPath(raw)
	if !ok || clean == string(os.PathSeparator) {
		return "", false
	}
	return verifyCanonicalTarget(clean, true)
}

// walkNoSymlinkPath resolves rawTarget relative to canonical baseDir without
// lexically erasing symlinks via filepath.Clean before Lstat. Any symlink or
// missing component encountered along the path (even before "..") fails closed.
func walkNoSymlinkPath(baseDir, rawTarget string, wantDir bool) (string, bool) {
	if rawTarget == "" || strings.ContainsAny(rawTarget, "\x00\r\n") {
		return "", false
	}
	if filepath.IsAbs(rawTarget) {
		clean, ok := cleanExactAbsPath(rawTarget)
		if !ok {
			return "", false
		}
		return verifyCanonicalTarget(clean, wantDir)
	}
	cur := baseDir
	parts := strings.Split(trimSingleTrailingSep(rawTarget), string(os.PathSeparator))
	for i, seg := range parts {
		next, ok := stepNoSymlinkSegment(cur, seg, i < len(parts)-1)
		if !ok {
			return "", false
		}
		cur = next
	}
	return verifyCanonicalTarget(cur, wantDir)
}

func stepNoSymlinkSegment(cur, seg string, needDir bool) (string, bool) {
	if seg == "" || seg == "." {
		return "", false
	}
	next := filepath.Join(cur, seg)
	if seg == ".." {
		next = filepath.Dir(cur)
		if next == cur {
			return "", false
		}
		needDir = true
	}
	info, err := os.Lstat(next)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || (needDir && !info.IsDir()) {
		return "", false
	}
	return next, true
}

func resolveCandidateRepoAndGitDir(canonicalCwd string) (string, string, bool) {
	dotGit := filepath.Join(canonicalCwd, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return "", "", false
	}
	if info.IsDir() {
		return canonicalCwd, dotGit, true
	}
	if !info.Mode().IsRegular() {
		return "", "", false
	}
	return resolveLinkedWorktreePointers(canonicalCwd, dotGit)
}

func resolveLinkedWorktreePointers(canonicalCwd, expectedDotGit string) (string, string, bool) {
	dotGitLine, ok := readSingleLineGitMetaFile(expectedDotGit)
	if !ok || !strings.HasPrefix(dotGitLine, "gitdir: ") {
		return "", "", false
	}
	gitDirPath, ok := walkNoSymlinkPath(canonicalCwd, strings.TrimPrefix(dotGitLine, "gitdir: "), true)
	if !ok {
		return "", "", false
	}
	worktreesDir := filepath.Dir(gitDirPath)
	commonDir := filepath.Dir(worktreesDir)
	if filepath.Base(worktreesDir) != "worktrees" || filepath.Base(commonDir) != ".git" {
		return "", "", false
	}
	if !verifyAdminBackPointers(gitDirPath, commonDir, expectedDotGit) {
		return "", "", false
	}
	return filepath.Dir(commonDir), gitDirPath, true
}

func verifyAdminBackPointers(gitDirPath, commonDir, expectedDotGit string) bool {
	commonLine, ok := readSingleLineGitMetaFile(filepath.Join(gitDirPath, "commondir"))
	if !ok {
		return false
	}
	if resolved, ok := walkNoSymlinkPath(gitDirPath, commonLine, true); !ok || resolved != commonDir {
		return false
	}
	gitdirLine, ok := readSingleLineGitMetaFile(filepath.Join(gitDirPath, "gitdir"))
	if !ok {
		return false
	}
	resolved, ok := walkNoSymlinkPath(gitDirPath, gitdirLine, false)
	return ok && resolved == expectedDotGit
}

func isEnrolledRepoRoot(repoRoot string, enrolledRepos []string) bool {
	if _, ok := canonicalStrictDir(repoRoot); !ok {
		return false
	}
	for _, raw := range enrolledRepos {
		if enrolled, ok := canonicalStrictDir(raw); ok && enrolled == repoRoot {
			return true
		}
	}
	return false
}

func verifyAuthoritativeGitMembership(ctx context.Context, repoRoot, canonicalCwd, expectedGitDir string) bool {
	commonDir := filepath.Join(repoRoot, ".git")
	if _, ok := verifyCanonicalTarget(commonDir, true); !ok {
		return false
	}
	if !verifyGitRevParse(ctx, repoRoot, repoRoot, commonDir, commonDir) {
		return false
	}
	if canonicalCwd != repoRoot && !verifyGitRevParse(ctx, canonicalCwd, canonicalCwd, expectedGitDir, commonDir) {
		return false
	}
	out, ok := runGitPlumbing(ctx, repoRoot, "worktree", "list", "--porcelain")
	return ok && matchSingleValidPorcelainWorktree(out, canonicalCwd)
}

func verifyGitRevParse(ctx context.Context, dir, wantTop, wantGitDir, wantCommon string) bool {
	out, ok := runGitPlumbing(ctx, dir, "rev-parse", "--path-format=absolute",
		"--show-toplevel", "--git-dir", "--git-common-dir", "--is-bare-repository")
	if !ok {
		return false
	}
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(out, "\r\n", "\n"), "\n"), "\n")
	return len(lines) == 4 && lines[0] == wantTop && lines[1] == wantGitDir && lines[2] == wantCommon && lines[3] == "false"
}

func runGitPlumbing(ctx context.Context, dir string, args ...string) (string, bool) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", false
	}
	gctx, cancel := context.WithTimeout(ctx, gitPlumbingTimeout)
	defer cancel()
	fullArgs := append([]string{
		"-C", dir, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null",
		"-c", "protocol.file.allow=never", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
	}, args...)
	cmd := exec.CommandContext(gctx, "git", fullArgs...)
	cmd.Env = sanitizedGitEnv(os.Environ())
	out := &limitedWriter{limit: maxGitWorktreeOutputBytes}
	cmd.Stdout, cmd.Stderr = out, io.Discard
	if err := cmd.Run(); err != nil || out.overflow {
		return "", false
	}
	return out.buf.String(), true
}

func sanitizedGitEnv(environ []string) []string {
	out := make([]string, 0, len(environ)+4)
	for _, entry := range environ {
		if k, _, ok := strings.Cut(entry, "="); ok && !strings.HasPrefix(strings.ToUpper(k), "GIT_") {
			out = append(out, entry)
		}
	}
	return append(out, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
}

func readSingleLineGitMetaFile(path string) (string, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxGitMetaFileBytes {
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxGitMetaFileBytes+1))
	if err != nil || int64(len(raw)) > maxGitMetaFileBytes || bytes.IndexByte(raw, 0) >= 0 {
		return "", false
	}
	text := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if text == "" || strings.ContainsAny(text, "\r\n") {
		return "", false
	}
	return text, true
}

type limitedWriter struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	origLen := len(p)
	if rem := w.limit - w.buf.Len(); rem <= 0 {
		w.overflow = true
	} else {
		if len(p) > rem {
			w.overflow = true
			p = p[:rem]
		}
		_, _ = w.buf.Write(p)
	}
	return origLen, nil
}

func matchSingleValidPorcelainWorktree(output, canonicalCwd string) bool {
	matches, valid := 0, false
	for _, stanza := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n\n") {
		if strings.TrimSpace(stanza) == "" {
			continue
		}
		path, head, bad := parsePorcelainStanza(stanza)
		if path == canonicalCwd {
			matches++
			valid = !bad && isValidGitOID(head)
		}
	}
	return matches == 1 && valid
}

func parsePorcelainStanza(stanza string) (path, head string, bad bool) {
	for _, line := range strings.Split(stanza, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "HEAD "):
			head = strings.TrimPrefix(line, "HEAD ")
		case line == "bare" || line == "prunable" || strings.HasPrefix(line, "prunable "):
			bad = true
		}
	}
	return path, head, bad
}

func isValidGitOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
