package tasks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgyTrustRejectsRelativeGitdirSymlinkTraversal(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	owner := filepath.Join(root, "repo")
	other := filepath.Join(root, "foreign", "repo")
	wt := filepath.Join(root, "wt1")
	for _, repo := range []string{owner, other} {
		runSyntheticGit(t, "init", "-q", repo)
		runSyntheticGit(t, "-C", repo, "-c", "user.name=tester", "-c", "user.email=tester@example.invalid", "commit", "-q", "--allow-empty", "-m", "init")
	}
	runSyntheticGit(t, "-C", owner, "worktree", "add", "-q", "-b", "own", wt)
	runSyntheticGit(t, "-C", other, "worktree", "add", "-q", "-b", "other", filepath.Join(root, "foreign", "wt1"))
	target := filepath.Join(root, "foreign", "inner", "sub")
	if err := os.MkdirAll(target, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(wt, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: link/../../repo/.git/worktrees/wt1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", wt, "rev-parse", "--path-format=absolute", "--git-common-dir")
	cmd.Env = sanitizedGitEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git fixture: %v: %s", err, out)
	}
	actual := strings.TrimSpace(string(out))
	if actual != filepath.Join(other, ".git") {
		t.Fatalf("fixture expected unrelated Git common dir, got %q", actual)
	}
	if _, _, ok := resolveAgyHerdrTrustSettings(context.Background(), wt, []string{owner}); ok {
		t.Fatal("trusted a worktree whose actual Git common dir is unrelated")
	}
}
