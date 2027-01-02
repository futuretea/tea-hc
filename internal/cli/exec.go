package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/futuretea/tea-hc/internal/cli/taskcmd"
	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

const (
	maxExecStdinBytes  = 768 * 1024
	defaultExecTimeout = 60.0
)

func cmdExec(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["exec"])
		return ExitOK
	}
	params, code := parseExecParams(&g, args, stdio)
	if code != ExitOK {
		return code
	}
	tc, code := connectTarget(ctx, stdio, g)
	if code != ExitOK {
		return code
	}
	defer tc.client.Close()

	rctx, cancel, remoteSec := blockingRPCContext(ctx, g, defaultExecTimeout)
	defer cancel()
	params.TimeoutSec = remoteSec
	raw, err := tc.client.Request(rctx, "host.exec", params)
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	var res proto.HostExecResult
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc exec: invalid response: %v\n", err)
		return ExitError
	}
	return emitExecResult(g, res, stdio)
}

func parseExecParams(g *globalOpts, args []string, stdio IO) (proto.HostExecParams, int) {
	fs := newSubFlagSet("exec", g, stdio.Stderr)
	cwd := fs.String("cwd", "", "working directory on remote host")
	cmdLine := fs.String("cmd", "", "shell command line to execute")
	useStdin := fs.Bool("stdin", false, "forward local stdin to remote command")
	argv, err := parseFlexFlags(fs, args)
	if err != nil {
		return proto.HostExecParams{}, ExitUsage
	}
	line := strings.TrimSpace(*cmdLine)
	if code := validateExecFlags(argv, line, *useStdin, g.URIStdin, stdio.Stderr); code != ExitOK {
		return proto.HostExecParams{}, code
	}
	inputB64, code := readOptionalStdinBase64(*useStdin, stdio)
	if code != ExitOK {
		return proto.HostExecParams{}, code
	}
	return proto.HostExecParams{
		Argv:        argv,
		Line:        line,
		Cwd:         strings.TrimSpace(*cwd),
		InputBase64: inputB64,
	}, ExitOK
}

func validateExecFlags(argv []string, line string, useStdin, uriStdin bool, stderr io.Writer) int {
	if len(argv) == 0 && line == "" {
		fmt.Fprintln(stderr, "tea-hc exec: command required (e.g. tea-hc exec -- git status or tea-hc exec --cmd 'ls -la')")
		return ExitUsage
	}
	if len(argv) > 0 && line != "" {
		fmt.Fprintln(stderr, "tea-hc exec: --cmd and positional argv are mutually exclusive")
		return ExitUsage
	}
	if useStdin && uriStdin {
		fmt.Fprintln(stderr, "tea-hc exec: --stdin cannot be combined with --uri-stdin")
		return ExitUsage
	}
	return ExitOK
}

func readOptionalStdinBase64(enabled bool, stdio IO) (string, int) {
	if !enabled {
		return "", ExitOK
	}
	data, err := io.ReadAll(io.LimitReader(stdio.Stdin, maxExecStdinBytes+1))
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc exec: read stdin: %v\n", err)
		return "", ExitError
	}
	if len(data) > maxExecStdinBytes {
		fmt.Fprintf(stdio.Stderr, "tea-hc exec: stdin exceeds %d byte limit\n", maxExecStdinBytes)
		return "", ExitUsage
	}
	return base64.StdEncoding.EncodeToString(data), ExitOK
}

func emitExecResult(g globalOpts, res proto.HostExecResult, stdio IO) int {
	outBytes, err := base64.StdEncoding.DecodeString(res.StdoutBase64)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc exec: invalid stdout base64: %v\n", err)
		return ExitError
	}
	errBytes, err := base64.StdEncoding.DecodeString(res.StderrBase64)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc exec: invalid stderr base64: %v\n", err)
		return ExitError
	}
	if g.JSON {
		return emitExecJSON(res, outBytes, errBytes, stdio.Stdout)
	}
	return emitExecPlain(res, outBytes, errBytes, stdio)
}

func emitExecJSON(res proto.HostExecResult, outBytes, errBytes []byte, stdout io.Writer) int {
	payload := map[string]any{
		"exitCode":  res.ExitCode,
		"signal":    res.Signal,
		"ms":        res.Ms,
		"timedOut":  res.TimedOut,
		"truncated": res.Truncated,
	}
	setOutputField(payload, "stdout", "stdoutBase64", outBytes, res.StdoutBase64)
	setOutputField(payload, "stderr", "stderrBase64", errBytes, res.StderrBase64)
	_ = writeJSON(stdout, payload)
	if res.TimedOut {
		return ExitPendingOrTimeout
	}
	if res.ExitCode != nil && *res.ExitCode == 0 {
		return ExitOK
	}
	return ExitError
}

func setOutputField(payload map[string]any, textKey, b64Key string, raw []byte, b64 string) {
	if utf8.Valid(raw) {
		payload[textKey] = string(raw)
		return
	}
	payload[b64Key] = b64
}

func emitExecPlain(res proto.HostExecResult, outBytes, errBytes []byte, stdio IO) int {
	_, _ = stdio.Stdout.Write(outBytes)
	_, _ = stdio.Stderr.Write(errBytes)
	if res.Truncated {
		fmt.Fprintln(stdio.Stderr, "tea-hc: warning: output truncated to fit E2E frame limit")
	}
	if res.TimedOut {
		fmt.Fprintln(stdio.Stderr, "tea-hc: remote command timed out")
		return ExitPendingOrTimeout
	}
	if res.ExitCode == nil || *res.ExitCode < 0 || *res.ExitCode > 255 {
		return ExitError
	}
	return *res.ExitCode
}

func resolveAskAgent(ctx context.Context, tc *targetConn, g globalOpts, opts askOpts, stdio IO) (string, int) {
	if opts.agent != "auto" {
		return opts.agent, ExitOK
	}
	if opts.sessionID == "" {
		return resolveAutoAgent(ctx, tc, g), ExitOK
	}
	if strings.HasPrefix(opts.sessionID, "hc:") || strings.HasPrefix(opts.sessionID, "tea:") {
		return "tea", ExitOK
	}
	fmt.Fprintln(stdio.Stderr, "tea-hc ask: --agent is required when resuming a non-tea --session ID (e.g. --agent codex --session <id>)")
	return "", ExitUsage
}

func resolveAutoAgent(ctx context.Context, tc *targetConn, g globalOpts) string {
	rctx, cancel := rpcContext(ctx, g, 5*time.Second)
	defer cancel()
	raw, err := tc.client.Request(rctx, "host.info", nil)
	if err != nil {
		return "tea"
	}
	var info proto.HostInfo
	if json.Unmarshal(raw, &info) != nil {
		return "tea"
	}
	return pickAutoAgent(info)
}

func pickAutoAgent(info proto.HostInfo) string {
	if info.HCConnected && agentIsAvailable(info.AvailableAgents, "tea") {
		return "tea"
	}
	for _, a := range info.AvailableAgents {
		if a.Available && a.Name != "tea" && a.Name != "acpx" {
			return a.Name
		}
	}
	return "tea"
}

func agentIsAvailable(list []proto.AgentCapability, name string) bool {
	for _, a := range list {
		if a.Name == name && a.Available {
			return true
		}
	}
	return false
}

func runAdapterAskFlow(ctx context.Context, tc *targetConn, g globalOpts, opts askOpts, stdio IO) int {
	rctx, cancel, timeoutSec := blockingRPCContext(ctx, g, defaultAskTimeout.Seconds())
	defer cancel()
	raw, err := tc.client.Request(rctx, "agent.ask", proto.AgentAskParams{
		Agent:      opts.agent,
		Prompt:     opts.prompt,
		Cwd:        opts.cwd,
		SessionID:  opts.sessionID,
		Model:      opts.model,
		TimeoutSec: timeoutSec,
	})
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	var res proto.AgentAskResult
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc ask: invalid agent.ask response: %v\n", err)
		return ExitError
	}
	return emitAdapterAskResult(g, res, stdio)
}

func emitAdapterAskResult(g globalOpts, res proto.AgentAskResult, stdio IO) int {
	if g.JSON {
		if code := writeJSON(stdio.Stdout, res); code != ExitOK {
			return code
		}
	} else {
		emitAdapterAskPlain(res, stdio)
	}
	switch res.Status {
	case "settled":
		return ExitOK
	case "pending_interaction", "timed_out":
		return ExitPendingOrTimeout
	default:
		return ExitError
	}
}

func emitAdapterAskPlain(res proto.AgentAskResult, stdio IO) {
	if res.Error != "" {
		fmt.Fprintf(stdio.Stderr, "tea-hc ask (%s): %s\n", res.Agent, res.Error)
	}
	if res.PendingDetail != "" {
		fmt.Fprintf(stdio.Stderr, "tea-hc ask (%s): pending approval/permission: %s\n", res.Agent, res.PendingDetail)
	}
	if res.Reply != "" {
		fmt.Fprintln(stdio.Stdout, res.Reply)
	}
	if res.SessionID != "" {
		fmt.Fprintf(stdio.Stderr, "session: %s (agent=%s)\n", res.SessionID, res.Agent)
	}
}

func runAsyncAskFlow(ctx context.Context, tc *targetConn, g globalOpts, opts askOpts, stdio IO) int {
	params := proto.TaskCreateParams{
		Agent:          opts.agent,
		Backend:        opts.backend,
		Prompt:         opts.prompt,
		Cwd:            opts.cwd,
		SessionID:      opts.sessionID,
		Model:          opts.model,
		Name:           opts.name,
		Keep:           opts.keep,
		IdempotencyKey: opts.idempotencyKey,
	}
	if g.Timeout > 0 {
		params.TimeoutSec = g.Timeout.Seconds()
	}
	rctx, cancel := context.WithTimeout(ctx, defaultRPCTimeout)
	defer cancel()
	raw, err := tc.client.Request(rctx, "task.create", params)
	if err != nil {
		return reportRPCError(stdio.Stderr, err, tc.secrets)
	}
	var res proto.TaskCreateResult
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc ask: invalid task.create response: %v\n", err)
		return ExitError
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, res)
	}
	fmt.Fprintln(stdio.Stdout, res.Task.ID)
	extra := ""
	if res.Task.Backend != "" {
		extra += ", backend=" + res.Task.Backend
	}
	if res.Task.HCTerminalID != "" {
		extra += ", terminal=hc:" + res.Task.HCTerminalID
	}
	fmt.Fprintf(stdio.Stderr, "task: %s (agent=%s%s, status=%s, timeout=%.0fs)\n", res.Task.ID, res.Task.Agent, extra, res.Task.Status, res.Task.TimeoutSec)
	return ExitOK
}

func cmdTask(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	return taskcmd.Run(ctx, args, taskcmd.Deps{
		Stdout:  stdio.Stdout,
		Stderr:  stdio.Stderr,
		IsJSON:  func() bool { return g.JSON },
		Timeout: func() time.Duration { return g.Timeout },
		BindGlobals: func(fs *flag.FlagSet) {
			fs.StringVar(&g.Host, "host", g.Host, "target saved host ID or name")
			fs.StringVar(&g.URI, "uri", g.URI, "ephemeral pairing URI")
			fs.BoolVar(&g.URIStdin, "uri-stdin", g.URIStdin, "read pairing URI from stdin")
			fs.BoolVar(&g.JSON, "json", g.JSON, "emit JSON output")
			fs.Var(&positiveDurationValue{target: &g.Timeout}, "timeout", "RPC/wait timeout (e.g. 30s, 30m)")
		},
		Connect: func(cctx context.Context) (*hostclient.Client, []string, int) {
			tc, code := connectTarget(cctx, stdio, g)
			if code != ExitOK {
				return nil, nil, code
			}
			return tc.client, tc.secrets, ExitOK
		},
		ReportRPCError: reportRPCError,
	})
}
