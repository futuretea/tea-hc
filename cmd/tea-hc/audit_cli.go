package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/futuretea/tea-hc/internal/cli"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/daemon/audit"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

type auditCLIFlags struct {
	limit      int
	follow     bool
	onlyErrors bool
	tokenID    string
	method     string
	filePath   string
	host       string
	uri        string
	uriStdin   bool
	jsonOut    bool
}

func runAuditCLI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f, done, code := parseAuditCLIFlags(args, stdout, stderr)
	if done {
		return code
	}
	if f.host != "" || f.uri != "" || f.uriStdin {
		if f.follow {
			fmt.Fprintln(stderr, "tea-hc audit: --follow is only supported for local audit logs")
			return cli.ExitUsage
		}
		return runRemoteAudit(ctx, f, stdout, stderr)
	}
	opts := audit.ReadOptions{
		Limit:      f.limit,
		TokenID:    f.tokenID,
		Method:     f.method,
		OnlyErrors: f.onlyErrors,
	}
	entries, err := audit.ReadRecent(f.filePath, opts)
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc audit: %v\n", err)
		return cli.ExitError
	}
	if !f.follow {
		return emitAuditEntries(entries, f.jsonOut, stdout, stderr)
	}
	emitAuditStream(entries, f.jsonOut, stdout)
	if err := audit.Follow(ctx, f.filePath, opts, func(e audit.Entry) {
		emitAuditStream([]audit.Entry{e}, f.jsonOut, stdout)
	}); err != nil {
		fmt.Fprintf(stderr, "tea-hc audit: %v\n", err)
		return cli.ExitError
	}
	return cli.ExitOK
}

func parseAuditCLIFlags(args []string, stdout, stderr io.Writer) (auditCLIFlags, bool, int) {
	var f auditCLIFlags
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	fs.IntVar(&f.limit, "n", 25, "number of recent audit entries to display")
	fs.BoolVar(&f.follow, "f", false, "follow new audit entries live")
	fs.BoolVar(&f.follow, "follow", false, "follow new audit entries live")
	fs.BoolVar(&f.onlyErrors, "errors", false, "show only failed or denied requests")
	fs.StringVar(&f.tokenID, "token", "", "filter by tokenId")
	fs.StringVar(&f.method, "method", "", "filter by RPC method")
	fs.StringVar(&f.filePath, "file", audit.DefaultLogPath(), "local audit.jsonl file path")
	fs.StringVar(&f.host, "host", "", "query remote host admin audit.recent RPC")
	fs.StringVar(&f.uri, "uri", "", "ephemeral admin pairing URI")
	fs.BoolVar(&f.uriStdin, "uri-stdin", false, "read ephemeral admin pairing URI from stdin")
	fs.BoolVar(&f.jsonOut, "json", false, "emit JSON output")
	if done, code := parseCLIFlags(fs, args, stdout, stderr); done {
		return f, true, code
	}
	return f, false, cli.ExitOK
}

func runRemoteAudit(ctx context.Context, f auditCLIFlags, stdout, stderr io.Writer) int {
	prof, secrets, err := resolveAuditRemoteProfile(f)
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc audit: %s\n", scrubAuditText(err.Error(), secrets))
		return cli.ExitUsage
	}
	rctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	c, _, err := hostclient.DialOneShot(rctx, prof, hostclient.ClientOptions{})
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc audit: connect failed: %s\n", scrubAuditText(err.Error(), secrets))
		return classifyAuditExitCode(err)
	}
	defer c.Close()
	raw, err := c.Request(rctx, "audit.recent", proto.AuditRecentParams{
		Limit:      f.limit,
		TokenID:    f.tokenID,
		Method:     f.method,
		OnlyErrors: f.onlyErrors,
	})
	if err != nil {
		fmt.Fprintf(stderr, "tea-hc audit: %s\n", scrubAuditText(err.Error(), secrets))
		return classifyAuditExitCode(err)
	}
	var res struct {
		Entries []audit.Entry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintf(stderr, "tea-hc audit: invalid response: %v\n", err)
		return cli.ExitError
	}
	return emitAuditEntries(res.Entries, f.jsonOut, stdout, stderr)
}

func collectProfileSecrets(prof hostclient.HostProfile, rawURI string) []string {
	var secrets []string
	if strings.TrimSpace(rawURI) != "" {
		secrets = append(secrets, strings.TrimSpace(rawURI))
	}
	if prof.ConnectCode != "" {
		secrets = append(secrets, prof.ConnectCode)
		if code, err := e2e.DecodeConnectCode(prof.ConnectCode); err == nil {
			if rt, rerr := e2e.DeriveRoutingToken(code); rerr == nil && rt != "" {
				secrets = append(secrets, rt)
			}
		}
	}
	return secrets
}

func scrubAuditText(msg string, secrets []string) string {
	for _, s := range secrets {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "[REDACTED]")
		}
	}
	return msg
}

func classifyAuditExitCode(err error) int {
	if errors.Is(err, e2e.ErrAuthFailed) || strings.Contains(err.Error(), "authentication failed") {
		return cli.ExitAuth
	}
	return cli.ExitError
}

func loadAuditProfileByName(host string) (hostclient.HostProfile, error) {
	if strings.EqualFold(strings.TrimSpace(host), "local") {
		st, err := daemon.LoadState(daemon.DefaultStatePath())
		if err != nil || st.LocalURL == "" || st.ConnectCode == "" {
			return hostclient.HostProfile{}, errors.New("local daemon state not available")
		}
		return hostclient.HostProfile{ID: "local", Name: "local", LocalURL: st.LocalURL, ConnectCode: st.ConnectCode, IsLocal: true}, nil
	}
	profiles, err := hostclient.NewProfileStore("").Load()
	if err != nil {
		return hostclient.HostProfile{}, err
	}
	for _, p := range profiles {
		if p.ID == host || strings.EqualFold(p.Name, host) {
			return p, nil
		}
	}
	return hostclient.HostProfile{}, fmt.Errorf("host %q not found", host)
}

func resolveAuditRemoteProfile(f auditCLIFlags) (hostclient.HostProfile, []string, error) {
	rawURI := strings.TrimSpace(f.uri)
	if f.uriStdin {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			return hostclient.HostProfile{}, nil, err
		}
		rawURI = strings.TrimSpace(string(raw))
	}
	if rawURI != "" {
		prof, err := hostclient.ProfileFromPairingURI("remote", rawURI)
		return prof, collectProfileSecrets(prof, rawURI), err
	}
	prof, err := loadAuditProfileByName(f.host)
	return prof, collectProfileSecrets(prof, ""), err
}

func emitAuditEntries(entries []audit.Entry, jsonOut bool, stdout, stderr io.Writer) int {
	if jsonOut {
		return writeCLIJSON(stdout, stderr, map[string]any{"entries": entries})
	}
	if len(entries) == 0 {
		fmt.Fprintln(stderr, "No audit entries recorded yet.")
		return cli.ExitOK
	}
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tTOKEN\tROLE\tMETHOD\tTARGET\tSTATUS\tMS")
	for _, e := range entries {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\n",
			formatAuditTime(e.TS), auditTokenLabel(e), e.Role, e.Method,
			formatAuditTarget(e), formatAuditStatus(e), e.DurationMs)
	}
	_ = tw.Flush()
	return cli.ExitOK
}

func emitAuditStream(entries []audit.Entry, jsonOut bool, stdout io.Writer) {
	for _, e := range entries {
		if jsonOut {
			if raw, err := json.Marshal(e); err == nil {
				fmt.Fprintln(stdout, string(raw))
			}
			continue
		}
		fmt.Fprintf(stdout, "%s  %-10s  %-8s  %-18s  %-28s  %s (%dms)\n",
			formatAuditTime(e.TS), auditTokenLabel(e), e.Role, e.Method,
			formatAuditTarget(e), formatAuditStatus(e), e.DurationMs)
	}
}

func formatAuditTime(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.Local().Format("15:04:05")
	}
	return ts
}

func auditTokenLabel(e audit.Entry) string {
	if e.TokenID == "" {
		return "admin"
	}
	return e.TokenID
}

func formatAuditTarget(e audit.Entry) string {
	t := e.Command
	if t == "" {
		t = e.Path
	}
	if t == "" {
		t = e.SessionID
	}
	if t == "" {
		t = e.Cwd
	}
	if t == "" {
		return "-"
	}
	runes := []rune(t)
	if len(runes) > 36 {
		return string(runes[:33]) + "..."
	}
	return t
}

func formatAuditStatus(e audit.Entry) string {
	if e.OK {
		return "ok"
	}
	if e.ErrorCode != "" {
		return "ERR:" + e.ErrorCode
	}
	return "err"
}
