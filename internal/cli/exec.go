package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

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
