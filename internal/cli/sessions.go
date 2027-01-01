package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/internal/transcript"
)

func normalizeSessionID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" || strings.HasPrefix(id, "hc:") || strings.HasPrefix(id, "tea:") {
		return id
	}
	return "hc:" + id
}

func cmdList(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["ls"])
		return ExitOK
	}
	fs := newSubFlagSet("ls", &g, stdio.Stderr)
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc ls: unexpected argument %q\n", pos[0])
		}
		return ExitUsage
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "sessions.list", nil)
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	return emitSessionList(g, raw, stdio)
}

func emitSessionList(g globalOpts, raw json.RawMessage, stdio IO) int {
	var res struct {
		Sessions []proto.SessionItem `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc ls: invalid response: %v\n", err)
		return ExitError
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, res)
	}
	if len(res.Sessions) == 0 {
		fmt.Fprintln(stdio.Stderr, "No active sessions or terminals. Create one with 'tea-hc new'.")
		return ExitOK
	}
	tw := tabwriter.NewWriter(stdio.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tSTATUS\tTEA\tPENDING\tTITLE")
	for _, s := range res.Sessions {
		teaCol := "no"
		if s.TeaBound {
			teaCol = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\n",
			s.ID, s.Kind, s.Status, teaCol, len(s.PendingInteractions), s.Title)
	}
	_ = tw.Flush()
	return ExitOK
}

func cmdNew(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["new"])
		return ExitOK
	}
	params, code := parseNewParams(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "session.create", params)
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	return emitNewResult(g, raw, stdio)
}

func parseNewParams(g *globalOpts, args []string, stdio IO) (proto.SessionCreateParams, int) {
	fs := newSubFlagSet("new", g, stdio.Stderr)
	kind := fs.String("kind", "shell", "session kind: shell or tea")
	cwd := fs.String("cwd", "", "working directory on remote host")
	name := fs.String("name", "", "optional terminal name")
	cmdLine := fs.String("cmd", "", "optional shell command line (for kind=shell)")
	argv, err := parseFlexFlags(fs, args)
	if err != nil {
		return proto.SessionCreateParams{}, ExitUsage
	}
	line := strings.TrimSpace(*cmdLine)
	if *kind != "shell" && *kind != "tea" {
		fmt.Fprintln(stdio.Stderr, "tea-hc new: --kind must be shell or tea")
		return proto.SessionCreateParams{}, ExitUsage
	}
	if len(argv) > 0 && line != "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc new: --cmd and positional argv are mutually exclusive")
		return proto.SessionCreateParams{}, ExitUsage
	}
	if *kind == "tea" && (len(argv) > 0 || line != "") {
		fmt.Fprintln(stdio.Stderr, "tea-hc new: --cmd / argv can only be used with --kind shell")
		return proto.SessionCreateParams{}, ExitUsage
	}
	return proto.SessionCreateParams{
		Kind: *kind,
		Cwd:  strings.TrimSpace(*cwd),
		Name: strings.TrimSpace(*name),
		Argv: argv,
		Line: line,
	}, ExitOK
}

func emitNewResult(g globalOpts, raw json.RawMessage, stdio IO) int {
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	var res struct {
		Session *proto.SessionItem `json:"session"`
	}
	if err := json.Unmarshal(raw, &res); err == nil && res.Session != nil {
		fmt.Fprintln(stdio.Stdout, res.Session.ID)
		return ExitOK
	}
	fmt.Fprintln(stdio.Stdout, string(raw))
	return ExitOK
}

func cmdKill(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["kill"])
		return ExitOK
	}
	fs := newSubFlagSet("kill", &g, stdio.Stderr)
	yes := fs.Bool("yes", false, "confirm terminating remote terminal")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return ExitUsage
	}
	if len(pos) != 1 || normalizeSessionID(pos[0]) == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc kill: single session/terminal ID required (e.g. tea-hc kill hc:work --yes)")
		return ExitUsage
	}
	id := normalizeSessionID(pos[0])
	if !*yes {
		fmt.Fprintf(stdio.Stderr, "tea-hc kill: refusing to terminate %q without --yes\n", id)
		return ExitUsage
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	if _, err := tc.client.Request(rctx, "session.kill", proto.SessionIDParams{SessionID: id}); err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{"ok": true, "sessionId": id})
	}
	fmt.Fprintln(stdio.Stdout, id)
	return ExitOK
}

func cmdHistory(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["history"])
		return ExitOK
	}
	fs := newSubFlagSet("history", &g, stdio.Stderr)
	limit := fs.Int("limit", 30, "maximum entries to fetch")
	before := fs.String("before", "", "pagination cursor")
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) != 1 || normalizeSessionID(pos[0]) == "" {
		if err == nil {
			fmt.Fprintln(stdio.Stderr, "tea-hc history: single session ID required")
		}
		return ExitUsage
	}
	id := normalizeSessionID(pos[0])
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "session.history", proto.SessionHistoryParams{
		SessionID:    id,
		BeforeCursor: strings.TrimSpace(*before),
		Limit:        *limit,
	})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	return emitHistoryResult(g, raw, stdio)
}

func emitHistoryResult(g globalOpts, raw json.RawMessage, stdio IO) int {
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	var page transcript.Page
	if err := json.Unmarshal(raw, &page); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc history: invalid response: %v\n", err)
		return ExitError
	}
	for _, e := range page.Entries {
		fmt.Fprintf(stdio.Stdout, "[%s] %s\n", e.Role, strings.TrimSpace(e.Text))
	}
	return ExitOK
}

func cmdAbort(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["abort"])
		return ExitOK
	}
	fs := newSubFlagSet("abort", &g, stdio.Stderr)
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) != 1 || normalizeSessionID(pos[0]) == "" {
		if err == nil {
			fmt.Fprintln(stdio.Stderr, "tea-hc abort: single session ID required")
		}
		return ExitUsage
	}
	id := normalizeSessionID(pos[0])
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "session.abort", proto.SessionIDParams{SessionID: id})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	fmt.Fprintf(stdio.Stdout, "aborted %s\n", id)
	return ExitOK
}

func cmdRespond(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["respond"])
		return ExitOK
	}
	id, reqID, payload, code := parseRespondArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "interaction.respond", proto.InteractionRespondParams{
		SessionID: id,
		RequestID: reqID,
		Response:  payload,
	})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	fmt.Fprintf(stdio.Stdout, "responded %s %s\n", id, reqID)
	return ExitOK
}

func parseRespondArgs(g *globalOpts, args []string, stdio IO) (string, string, json.RawMessage, int) {
	fs := newSubFlagSet("respond", g, stdio.Stderr)
	approve := fs.Bool("approve", false, "approve pending interaction (requires --allow-approve)")
	allowApprove := fs.Bool("allow-approve", false, "explicitly permit approving remote actions")
	option := fs.String("option", "", "optional choice label with --approve")
	deny := fs.Bool("deny", false, "deny/reject pending interaction")
	revise := fs.String("revise", "", "request revision with feedback text")
	cancelAct := fs.Bool("cancel", false, "cancel pending interaction")
	rawJSON := fs.String("response-json", "", "raw JSON response payload (requires --allow-approve)")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return "", "", nil, ExitUsage
	}
	if len(pos) != 2 {
		fmt.Fprintln(stdio.Stderr, "tea-hc respond: usage: tea-hc respond <sessionId> <requestId> (--approve --allow-approve | --deny | --revise <text> | --cancel)")
		return "", "", nil, ExitUsage
	}
	payload, code, err := buildRespondPayload(*approve, *allowApprove, *option, *deny, *revise, *cancelAct, *rawJSON)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc respond: %v\n", err)
		return "", "", nil, code
	}
	return normalizeSessionID(pos[0]), strings.TrimSpace(pos[1]), payload, ExitOK
}

func countSet(flags ...bool) int {
	n := 0
	for _, f := range flags {
		if f {
			n++
		}
	}
	return n
}

func buildRespondPayload(approve, allowApprove bool, option string, deny bool, revise string, cancelAct bool, rawJSON string) (json.RawMessage, int, error) {
	reviseText := strings.TrimSpace(revise)
	trimmedJSON := strings.TrimSpace(rawJSON)
	if countSet(approve, deny, reviseText != "", cancelAct, trimmedJSON != "") != 1 {
		return nil, ExitUsage, fmt.Errorf("specify exactly one of --approve, --deny, --revise, --cancel, or --response-json")
	}
	if (approve || trimmedJSON != "") && !allowApprove {
		return nil, ExitUsage, fmt.Errorf("--approve and --response-json require --allow-approve to confirm remote approval")
	}
	return marshalRespondAction(approve, option, deny, reviseText, cancelAct, trimmedJSON)
}

func marshalRespondAction(approve bool, option string, deny bool, reviseText string, cancelAct bool, trimmedJSON string) (json.RawMessage, int, error) {
	if approve {
		obj := map[string]any{"approved": true}
		if strings.TrimSpace(option) != "" {
			obj["option"] = strings.TrimSpace(option)
		}
		b, _ := json.Marshal(obj)
		return b, ExitOK, nil
	}
	if deny {
		return json.RawMessage(`{"approved":false}`), ExitOK, nil
	}
	if reviseText != "" {
		b, _ := json.Marshal(map[string]any{"action": "revise", "feedback": reviseText})
		return b, ExitOK, nil
	}
	if cancelAct {
		return json.RawMessage(`{"cancelled":true}`), ExitOK, nil
	}
	if !json.Valid([]byte(trimmedJSON)) {
		return nil, ExitUsage, fmt.Errorf("--response-json must be valid JSON")
	}
	return json.RawMessage(trimmedJSON), ExitOK, nil
}
