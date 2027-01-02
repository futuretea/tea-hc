package cli

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/hostsvc"
	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/hostclient"
)

// DoctorCheck describes one diagnostic check in a doctor report.
type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "pass" | "warn" | "fail" | "info"
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
	RTTMs  int64  `json:"rttMs,omitempty"`
}

// DoctorReport is the structured result of local host or remote client doctor checks.
type DoctorReport struct {
	Mode   string        `json:"mode"`
	OK     bool          `json:"ok"`
	Checks []DoctorCheck `json:"checks"`
}

type doctorCheck = DoctorCheck
type doctorReport = DoctorReport

// RunHostDoctor executes the standard local host diagnostics (used by CLI, daemon install, and Desktop UI).
func RunHostDoctor(ctx context.Context, statePath, relayURL, hcSock string) DoctorReport {
	if strings.TrimSpace(statePath) == "" {
		statePath = daemon.DefaultStatePath()
	}
	report, _ := runHostDoctor(ctx, globalOpts{}, doctorOpts{
		relayURL:  relayURL,
		statePath: statePath,
		hcSock:    hcSock,
	}, IO{DaemonStatePath: statePath}.normalize())
	return report
}

type doctorOpts struct {
	relayURL  string
	statePath string
	hcSock    string
	localOnly bool
}

func cmdDoctor(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["doctor"])
		return ExitOK
	}
	opts, code := parseDoctorArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	var report doctorReport
	exitCode := ExitOK
	if isClientDoctorMode(g, opts, stdio) {
		report, exitCode = runClientDoctor(ctx, g, opts, stdio)
	} else {
		report, exitCode = runHostDoctor(ctx, g, opts, stdio)
	}
	return emitDoctorReport(g, report, exitCode, stdio)
}

func parseDoctorArgs(g *globalOpts, args []string, stdio IO) (doctorOpts, int) {
	fs := newSubFlagSet("doctor", g, stdio.Stderr)
	var opts doctorOpts
	fs.StringVar(&opts.relayURL, "relay", "", "override relay wss:// URL for /healthz check")
	fs.StringVar(&opts.statePath, "state", stdio.DaemonStatePath, "local daemon.json state path")
	fs.StringVar(&opts.hcSock, "hc-sock", "", "herdr-core Unix socket path override")
	fs.BoolVar(&opts.localOnly, "local", false, "force local host daemon diagnostics even when remote hosts are saved")
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc doctor: unexpected argument %q\n", pos[0])
		}
		return doctorOpts{}, ExitUsage
	}
	return opts, ExitOK
}

func isClientDoctorMode(g globalOpts, opts doctorOpts, stdio IO) bool {
	if opts.localOnly {
		return false
	}
	if g.URIStdin || strings.TrimSpace(g.URI) != "" || strings.TrimSpace(g.Host) != "" {
		return true
	}
	if strings.TrimSpace(stdio.Env("TEA_HC_PAIR_URI")) != "" || strings.TrimSpace(stdio.Env("TEA_HC_HOST")) != "" {
		return true
	}
	// On pure client machines (e.g. cloud Linux sandboxes with no local daemon.json),
	// auto-switch to client mode whenever one or more remote hosts have been saved.
	if _, err := os.Lstat(opts.statePath); err == nil {
		return false
	}
	saved, err := hostclient.NewProfileStore(stdio.ProfilesPath).Load()
	return err == nil && len(saved) > 0
}

func runClientDoctor(ctx context.Context, g globalOpts, opts doctorOpts, stdio IO) (doctorReport, int) {
	report := doctorReport{Mode: "client", OK: true}
	prof, secrets, code, err := resolveTarget(stdio, g)
	if err != nil {
		report.OK = false
		report.Checks = append(report.Checks, doctorCheck{
			Name:   "target",
			Status: "fail",
			Detail: scrubSecrets(err.Error(), secrets),
			Hint:   "Pass --host <alias> (see 'tea-hc hosts'), set TEA_HC_PAIR_URI, or pass --local for local host diagnostics.",
		})
		return report, code
	}
	ep := firstNonEmpty(sanitizeEndpoint(prof.RelayURL), sanitizeEndpoint(prof.LANURL), sanitizeEndpoint(prof.LocalURL))
	report.Checks = append(report.Checks, doctorCheck{
		Name:   "target",
		Status: "pass",
		Detail: fmt.Sprintf("host=%s endpoint=%s", prof.Name, ep),
	})

	relayURL := firstNonEmpty(strings.TrimSpace(opts.relayURL), prof.RelayURL)
	if relayURL != "" {
		chk := probeRelayHealthz(ctx, relayURL, secrets)
		report.Checks = append(report.Checks, chk)
		if chk.Status == "fail" {
			report.OK = false
		}
	}

	e2eChecks, e2eCode := probeE2EHostInfo(ctx, g, prof, secrets)
	report.Checks = append(report.Checks, e2eChecks...)
	for _, c := range e2eChecks {
		if c.Status == "fail" {
			report.OK = false
		}
	}
	if e2eCode != ExitOK {
		return report, e2eCode
	}
	if !report.OK {
		return report, ExitError
	}
	return report, ExitOK
}

func runHostDoctor(ctx context.Context, g globalOpts, opts doctorOpts, stdio IO) (doctorReport, int) {
	report := doctorReport{Mode: "host", OK: true}
	st, stateChk := inspectLocalDaemonState(opts.statePath)
	report.Checks = append(report.Checks, stateChk)

	hcSock := strings.TrimSpace(opts.hcSock)
	if hcSock == "" {
		hcSock = hcclient.DefaultSocketPath()
	}
	report.Checks = append(report.Checks, probeLocalHC(ctx, hcSock))

	if st.LocalURL != "" && st.ConnectCode != "" {
		localProf := hostclient.HostProfile{
			ID:          "local",
			Name:        "local",
			LocalURL:    st.LocalURL,
			ConnectCode: st.ConnectCode,
			IsLocal:     true,
		}
		report.Checks = append(report.Checks, probeLocalDaemonLoopback(ctx, g, localProf))
	}

	relayURL := firstNonEmpty(strings.TrimSpace(opts.relayURL), strings.TrimSpace(stdio.Env("TEA_RELAY_URL")), st.RelayURL)
	if relayURL != "" {
		report.Checks = append(report.Checks, probeRelayHealthz(ctx, relayURL, nil))
	}

	report.Checks = append(report.Checks, inspectOptionalTeaBinary())
	if chk := inspectLinuxLingerCheck(opts.statePath); chk != nil {
		report.Checks = append(report.Checks, *chk)
	}
	for _, c := range report.Checks {
		if c.Status == "fail" {
			report.OK = false
		}
	}
	if !report.OK {
		return report, ExitError
	}
	return report, ExitOK
}

func inspectLinuxLingerCheck(statePath string) *doctorCheck {
	svcSt, err := hostsvc.Status("", statePath)
	if err != nil || !svcSt.Installed || !svcSt.LingerChecked || svcSt.LingerEnabled {
		return nil
	}
	return &doctorCheck{
		Name:   "systemd_linger",
		Status: "warn",
		Detail: "systemd user linger is disabled (daemon may stop when SSH session closes)",
		Hint:   svcSt.LingerHint,
	}
}

func emitDoctorReport(g globalOpts, report doctorReport, exitCode int, stdio IO) int {
	if g.JSON {
		if writeJSON(stdio.Stdout, report) != ExitOK {
			return ExitError
		}
		return exitCode
	}
	fmt.Fprintf(stdio.Stdout, "tea-hc doctor (mode=%s)\n", report.Mode)
	for _, c := range report.Checks {
		tag := strings.ToUpper(c.Status)
		if c.RTTMs > 0 {
			fmt.Fprintf(stdio.Stdout, "  [%s] %-14s %s (%dms)\n", tag, c.Name, c.Detail, c.RTTMs)
		} else {
			fmt.Fprintf(stdio.Stdout, "  [%s] %-14s %s\n", tag, c.Name, c.Detail)
		}
		if c.Hint != "" && (c.Status == "fail" || c.Status == "warn") {
			fmt.Fprintf(stdio.Stdout, "         hint: %s\n", c.Hint)
		}
	}
	return exitCode
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
