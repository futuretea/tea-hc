package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/futuretea/tea-hc/internal/proto"
)

type sendFlags struct {
	mode    string
	deliver string
	ifState string
	wait    bool
	force   bool
	stdin   bool
}

func cmdSend(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["send"])
		return ExitOK
	}
	fs := newSubFlagSet("send", &g, stdio.Stderr)
	var sf sendFlags
	fs.StringVar(&sf.mode, "mode", "auto", "routing mode: auto, tea, or terminal")
	fs.StringVar(&sf.deliver, "deliver", "", "tea delivery mode: steer or followUp")
	fs.StringVar(&sf.ifState, "if", "", "terminal condition: idle or working")
	fs.BoolVar(&sf.wait, "wait", false, "wait for turn/command completion")
	fs.BoolVar(&sf.force, "force", false, "force terminal.send even when working")
	fs.BoolVar(&sf.stdin, "stdin", false, "read text from stdin")
	pos, err := parseFlexFlags(fs, args)
	if err != nil {
		return ExitUsage
	}
	id, text, code := parseSendTargetAndText(pos, sf, g, stdio)
	if code != ExitOK {
		return code
	}

	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	useTea, err := shouldUseTeaSend(ctx, tc, g, id, sf.mode)
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	if useTea {
		return sendViaTea(ctx, tc, g, id, text, sf, stdio)
	}
	return sendViaTerminal(ctx, tc, g, id, text, sf, stdio)
}

func parseSendTargetAndText(pos []string, sf sendFlags, g globalOpts, stdio IO) (string, string, int) {
	if sf.mode != "auto" && sf.mode != "tea" && sf.mode != "terminal" {
		fmt.Fprintln(stdio.Stderr, "tea-hc send: --mode must be auto, tea, or terminal")
		return "", "", ExitUsage
	}
	if len(pos) == 0 {
		fmt.Fprintln(stdio.Stderr, "tea-hc send: usage: tea-hc send <id> <text> [--wait] [--stdin]")
		return "", "", ExitUsage
	}
	id := normalizeSessionID(pos[0])
	if sf.stdin {
		return readSendTextFromStdin(id, pos[1:], g.URIStdin, stdio)
	}
	if len(pos) < 2 {
		fmt.Fprintln(stdio.Stderr, "tea-hc send: text required (pass positional text or --stdin)")
		return "", "", ExitUsage
	}
	return id, strings.Join(pos[1:], " "), ExitOK
}

func readSendTextFromStdin(id string, extraPos []string, uriStdin bool, stdio IO) (string, string, int) {
	if uriStdin {
		fmt.Fprintln(stdio.Stderr, "tea-hc send: --stdin cannot be combined with --uri-stdin")
		return "", "", ExitUsage
	}
	if len(extraPos) > 0 {
		fmt.Fprintln(stdio.Stderr, "tea-hc send: --stdin and positional text are mutually exclusive")
		return "", "", ExitUsage
	}
	b, err := io.ReadAll(io.LimitReader(stdio.Stdin, maxExecStdinBytes+1))
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc send: read stdin: %v\n", err)
		return "", "", ExitError
	}
	if len(b) > maxExecStdinBytes {
		fmt.Fprintf(stdio.Stderr, "tea-hc send: stdin exceeds %d byte limit\n", maxExecStdinBytes)
		return "", "", ExitUsage
	}
	text := string(b)
	if strings.TrimSpace(text) == "" {
		fmt.Fprintln(stdio.Stderr, "tea-hc send: stdin text is empty")
		return "", "", ExitUsage
	}
	return id, text, ExitOK
}

func shouldUseTeaSend(ctx context.Context, tc *targetConn, g globalOpts, id, mode string) (bool, error) {
	if mode == "tea" || strings.HasPrefix(id, "tea:") {
		return true, nil
	}
	if mode == "terminal" {
		return false, nil
	}
	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "sessions.list", nil)
	if err != nil {
		return false, err
	}
	var list struct {
		Sessions []proto.SessionItem `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return false, err
	}
	for _, s := range list.Sessions {
		if s.ID == id {
			return s.TeaBound, nil
		}
	}
	return false, nil
}

func drainBufferedEvents(tc *targetConn) {
	for {
		select {
		case _, ok := <-tc.client.Events():
			if !ok {
				return
			}
		default:
			return
		}
	}
}

func sendViaTea(ctx context.Context, tc *targetConn, g globalOpts, id, text string, sf sendFlags, stdio IO) int {
	if sf.wait {
		drainBufferedEvents(tc)
	}
	rctx, cancel := rpcContext(ctx, g, defaultRPCTimeout)
	raw, err := tc.client.Request(rctx, "session.prompt", proto.SessionPromptParams{
		SessionID: id,
		Text:      text,
		DeliverAs: sf.deliver,
	})
	cancel()
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	if !sf.wait {
		if g.JSON {
			fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
			return ExitOK
		}
		fmt.Fprintf(stdio.Stdout, "sent to %s\n", id)
		return ExitOK
	}
	return awaitTeaSettle(ctx, tc, g, id, stdio)
}

func awaitTeaSettle(ctx context.Context, tc *targetConn, g globalOpts, id string, stdio IO) int {
	wctx, cancel := rpcContext(ctx, g, defaultWaitTimeout)
	defer cancel()
	for {
		select {
		case ev, ok := <-tc.client.Events():
			if !ok {
				fmt.Fprintln(stdio.Stderr, "tea-hc send: connection closed while waiting for tea turn")
				return ExitError
			}
			if done, code := handleTeaWaitEvent(ev.Event, ev.Data, g, id, stdio); done {
				return code
			}
		case <-wctx.Done():
			if ctx.Err() != nil {
				fmt.Fprintln(stdio.Stderr, "tea-hc send: canceled")
				return ExitError
			}
			fmt.Fprintf(stdio.Stderr, "tea-hc send: timed out waiting for %s to settle\n", id)
			return ExitPendingOrTimeout
		}
	}
}

func extractWaitEventMeta(data json.RawMessage) (string, string) {
	var meta struct {
		SessionID string `json:"sessionId"`
		RequestID string `json:"requestId,omitempty"`
		Payload   struct {
			Request struct {
				RequestID string `json:"requestId,omitempty"`
			} `json:"request"`
			Interaction struct {
				RequestID string `json:"requestId,omitempty"`
			} `json:"interaction"`
		} `json:"payload"`
	}
	_ = json.Unmarshal(data, &meta)
	reqID := meta.Payload.Request.RequestID
	if reqID == "" {
		reqID = meta.Payload.Interaction.RequestID
	}
	if reqID == "" {
		reqID = meta.RequestID
	}
	return meta.SessionID, reqID
}

func handleTeaWaitEvent(eventName string, data json.RawMessage, g globalOpts, id string, stdio IO) (bool, int) {
	sessID, reqID := extractWaitEventMeta(data)
	if sessID != id {
		return false, ExitOK
	}
	if eventName == "interaction.open" {
		if g.JSON {
			_ = writeJSON(stdio.Stdout, map[string]any{
				"status":      "pending_interaction",
				"sessionId":   id,
				"requestId":   reqID,
				"interaction": data,
			})
		} else {
			fmt.Fprintf(stdio.Stderr, "tea-hc: pending interaction %s on %s; resolve with 'tea-hc respond %s %s ...'\n",
				reqID, id, id, reqID)
		}
		return true, ExitPendingOrTimeout
	}
	if eventName == "chat.settled" {
		if g.JSON {
			return true, writeJSON(stdio.Stdout, map[string]any{"status": "settled", "sessionId": id})
		}
		fmt.Fprintf(stdio.Stdout, "settled %s\n", id)
		return true, ExitOK
	}
	return false, ExitOK
}

func sendViaTerminal(ctx context.Context, tc *targetConn, g globalOpts, id, text string, sf sendFlags, stdio IO) int {
	var (
		rctx       context.Context
		cancel     context.CancelFunc
		timeoutSec float64
	)
	if sf.wait {
		rctx, cancel, timeoutSec = blockingRPCContext(ctx, g, defaultSendWaitSecs)
	} else {
		rctx, cancel = rpcContext(ctx, g, defaultRPCTimeout)
	}
	defer cancel()
	raw, err := tc.client.Request(rctx, "terminal.send", proto.TerminalSendParams{
		SessionID:  id,
		Text:       text,
		Force:      sf.force,
		If:         sf.ifState,
		Wait:       sf.wait,
		TimeoutSec: timeoutSec,
	})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	return emitSendTerminalResult(g, id, raw, stdio)
}

func emitSendTerminalResult(g globalOpts, id string, raw json.RawMessage, stdio IO) int {
	var res proto.TerminalSendResult
	_ = json.Unmarshal(raw, &res)
	if g.JSON {
		fmt.Fprintf(stdio.Stdout, "%s\n", strings.TrimSpace(string(raw)))
	} else {
		fmt.Fprintf(stdio.Stdout, "sent to %s (turn=%d status=%s)\n", id, res.Turn, res.Status)
	}
	if res.Wait != nil && res.Wait.Reason == "timeout" && !res.Wait.Ended {
		return ExitPendingOrTimeout
	}
	return ExitOK
}
