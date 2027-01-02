package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/hostsvc"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

func isDaemonServiceSubcommand(arg string) bool {
	switch arg {
	case "install", "status", "start", "stop", "restart", "logs", "uninstall":
		return true
	default:
		return false
	}
}

func runDaemonSubcommand(sub string, args []string, stdout, stderr io.Writer) int {
	switch sub {
	case "install":
		return runDaemonInstall(args, stdout, stderr)
	case "status":
		return runDaemonStatus(args, stdout, stderr)
	case "start", "stop", "restart":
		return runDaemonLifecycle(sub, args, stdout, stderr)
	case "logs":
		return runDaemonLogs(args, stdout, stderr)
	case "uninstall":
		return runDaemonUninstall(args, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tea-hc daemon: unknown subcommand %q\n", sub)
		return cli.ExitUsage
	}
}

type daemonInstallFlags struct {
	envPath         string
	statePath       string
	binPath         string
	relayURL        string
	relayToken      string
	relayTokenStdin bool
	webhookURL      string
	preventSleep    bool
	noDesktopNotify bool
	jsonOut         bool
	setFlags        map[string]bool
}

func parseDaemonInstallFlags(args []string, stdout, stderr io.Writer) (daemonInstallFlags, bool, int) {
	var f daemonInstallFlags
	fs := flag.NewFlagSet("daemon install", flag.ContinueOnError)
	fs.StringVar(&f.envPath, "env", "", "path to 0600 daemon.env (default ~/.config/tea-hc/daemon.env)")
	fs.StringVar(&f.statePath, "state", "", "path to daemon.json state file")
	fs.StringVar(&f.binPath, "bin", "", "override tea-hc binary path for service unit")
	fs.StringVar(&f.relayURL, "relay", "", "tea-relay wss:// URL (empty for local-only)")
	fs.StringVar(&f.relayToken, "relay-token", "", "tea-relay host auth token (prefer --relay-token-stdin)")
	fs.BoolVar(&f.relayTokenStdin, "relay-token-stdin", false, "read tea-relay host auth token from stdin")
	fs.StringVar(&f.webhookURL, "notify-webhook", "", "optional webhook URL for approval notifications")
	fs.BoolVar(&f.preventSleep, "prevent-sleep", false, "prevent macOS idle sleep while daemon runs (caffeinate -i)")
	fs.BoolVar(&f.noDesktopNotify, "no-desktop-notify", false, "disable native macOS approval notifications")
	fs.BoolVar(&f.jsonOut, "json", false, "emit JSON output")
	if done, code := parseCLIFlags(fs, args, stdout, stderr); done {
		return f, true, code
	}
	f.setFlags = make(map[string]bool)
	fs.Visit(func(fl *flag.Flag) { f.setFlags[fl.Name] = true })
	return f, false, cli.ExitOK
}

func hasInstallConfigFlags(set map[string]bool) bool {
	for _, k := range []string{"relay", "relay-token", "relay-token-stdin", "notify-webhook", "prevent-sleep", "no-desktop-notify"} {
		if set[k] {
			return true
		}
	}
	return false
}

func readRelayTokenForInstall(f daemonInstallFlags) (*string, error) {
	if f.relayTokenStdin {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			return nil, fmt.Errorf("read --relay-token-stdin: %w", err)
		}
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			return &tok, nil
		}
		return nil, nil
	}
	if f.setFlags["relay-token"] {
		if tok := strings.TrimSpace(f.relayToken); tok != "" {
			return &tok, nil
		}
	}
	return nil, nil
}

func buildInstallEnvUpdate(f daemonInstallFlags, stderr io.Writer) (hostsvc.EnvUpdate, error) {
	var upd hostsvc.EnvUpdate
	if f.setFlags["relay"] {
		v := strings.TrimSpace(f.relayURL)
		upd.RelayURL = &v
	}
	tok, err := readRelayTokenForInstall(f)
	if err != nil {
		return upd, err
	}
	upd.RelayAuthToken = tok
	if f.setFlags["notify-webhook"] {
		v := strings.TrimSpace(f.webhookURL)
		upd.WebhookURL = &v
	}
	if f.setFlags["prevent-sleep"] {
		v := f.preventSleep
		upd.PreventSleep = &v
	}
	if f.setFlags["no-desktop-notify"] {
		v := !f.noDesktopNotify
		upd.DesktopNotify = &v
	}
	if !hasInstallConfigFlags(f.setFlags) && !f.jsonOut && isStdinTTY() {
		promptInstallWizard(f.envPath, &upd, stderr)
	}
	return upd, nil
}

func promptLine(reader *bufio.Reader, out io.Writer, prompt string) string {
	fmt.Fprint(out, prompt)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return ""
	}
	return strings.TrimSpace(line)
}

func parseYesNoAnswer(ans string) *bool {
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "y", "yes":
		t := true
		return &t
	case "n", "no":
		f := false
		return &f
	default:
		return nil
	}
}

func promptInstallWizard(envPath string, upd *hostsvc.EnvUpdate, out io.Writer) {
	existing, _ := hostsvc.LoadEnvMeta(envPath)
	reader := bufio.NewReader(os.Stdin)
	fmt.Fprintln(out, "tea-hc daemon install — configure this machine as a remote host")
	fmt.Fprintln(out, "Press Enter to keep the current value (or skip optional fields).")
	relayHint := existing.RelayURL
	if relayHint == "" {
		relayHint = "none (local-only)"
	}
	if v := promptLine(reader, out, fmt.Sprintf("1. Relay URL (wss://...) [%s]: ", relayHint)); v != "" {
		upd.RelayURL = &v
	}
	tokHint := "optional"
	if existing.RelayTokenSet {
		tokHint = "already set — press Enter to keep"
	}
	if tok, err := readSecretLineFromTTY(reader, fmt.Sprintf("2. Relay Auth Token [%s]: ", tokHint), out); err == nil && tok != "" {
		upd.RelayAuthToken = &tok
	}
	if runtime.GOOS == "darwin" {
		def := "y/N"
		if existing.PreventSleep {
			def = "Y/n"
		}
		if ans := parseYesNoAnswer(promptLine(reader, out, fmt.Sprintf("3. Prevent Mac idle sleep while daemon runs (caffeinate -i)? [%s]: ", def))); ans != nil {
			upd.PreventSleep = ans
		}
	}
}

func runDaemonInstall(args []string, stdout, stderr io.Writer) int {
	f, done, code := parseDaemonInstallFlags(args, stdout, stderr)
	if done {
		return code
	}
	upd, err := buildInstallEnvUpdate(f, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc daemon install: %v\n", err)
		return cli.ExitError
	}
	st, err := hostsvc.Install(hostsvc.InstallOptions{
		BinaryPath: f.binPath,
		EnvPath:    f.envPath,
		StatePath:  f.statePath,
		Env:        upd,
	})
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc daemon install: %v\n", err)
		return cli.ExitError
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	doc := cli.RunHostDoctor(ctx, st.StatePath, st.RelayURL, "")
	if f.jsonOut {
		return writeCLIJSON(stdout, stderr, map[string]any{"service": st, "doctor": doc})
	}
	printServiceSummary(stdout, st, nil)
	fmt.Fprintln(stdout)
	for _, c := range doc.Checks {
		fmt.Fprintf(stdout, "  [%s] %-14s %s\n", strings.ToUpper(c.Status), c.Name, c.Detail)
		if c.Hint != "" && (c.Status == "fail" || c.Status == "warn") {
			fmt.Fprintf(stdout, "         hint: %s\n", c.Hint)
		}
	}
	if st.RelayURL != "" {
		fmt.Fprintln(stdout, "\nNext step: create an agent access prompt with:")
		fmt.Fprintln(stdout, "  tea-hc token create --label my-agent --role agent --prompt --copy")
	} else {
		fmt.Fprintln(stdout, "\nNext step: open the tea-hc desktop app or run 'tea-hc daemon status' (pass --relay wss://... later for remote agents).")
	}
	return cli.ExitOK
}

func runDaemonStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon status", flag.ContinueOnError)
	envPath := fs.String("env", "", "path to daemon.env")
	statePath := fs.String("state", "", "path to daemon.json")
	jsonOut := fs.Bool("json", false, "emit JSON output")
	if done, code := parseCLIFlags(fs, args, stdout, stderr); done {
		return code
	}
	st, err := hostsvc.Status(*envPath, *statePath)
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc daemon status: %v\n", err)
		return cli.ExitError
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	info := queryLocalHostInfo(ctx, st.StatePath)
	if *jsonOut {
		out := map[string]any{"service": st}
		if info != nil {
			out["hostInfo"] = info
		}
		return writeCLIJSON(stdout, stderr, out)
	}
	printServiceSummary(stdout, st, info)
	return cli.ExitOK
}

func formatServiceStateLabel(st hostsvc.ServiceStatus) string {
	if st.Running {
		return fmt.Sprintf("running (pid %d)", st.PID)
	}
	if !st.Installed {
		return "not installed"
	}
	return "stopped"
}

func formatRelaySummary(st hostsvc.ServiceStatus) string {
	if st.RelayURL == "" {
		return "disabled (local-only)"
	}
	if st.RelayTokenSet {
		return st.RelayURL + " (token set)"
	}
	return st.RelayURL + " (no token)"
}

func printServiceSummary(out io.Writer, st hostsvc.ServiceStatus, info *proto.HostInfo) {
	fmt.Fprintf(out, "Service:      %s (%s)\n", formatServiceStateLabel(st), st.Platform)
	fmt.Fprintf(out, "Relay:        %s\n", formatRelaySummary(st))
	if st.Platform == "darwin" {
		fmt.Fprintf(out, "Sleep guard:  %v (notifications: %v)\n", st.PreventSleep, st.DesktopNotify)
	}
	hcLine := "missing (install herdr-core and ensure 'hc' is in PATH)"
	if st.HCInstalled {
		hcLine = st.HCPath
	}
	fmt.Fprintf(out, "herdr (hc):   %s\n", hcLine)
	if info != nil {
		fmt.Fprintf(out, "Live bridge:  hc=%v terminals=%d tea=%d clients=%d\n",
			info.HCConnected, info.TerminalCount, info.TeaCount, info.ActiveClients)
	}
	if st.LingerChecked && !st.LingerEnabled && st.LingerHint != "" {
		fmt.Fprintf(out, "Warning:      %s\n", st.LingerHint)
	}
}

func queryLocalHostInfo(ctx context.Context, statePath string) *proto.HostInfo {
	st, err := daemon.LoadState(statePath)
	if err != nil || st.LocalURL == "" || st.ConnectCode == "" {
		return nil
	}
	c, _, err := hostclient.DialOneShot(ctx, hostclient.HostProfile{
		ID:          "local",
		Name:        "local",
		LocalURL:    st.LocalURL,
		ConnectCode: st.ConnectCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		return nil
	}
	defer c.Close()
	raw, err := c.Request(ctx, "host.info", nil)
	if err != nil {
		return nil
	}
	var info proto.HostInfo
	if json.Unmarshal(raw, &info) != nil {
		return nil
	}
	return &info
}

func runDaemonLifecycle(action string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon "+action, flag.ContinueOnError)
	envPath := fs.String("env", "", "path to daemon.env")
	statePath := fs.String("state", "", "path to daemon.json")
	jsonOut := fs.Bool("json", false, "emit JSON output")
	if done, code := parseCLIFlags(fs, args, stdout, stderr); done {
		return code
	}
	var (
		st  hostsvc.ServiceStatus
		err error
	)
	switch action {
	case "start":
		st, err = hostsvc.Start(*envPath, *statePath)
	case "stop":
		st, err = hostsvc.Stop(*envPath, *statePath)
	case "restart":
		st, err = hostsvc.Restart(*envPath, *statePath)
	}
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc daemon %s: %v\n", action, err)
		return cli.ExitError
	}
	if *jsonOut {
		return writeCLIJSON(stdout, stderr, map[string]any{"service": st})
	}
	printServiceSummary(stdout, st, nil)
	return cli.ExitOK
}

func runDaemonLogs(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon logs", flag.ContinueOnError)
	lines := fs.Int("n", 50, "number of log lines to display")
	follow := fs.Bool("f", false, "follow daemon log output")
	statePath := fs.String("state", "", "path to daemon.json")
	if done, code := parseCLIFlags(fs, args, stdout, stderr); done {
		return code
	}
	text, err := hostsvc.ReadLogs(*statePath, *lines)
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc daemon logs: %v\n", err)
		return cli.ExitError
	}
	if text != "" {
		fmt.Fprintln(stdout, text)
	}
	if !*follow {
		return cli.ExitOK
	}
	return followDaemonLogs(*statePath, stdout, stderr)
}

func followDaemonLogs(statePath string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := hostsvc.FollowLogs(ctx, statePath, func(chunk string) {
		fmt.Fprint(stdout, chunk)
	}); err != nil {
		fmt.Fprintf(stderr, "tea-hc daemon logs: %v\n", err)
		return cli.ExitError
	}
	return cli.ExitOK
}

func runDaemonUninstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon uninstall", flag.ContinueOnError)
	purgeEnv := fs.Bool("purge-env", false, "also remove 0600 daemon.env")
	yes := fs.Bool("yes", false, "confirm uninstalling background daemon service")
	envPath := fs.String("env", "", "path to daemon.env")
	statePath := fs.String("state", "", "path to daemon.json")
	jsonOut := fs.Bool("json", false, "emit JSON output")
	if done, code := parseCLIFlags(fs, args, stdout, stderr); done {
		return code
	}
	if !*yes {
		fmt.Fprintln(stderr, "tea-hc daemon uninstall: refusing without --yes")
		return cli.ExitUsage
	}
	if err := hostsvc.Uninstall(*envPath, *statePath, *purgeEnv); err != nil {
		fmt.Fprintf(stderr, "tea-hc daemon uninstall: %v\n", err)
		return cli.ExitError
	}
	if *jsonOut {
		return writeCLIJSON(stdout, stderr, map[string]any{"ok": true, "purgedEnv": *purgeEnv})
	}
	fmt.Fprintln(stdout, "tea-hc daemon service uninstalled.")
	return cli.ExitOK
}

func writeCLIJSON(stdout, stderr io.Writer, v any) int {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(stderr, "tea-hc: encode JSON: %v\n", err)
		return cli.ExitError
	}
	return cli.ExitOK
}
