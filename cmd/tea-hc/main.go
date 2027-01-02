package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-hc/internal/notify"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

var appVersion = "0.1.0"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "daemon":
			os.Exit(runDaemonCLI(os.Args[2:]))
		case "audit":
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			code := runAuditCLI(ctx, os.Args[2:], os.Stdout, os.Stderr)
			stop()
			os.Exit(code)
		case "pair":
			os.Exit(runPairCLI(os.Args[2:], os.Stdout, os.Stderr))
		default:
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			code := cli.Run(ctx, os.Args[1:], cli.IO{
				BuildVariant: buildVariant,
				Version:      appVersion,
			})
			stop()
			os.Exit(code)
		}
	}
	if err := runDesktopGUI(); err != nil {
		fmt.Fprintf(os.Stderr, "tea-hc: %v\n", err)
		os.Exit(cli.ExitUsage)
	}
}

func envBool(key string) bool {
	v := strings.TrimSpace(os.Getenv(key))
	return v == "1" || strings.EqualFold(v, "true")
}

func hasFlagHelp(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-h" || a == "--help" || a == "-help" {
			return true
		}
	}
	return false
}

func parseCLIFlags(fs *flag.FlagSet, args []string, stdout, stderr io.Writer) (bool, int) {
	if hasFlagHelp(args) {
		fs.SetOutput(stdout)
		fs.Usage()
		return true, cli.ExitOK
	}
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return true, cli.ExitUsage
	}
	return false, cli.ExitOK
}

func parseDaemonOptions(args []string, logger *slog.Logger) (daemon.Options, bool, error) {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	statePath := fs.String("state", daemon.DefaultStatePath(), "daemon.json state file path")
	bridgeSock := fs.String("bridge-sock", "", "local Unix socket path for tea hc-bridge")
	hcSock := fs.String("hc-sock", "", "herdr-core Unix socket path (defaults to HC_SOCKET / HC_SESSION)")
	localAddr := fs.String("local-addr", "127.0.0.1:0", "loopback listen address for local GUI")
	lanAddr := fs.String("lan-addr", "", "optional LAN listen address (e.g. 0.0.0.0:9443)")
	lanURL := fs.String("lan-url", "", "optional advertised LAN ws:// URL for pairing URI")
	relayURL := fs.String("relay", os.Getenv("TEA_RELAY_URL"), "tea-relay WebSocket base URL (wss://...)")
	relayToken := fs.String("relay-token", os.Getenv("TEA_RELAY_AUTH_TOKEN"), "Bearer token for tea-relay host auth")
	webhookURL := fs.String("notify-webhook", os.Getenv("TEA_HC_NOTIFY_WEBHOOK"), "optional webhook URL for interaction/turn alerts")
	teaBin := fs.String("tea-bin", "tea", "tea CLI binary name or path")
	disableExec := fs.Bool("disable-exec", false, "disable remote host.exec (hc machine.exec) RPC")
	var agyTrustedReposFlag, agyAutoApproveReposFlag stringListFlag
	fs.Var(&agyTrustedReposFlag, "agy-trusted-worktree-repo", "owner-approved non-bare Git repository root whose registered worktrees may receive session-only Herdr Agy trust (repeatable; defaults to TEA_HC_AGY_TRUSTED_WORKTREE_REPOS)")
	fs.Var(&agyAutoApproveReposFlag, "agy-auto-approve-worktree-repo", "owner-approved Git repository whose verified linked Agy Herdr worktrees may auto-approve ALL Agy tool requests (repeatable; defaults to TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS)")
	preventSleep := fs.Bool("prevent-sleep", envBool("TEA_HC_PREVENT_SLEEP"), "prevent macOS idle sleep while daemon runs (caffeinate -i)")
	noDesktopNotify := fs.Bool("no-desktop-notify", envBool("TEA_HC_NO_DESKTOP_NOTIFY"), "disable native macOS approval notifications")
	auditLogPath := fs.String("audit-log", audit.DefaultLogPath(), "0600 JSONL audit log path (empty disables audit logging)")
	if err := fs.Parse(args); err != nil {
		return daemon.Options{}, false, err
	}

	agyTrustedRepos, err := resolveAgyTrustedWorktreeRepos(agyTrustedReposFlag, os.Getenv("TEA_HC_AGY_TRUSTED_WORKTREE_REPOS"))
	if err != nil {
		return daemon.Options{}, false, err
	}
	agyAutoApproveRepos, err := resolveOwnerRepoList(agyAutoApproveReposFlag, os.Getenv("TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS"), "--agy-auto-approve-worktree-repo", "TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS")
	if err != nil {
		return daemon.Options{}, false, err
	}
	sink, err := buildDaemonNotifySink(*webhookURL, *noDesktopNotify)
	if err != nil {
		return daemon.Options{}, false, err
	}
	auditLogger, cleanAuditPath, err := buildDaemonAuditLogger(*auditLogPath)
	if err != nil {
		return daemon.Options{}, false, err
	}
	return daemon.Options{
		StatePath:                   *statePath,
		BridgeSockPath:              *bridgeSock,
		HCSocketPath:                *hcSock,
		LocalListenAddr:             *localAddr,
		LANListenAddr:               *lanAddr,
		LANAdvertiseURL:             *lanURL,
		RelayURL:                    *relayURL,
		RelayAuthToken:              *relayToken,
		TeaBinary:                   *teaBin,
		DisableExec:                 *disableExec,
		AgyTrustedWorktreeRepos:     agyTrustedRepos,
		AgyAutoApproveWorktreeRepos: agyAutoApproveRepos,
		NotifySink:                  sink,
		AuditLogger:                 auditLogger,
		AuditLogPath:                cleanAuditPath,
		Version:                     appVersion,
		Logger:                      logger,
	}, *preventSleep, nil
}

type stringListFlag struct {
	values []string
	set    bool
}

func (f *stringListFlag) String() string {
	return strings.Join(f.values, string(os.PathListSeparator))
}

func (f *stringListFlag) Set(val string) error {
	f.set = true
	f.values = append(f.values, val)
	return nil
}

func resolveAgyTrustedWorktreeRepos(flagVals stringListFlag, envRaw string) ([]string, error) {
	return resolveOwnerRepoList(flagVals, envRaw, "--agy-trusted-worktree-repo", "TEA_HC_AGY_TRUSTED_WORKTREE_REPOS")
}

func resolveOwnerRepoList(flagVals stringListFlag, envRaw, flagName, envName string) ([]string, error) {
	if flagVals.set {
		return validateTrustedRepoList(flagName, flagVals.values, false)
	}
	if strings.ContainsAny(envRaw, "\x00\r\n") {
		return nil, fmt.Errorf("invalid %s: control characters not allowed", envName)
	}
	if strings.TrimSpace(envRaw) == "" {
		return nil, nil
	}
	return validateTrustedRepoList(envName, filepath.SplitList(envRaw), true)
}

func validateTrustedRepoList(source string, rawList []string, skipEmpty bool) ([]string, error) {
	out := make([]string, 0, len(rawList))
	seen := make(map[string]struct{}, len(rawList))
	for _, raw := range rawList {
		if strings.ContainsAny(raw, "\x00\r\n") {
			return nil, fmt.Errorf("invalid %s: control characters not allowed", source)
		}
		p := strings.TrimSpace(raw)
		if p == "" {
			if skipEmpty {
				continue
			}
			return nil, fmt.Errorf("invalid %s: empty repository path", source)
		}
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("invalid %s %q: absolute repository path required", source, p)
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out, nil
}

func buildDaemonNotifySink(webhookURL string, noDesktopNotify bool) (notify.Sink, error) {
	var sinks []notify.Sink
	if !noDesktopNotify {
		sinks = append(sinks, notify.NewDesktopNotificationSink())
	}
	if strings.TrimSpace(webhookURL) != "" {
		ws, err := notify.NewWebhookSink(webhookURL, 5*time.Second)
		if err != nil {
			return nil, fmt.Errorf("invalid --notify-webhook: %w", err)
		}
		sinks = append(sinks, ws)
	}
	if len(sinks) == 0 {
		return notify.NoopSink{}, nil
	}
	return notify.MultiSink{Sinks: sinks}, nil
}

func buildDaemonAuditLogger(rawPath string) (audit.Logger, string, error) {
	clean := strings.TrimSpace(rawPath)
	if clean == "" {
		return audit.NoopLogger{}, "", nil
	}
	al, err := audit.NewFileLogger(clean, audit.DefaultMaxBytes, audit.DefaultBackups)
	if err != nil {
		return nil, "", fmt.Errorf("invalid --audit-log: %w", err)
	}
	return al, clean, nil
}

const daemonHelpText = `tea-hc daemon — run or manage the local host daemon background service

SERVICE SUBCOMMANDS (macOS launchd / Linux systemd --user)
  tea-hc daemon install [flags]     Interactive setup wizard (or scripted with --relay/--relay-token-stdin)
  tea-hc daemon status [--json]     Show background service state, relay config, hc, and live bridge counts
  tea-hc daemon start|stop|restart  Control the installed background daemon service
  tea-hc daemon logs [-n 50] [-f]   Show or follow secret-scrubbed daemon logs
  tea-hc daemon uninstall --yes     Remove background service (--purge-env also deletes 0600 daemon.env)

FOREGROUND MODE
  tea-hc daemon [--relay wss://...] [--relay-token <tok>] [--prevent-sleep] [--no-desktop-notify] [--state <path>]
`

func printDaemonHelp(out io.Writer) int {
	fmt.Fprint(out, daemonHelpText)
	return cli.ExitOK
}

func runDaemonCLI(args []string) int {
	if len(args) > 0 {
		if args[0] == "help" || (!isDaemonServiceSubcommand(args[0]) && hasFlagHelp(args)) {
			return printDaemonHelp(os.Stdout)
		}
		if isDaemonServiceSubcommand(args[0]) {
			return runDaemonSubcommand(args[0], args[1:], os.Stdout, os.Stderr)
		}
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	opts, preventSleep, err := parseDaemonOptions(args, logger)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tea-hc daemon: %v\n", err)
		return cli.ExitUsage
	}

	d, err := daemon.New(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tea-hc daemon init failed: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := d.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "tea-hc daemon start failed: %v\n", err)
		return 1
	}
	defer d.Close()

	stopSleep := startIdleSleepGuard(preventSleep, logger)
	defer stopSleep()

	// Never log connectCode, pairing URI, or relay auth token.
	logger.Info("tea-hc daemon started",
		"host_id", d.StateSnapshot().HostID,
		"local_url", d.LocalURL(),
		"bridge_sock", d.BridgeSocketPath(),
		"relay_enabled", strings.TrimSpace(opts.RelayURL) != "",
	)
	<-ctx.Done()
	logger.Info("tea-hc daemon stopping")
	return 0
}

func resolvePairEndpoints(st daemon.State, relayOverride, lanOverride string) (string, string, error) {
	uRelay := strings.TrimSpace(relayOverride)
	if uRelay == "" {
		uRelay = st.RelayURL
	}
	uLAN := strings.TrimSpace(lanOverride)
	if uLAN == "" {
		uLAN = st.LANURL
	}
	if uRelay == "" {
		return "", "", fmt.Errorf("no relay URL recorded yet; pass --relay wss://... or start tea-hc daemon --relay ...")
	}
	// Dry-run URL validation before mutating daemon.json (especially under --rotate).
	if _, err := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    uRelay,
		LANURL:      uLAN,
		ConnectCode: make([]byte, e2e.ConnectCodeSize),
	}); err != nil {
		return "", "", fmt.Errorf("invalid pairing endpoint URL: %w", err)
	}
	return uRelay, uLAN, nil
}

func loadExistingStateReadOnly(statePath string) (daemon.State, error) {
	st, err := daemon.LoadState(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return daemon.State{}, nil
		}
		return daemon.State{}, err
	}
	return st, nil
}

func runPairCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	statePath := fs.String("state", daemon.DefaultStatePath(), "daemon.json state file path")
	relayURL := fs.String("relay", "", "override relay wss:// URL in output URI")
	lanURL := fs.String("lan", "", "override LAN ws:// URL in output URI")
	rotate := fs.Bool("rotate", false, "generate a new connectCode (invalidates existing paired clients)")
	if done, code := parseCLIFlags(fs, args, stdout, stderr); done {
		return code
	}

	existing, err := loadExistingStateReadOnly(*statePath)
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc pair failed: %v\n", err)
		return 1
	}
	primary, secondary, err := resolvePairEndpoints(existing, *relayURL, *lanURL)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	loadFn := daemon.LoadOrCreateState
	if *rotate {
		loadFn = daemon.RotateStateConnectCode
	}
	st, err := loadFn(*statePath)
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc pair failed: %v\n", err)
		return 1
	}

	code, err := e2e.DecodeConnectCode(st.ConnectCode)
	if err != nil {
		fmt.Fprintf(stderr, "invalid stored connectCode: %v\n", err)
		return 1
	}
	uri, err := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    primary,
		ConnectCode: code,
		LANURL:      secondary,
	})
	if err != nil {
		fmt.Fprintf(stderr, "format pairing URI: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, uri)
	if *rotate {
		fmt.Fprintln(stderr, "connectCode rotated; restart tea-hc daemon to apply to active connections.")
	}
	return 0
}
