package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/notify"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "daemon":
			os.Exit(runDaemonCLI(os.Args[2:]))
		case "pair":
			os.Exit(runPairCLI(os.Args[2:]))
		case "-h", "--help", "help":
			printUsage()
			os.Exit(0)
		}
	}
	if err := runDesktopGUI(); err != nil {
		fmt.Fprintf(os.Stderr, "tea-hc: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`tea-hc — dedicated remote control host daemon & desktop client for @futuretea/tea + hc

Usage:
  tea-hc                       Launch desktop GUI
  tea-hc daemon [flags]        Run host daemon bridging hc + tea to local/LAN/tea-relay
  tea-hc pair [flags]          Print (or --rotate) pairing URI for this host
`)
}

func runDaemonCLI(args []string) int {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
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
	_ = fs.Parse(args)

	var sink notify.Sink = notify.NoopSink{}
	if strings.TrimSpace(*webhookURL) != "" {
		ws, err := notify.NewWebhookSink(*webhookURL, 5*time.Second)
		if err != nil {
			fmt.Fprintf(os.Stderr, "invalid --notify-webhook: %v\n", err)
			return 1
		}
		sink = ws
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	d, err := daemon.New(daemon.Options{
		StatePath:       *statePath,
		BridgeSockPath:  *bridgeSock,
		HCSocketPath:    *hcSock,
		LocalListenAddr: *localAddr,
		LANListenAddr:   *lanAddr,
		LANAdvertiseURL: *lanURL,
		RelayURL:        *relayURL,
		RelayAuthToken:  *relayToken,
		TeaBinary:       *teaBin,
		NotifySink:      sink,
		Logger:          logger,
	})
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
		"relay_enabled", strings.TrimSpace(*relayURL) != "",
	)
	<-ctx.Done()
	logger.Info("tea-hc daemon stopping")
	return 0
}

func runPairCLI(args []string) int {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	statePath := fs.String("state", daemon.DefaultStatePath(), "daemon.json state file path")
	relayURL := fs.String("relay", "", "override relay wss:// URL in output URI")
	lanURL := fs.String("lan", "", "override LAN ws:// URL in output URI")
	rotate := fs.Bool("rotate", false, "generate a new connectCode (invalidates existing paired clients)")
	_ = fs.Parse(args)

	var (
		st  daemon.State
		err error
	)
	if *rotate {
		st, err = daemon.RotateStateConnectCode(*statePath)
	} else {
		st, err = daemon.LoadOrCreateState(*statePath)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "tea-hc pair failed: %v\n", err)
		return 1
	}

	uRelay := strings.TrimSpace(*relayURL)
	if uRelay == "" {
		uRelay = st.RelayURL
	}
	uLAN := strings.TrimSpace(*lanURL)
	if uLAN == "" {
		uLAN = st.LANURL
	}
	if uRelay == "" && uLAN == "" {
		fmt.Fprintf(os.Stderr, "no relay or LAN URL recorded yet; pass --relay wss://... or start tea-hc daemon --relay ...\n")
		return 1
	}
	code, err := e2e.DecodeConnectCode(st.ConnectCode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid stored connectCode: %v\n", err)
		return 1
	}
	primary := uRelay
	secondary := uLAN
	if primary == "" {
		primary = uLAN
		secondary = ""
	}
	uri, err := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    primary,
		ConnectCode: code,
		LANURL:      secondary,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "format pairing URI: %v\n", err)
		return 1
	}
	fmt.Println(uri)
	if *rotate {
		fmt.Fprintln(os.Stderr, "connectCode rotated; restart tea-hc daemon to apply to active connections.")
	}
	return 0
}
