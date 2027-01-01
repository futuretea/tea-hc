package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/futuretea/tea-hc/internal/hcclient"
	"github.com/futuretea/tea-hc/internal/hostclient"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "pass" | "warn" | "fail" | "info"
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
	RTTMs  int64  `json:"rttMs,omitempty"`
}

type doctorReport struct {
	Mode   string        `json:"mode"`
	OK     bool          `json:"ok"`
	Checks []doctorCheck `json:"checks"`
}

type doctorOpts struct {
	relayURL  string
	statePath string
	hcSock    string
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
	if isClientDoctorMode(g, stdio) {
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
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc doctor: unexpected argument %q\n", pos[0])
		}
		return doctorOpts{}, ExitUsage
	}
	return opts, ExitOK
}

func isClientDoctorMode(g globalOpts, stdio IO) bool {
	if g.URIStdin || strings.TrimSpace(g.URI) != "" || strings.TrimSpace(g.Host) != "" {
		return true
	}
	return strings.TrimSpace(stdio.Env("TEA_HC_PAIR_URI")) != "" ||
		strings.TrimSpace(stdio.Env("TEA_HC_HOST")) != ""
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
			Hint:   "Set TEA_HC_PAIR_URI, pass --uri-stdin, or run 'tea-hc hosts'.",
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
