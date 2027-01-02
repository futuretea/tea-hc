package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/futuretea/tea-hc/internal/proto"
)

func cmdList(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["ls"])
		return ExitOK
	}
	fs := newSubFlagSet("ls", &g, stdio.Stderr)
	all := fs.Bool("all", false, "include finished/exited terminals")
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
	var params any
	if *all {
		params = proto.SessionsListParams{All: true}
	}
	raw, err := tc.client.Request(rctx, "sessions.list", params)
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
		teaCol, st := "no", s.Status
		if s.TeaBound {
			teaCol = "yes"
		}
		if s.HCStatus != nil && s.HCStatus.Kind != "" && st == "blocked" {
			st = fmt.Sprintf("blocked(%s)", s.HCStatus.Kind)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\n", s.ID, s.Kind, st, teaCol, len(s.PendingInteractions), s.Title)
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
	rmAfter := fs.Bool("rm", false, "also remove finished terminal record after killing")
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
	raw, err := tc.client.Request(rctx, "session.kill", proto.SessionIDParams{SessionID: id, Remove: *rmAfter})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	return emitKillResult(g, id, *rmAfter, raw, stdio)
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

type respondOpts struct {
	sessionID    string
	requestID    string
	approve      bool
	allowApprove bool
	option       string
	deny         bool
	revise       string
	cancelAct    bool
	rawJSON      string
}

type pendingInteractionSpec struct {
	RequestID string `json:"requestId"`
	Kind      string `json:"kind"`
	Options   []struct {
		Label string `json:"label"`
	} `json:"options,omitempty"`
}

func cmdRespond(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["respond"])
		return ExitOK
	}
	opts, code := parseRespondArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	spec, code := fetchPendingInteraction(ctx, tc, g, opts.sessionID, opts.requestID, stdio)
	if code != ExitOK {
		return code
	}
	payload, code, err := buildRespondPayloadForSpec(spec, opts)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc respond: %v\n", err)
		return code
	}
	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "interaction.respond", proto.InteractionRespondParams{
		SessionID: opts.sessionID,
		RequestID: opts.requestID,
		Response:  payload,
	})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	return verifyAndEmitRespondResult(g, opts, raw, stdio)
}

func fetchPendingInteraction(ctx context.Context, tc *targetConn, g globalOpts, sessionID, reqID string, stdio IO) (pendingInteractionSpec, int) {
	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "sessions.list", nil)
	if err != nil {
		return pendingInteractionSpec{}, reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	var list struct {
		Sessions []proto.SessionItem `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc respond: invalid sessions.list response: %v\n", err)
		return pendingInteractionSpec{}, ExitError
	}
	for _, s := range list.Sessions {
		if s.ID != sessionID {
			continue
		}
		for _, item := range s.PendingInteractions {
			var spec pendingInteractionSpec
			if json.Unmarshal(item, &spec) == nil && spec.RequestID == reqID {
				return spec, ExitOK
			}
		}
		fmt.Fprintf(stdio.Stderr, "tea-hc respond: interaction %q is not pending on %s\n", reqID, sessionID)
		return pendingInteractionSpec{}, ExitError
	}
	fmt.Fprintf(stdio.Stderr, "tea-hc respond: session %q not found\n", sessionID)
	return pendingInteractionSpec{}, ExitError
}

func verifyAndEmitRespondResult(g globalOpts, opts respondOpts, raw json.RawMessage, stdio IO) int {
	var res struct {
		OK       bool   `json:"ok"`
		Resolved bool   `json:"resolved"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || !res.OK || !res.Resolved {
		fmt.Fprintf(stdio.Stderr, "tea-hc respond: interaction %s was not confirmed resolved (%s)\n", opts.requestID, strings.TrimSpace(string(raw)))
		return ExitError
	}
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	fmt.Fprintf(stdio.Stdout, "responded %s %s (%s)\n", opts.sessionID, opts.requestID, res.Reason)
	return ExitOK
}

func parseRespondArgs(g *globalOpts, args []string, stdio IO) (respondOpts, int) {
	fs := newSubFlagSet("respond", g, stdio.Stderr)
	var o respondOpts
	fs.BoolVar(&o.approve, "approve", false, "approve pending interaction (requires --allow-approve)")
	fs.BoolVar(&o.allowApprove, "allow-approve", false, "explicitly permit approving remote actions")
	fs.StringVar(&o.option, "option", "", "plan approach option label with --approve")
	fs.BoolVar(&o.deny, "deny", false, "deny/close pending interaction")
	fs.StringVar(&o.revise, "revise", "", "request plan revision with feedback text")
	fs.BoolVar(&o.cancelAct, "cancel", false, "cancel/close pending interaction")
	fs.StringVar(&o.rawJSON, "response-json", "", "raw JSON response payload (requires --allow-approve)")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return respondOpts{}, ExitUsage
	}
	if len(pos) != 2 {
		fmt.Fprintln(stdio.Stderr, "tea-hc respond: usage: tea-hc respond <sessionId> <requestId> (--approve --allow-approve [--option <label>] | --deny | --revise <text> | --cancel)")
		return respondOpts{}, ExitUsage
	}
	o.sessionID = normalizeSessionID(pos[0])
	o.requestID = strings.TrimSpace(pos[1])
	o.option = strings.TrimSpace(o.option)
	o.revise = strings.TrimSpace(o.revise)
	o.rawJSON = strings.TrimSpace(o.rawJSON)
	if countSet(o.approve, o.deny, o.revise != "", o.cancelAct, o.rawJSON != "") != 1 {
		fmt.Fprintln(stdio.Stderr, "tea-hc respond: specify exactly one of --approve, --deny, --revise, --cancel, or --response-json")
		return respondOpts{}, ExitUsage
	}
	if (o.approve || o.rawJSON != "") && !o.allowApprove {
		fmt.Fprintln(stdio.Stderr, "tea-hc respond: --approve and --response-json require --allow-approve to confirm remote approval")
		return respondOpts{}, ExitUsage
	}
	if o.option != "" && !o.approve {
		fmt.Fprintln(stdio.Stderr, "tea-hc respond: --option can only be used with --approve")
		return respondOpts{}, ExitUsage
	}
	return o, ExitOK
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

func buildRespondPayloadForSpec(spec pendingInteractionSpec, o respondOpts) (json.RawMessage, int, error) {
	if o.rawJSON != "" {
		if !json.Valid([]byte(o.rawJSON)) {
			return nil, ExitUsage, fmt.Errorf("--response-json must be valid JSON")
		}
		return json.RawMessage(o.rawJSON), ExitOK, nil
	}
	switch spec.Kind {
	case "confirm":
		return buildConfirmPayload(o)
	case "plan_review":
		return buildPlanReviewPayload(spec, o)
	case "question":
		if o.cancelAct {
			return json.RawMessage(`{"kind":"cancelled"}`), ExitOK, nil
		}
		return nil, ExitUsage, fmt.Errorf(`question interaction only supports --cancel or --response-json '{"kind":"submitted","answers":[{"questionId":"...","selectedOptionIds":["..."]}]}'`)
	default:
		return nil, ExitError, fmt.Errorf("unsupported pending interaction kind %q", spec.Kind)
	}
}

func buildConfirmPayload(o respondOpts) (json.RawMessage, int, error) {
	if o.approve {
		if o.option != "" {
			return nil, ExitUsage, fmt.Errorf("--option is only supported for plan_review interactions")
		}
		return json.RawMessage(`{"kind":"approved"}`), ExitOK, nil
	}
	if o.deny {
		return json.RawMessage(`{"kind":"denied"}`), ExitOK, nil
	}
	return nil, ExitUsage, fmt.Errorf("confirm interaction only supports --approve or --deny")
}

func buildPlanReviewPayload(spec pendingInteractionSpec, o respondOpts) (json.RawMessage, int, error) {
	if o.approve {
		return buildPlanApprovePayload(spec, o.option)
	}
	if o.revise != "" {
		b, _ := json.Marshal(map[string]any{"kind": "revise", "feedback": o.revise})
		return b, ExitOK, nil
	}
	if o.deny || o.cancelAct {
		return json.RawMessage(`{"kind":"close"}`), ExitOK, nil
	}
	return nil, ExitUsage, fmt.Errorf("unsupported action for plan_review")
}

func buildPlanApprovePayload(spec pendingInteractionSpec, option string) (json.RawMessage, int, error) {
	if option == "" {
		return json.RawMessage(`{"kind":"approve"}`), ExitOK, nil
	}
	labels := make([]string, 0, len(spec.Options))
	for _, opt := range spec.Options {
		labels = append(labels, opt.Label)
		if opt.Label == option {
			b, _ := json.Marshal(map[string]any{"kind": "approve", "selectedOptionLabel": option})
			return b, ExitOK, nil
		}
	}
	if len(labels) == 0 {
		return nil, ExitUsage, fmt.Errorf("plan_review interaction has no selectable options")
	}
	return nil, ExitUsage, fmt.Errorf("unknown --option %q (valid: %s)", option, strings.Join(labels, ", "))
}
