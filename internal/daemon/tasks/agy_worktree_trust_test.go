package tasks

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

type trustTestFixture struct {
	root         string
	reposDir     string
	worktreesDir string
	ownerRepo    string
	wtFeature    string
	wtDetached   string
	wtRelative   string
	otherRepo    string
	otherWT      string
	bareRepo     string
	bareWT       string
	plainDir     string
}

func runSyntheticGit(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = sanitizedGitEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func newSyntheticTrustFixture(t *testing.T) trustTestFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary required for worktree trust tests")
	}
	rawRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", rawRoot, err)
	}

	reposDir := filepath.Join(root, "repos")
	worktreesDir := filepath.Join(root, "worktrees")
	ownerRepo := filepath.Join(reposDir, "owner-repo")
	wtFeature := filepath.Join(worktreesDir, "wt-feature")
	wtDetached := filepath.Join(worktreesDir, "wt-detached")
	wtRelative := filepath.Join(worktreesDir, "wt-relative")
	otherRepo := filepath.Join(reposDir, "other-repo")
	otherWT := filepath.Join(worktreesDir, "other-wt")
	bareRepo := filepath.Join(reposDir, "bare-repo.git")
	bareWT := filepath.Join(worktreesDir, "bare-wt")
	plainDir := filepath.Join(root, "plain-dir")

	for _, d := range []string{reposDir, worktreesDir, plainDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	initRepo := func(repoPath string) {
		runSyntheticGit(t, "init", "-q", repoPath)
		runSyntheticGit(t, "-C", repoPath, "-c", "user.name=tester", "-c", "user.email=tester@example.invalid", "commit", "-q", "--allow-empty", "-m", "initial")
	}
	initRepo(ownerRepo)
	runSyntheticGit(t, "-C", ownerRepo, "worktree", "add", "-q", wtFeature, "-b", "feat-1")
	runSyntheticGit(t, "-C", ownerRepo, "worktree", "add", "-q", "--detach", wtDetached, "HEAD")
	runSyntheticGit(t, "-C", ownerRepo, "worktree", "add", "-q", wtRelative, "-b", "feat-rel")

	// Convert wtRelative metadata to relative pointers (Git 2.48+ worktree.useRelativePaths style).
	relAdminDir := filepath.Join(ownerRepo, ".git", "worktrees", "wt-relative")
	relToAdmin, err := filepath.Rel(wtRelative, relAdminDir)
	if err != nil {
		t.Fatalf("filepath.Rel to admin: %v", err)
	}
	relToDotGit, err := filepath.Rel(relAdminDir, filepath.Join(wtRelative, ".git"))
	if err != nil {
		t.Fatalf("filepath.Rel to .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtRelative, ".git"), []byte("gitdir: "+relToAdmin+"\n"), 0o644); err != nil {
		t.Fatalf("write relative .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(relAdminDir, "gitdir"), []byte(relToDotGit+"\n"), 0o644); err != nil {
		t.Fatalf("write relative admin gitdir: %v", err)
	}

	initRepo(otherRepo)
	runSyntheticGit(t, "-C", otherRepo, "worktree", "add", "-q", otherWT, "-b", "other-b")

	runSyntheticGit(t, "init", "-q", "--bare", bareRepo)
	runSyntheticGit(t, "-C", ownerRepo, "push", "-q", bareRepo, "HEAD:refs/heads/main")
	runSyntheticGit(t, "--git-dir="+bareRepo, "worktree", "add", "-q", bareWT, "main")

	return trustTestFixture{
		root:         root,
		reposDir:     reposDir,
		worktreesDir: worktreesDir,
		ownerRepo:    ownerRepo,
		wtFeature:    wtFeature,
		wtDetached:   wtDetached,
		wtRelative:   wtRelative,
		otherRepo:    otherRepo,
		otherWT:      otherWT,
		bareRepo:     bareRepo,
		bareWT:       bareWT,
		plainDir:     plainDir,
	}
}

func runOneHerdrAgyTask(t *testing.T, enrolled []string, req proto.TaskCreateParams) hcclient.RunParams {
	t.Helper()
	return runOneHerdrAgyTaskWithPolicy(t, enrolled, nil, req)
}

func runOneHerdrAgyTaskWithPolicy(t *testing.T, enrolled, autoApprove []string, req proto.TaskCreateParams) hcclient.RunParams {
	t.Helper()
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	reg := newTestRegistryWithBin(t, binDir, `true`, "")

	runCh := make(chan hcclient.RunParams, 1)
	host := &fakeHerdrHost{
		available: true,
		onCreate: func(_ hcclient.Terminal, params hcclient.RunParams) {
			runCh <- params
		},
	}
	mgr, err := NewManager(Config{
		Dir:                         filepath.Join(dir, "tasks"),
		Registry:                    reg,
		HerdrHost:                   host,
		AgyTrustedWorktreeRepos:     enrolled,
		AgyAutoApproveWorktreeRepos: autoApprove,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if req.Agent == "" {
		req.Agent = "agy"
	}
	if req.Backend == "" {
		req.Backend = proto.TaskBackendHerdr
	}
	if req.Prompt == "" {
		req.Prompt = "verify"
	}
	if req.TimeoutSec == 0 {
		req.TimeoutSec = 30
	}
	if _, err := mgr.Create("primary", req); err != nil {
		t.Fatalf("mgr.Create: %v", err)
	}

	select {
	case params := <-runCh:
		return params
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for CreateHerdrTerminal")
		return hcclient.RunParams{}
	}
}

func assertExactTrustedArgv(t *testing.T, params hcclient.RunParams, wantCwd string, wantArgv []string) {
	t.Helper()
	if !slices.Equal(params.Argv, wantArgv) {
		t.Fatalf("unexpected argv:\n got: %#v\nwant: %#v", params.Argv, wantArgv)
	}
	if params.Cwd != wantCwd {
		t.Fatalf("unexpected RunParams.Cwd: got %q want %q", params.Cwd, wantCwd)
	}
	if params.Line != "" {
		t.Fatalf("expected direct argv exec with empty shell Line, got %q", params.Line)
	}
	settingsIdx := slices.Index(params.Argv, "--settings")
	if settingsIdx < 0 || settingsIdx+1 >= len(params.Argv) {
		t.Fatalf("missing --settings JSON value in argv: %#v", params.Argv)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(params.Argv[settingsIdx+1]), &parsed); err != nil {
		t.Fatalf("invalid --settings JSON %q: %v", params.Argv[settingsIdx+1], err)
	}
	if len(parsed) != 1 {
		t.Fatalf("expected ONLY trustedWorkspaces key in --settings, got %#v", parsed)
	}
	rawList, ok := parsed["trustedWorkspaces"].([]any)
	if !ok || len(rawList) != 1 || rawList[0] != wantCwd {
		t.Fatalf("unexpected trustedWorkspaces value: %#v (want [%q])", parsed["trustedWorkspaces"], wantCwd)
	}
	for _, arg := range params.Argv {
		if strings.Contains(arg, "dangerously-skip-permissions") || strings.Contains(arg, "autoApprove") {
			t.Fatalf("forbidden permission override in argv: %#v", params.Argv)
		}
	}
}

func assertUntrustedExactArgv(t *testing.T, params hcclient.RunParams, wantArgv []string) {
	t.Helper()
	if !slices.Equal(params.Argv, wantArgv) {
		t.Fatalf("expected unapproved task to keep exact default argv:\n got: %#v\nwant: %#v", params.Argv, wantArgv)
	}
	if params.Line != "" {
		t.Fatalf("expected empty shell Line, got %q", params.Line)
	}
	for _, arg := range params.Argv {
		if arg == "--settings" || strings.HasPrefix(arg, "--settings=") || strings.Contains(arg, "trustedWorkspaces") {
			t.Fatalf("unexpected trust settings injection for unapproved cwd: %#v", params.Argv)
		}
	}
}

func TestAgyHerdrWorktreeTrustPositiveCases(t *testing.T) {
	fx := newSyntheticTrustFixture(t)
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fakeHome, "xdg"))

	t.Run("enrolled-main-repo-root", func(t *testing.T) {
		params := runOneHerdrAgyTask(t, []string{fx.ownerRepo}, proto.TaskCreateParams{
			Prompt: "check main",
			Cwd:    fx.ownerRepo,
		})
		wantSettings := `{"trustedWorkspaces":[` + mustJSONQuote(t, fx.ownerRepo) + `]}`
		assertExactTrustedArgv(t, params, fx.ownerRepo, []string{
			"agy", "--settings", wantSettings, "--prompt-interactive=check main",
		})
	})

	t.Run("registered-linked-worktree-with-session-and-model", func(t *testing.T) {
		params := runOneHerdrAgyTask(t, []string{fx.ownerRepo}, proto.TaskCreateParams{
			Prompt:    "fix tests",
			Cwd:       fx.wtFeature,
			SessionID: "conv-12",
			Model:     "flash",
		})
		wantSettings := `{"trustedWorkspaces":[` + mustJSONQuote(t, fx.wtFeature) + `]}`
		assertExactTrustedArgv(t, params, fx.wtFeature, []string{
			"agy", "--conversation", "conv-12", "--model", "flash", "--settings", wantSettings, "--prompt-interactive=fix tests",
		})
	})

	t.Run("registered-linked-worktree-trailing-slash-normalized", func(t *testing.T) {
		params := runOneHerdrAgyTask(t, []string{fx.ownerRepo}, proto.TaskCreateParams{
			Prompt: "check slash",
			Cwd:    fx.wtFeature + string(os.PathSeparator),
		})
		wantSettings := `{"trustedWorkspaces":[` + mustJSONQuote(t, fx.wtFeature) + `]}`
		assertExactTrustedArgv(t, params, fx.wtFeature, []string{
			"agy", "--settings", wantSettings, "--prompt-interactive=check slash",
		})
	})

	t.Run("registered-detached-head-worktree", func(t *testing.T) {
		params := runOneHerdrAgyTask(t, []string{fx.ownerRepo}, proto.TaskCreateParams{
			Prompt: "detached check",
			Cwd:    fx.wtDetached,
		})
		wantSettings := `{"trustedWorkspaces":[` + mustJSONQuote(t, fx.wtDetached) + `]}`
		assertExactTrustedArgv(t, params, fx.wtDetached, []string{
			"agy", "--settings", wantSettings, "--prompt-interactive=detached check",
		})
	})

	t.Run("registered-relative-gitdir-worktree", func(t *testing.T) {
		params := runOneHerdrAgyTask(t, []string{fx.ownerRepo}, proto.TaskCreateParams{
			Prompt: "rel check",
			Cwd:    fx.wtRelative,
		})
		wantSettings := `{"trustedWorkspaces":[` + mustJSONQuote(t, fx.wtRelative) + `]}`
		assertExactTrustedArgv(t, params, fx.wtRelative, []string{
			"agy", "--settings", wantSettings, "--prompt-interactive=rel check",
		})
	})

	t.Run("hostile-ambient-git-env-ignored", func(t *testing.T) {
		t.Setenv("GIT_DIR", filepath.Join(fx.otherRepo, ".git"))
		t.Setenv("GIT_WORK_TREE", fx.otherRepo)
		params := runOneHerdrAgyTask(t, []string{fx.ownerRepo}, proto.TaskCreateParams{
			Prompt: "env check",
			Cwd:    fx.wtFeature,
		})
		wantSettings := `{"trustedWorkspaces":[` + mustJSONQuote(t, fx.wtFeature) + `]}`
		assertExactTrustedArgv(t, params, fx.wtFeature, []string{
			"agy", "--settings", wantSettings, "--prompt-interactive=env check",
		})
	})

	// Global Agy config / HOME directories must never be created or modified.
	if entries, err := os.ReadDir(fakeHome); err != nil || len(entries) != 0 {
		t.Fatalf("expected zero global settings writes under HOME, got entries=%v err=%v", entries, err)
	}
}

func TestAgyHerdrWorktreeTrustNegativeAndForgeryCases(t *testing.T) {
	fx := newSyntheticTrustFixture(t)

	// Prepare adversarial / edge-case directories under fx.root.
	prefixSibling := filepath.Join(fx.reposDir, "owner-repo-evil")
	repoSubdir := filepath.Join(fx.ownerRepo, "subdir")
	wtSubdir := filepath.Join(fx.wtFeature, "subdir")
	forgedPointToRealAdmin := filepath.Join(fx.root, "forged-real-admin")
	forgedPointToCommon := filepath.Join(fx.root, "forged-common")
	forgedFakeGitDir := filepath.Join(fx.root, "forged-fake-gitdir")
	forgedFakeAdmin := filepath.Join(fx.root, "fake-admin-dir")
	copiedWT := filepath.Join(fx.worktreesDir, "wt-copied")
	symLeaf := filepath.Join(fx.worktreesDir, "wt-symlink")
	symParent := filepath.Join(fx.root, "worktrees-symlink")
	forgedSymDotGit := filepath.Join(fx.root, "forged-sym-dotgit")
	submoduleLike := filepath.Join(fx.ownerRepo, "vendor-sub")
	submoduleStore := filepath.Join(fx.ownerRepo, ".git", "modules", "vendor-sub")

	for _, d := range []string{
		prefixSibling, repoSubdir, wtSubdir, forgedPointToRealAdmin, forgedPointToCommon,
		forgedFakeGitDir, forgedFakeAdmin, copiedWT, forgedSymDotGit, submoduleLike, submoduleStore,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	realAdminDir := filepath.Join(fx.ownerRepo, ".git", "worktrees", "wt-feature")
	_ = os.WriteFile(filepath.Join(forgedPointToRealAdmin, ".git"), []byte("gitdir: "+realAdminDir+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(forgedPointToCommon, ".git"), []byte("gitdir: "+filepath.Join(fx.ownerRepo, ".git")+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(forgedFakeAdmin, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	_ = os.WriteFile(filepath.Join(forgedFakeAdmin, "commondir"), []byte(filepath.Join(fx.ownerRepo, ".git")+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(forgedFakeAdmin, "gitdir"), []byte(filepath.Join(forgedFakeGitDir, ".git")+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(forgedFakeGitDir, ".git"), []byte("gitdir: "+forgedFakeAdmin+"\n"), 0o644)
	rawDotGit, _ := os.ReadFile(filepath.Join(fx.wtFeature, ".git"))
	_ = os.WriteFile(filepath.Join(copiedWT, ".git"), rawDotGit, 0o644)
	_ = os.Symlink(fx.wtFeature, symLeaf)
	_ = os.Symlink(fx.worktreesDir, symParent)
	_ = os.Symlink(filepath.Join(fx.wtFeature, ".git"), filepath.Join(forgedSymDotGit, ".git"))
	_ = os.WriteFile(filepath.Join(submoduleStore, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	_ = os.WriteFile(filepath.Join(submoduleLike, ".git"), []byte("gitdir: ../.git/modules/vendor-sub\n"), 0o644)

	// Removed worktree recreated as a stale directory with its old .git pointer.
	removedWT := filepath.Join(fx.worktreesDir, "wt-removed")
	runSyntheticGit(t, "-C", fx.ownerRepo, "worktree", "add", "-q", removedWT, "-b", "removed-b")
	staleDotGit, _ := os.ReadFile(filepath.Join(removedWT, ".git"))
	runSyntheticGit(t, "-C", fx.ownerRepo, "worktree", "remove", "--force", removedWT)
	_ = os.MkdirAll(removedWT, 0o755)
	_ = os.WriteFile(filepath.Join(removedWT, ".git"), staleDotGit, 0o644)

	wantDefaultArgv := []string{"agy", "--prompt-interactive=verify"}

	cases := []struct {
		name     string
		enrolled []string
		cwd      string
	}{
		{"disabled-default-empty", nil, fx.wtFeature},
		{"unrelated-repo", []string{fx.ownerRepo}, fx.otherRepo},
		{"unrelated-repo-worktree", []string{fx.ownerRepo}, fx.otherWT},
		{"parent-dir-enrolled-must-not-match-repo", []string{fx.reposDir}, fx.ownerRepo},
		{"parent-dir-enrolled-must-not-match-worktree", []string{fx.worktreesDir}, fx.wtFeature},
		{"prefix-sibling-dir", []string{fx.ownerRepo}, prefixSibling},
		{"subdir-of-enrolled-repo", []string{fx.ownerRepo}, repoSubdir},
		{"subdir-of-linked-worktree", []string{fx.ownerRepo}, wtSubdir},
		{"enrolled-linked-worktree-rejected", []string{fx.wtFeature}, fx.wtFeature},
		{"forged-dotgit-pointing-to-real-admin-dir", []string{fx.ownerRepo}, forgedPointToRealAdmin},
		{"forged-dotgit-pointing-to-common-dir", []string{fx.ownerRepo}, forgedPointToCommon},
		{"forged-dotgit-pointing-to-fake-admin-dir", []string{fx.ownerRepo}, forgedFakeGitDir},
		{"copied-unregistered-worktree", []string{fx.ownerRepo}, copiedWT},
		{"removed-worktree-stale-dir", []string{fx.ownerRepo}, removedWT},
		{"symlink-leaf-to-worktree", []string{fx.ownerRepo}, symLeaf},
		{"symlink-parent-of-worktree", []string{fx.ownerRepo}, filepath.Join(symParent, "wt-feature")},
		{"symlink-dotgit-file", []string{fx.ownerRepo}, forgedSymDotGit},
		{"path-traversal-dotdot", []string{fx.ownerRepo}, fx.ownerRepo + "/../worktrees/wt-feature"},
		{"submodule-is-not-worktree", []string{fx.ownerRepo}, submoduleLike},
		{"missing-dotgit-plain-dir", []string{fx.ownerRepo}, fx.plainDir},
		{"missing-cwd-directory", []string{fx.ownerRepo}, filepath.Join(fx.worktreesDir, "does-not-exist")},
		{"empty-cwd", []string{fx.ownerRepo}, ""},
		{"bare-repo-dir-itself-not-trusted", []string{fx.bareRepo}, fx.bareRepo},
		{"bare-repo-worktree-not-trusted", []string{fx.bareRepo}, fx.bareWT},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := runOneHerdrAgyTask(t, tc.enrolled, proto.TaskCreateParams{
				Prompt: "verify",
				Cwd:    tc.cwd,
			})
			assertUntrustedExactArgv(t, params, wantDefaultArgv)
		})
	}

	t.Run("relative-gitdir-symlink-traversal-even-same-repo-rejected", func(t *testing.T) {
		symRoot, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		repo := filepath.Join(symRoot, "repo")
		wt := filepath.Join(symRoot, "wt1")
		sub := filepath.Join(symRoot, "real-sub")
		runSyntheticGit(t, "init", "-q", repo)
		runSyntheticGit(t, "-C", repo, "-c", "user.name=tester", "-c", "user.email=tester@example.invalid", "commit", "-q", "--allow-empty", "-m", "init")
		runSyntheticGit(t, "-C", repo, "worktree", "add", "-q", wt, "-b", "b1")
		_ = os.MkdirAll(sub, 0o755)
		_ = os.Symlink(sub, filepath.Join(wt, "link"))
		// Points through symlink wt/link -> real-sub, then ../repo/.git/worktrees/wt1 (same owner repo!).
		if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: link/../repo/.git/worktrees/wt1\n"), 0o644); err != nil {
			t.Fatalf("write .git: %v", err)
		}
		params := runOneHerdrAgyTask(t, []string{repo}, proto.TaskCreateParams{
			Prompt: "verify",
			Cwd:    wt,
		})
		assertUntrustedExactArgv(t, params, wantDefaultArgv)
	})

	t.Run("relative-gitdir-nonexistent-dotdot-rejected", func(t *testing.T) {
		ghostRoot, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		repo := filepath.Join(ghostRoot, "repo")
		wt := filepath.Join(ghostRoot, "wt1")
		runSyntheticGit(t, "init", "-q", repo)
		runSyntheticGit(t, "-C", repo, "-c", "user.name=tester", "-c", "user.email=tester@example.invalid", "commit", "-q", "--allow-empty", "-m", "init")
		runSyntheticGit(t, "-C", repo, "worktree", "add", "-q", wt, "-b", "b1")
		if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: nonexistent/../../repo/.git/worktrees/wt1\n"), 0o644); err != nil {
			t.Fatalf("write .git: %v", err)
		}
		params := runOneHerdrAgyTask(t, []string{repo}, proto.TaskCreateParams{
			Prompt: "verify",
			Cwd:    wt,
		})
		assertUntrustedExactArgv(t, params, wantDefaultArgv)
	})

	t.Run("admin-gitdir-symlink-traversal-rejected", func(t *testing.T) {
		admRoot, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		repo := filepath.Join(admRoot, "repo")
		wt := filepath.Join(admRoot, "wt1")
		runSyntheticGit(t, "init", "-q", repo)
		runSyntheticGit(t, "-C", repo, "-c", "user.name=tester", "-c", "user.email=tester@example.invalid", "commit", "-q", "--allow-empty", "-m", "init")
		runSyntheticGit(t, "-C", repo, "worktree", "add", "-q", wt, "-b", "b1")
		adminDir := filepath.Join(repo, ".git", "worktrees", "wt1")
		_ = os.Symlink(wt, filepath.Join(adminDir, "jump"))
		if err := os.WriteFile(filepath.Join(adminDir, "gitdir"), []byte("jump/../wt1/.git\n"), 0o644); err != nil {
			t.Fatalf("write admin gitdir: %v", err)
		}
		params := runOneHerdrAgyTask(t, []string{repo}, proto.TaskCreateParams{
			Prompt: "verify",
			Cwd:    wt,
		})
		assertUntrustedExactArgv(t, params, wantDefaultArgv)
	})

	t.Run("corrupted-worktree-head-rejected", func(t *testing.T) {
		badHeadRoot, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		repo := filepath.Join(badHeadRoot, "repo")
		wt := filepath.Join(badHeadRoot, "wt1")
		runSyntheticGit(t, "init", "-q", repo)
		runSyntheticGit(t, "-C", repo, "-c", "user.name=tester", "-c", "user.email=tester@example.invalid", "commit", "-q", "--allow-empty", "-m", "init")
		runSyntheticGit(t, "-C", repo, "worktree", "add", "-q", wt, "-b", "b1")
		if err := os.WriteFile(filepath.Join(repo, ".git", "worktrees", "wt1", "HEAD"), []byte("not-a-valid-head\n"), 0o644); err != nil {
			t.Fatalf("corrupt HEAD: %v", err)
		}
		params := runOneHerdrAgyTask(t, []string{repo}, proto.TaskCreateParams{
			Prompt: "verify",
			Cwd:    wt,
		})
		assertUntrustedExactArgv(t, params, wantDefaultArgv)
	})

	t.Run("ambiguous-duplicate-worktree-admin-rejected", func(t *testing.T) {
		dupRoot, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		repo := filepath.Join(dupRoot, "repo")
		wt := filepath.Join(dupRoot, "wt1")
		runSyntheticGit(t, "init", "-q", repo)
		runSyntheticGit(t, "-C", repo, "-c", "user.name=tester", "-c", "user.email=tester@example.invalid", "commit", "-q", "--allow-empty", "-m", "init")
		runSyntheticGit(t, "-C", repo, "worktree", "add", "-q", wt, "-b", "b1")

		// Duplicate admin entry pointing to the same worktree .git creates ambiguity.
		dupAdmin := filepath.Join(repo, ".git", "worktrees", "wt1-dup")
		if err := os.MkdirAll(dupAdmin, 0o755); err != nil {
			t.Fatalf("mkdir dupAdmin: %v", err)
		}
		for _, f := range []string{"HEAD", "commondir", "gitdir"} {
			data, err := os.ReadFile(filepath.Join(repo, ".git", "worktrees", "wt1", f))
			if err != nil {
				t.Fatalf("read %s: %v", f, err)
			}
			if err := os.WriteFile(filepath.Join(dupAdmin, f), data, 0o644); err != nil {
				t.Fatalf("write dup %s: %v", f, err)
			}
		}

		params := runOneHerdrAgyTask(t, []string{repo}, proto.TaskCreateParams{
			Prompt: "verify",
			Cwd:    wt,
		})
		assertUntrustedExactArgv(t, params, wantDefaultArgv)
	})

	t.Run("missing-git-binary-fails-closed", func(t *testing.T) {
		emptyPathDir := t.TempDir()
		t.Setenv("PATH", emptyPathDir)
		if _, _, ok := resolveAgyHerdrTrustSettings(context.Background(), fx.wtFeature, []string{fx.ownerRepo}); ok {
			t.Fatalf("expected fail-closed when git binary is missing from PATH")
		}
		params := runOneHerdrAgyTask(t, []string{fx.ownerRepo}, proto.TaskCreateParams{
			Prompt: "verify",
			Cwd:    fx.wtFeature,
		})
		assertUntrustedExactArgv(t, params, wantDefaultArgv)
	})

	t.Run("failing-git-binary-fails-closed", func(t *testing.T) {
		badBin := t.TempDir()
		writeScript(t, badBin, "git", `exit 1`)
		t.Setenv("PATH", badBin)
		params := runOneHerdrAgyTask(t, []string{fx.ownerRepo}, proto.TaskCreateParams{
			Prompt: "verify",
			Cwd:    fx.wtFeature,
		})
		assertUntrustedExactArgv(t, params, wantDefaultArgv)
	})
}

func TestAgyHerdrWorktreeTrustNonHerdrNonAgyAndSliceIsolation(t *testing.T) {
	fx := newSyntheticTrustFixture(t)

	// 1. Non-Herdr agy (backend=cli-json) MUST NOT receive --settings even in an enrolled worktree.
	t.Run("cli-json-agy-unchanged", func(t *testing.T) {
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		_ = os.MkdirAll(binDir, 0o755)
		argsFile := filepath.Join(dir, "agy-argv.txt")
		reg := newTestRegistryWithBin(t, binDir, `
printf '%s\n' "$@" > "`+argsFile+`"
printf '{"conversation_id":"conv-cli-1","status":"SUCCESS","response":"cli ok"}\n'
`, "")
		mgr, err := NewManager(Config{
			Dir:                         filepath.Join(dir, "tasks"),
			Registry:                    reg,
			HerdrHost:                   &fakeHerdrHost{available: true},
			AgyTrustedWorktreeRepos:     []string{fx.ownerRepo},
			AgyAutoApproveWorktreeRepos: []string{fx.ownerRepo},
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()

		c, err := mgr.Create("primary", proto.TaskCreateParams{
			Agent:      "agy",
			Backend:    proto.TaskBackendCLIJSON,
			Prompt:     "headless check",
			Cwd:        fx.wtFeature,
			TimeoutSec: 30,
		})
		if err != nil {
			t.Fatalf("Create cli-json agy: %v", err)
		}
		w, err := mgr.Wait(context.Background(), c.Task.ID, AccessScope{Role: "admin", TokenID: "primary"}, 5*time.Second)
		if err != nil || w.Task.Status != proto.TaskStatusSucceeded {
			t.Fatalf("unexpected cli-json task result: %+v err=%v", w, err)
		}
		rawArgs, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatalf("read agy argv: %v", err)
		}
		if strings.Contains(string(rawArgs), "--settings") || strings.Contains(string(rawArgs), "trustedWorkspaces") || strings.Contains(string(rawArgs), "--dangerously-skip-permissions") {
			t.Fatalf("backend=cli-json must not receive --settings, got:\n%s", rawArgs)
		}
	})

	// 2. Non-Agy (tea) MUST stay on TeaHost without Herdr Agy trust injection.
	t.Run("tea-agent-unchanged", func(t *testing.T) {
		dir := t.TempDir()
		teaHost := &fakeTeaHost{}
		herdrHost := &fakeHerdrHost{available: true}
		mgr, err := NewManager(Config{
			Dir:                         filepath.Join(dir, "tasks"),
			TeaHost:                     teaHost,
			HerdrHost:                   herdrHost,
			AgyTrustedWorktreeRepos:     []string{fx.ownerRepo},
			AgyAutoApproveWorktreeRepos: []string{fx.ownerRepo},
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()

		if _, err := mgr.Create("primary", proto.TaskCreateParams{
			Agent:      "tea",
			Backend:    proto.TaskBackendHerdr,
			Prompt:     "tea check",
			Cwd:        fx.wtFeature,
			TimeoutSec: 30,
		}); err != nil {
			t.Fatalf("Create tea task: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			teaHost.mu.Lock()
			n := len(teaHost.created)
			teaHost.mu.Unlock()
			if n > 0 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		herdrHost.mu.Lock()
		herdrRuns := len(herdrHost.runs)
		herdrHost.mu.Unlock()
		if herdrRuns != 0 {
			t.Fatalf("expected tea task not to use HerdrHost agy runner, got %d runs", herdrRuns)
		}
	})

	// 3. Mutating the caller's enrolled slice after NewManager must not widen trust.
	t.Run("config-slice-defensively-copied", func(t *testing.T) {
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		_ = os.MkdirAll(binDir, 0o755)
		reg := newTestRegistryWithBin(t, binDir, `true`, "")
		runCh := make(chan hcclient.RunParams, 1)
		host := &fakeHerdrHost{
			available: true,
			onCreate:  func(_ hcclient.Terminal, p hcclient.RunParams) { runCh <- p },
		}
		enrolled := []string{fx.ownerRepo}
		mgr, err := NewManager(Config{
			Dir:                     filepath.Join(dir, "tasks"),
			Registry:                reg,
			HerdrHost:               host,
			AgyTrustedWorktreeRepos: enrolled,
		})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		defer mgr.Close()

		enrolled[0] = fx.otherRepo
		if _, err := mgr.Create("primary", proto.TaskCreateParams{
			Agent:      "agy",
			Backend:    proto.TaskBackendHerdr,
			Prompt:     "verify",
			Cwd:        fx.otherWT,
			TimeoutSec: 30,
		}); err != nil {
			t.Fatalf("Create: %v", err)
		}
		select {
		case p := <-runCh:
			assertUntrustedExactArgv(t, p, []string{"agy", "--prompt-interactive=verify"})
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for CreateHerdrTerminal")
		}
	})
}

func mustJSONQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("json.Marshal(%q): %v", s, err)
	}
	return string(b)
}

func TestAgyHerdrAutoApproveRequiresSeparateOwnerEnrollment(t *testing.T) {
	fx := newSyntheticTrustFixture(t)
	trusted := []string{fx.ownerRepo}
	approved := []string{fx.ownerRepo}
	link := filepath.Join(fx.root, "worktree-link")
	if err := os.Symlink(fx.wtFeature, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, cwd, session string
		trusted, approve   []string
		want               bool
	}{
		{"default-off", fx.wtFeature, "", trusted, nil, false},
		{"trust-and-explicit-approval", fx.wtFeature, "", trusted, approved, true},
		{"approval-alone", fx.wtFeature, "", nil, approved, false},
		{"different-repo", fx.otherWT, "", []string{fx.ownerRepo, fx.otherRepo}, approved, false},
		{"main-checkout", fx.ownerRepo, "", trusted, approved, false},
		{"resume-conversation", fx.wtFeature, "existing-conversation", trusted, approved, false},
		{"symlink", link, "", trusted, approved, false},
		{"plain-dir", fx.plainDir, "", trusted, approved, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := runOneHerdrAgyTaskWithPolicy(t, tc.trusted, tc.approve, proto.TaskCreateParams{
				Cwd: tc.cwd, SessionID: tc.session, Prompt: "verify",
			})
			if got := slices.Contains(params.Argv, "--dangerously-skip-permissions"); got != tc.want {
				t.Fatalf("auto-approve flag = %v, want %v", got, tc.want)
			}
			if params.Line != "" {
				t.Fatal("expected direct argv")
			}
		})
	}
}
