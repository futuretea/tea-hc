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

func parseDaemonOptions(args []string, logger *slog.Logger) (daemon.Options, error) {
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
	auditLogPath := fs.String("audit-log", audit.DefaultLogPath(), "0600 JSONL audit log path (empty disables audit logging)")
	if err := fs.Parse(args); err != nil {
		return daemon.Options{}, err
	}

	var sink notify.Sink = notify.NoopSink{}
	if strings.TrimSpace(*webhookURL) != "" {
		ws, err := notify.NewWebhookSink(*webhookURL, 5*time.Second)
		if err != nil {
			return daemon.Options{}, fmt.Errorf("invalid --notify-webhook: %w", err)
		}
		sink = ws
	}
	var auditLogger audit.Logger = audit.NoopLogger{}
	if strings.TrimSpace(*auditLogPath) != "" {
		al, err := audit.NewFileLogger(strings.TrimSpace(*auditLogPath), audit.DefaultMaxBytes, audit.DefaultBackups)
		if err != nil {
			return daemon.Options{}, fmt.Errorf("invalid --audit-log: %w", err)
		}
		auditLogger = al
	}
	return daemon.Options{
		StatePath:       *statePath,
		BridgeSockPath:  *bridgeSock,
		HCSocketPath:    *hcSock,
		LocalListenAddr: *localAddr,
		LANListenAddr:   *lanAddr,
		LANAdvertiseURL: *lanURL,
		RelayURL:        *relayURL,
		RelayAuthToken:  *relayToken,
		TeaBinary:       *teaBin,
		DisableExec:     *disableExec,
		NotifySink:      sink,
		AuditLogger:     auditLogger,
		Logger:          logger,
	}, nil
}

func runDaemonCLI(args []string) int {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	opts, err := parseDaemonOptions(args, logger)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tea-hc daemon: %v\n", err)
		return 1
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
	fs.SetOutput(stderr)
	statePath := fs.String("state", daemon.DefaultStatePath(), "daemon.json state file path")
	relayURL := fs.String("relay", "", "override relay wss:// URL in output URI")
	lanURL := fs.String("lan", "", "override LAN ws:// URL in output URI")
	rotate := fs.Bool("rotate", false, "generate a new connectCode (invalidates existing paired clients)")
	if err := fs.Parse(args); err != nil {
		return 1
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
