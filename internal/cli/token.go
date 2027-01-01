package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-relay/pkg/e2e"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	if strings.TrimSpace(v) != "" {
		*s = append(*s, strings.TrimSpace(v))
	}
	return nil
}

func cmdToken(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if len(args) == 0 || hasHelpFlag(args[:1]) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["token"])
		return ExitOK
	}
	switch args[0] {
	case "create":
		return cmdTokenCreate(ctx, g, args[1:], stdio)
	case "ls", "list":
		return cmdTokenList(ctx, g, args[1:], stdio)
	case "revoke", "rm":
		return cmdTokenRevoke(ctx, g, args[1:], stdio)
	default:
		fmt.Fprintf(stdio.Stderr, "tea-hc token: unknown subcommand %q (expected create, ls, or revoke)\n", args[0])
		return ExitUsage
	}
}

func hasExplicitRemoteTarget(g globalOpts) bool {
	return strings.TrimSpace(g.Host) != "" || strings.TrimSpace(g.URI) != "" || g.URIStdin
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func connectTokenAdmin(ctx context.Context, g globalOpts, statePath string, stdio IO) (*hostclient.Client, []string, bool, int) {
	if hasExplicitRemoteTarget(g) {
		tc, code := connectTarget(ctx, stdio, g)
		if code != ExitOK {
			return nil, nil, false, code
		}
		return tc.client, tc.secrets, true, ExitOK
	}
	if client, online := connectLocalAdminIfRunning(ctx, statePath); online {
		return client, nil, true, ExitOK
	}
	return nil, nil, false, ExitOK
}

func connectLocalAdminIfRunning(ctx context.Context, statePath string) (*hostclient.Client, bool) {
	st, err := daemon.LoadState(statePath)
	if err != nil || st.LocalURL == "" || st.ConnectCode == "" {
		return nil, false
	}
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, _, err := hostclient.DialOneShot(dctx, hostclient.HostProfile{
		ID:          "local",
		Name:        "local",
		LocalURL:    st.LocalURL,
		ConnectCode: st.ConnectCode,
		IsLocal:     true,
	}, hostclient.ClientOptions{})
	if err != nil {
		return nil, false
	}
	return c, true
}

func cmdTokenCreate(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["token"])
		return ExitOK
	}
	params, statePath, code := parseTokenCreateArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	client, secrets, online, code := connectTokenAdmin(ctx, g, statePath, stdio)
	if code != ExitOK {
		return code
	}
	if online {
		defer client.Close()
		rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
		defer cancel()
		raw, err := client.Request(rctx, "token.create", params)
		if err != nil {
			return reportRPCError(stdio.Stderr, err, secrets)
		}
		var res proto.TokenCreateResult
		if err := json.Unmarshal(raw, &res); err != nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc token create: invalid response: %v\n", err)
			return ExitError
		}
		return emitTokenCreateResult(g, res, false, stdio)
	}
	tok, st, err := daemon.AddScopedTokenToState(statePath, params)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc token create: %v\n", err)
		return ExitError
	}
	uri := formatOfflineTokenURI(st, tok)
	return emitTokenCreateResult(g, proto.TokenCreateResult{
		Token:      tok.Summary(time.Now()),
		PairingURI: uri,
	}, true, stdio)
}

func parseTokenCreateArgs(g *globalOpts, args []string, stdio IO) (proto.TokenCreateParams, string, int) {
	fs := newSubFlagSet("token create", g, stdio.Stderr)
	label := fs.String("label", "", "human label for token (e.g. chatgpt)")
	role := fs.String("role", daemon.RoleAgent, "role: readonly, agent, or admin")
	noExec := fs.Bool("no-exec", false, "disable host.exec for agent role")
	allowApprove := fs.Bool("allow-approve", false, "permit interaction.respond for agent role")
	ttlStr := fs.String("ttl", "", "optional expiry duration (e.g. 24h, 168h)")
	statePath := fs.String("state", stdio.DaemonStatePath, "local daemon.json state path")
	var roots stringSliceFlag
	fs.Var(&roots, "root", "allowed root directory (repeatable)")
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc token create: unexpected argument %q\n", pos[0])
		}
		return proto.TokenCreateParams{}, "", ExitUsage
	}
	if hasExplicitRemoteTarget(*g) && flagWasSet(fs, "state") {
		fmt.Fprintln(stdio.Stderr, "tea-hc token create: --state cannot be combined with --host, --uri, or --uri-stdin")
		return proto.TokenCreateParams{}, "", ExitUsage
	}
	if strings.TrimSpace(*label) == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc token create: --label required (e.g. tea-hc token create --label chatgpt --role agent)")
		return proto.TokenCreateParams{}, "", ExitUsage
	}
	var ttlSec int64
	if strings.TrimSpace(*ttlStr) != "" {
		d, derr := time.ParseDuration(strings.TrimSpace(*ttlStr))
		if derr != nil || d <= 0 {
			fmt.Fprintf(stdio.Stderr, "tea-hc token create: invalid --ttl %q\n", *ttlStr)
			return proto.TokenCreateParams{}, "", ExitUsage
		}
		ttlSec = int64(d.Seconds())
	}
	return proto.TokenCreateParams{
		Label:        strings.TrimSpace(*label),
		Role:         strings.TrimSpace(*role),
		AllowedRoots: roots,
		AllowExec:    !*noExec,
		AllowApprove: *allowApprove,
		TTLSeconds:   ttlSec,
	}, *statePath, ExitOK
}

func emitTokenCreateResult(g globalOpts, res proto.TokenCreateResult, offline bool, stdio IO) int {
	if g.JSON {
		return writeJSON(stdio.Stdout, res)
	}
	if res.PairingURI != "" {
		fmt.Fprintln(stdio.Stdout, res.PairingURI)
	} else {
		fmt.Fprintln(stdio.Stdout, res.Token.ID)
		fmt.Fprintln(stdio.Stderr, "tea-hc: no relay URL recorded yet; start 'tea-hc daemon --relay wss://...' to generate pairing URIs.")
	}
	fmt.Fprintf(stdio.Stderr, "created token %s (label=%s role=%s exec=%v approve=%v)\n",
		res.Token.ID, res.Token.Label, res.Token.Role, res.Token.AllowExec, res.Token.AllowApprove)
	if offline {
		fmt.Fprintln(stdio.Stderr, "daemon not running locally; token saved to daemon.json and will activate on next daemon start.")
	}
	return ExitOK
}

func formatOfflineTokenURI(st daemon.State, tok daemon.ScopedToken) string {
	if strings.TrimSpace(st.RelayURL) == "" {
		return ""
	}
	code, err := e2e.DecodeConnectCode(tok.ConnectCode)
	if err != nil {
		return ""
	}
	uri, _ := e2e.FormatPairingURI(e2e.PairingURI{
		RelayURL:    st.RelayURL,
		LANURL:      st.LANURL,
		ConnectCode: code,
	})
	return uri
}

func cmdTokenList(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["token"])
		return ExitOK
	}
	fs := newSubFlagSet("token ls", &g, stdio.Stderr)
	statePath := fs.String("state", stdio.DaemonStatePath, "local daemon.json state path")
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		return ExitUsage
	}
	if hasExplicitRemoteTarget(g) && flagWasSet(fs, "state") {
		fmt.Fprintln(stdio.Stderr, "tea-hc token ls: --state cannot be combined with --host, --uri, or --uri-stdin")
		return ExitUsage
	}
	tokens, code := fetchTokenSummaries(ctx, g, *statePath, stdio)
	if code != ExitOK {
		return code
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{"tokens": tokens})
	}
	printTokenTable(tokens, stdio)
	return ExitOK
}

func printTokenTable(tokens []proto.TokenSummary, stdio IO) {
	if len(tokens) == 0 {
		fmt.Fprintln(stdio.Stderr, "No scoped tokens configured. Create one with 'tea-hc token create --label <name>'.")
		return
	}
	tw := tabwriter.NewWriter(stdio.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tLABEL\tROLE\tEXEC\tAPPROVE\tEXPIRES\tROOTS")
	for _, t := range tokens {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%v\t%s\t%s\n",
			t.ID, t.Label, t.Role, t.AllowExec, t.AllowApprove, formatTokenExpiry(t), formatTokenRoots(t.AllowedRoots))
	}
	_ = tw.Flush()
}

func formatTokenExpiry(t proto.TokenSummary) string {
	if t.ExpiresAt == "" {
		return "never"
	}
	if t.Expired {
		return t.ExpiresAt + " (expired)"
	}
	return t.ExpiresAt
}

func formatTokenRoots(roots []string) string {
	if len(roots) == 0 {
		return "*"
	}
	return strings.Join(roots, ",")
}

func fetchTokenSummaries(ctx context.Context, g globalOpts, statePath string, stdio IO) ([]proto.TokenSummary, int) {
	client, secrets, online, code := connectTokenAdmin(ctx, g, statePath, stdio)
	if code != ExitOK {
		return nil, code
	}
	if online {
		defer client.Close()
		rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
		defer cancel()
		raw, err := client.Request(rctx, "token.list", nil)
		if err != nil {
			return nil, reportRPCError(stdio.Stderr, err, secrets)
		}
		var res struct {
			Tokens []proto.TokenSummary `json:"tokens"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc token ls: invalid response: %v\n", err)
			return nil, ExitError
		}
		return res.Tokens, ExitOK
	}
	st, err := daemon.LoadState(statePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []proto.TokenSummary{}, ExitOK
		}
		fmt.Fprintf(stdio.Stderr, "tea-hc token ls: %v\n", err)
		return nil, ExitError
	}
	now := time.Now()
	out := make([]proto.TokenSummary, 0, len(st.Tokens))
	for _, t := range st.Tokens {
		out = append(out, t.Summary(now))
	}
	return out, ExitOK
}

func cmdTokenRevoke(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["token"])
		return ExitOK
	}
	id, statePath, code := parseTokenRevokeArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	client, secrets, online, code := connectTokenAdmin(ctx, g, statePath, stdio)
	if code != ExitOK {
		return code
	}
	if online {
		defer client.Close()
		rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
		defer cancel()
		if _, err := client.Request(rctx, "token.revoke", proto.TokenRevokeParams{TokenID: id}); err != nil {
			return reportRPCError(stdio.Stderr, err, secrets)
		}
		return emitTokenRevoked(g, id, stdio)
	}
	_, found, err := daemon.RevokeScopedTokenFromState(statePath, id)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc token revoke: %v\n", err)
		return ExitError
	}
	if !found {
		fmt.Fprintf(stdio.Stderr, "tea-hc token revoke: token %q not found\n", id)
		return ExitError
	}
	return emitTokenRevoked(g, id, stdio)
}

func parseTokenRevokeArgs(g *globalOpts, args []string, stdio IO) (string, string, int) {
	fs := newSubFlagSet("token revoke", g, stdio.Stderr)
	yes := fs.Bool("yes", false, "confirm revoking scoped token")
	statePath := fs.String("state", stdio.DaemonStatePath, "local daemon.json state path")
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		if err == nil {
			fmt.Fprintln(stdio.Stderr, "tea-hc token revoke: usage: tea-hc token revoke <tokenId> --yes")
		}
		return "", "", ExitUsage
	}
	if hasExplicitRemoteTarget(*g) && flagWasSet(fs, "state") {
		fmt.Fprintln(stdio.Stderr, "tea-hc token revoke: --state cannot be combined with --host, --uri, or --uri-stdin")
		return "", "", ExitUsage
	}
	id := strings.TrimSpace(pos[0])
	if !*yes {
		fmt.Fprintf(stdio.Stderr, "tea-hc token revoke: refusing to revoke %q without --yes\n", id)
		return "", "", ExitUsage
	}
	return id, *statePath, ExitOK
}

func emitTokenRevoked(g globalOpts, id string, stdio IO) int {
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{"ok": true, "tokenId": id})
	}
	fmt.Fprintln(stdio.Stdout, id)
	return ExitOK
}
