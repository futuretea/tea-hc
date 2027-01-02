package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

func TestRunPairCLIFormatsAndRotatesConnectCode(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "daemon.json")

	// Without relay URL, pair exits non-zero cleanly and MUST NOT create daemon.json.
	var out, errBuf bytes.Buffer
	if code := runPairCLI([]string{"-state", statePath}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit when no relay URL exists")
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("failed pair must not create daemon.json on disk, stat err=%v", err)
	}

	// LAN-only without --relay must fail cleanly instead of emitting an unconnectable URI.
	out.Reset()
	errBuf.Reset()
	if code := runPairCLI([]string{"-state", statePath, "-lan", "ws://192.168.1.5:9443/ws"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit for LAN-only pair without --relay")
	}

	// With --relay and --lan, outputs valid pairing URI.
	out.Reset()
	errBuf.Reset()
	if code := runPairCLI([]string{
		"-state", statePath,
		"-relay", "wss://relay.example.com",
		"-lan", "ws://192.168.1.5:9443/ws",
	}, &out, &errBuf); code != 0 {
		t.Fatalf("pair failed (%d): %s", code, errBuf.String())
	}
	uri1 := strings.TrimSpace(out.String())
	parsed1, err := e2e.ParsePairingURI(uri1)
	if err != nil {
		t.Fatalf("ParsePairingURI(%q): %v", uri1, err)
	}
	if parsed1.RelayURL != "wss://relay.example.com" || parsed1.LANURL != "ws://192.168.1.5:9443/ws" {
		t.Fatalf("unexpected parsed URI: %+v", parsed1)
	}
	if info, err := os.Stat(statePath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 daemon.json, got err=%v mode=%v", err, info.Mode().Perm())
	}

	// Failed --rotate with invalid relay URL MUST NOT mutate daemon.json on disk!
	beforeBadRotate, _ := os.ReadFile(statePath)
	out.Reset()
	errBuf.Reset()
	if code := runPairCLI([]string{"-state", statePath, "-relay", "http://bad.example.com", "-rotate"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected --rotate with http:// URL to fail")
	}
	afterBadRotate, _ := os.ReadFile(statePath)
	if !bytes.Equal(beforeBadRotate, afterBadRotate) {
		t.Fatalf("failed --rotate mutated daemon.json on disk")
	}

	// --rotate generates a distinct connectCode and prints restart notice to stderr.
	out.Reset()
	errBuf.Reset()
	if code := runPairCLI([]string{
		"-state", statePath,
		"-relay", "wss://relay.example.com",
		"-rotate",
	}, &out, &errBuf); code != 0 {
		t.Fatalf("pair --rotate failed (%d): %s", code, errBuf.String())
	}
	uri2 := strings.TrimSpace(out.String())
	parsed2, err := e2e.ParsePairingURI(uri2)
	if err != nil {
		t.Fatalf("ParsePairingURI rotated: %v", err)
	}
	if bytes.Equal(parsed1.ConnectCode, parsed2.ConnectCode) {
		t.Fatalf("expected --rotate to change connectCode")
	}
	if !strings.Contains(errBuf.String(), "rotated") {
		t.Fatalf("expected rotation warning on stderr, got %q", errBuf.String())
	}
}

func TestParseDaemonOptionsValidation(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	opts, preventSleep, err := parseDaemonOptions([]string{"-local-addr", "127.0.0.1:0", "-tea-bin", "/bin/echo", "-prevent-sleep"}, logger)
	if err != nil {
		t.Fatalf("parseDaemonOptions: %v", err)
	}
	if opts.LocalListenAddr != "127.0.0.1:0" || opts.TeaBinary != "/bin/echo" || !preventSleep {
		t.Fatalf("unexpected options: %+v preventSleep=%v", opts, preventSleep)
	}

	if _, _, err := parseDaemonOptions([]string{"-notify-webhook", "ftp://bad.example.com"}, logger); err == nil {
		t.Fatalf("expected error on invalid webhook scheme")
	}

	// Default Agy trusted worktree repos is empty/off.
	t.Setenv("TEA_HC_AGY_TRUSTED_WORKTREE_REPOS", "")
	optsDefault, _, err := parseDaemonOptions(nil, logger)
	if err != nil {
		t.Fatalf("parseDaemonOptions default: %v", err)
	}
	if len(optsDefault.AgyTrustedWorktreeRepos) != 0 {
		t.Fatalf("expected default AgyTrustedWorktreeRepos empty, got %#v", optsDefault.AgyTrustedWorktreeRepos)
	}

	// Env var populates AgyTrustedWorktreeRepos with deduplication.
	t.Setenv("TEA_HC_AGY_TRUSTED_WORKTREE_REPOS", "/srv/repos/alpha:/srv/repos/beta:/srv/repos/alpha:")
	optsEnv, _, err := parseDaemonOptions(nil, logger)
	if err != nil {
		t.Fatalf("parseDaemonOptions env: %v", err)
	}
	if len(optsEnv.AgyTrustedWorktreeRepos) != 2 || optsEnv.AgyTrustedWorktreeRepos[0] != "/srv/repos/alpha" || optsEnv.AgyTrustedWorktreeRepos[1] != "/srv/repos/beta" {
		t.Fatalf("unexpected env AgyTrustedWorktreeRepos: %#v", optsEnv.AgyTrustedWorktreeRepos)
	}

	// Explicit repeatable CLI flags override env var.
	optsFlag, _, err := parseDaemonOptions([]string{
		"--agy-trusted-worktree-repo", "/srv/repos/gamma",
		"--agy-trusted-worktree-repo", "/srv/repos/delta",
	}, logger)
	if err != nil {
		t.Fatalf("parseDaemonOptions flag: %v", err)
	}
	if len(optsFlag.AgyTrustedWorktreeRepos) != 2 || optsFlag.AgyTrustedWorktreeRepos[0] != "/srv/repos/gamma" || optsFlag.AgyTrustedWorktreeRepos[1] != "/srv/repos/delta" {
		t.Fatalf("unexpected flag AgyTrustedWorktreeRepos: %#v", optsFlag.AgyTrustedWorktreeRepos)
	}

	// Reject relative paths, empty explicit flag, and control characters.
	if _, _, err := parseDaemonOptions([]string{"--agy-trusted-worktree-repo", "relative/repo"}, logger); err == nil {
		t.Fatalf("expected error on relative --agy-trusted-worktree-repo")
	}
	if _, _, err := parseDaemonOptions([]string{"--agy-trusted-worktree-repo", ""}, logger); err == nil {
		t.Fatalf("expected error on empty --agy-trusted-worktree-repo")
	}
	t.Setenv("TEA_HC_AGY_TRUSTED_WORKTREE_REPOS", "/srv/repos/good:bad/relative")
	if _, _, err := parseDaemonOptions(nil, logger); err == nil {
		t.Fatalf("expected error on relative path in TEA_HC_AGY_TRUSTED_WORKTREE_REPOS")
	}
	t.Setenv("TEA_HC_AGY_TRUSTED_WORKTREE_REPOS", "/srv/repos/good\nEVIL=1")
	if _, _, err := parseDaemonOptions(nil, logger); err == nil {
		t.Fatalf("expected error on control char in TEA_HC_AGY_TRUSTED_WORKTREE_REPOS")
	}
}

func TestRunAuditCLIAndDaemonSubcommands(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	al, err := audit.NewFileLogger(auditPath, 1024*1024, 2)
	if err != nil {
		t.Fatalf("NewFileLogger: %v", err)
	}
	al.Record(audit.Entry{ClientID: "c1", TokenID: "tok-1", Role: "agent", Method: "host.exec", Command: "git status", OK: true, DurationMs: 12})
	al.Record(audit.Entry{ClientID: "c1", TokenID: "tok-1", Role: "agent", Method: "interaction.respond", OK: false, ErrorCode: "forbidden", DurationMs: 1})
	_ = al.Close()

	var out, errBuf bytes.Buffer
	code := runAuditCLI(context.Background(), []string{"--file", auditPath, "--errors"}, &out, &errBuf)
	if code != cli.ExitOK || !strings.Contains(out.String(), "ERR:forbidden") || strings.Contains(out.String(), "git status") {
		t.Fatalf("unexpected audit --errors output: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runDaemonSubcommand("uninstall", []string{"--state", filepath.Join(dir, "daemon.json")}, &out, &errBuf)
	if code != cli.ExitUsage || !strings.Contains(errBuf.String(), "--yes") {
		t.Fatalf("expected uninstall without --yes to fail with usage, got code=%d err=%q", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runDaemonSubcommand("status", []string{"--env", filepath.Join(dir, "daemon.env"), "--state", filepath.Join(dir, "daemon.json"), "--json"}, &out, &errBuf)
	if code != cli.ExitOK || !strings.Contains(out.String(), `"service"`) {
		t.Fatalf("unexpected daemon status --json: code=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	// Verify audit error scrubbing strips pairing URI, connectCode, and derived routingToken.
	rawCode := bytes.Repeat([]byte{0x42}, e2e.ConnectCodeSize)
	uri, err := e2e.FormatPairingURI(e2e.PairingURI{RelayURL: "wss://relay.example.com", ConnectCode: rawCode})
	if err != nil {
		t.Fatalf("FormatPairingURI: %v", err)
	}
	rt, _ := e2e.DeriveRoutingToken(rawCode)
	prof, secrets, err := resolveAuditRemoteProfile(auditCLIFlags{uri: uri})
	if err != nil || prof.ConnectCode == "" {
		t.Fatalf("resolveAuditRemoteProfile: err=%v", err)
	}
	scrubbed := scrubAuditText("dial wss://relay.example.com/ws?room="+rt+" code="+prof.ConnectCode+" uri="+uri, secrets)
	for _, secret := range []string{rt, prof.ConnectCode, uri} {
		if strings.Contains(scrubbed, secret) {
			t.Fatalf("scrubAuditText leaked secret %q in %q", secret, scrubbed)
		}
	}

	// Verify daemon --help shows service subcommands before foreground flags.
	var helpBuf bytes.Buffer
	if code := printDaemonHelp(&helpBuf); code != cli.ExitOK {
		t.Fatalf("printDaemonHelp exit=%d", code)
	}
	for _, sub := range []string{"daemon install", "daemon status", "daemon start|stop|restart", "daemon logs", "daemon uninstall"} {
		if !strings.Contains(helpBuf.String(), sub) {
			t.Fatalf("expected %q in daemon help:\n%s", sub, helpBuf.String())
		}
	}

	// Verify --help returns ExitOK (0) on stdout across daemon subcommands, audit, and pair,
	// while invalid flags return ExitUsage (2).
	for _, tc := range []struct {
		name string
		run  func(stdout, stderr io.Writer) int
	}{
		{"pair --help", func(o, e io.Writer) int { return runPairCLI([]string{"--help"}, o, e) }},
		{"audit --help", func(o, e io.Writer) int { return runAuditCLI(context.Background(), []string{"--help"}, o, e) }},
		{"daemon install --help", func(o, e io.Writer) int { return runDaemonSubcommand("install", []string{"--help"}, o, e) }},
		{"daemon status --help", func(o, e io.Writer) int { return runDaemonSubcommand("status", []string{"--help"}, o, e) }},
	} {
		var o, e bytes.Buffer
		if code := tc.run(&o, &e); code != cli.ExitOK || o.Len() == 0 {
			t.Fatalf("%s: expected exit=0 and stdout usage, got code=%d out=%q err=%q", tc.name, code, o.String(), e.String())
		}
	}
	var oBad, eBad bytes.Buffer
	if code := runPairCLI([]string{"--unknown-flag"}, &oBad, &eBad); code != cli.ExitUsage {
		t.Fatalf("pair --unknown-flag: expected ExitUsage (2), got %d", code)
	}
}

func TestParseAgyAutoApproveOwnerRepoOptions(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Setenv("TEA_HC_AGY_TRUSTED_WORKTREE_REPOS", "/srv/repos/alpha")
	t.Setenv("TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS", "")
	opts, _, err := parseDaemonOptions(nil, logger)
	if err != nil || len(opts.AgyAutoApproveWorktreeRepos) != 0 {
		t.Fatalf("default must be off: %v", err)
	}
	t.Setenv("TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS", "/srv/repos/alpha:/srv/repos/alpha")
	opts, _, err = parseDaemonOptions(nil, logger)
	if err != nil || len(opts.AgyAutoApproveWorktreeRepos) != 1 || opts.AgyAutoApproveWorktreeRepos[0] != "/srv/repos/alpha" {
		t.Fatalf("unexpected owner repo configuration: %v", err)
	}
	opts, _, err = parseDaemonOptions([]string{"--agy-auto-approve-worktree-repo", "/srv/repos/beta"}, logger)
	if err != nil || len(opts.AgyAutoApproveWorktreeRepos) != 1 || opts.AgyAutoApproveWorktreeRepos[0] != "/srv/repos/beta" {
		t.Fatalf("explicit owner flag must override env: %v", err)
	}
	for _, value := range []string{"relative/path", "/srv/repos/alpha\nOTHER=1"} {
		t.Setenv("TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS", value)
		if _, _, err := parseDaemonOptions(nil, logger); err == nil {
			t.Fatal("expected invalid owner repo path to be rejected")
		}
	}
}
