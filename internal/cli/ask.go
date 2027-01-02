package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/internal/transcript"
)

const (
	defaultAskTimeout      = 180 * time.Second
	defaultTeaBindTimeout  = 25 * time.Second
	teaBindPollInterval    = 250 * time.Millisecond
)

type askOpts struct {
	agent          string
	backend        string
	model          string
	cwd            string
	sessionID      string
	name           string
	keep           bool
	async          bool
	idempotencyKey string
	stdin          bool
	prompt         string
}

func cmdAsk(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["ask"])
		return ExitOK
	}
	opts, code := parseAskArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	if opts.async {
		return runAsyncAskFlow(ctx, tc, g, opts, stdio)
	}
	agentName, code := resolveAskAgent(ctx, tc, g, opts, stdio)
	if code != ExitOK {
		return code
	}
	if agentName != "tea" {
		opts.agent = agentName
		return runAdapterAskFlow(ctx, tc, g, opts, stdio)
	}
	opts.sessionID = normalizeSessionID(opts.sessionID)
	if opts.sessionID != "" && (opts.cwd != "" || opts.name != "") {
		fmt.Fprintln(stdio.Stderr, "tea-hc ask: --session cannot be combined with --cwd or --name for tea")
		return ExitUsage
	}
	return runAskFlow(ctx, tc, g, opts, stdio)
}

func parseAskArgs(g *globalOpts, args []string, stdio IO) (askOpts, int) {
	fs := newSubFlagSet("ask", g, stdio.Stderr)
	var o askOpts
	fs.StringVar(&o.agent, "agent", "auto", "target agent adapter (auto [default], tea, codex, kimi, agy, claude, acp:<name>)")
	fs.StringVar(&o.backend, "backend", "", "execution backend for --async tasks (auto [default], herdr, cli-json)")
	fs.StringVar(&o.model, "model", "", "optional model ID override (for non-tea CLI/ACP adapters)")
	fs.StringVar(&o.cwd, "cwd", "", "working directory on remote host")
	fs.StringVar(&o.sessionID, "session", "", "reuse an existing agent session/thread ID")
	fs.StringVar(&o.name, "name", "", "optional terminal name (for new tea session)")
	fs.BoolVar(&o.keep, "keep", false, "keep newly created tea session alive after turn settles")
	fs.BoolVar(&o.async, "async", false, "submit as a persistent background task and return taskId immediately")
	fs.StringVar(&o.idempotencyKey, "idempotency-key", "", "deduplicate retries of the same async task submission")
	fs.BoolVar(&o.stdin, "stdin", false, "read prompt text from stdin")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return askOpts{}, ExitUsage
	}
	o.agent = firstNonEmpty(strings.ToLower(o.agent), "auto")
	o.backend = strings.ToLower(strings.TrimSpace(o.backend))
	o.model = strings.TrimSpace(o.model)
	o.cwd = strings.TrimSpace(o.cwd)
	o.sessionID = strings.TrimSpace(o.sessionID)
	o.name = strings.TrimSpace(o.name)
	o.idempotencyKey = strings.TrimSpace(o.idempotencyKey)
	if code := validateAskOpts(o, stdio.Stderr); code != ExitOK {
		return askOpts{}, code
	}
	prompt, code := readAskPrompt(pos, o.stdin, g.URIStdin, stdio)
	if code != ExitOK {
		return askOpts{}, code
	}
	o.prompt = prompt
	return o, ExitOK
}

func validateAskOpts(o askOpts, stderr io.Writer) int {
	if o.idempotencyKey != "" && !o.async {
		fmt.Fprintln(stderr, "tea-hc ask: --idempotency-key requires --async")
		return ExitUsage
	}
	if o.backend != "" && o.backend != "auto" && !o.async {
		fmt.Fprintln(stderr, "tea-hc ask: --backend requires --async")
		return ExitUsage
	}
	if o.agent == "tea" && o.sessionID != "" && (o.cwd != "" || o.name != "") {
		fmt.Fprintln(stderr, "tea-hc ask: --session cannot be combined with --cwd or --name")
		return ExitUsage
	}
	return ExitOK
}

func readAskPrompt(pos []string, fromStdin, uriStdin bool, stdio IO) (string, int) {
	if fromStdin {
		_, text, code := readSendTextFromStdin("ask", pos, uriStdin, stdio)
		return text, code
	}
	if len(pos) == 0 || strings.TrimSpace(strings.Join(pos, " ")) == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc ask: prompt text required (pass positional prompt or --stdin)")
		return "", ExitUsage
	}
	return strings.Join(pos, " "), ExitOK
}

func runAskFlow(ctx context.Context, tc *targetConn, g globalOpts, opts askOpts, stdio IO) int {
	sid := opts.sessionID
	created := false
	if sid == "" {
		var code int
		sid, code = createAndBindTeaSession(ctx, tc, g, opts, stdio)
		if code != ExitOK {
			return code
		}
		created = true
	}

	keepAlive := opts.keep || !created
	cleanupSession := func() {
		if !created || keepAlive {
			return
		}
		kctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = tc.client.Request(kctx, "session.kill", proto.SessionIDParams{SessionID: sid, Remove: true})
	}
	defer func() { cleanupSession() }()

	drainBufferedEvents(tc)
	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	_, err := tc.client.Request(rctx, "session.prompt", proto.SessionPromptParams{
		SessionID: sid,
		Text:      opts.prompt,
	})
	cancel()
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}

	res, code := waitAskTurn(ctx, tc, g, sid, stdio)
	if res.pendingInteraction {
		keepAlive = true
		return code
	}
	if code != ExitOK {
		return code
	}
	reply := resolveAskReply(ctx, tc, g, sid, res)
	return emitAskResult(g, sid, keepAlive, reply, res, stdio)
}

func createAndBindTeaSession(ctx context.Context, tc *targetConn, g globalOpts, opts askOpts, stdio IO) (string, int) {
	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	raw, err := tc.client.Request(rctx, "session.create", proto.SessionCreateParams{
		Kind: "tea",
		Cwd:  opts.cwd,
		Name: opts.name,
	})
	cancel()
	if err != nil {
		return "", reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	var created struct {
		Session *proto.SessionItem `json:"session"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.Session == nil || created.Session.ID == "" {
		fmt.Fprintf(stdio.Stderr, "tea-hc ask: unexpected session.create response: %s\n", strings.TrimSpace(string(raw)))
		return "", ExitError
	}
	sid := created.Session.ID
	if err := waitForTeaBound(ctx, tc, g, sid); err != nil {
		kctx, kcancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = tc.client.Request(kctx, "session.kill", proto.SessionIDParams{SessionID: sid, Remove: true})
		kcancel()
		fmt.Fprintf(stdio.Stderr, "tea-hc ask: %s\n", scrubSecrets(err.Error(), tc.secrets))
		return "", ExitError
	}
	return sid, ExitOK
}

func waitForTeaBound(ctx context.Context, tc *targetConn, g globalOpts, sid string) error {
	budget := defaultTeaBindTimeout
	if g.Timeout > 0 && g.Timeout < budget {
		budget = g.Timeout
	}
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		rctx, cancel := context.WithTimeout(ctx, min(time.Until(deadline), defaultRPCTimeout))
		raw, err := tc.client.Request(rctx, "sessions.list", proto.SessionsListParams{All: true})
		cancel()
		if err == nil {
			bound, exited := inspectTeaBindState(raw, sid)
			if bound {
				return nil
			}
			if exited {
				return fmt.Errorf("tea session %s exited before binding to hc-bridge", sid)
			}
		}
		if err := sleepWithContext(ctx, teaBindPollInterval); err != nil {
			return err
		}
	}
	return fmt.Errorf("tea session %s did not bind to hc-bridge within %s (verify 'tea' is installed on remote host)", sid, budget)
}

func inspectTeaBindState(raw json.RawMessage, sid string) (bound, exited bool) {
	var list struct {
		Sessions []proto.SessionItem `json:"sessions"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return false, false
	}
	for _, s := range list.Sessions {
		if s.ID == sid {
			return s.TeaBound, s.Status == "exited"
		}
	}
	return false, false
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type askWaitOutcome struct {
	settledText        string
	settledErr         string
	aborted            bool
	hasAssistantReply  *bool
	pendingInteraction bool
}

func waitAskTurn(ctx context.Context, tc *targetConn, g globalOpts, sid string, stdio IO) (askWaitOutcome, int) {
	wctx, cancel := rpcContext(ctx, g, defaultAskTimeout)
	defer cancel()
	for {
		select {
		case ev, ok := <-tc.client.Events():
			if !ok {
				fmt.Fprintln(stdio.Stderr, "tea-hc ask: connection closed while waiting for tea response")
				return askWaitOutcome{}, ExitError
			}
			if out, code, done := handleAskEvent(ev.Event, ev.Data, g, sid, stdio); done {
				return out, code
			}
		case <-wctx.Done():
			if ctx.Err() != nil {
				fmt.Fprintln(stdio.Stderr, "tea-hc ask: canceled")
				return askWaitOutcome{}, ExitError
			}
			fmt.Fprintf(stdio.Stderr, "tea-hc ask: timed out waiting for %s to finish\n", sid)
			return askWaitOutcome{}, ExitPendingOrTimeout
		}
	}
}

func handleAskEvent(eventName string, data json.RawMessage, g globalOpts, sid string, stdio IO) (askWaitOutcome, int, bool) {
	if eventName == "session.upsert" {
		if isTeaSessionLost(data, sid) {
			fmt.Fprintf(stdio.Stderr, "tea-hc ask: tea session %s disconnected or exited before turn settled\n", sid)
			return askWaitOutcome{}, ExitError, true
		}
		return askWaitOutcome{}, ExitOK, false
	}
	sessID, reqID := extractWaitEventMeta(data)
	if sessID != sid {
		return askWaitOutcome{}, ExitOK, false
	}
	switch eventName {
	case "session.removed":
		fmt.Fprintf(stdio.Stderr, "tea-hc ask: tea session %s exited before turn settled\n", sid)
		return askWaitOutcome{}, ExitError, true
	case "interaction.open":
		emitPendingInteraction(g, sid, reqID, data, stdio)
		return askWaitOutcome{pendingInteraction: true}, ExitPendingOrTimeout, true
	case "chat.settled":
		return extractSettledOutcome(data), ExitOK, true
	default:
		return askWaitOutcome{}, ExitOK, false
	}
}

func isTeaSessionLost(data json.RawMessage, sid string) bool {
	var item proto.SessionItem
	if json.Unmarshal(data, &item) != nil || item.ID != sid {
		return false
	}
	return !item.TeaBound || item.Status == "exited"
}

func emitPendingInteraction(g globalOpts, sid, reqID string, data json.RawMessage, stdio IO) {
	if g.JSON {
		_ = writeJSON(stdio.Stdout, map[string]any{
			"agent":             "tea",
			"approvalSupported": true,
			"status":            "pending_interaction",
			"sessionId":         sid,
			"requestId":         reqID,
			"kept":              true,
			"interaction":       data,
		})
		return
	}
	fmt.Fprintf(stdio.Stderr, "tea-hc ask: pending interaction %s on %s (session kept alive); resolve with 'tea-hc respond %s %s ...'\n",
		reqID, sid, sid, reqID)
}

func extractSettledOutcome(data json.RawMessage) askWaitOutcome {
	var env struct {
		Payload struct {
			Text              string `json:"text"`
			Error             string `json:"error"`
			Aborted           bool   `json:"aborted"`
			HasAssistantReply *bool  `json:"hasAssistantReply"`
		} `json:"payload"`
	}
	_ = json.Unmarshal(data, &env)
	return askWaitOutcome{
		settledText:       strings.TrimSpace(env.Payload.Text),
		settledErr:        strings.TrimSpace(env.Payload.Error),
		aborted:           env.Payload.Aborted,
		hasAssistantReply: env.Payload.HasAssistantReply,
	}
}

func shouldFallbackToHistory(res askWaitOutcome) bool {
	if res.settledText != "" || res.settledErr != "" || res.aborted {
		return false
	}
	return res.hasAssistantReply == nil || *res.hasAssistantReply
}

func resolveAskReply(ctx context.Context, tc *targetConn, g globalOpts, sid string, res askWaitOutcome) string {
	if !shouldFallbackToHistory(res) {
		return res.settledText
	}
	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "session.history", proto.SessionHistoryParams{
		SessionID: sid,
		Limit:     10,
	})
	if err != nil {
		return ""
	}
	var page transcript.Page
	if json.Unmarshal(raw, &page) != nil {
		return ""
	}
	for i := len(page.Entries) - 1; i >= 0; i-- {
		if page.Entries[i].Role == "assistant" && strings.TrimSpace(page.Entries[i].Text) != "" {
			return strings.TrimSpace(page.Entries[i].Text)
		}
	}
	return ""
}

func emitAskResult(g globalOpts, sid string, kept bool, reply string, res askWaitOutcome, stdio IO) int {
	failed := res.settledErr != "" || (res.aborted && reply == "")
	if g.JSON {
		return emitAskJSON(sid, kept, reply, res, failed, stdio)
	}
	return emitAskPlain(sid, kept, reply, res, failed, stdio)
}

func emitAskJSON(sid string, kept bool, reply string, res askWaitOutcome, failed bool, stdio IO) int {
	out := map[string]any{
		"agent":             "tea",
		"approvalSupported": true,
		"status":            "settled",
		"sessionId":         sid,
		"kept":              kept,
		"reply":             reply,
	}
	if res.aborted {
		out["aborted"] = true
	}
	if res.settledErr != "" {
		out["error"] = res.settledErr
	}
	if code := writeJSON(stdio.Stdout, out); code != ExitOK {
		return code
	}
	if failed {
		return ExitError
	}
	return ExitOK
}

func emitAskPlain(sid string, kept bool, reply string, res askWaitOutcome, failed bool, stdio IO) int {
	if res.settledErr != "" {
		fmt.Fprintf(stdio.Stderr, "tea-hc ask: %s\n", res.settledErr)
	} else if res.aborted && reply == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc ask: turn aborted before producing a reply")
	}
	if reply != "" {
		fmt.Fprintln(stdio.Stdout, reply)
	}
	if kept {
		fmt.Fprintf(stdio.Stderr, "session: %s\n", sid)
	}
	if failed {
		return ExitError
	}
	return ExitOK
}
