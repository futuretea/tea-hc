package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/proto"
	"github.com/futuretea/tea-hc/internal/transcript"
)

const (
	defaultWaitTimeout      = 185 * time.Second
	defaultSendWaitSecs     = 180.0
	defaultInterruptTimeout = 10.0
)

func normalizeSessionID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" || strings.HasPrefix(id, "hc:") || strings.HasPrefix(id, "tea:") {
		return id
	}
	return "hc:" + id
}

func cmdRead(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["read"])
		return ExitOK
	}
	id, lines, code := parseReadArgs(&g, args, stdio)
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
	raw, err := tc.client.Request(rctx, "terminal.read", proto.TerminalReadParams{
		SessionID: id,
		Lines:     lines,
	})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	return emitReadResult(g, raw, stdio)
}

func parseReadArgs(g *globalOpts, args []string, stdio IO) (string, int, int) {
	fs := newSubFlagSet("read", g, stdio.Stderr)
	lines := fs.Int("lines", 0, "optional scrollback lines to include (0 = current screen)")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return "", 0, ExitUsage
	}
	if *lines < 0 {
		fmt.Fprintln(stdio.Stderr, "tea-hc read: --lines must be >= 0")
		return "", 0, ExitUsage
	}
	if len(pos) != 1 || normalizeSessionID(pos[0]) == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc read: single terminal ID required (e.g. tea-hc read hc:work --lines 50)")
		return "", 0, ExitUsage
	}
	return normalizeSessionID(pos[0]), *lines, ExitOK
}

func emitReadResult(g globalOpts, raw json.RawMessage, stdio IO) int {
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	var res proto.TerminalReadResult
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc read: invalid response: %v\n", err)
		return ExitError
	}
	fmt.Fprint(stdio.Stdout, res.Text)
	if res.Text != "" && !strings.HasSuffix(res.Text, "\n") {
		fmt.Fprintln(stdio.Stdout)
	}
	if res.Truncated {
		fmt.Fprintln(stdio.Stderr, "tea-hc: warning: terminal output truncated to fit E2E frame limit")
	}
	return ExitOK
}

func cmdKeys(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["keys"])
		return ExitOK
	}
	fs := newSubFlagSet("keys", &g, stdio.Stderr)
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return ExitUsage
	}
	if len(pos) < 2 {
		fmt.Fprintln(stdio.Stderr, "tea-hc keys: usage: tea-hc keys <id> <key...> (e.g. enter, esc, tab, ctrl+c)")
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
	raw, err := tc.client.Request(rctx, "terminal.keys", proto.TerminalKeysParams{
		SessionID: id,
		Keys:      pos[1:],
	})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	fmt.Fprintf(stdio.Stdout, "sent %d key(s) to %s\n", len(pos)-1, id)
	return ExitOK
}

func cmdInterrupt(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["interrupt"])
		return ExitOK
	}
	fs := newSubFlagSet("interrupt", &g, stdio.Stderr)
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) != 1 || normalizeSessionID(pos[0]) == "" {
		if err == nil {
			fmt.Fprintln(stdio.Stderr, "tea-hc interrupt: single terminal ID required")
		}
		return ExitUsage
	}
	id := normalizeSessionID(pos[0])
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel, timeoutSec := blockingRPCContext(ctx, g, defaultInterruptTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "terminal.interrupt", proto.TerminalInterruptParams{
		SessionID:  id,
		TimeoutSec: timeoutSec,
	})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	var res proto.TerminalInterruptResult
	_ = json.Unmarshal(raw, &res)
	fmt.Fprintf(stdio.Stdout, "%s: key=%s outcome=%s\n", id, res.Key, res.Outcome)
	return ExitOK
}

func cmdWait(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["wait"])
		return ExitOK
	}
	id, output, code := parseWaitArgs(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel, timeoutSec := blockingRPCContext(ctx, g, defaultSendWaitSecs)
	defer cancel()
	raw, err := tc.client.Request(rctx, "terminal.wait", proto.TerminalWaitParams{
		SessionID:  id,
		Output:     output,
		TimeoutSec: timeoutSec,
	})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	return emitWaitResult(g, id, raw, stdio)
}

func parseWaitArgs(g *globalOpts, args []string, stdio IO) (string, string, int) {
	fs := newSubFlagSet("wait", g, stdio.Stderr)
	output := fs.String("output", "", "wait until terminal output contains this substring")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return "", "", ExitUsage
	}
	if len(pos) != 1 || normalizeSessionID(pos[0]) == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc wait: single terminal ID required")
		return "", "", ExitUsage
	}
	return normalizeSessionID(pos[0]), *output, ExitOK
}

func emitWaitResult(g globalOpts, id string, raw json.RawMessage, stdio IO) int {
	var res proto.TerminalWaitResult
	_ = json.Unmarshal(raw, &res)
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
	} else {
		fmt.Fprintf(stdio.Stdout, "%s: reason=%s ended=%v status=%s\n", id, res.Reason, res.Ended, res.Status)
	}
	if res.Reason == "timeout" && !res.Ended {
		return ExitPendingOrTimeout
	}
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

func cmdRemove(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["rm"])
		return ExitOK
	}
	fs := newSubFlagSet("rm", &g, stdio.Stderr)
	yes := fs.Bool("yes", false, "confirm removing finished terminal record")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return ExitUsage
	}
	if len(pos) != 1 || normalizeSessionID(pos[0]) == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc rm: single finished terminal ID required (e.g. tea-hc rm hc:t1 --yes)")
		return ExitUsage
	}
	id := normalizeSessionID(pos[0])
	if !*yes {
		fmt.Fprintf(stdio.Stderr, "tea-hc rm: refusing to remove %q without --yes\n", id)
		return ExitUsage
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	if _, err := tc.client.Request(rctx, "session.rm", proto.SessionIDParams{SessionID: id}); err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{"ok": true, "sessionId": id})
	}
	fmt.Fprintln(stdio.Stdout, id)
	return ExitOK
}

func emitKillResult(g globalOpts, id string, rmAfter bool, raw json.RawMessage, stdio IO) int {
	var killRes struct {
		Removed bool `json:"removed"`
	}
	_ = json.Unmarshal(raw, &killRes)
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{"ok": true, "sessionId": id, "removed": killRes.Removed})
	}
	if rmAfter && !killRes.Removed {
		fmt.Fprintf(stdio.Stderr, "tea-hc kill: terminated %s, but finished record was not removed yet (run 'tea-hc rm %s --yes')\n", id, id)
	}
	fmt.Fprintln(stdio.Stdout, id)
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
	raw, err := tc.client.Request(rctx, "session.abort", proto.SessionIDParams{SessionID: id})
	cancel()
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
