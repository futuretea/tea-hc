package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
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

type tokenCreateOutOpts struct {
	statePath string
	hostName  string
	prompt    bool
	copyClip  bool
}

func cmdTokenCreate(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["token"])
		return ExitOK
	}
	params, outOpts, code := parseTokenCreateArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	client, secrets, online, code := connectTokenAdmin(ctx, g, outOpts.statePath, stdio)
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
		if outOpts.prompt && strings.TrimSpace(outOpts.hostName) == "" {
			outOpts.hostName = resolveOnlineHostAlias(ctx, client, g)
		}
		return emitTokenCreateResult(g, res, outOpts, false, stdio)
	}
	tok, st, err := daemon.AddScopedTokenToState(outOpts.statePath, params)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc token create: %v\n", err)
		return ExitError
	}
	uri := formatOfflineTokenURI(st, tok)
	return emitTokenCreateResult(g, proto.TokenCreateResult{
		Token:      tok.Summary(time.Now()),
		PairingURI: uri,
	}, outOpts, true, stdio)
}

func resolveOnlineHostAlias(ctx context.Context, client *hostclient.Client, g globalOpts) string {
	rctx, cancel := rpcContext(ctx, g, 3*time.Second)
	defer cancel()
	raw, err := client.Request(rctx, "host.info", nil)
	if err != nil {
		return DefaultHostAlias()
	}
	var info proto.HostInfo
	if json.Unmarshal(raw, &info) != nil || strings.TrimSpace(info.Hostname) == "" {
		return DefaultHostAlias()
	}
	return SanitizeHostAlias(info.Hostname)
}

var validTokenRoles = map[string]bool{daemon.RoleReadOnly: true, daemon.RoleAgent: true, daemon.RoleAdmin: true}

func validateTokenCreateParams(g globalOpts, fs *flag.FlagSet, label, role string, roots []string, copyClip bool, stderr io.Writer) int {
	if hasExplicitRemoteTarget(g) && flagWasSet(fs, "state") {
		fmt.Fprintln(stderr, "tea-hc token create: --state cannot be combined with --host, --uri, or --uri-stdin")
		return ExitUsage
	}
	if label == "" {
		fmt.Fprintln(stderr, "tea-hc token create: --label required (e.g. tea-hc token create --label chatgpt --role agent)")
		return ExitUsage
	}
	if code := validateTokenRoleFlags(fs, role, roots, stderr); code != ExitOK {
		return code
	}
	if copyClip {
		if _, err := findClipboardCommand(); err != nil {
			fmt.Fprintf(stderr, "tea-hc token create: %v\n", err)
			return ExitError
		}
	}
	return ExitOK
}

func hasAnyFlagSet(fs *flag.FlagSet, names ...string) bool {
	for _, n := range names {
		if flagWasSet(fs, n) {
			return true
		}
	}
	return false
}

func validateTokenRoleFlags(fs *flag.FlagSet, role string, roots []string, stderr io.Writer) int {
	if !validTokenRoles[role] {
		fmt.Fprintf(stderr, "tea-hc token create: invalid --role %q (expected readonly, agent, or admin)\n", role)
		return ExitUsage
	}
	if role == daemon.RoleAdmin && (len(roots) > 0 || hasAnyFlagSet(fs, "no-exec", "no-terminal", "no-write", "no-agent")) {
		fmt.Fprintln(stderr, "tea-hc token create: --root and --no-* capability restrictions cannot be combined with --role admin (use --role agent)")
		return ExitUsage
	}
	if flagWasSet(fs, "no-terminal") && flagWasSet(fs, "allow-terminal") {
		fmt.Fprintln(stderr, "tea-hc token create: --no-terminal and --allow-terminal are mutually exclusive")
		return ExitUsage
	}
	if role == daemon.RoleReadOnly && hasAnyFlagSet(fs, "allow-approve", "allow-terminal") {
		fmt.Fprintln(stderr, "tea-hc token create: --allow-approve/--allow-terminal cannot be combined with --role readonly")
		return ExitUsage
	}
	return ExitOK
}

func optBoolPtr(val bool) *bool { return &val }

func parseTokenCreateArgs(g *globalOpts, args []string, stdio IO) (proto.TokenCreateParams, tokenCreateOutOpts, int) {
	fs := newSubFlagSet("token create", g, stdio.Stderr)
	label := fs.String("label", "", "human label for token (e.g. chatgpt)")
	role := fs.String("role", daemon.RoleAgent, "role: readonly, agent, or admin")
	noExec := fs.Bool("no-exec", false, "disable host.exec (and shell terminals unless --allow-terminal is set)")
	noTerminal := fs.Bool("no-terminal", false, "disable shell terminal creation and PTY/input control")
	allowTerminal := fs.Bool("allow-terminal", false, "explicitly permit shell terminal control (even with --no-exec)")
	noWrite := fs.Bool("no-write", false, "disable remote file writes (file.put)")
	noAgent := fs.Bool("no-agent", false, "disable remote coding agent delegation (tea/ask)")
	allowApprove := fs.Bool("allow-approve", false, "permit interaction.respond for agent role")
	ttlStr := fs.String("ttl", "", "optional expiry duration (e.g. 24h, 168h)")
	hostName := fs.String("host-name", "", "host alias used in generated --prompt (defaults to hostname)")
	prompt := fs.Bool("prompt", false, "emit self-contained onboarding prompt ready to paste into an AI Agent")
	copyClip := fs.Bool("copy", false, "copy pairing URI (or --prompt text) to system clipboard without printing secret")
	statePath := fs.String("state", stdio.DaemonStatePath, "local daemon.json state path")
	var roots stringSliceFlag
	fs.Var(&roots, "root", "allowed root directory (repeatable)")
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc token create: unexpected argument %q\n", pos[0])
		}
		return proto.TokenCreateParams{}, tokenCreateOutOpts{}, ExitUsage
	}
	labelVal, roleVal := strings.TrimSpace(*label), strings.TrimSpace(*role)
	if code := validateTokenCreateParams(*g, fs, labelVal, roleVal, roots, *copyClip, stdio.Stderr); code != ExitOK {
		return proto.TokenCreateParams{}, tokenCreateOutOpts{}, code
	}
	ttlSec, code := parseOptionalTTL(*ttlStr, stdio.Stderr)
	if code != ExitOK {
		return proto.TokenCreateParams{}, tokenCreateOutOpts{}, code
	}
	params := proto.TokenCreateParams{
		Label: labelVal, Role: roleVal, AllowedRoots: roots,
		AllowExec: !*noExec, AllowApprove: *allowApprove, TTLSeconds: ttlSec,
	}
	if *noTerminal {
		params.AllowTerminal = optBoolPtr(false)
	} else if *allowTerminal {
		params.AllowTerminal = optBoolPtr(true)
	}
	if *noWrite {
		params.AllowWrite = optBoolPtr(false)
	}
	if *noAgent {
		params.AllowAgent = optBoolPtr(false)
	}
	return params, tokenCreateOutOpts{
		statePath: *statePath, hostName: strings.TrimSpace(*hostName), prompt: *prompt, copyClip: *copyClip,
	}, ExitOK
}

func emitTokenCreateResult(g globalOpts, res proto.TokenCreateResult, opts tokenCreateOutOpts, offline bool, stdio IO) int {
	var promptText string
	if opts.prompt {
		var err error
		promptText, err = FormatAgentOnboardingPrompt(res, PromptOptions{
			HostAlias:  opts.hostName,
			MinVersion: stdio.Version,
		})
		if err != nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc token create: %v (created token %s; revoke with 'tea-hc token revoke %s --yes')\n", err, res.Token.ID, res.Token.ID)
			return ExitError
		}
	}
	if opts.copyClip {
		return emitTokenClipboardResult(g, res, promptText, opts.prompt, stdio)
	}
	if g.JSON {
		out := map[string]any{"token": res.Token, "pairingUri": res.PairingURI}
		if promptText != "" {
			out["prompt"] = promptText
		}
		return writeJSON(stdio.Stdout, out)
	}
	emitTokenPlainStdout(res, promptText, stdio)
	fmt.Fprintf(stdio.Stderr, "created token %s (label=%s role=%s caps=%s)\n",
		res.Token.ID, res.Token.Label, res.Token.Role, formatTokenCapsSummary(res.Token))
	if offline {
		fmt.Fprintln(stdio.Stderr, "daemon not running locally; token saved to daemon.json and will activate on next daemon start.")
	}
	return ExitOK
}

func emitTokenClipboardResult(g globalOpts, res proto.TokenCreateResult, promptText string, isPrompt bool, stdio IO) int {
	clipPayload, kindLabel := res.PairingURI, "pairing URI"
	if isPrompt {
		clipPayload, kindLabel = promptText, "agent onboarding prompt"
	}
	if clipPayload == "" {
		fmt.Fprintf(stdio.Stderr, "tea-hc token create: cannot --copy without a relay pairing URI (created token %s; revoke with 'tea-hc token revoke %s --yes')\n", res.Token.ID, res.Token.ID)
		return ExitError
	}
	if err := CopyToClipboard(clipPayload); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc token create: clipboard copy failed: %v (created token %s; revoke with 'tea-hc token revoke %s --yes')\n", err, res.Token.ID, res.Token.ID)
		return ExitError
	}
	fmt.Fprintf(stdio.Stderr, "copied %s to clipboard for token %s (label=%s role=%s)\n", kindLabel, res.Token.ID, res.Token.Label, res.Token.Role)
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{"token": res.Token, "copied": true})
	}
	return ExitOK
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
	active, _ := daemon.PruneExpiredTokens(st.Tokens, now)
	out := make([]proto.TokenSummary, 0, len(active))
	for _, t := range active {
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
