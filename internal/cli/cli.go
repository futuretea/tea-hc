package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/cli/mcp"
	"github.com/futuretea/tea-hc/internal/daemon"
	"github.com/futuretea/tea-hc/internal/hostclient"
)

const (
	ExitOK               = 0
	ExitError            = 1
	ExitUsage            = 2
	ExitAuth             = 3
	ExitPendingOrTimeout = 4
)

// IO carries injectable streams, paths, and metadata for CLI commands.
type IO struct {
	Stdin           io.Reader
	Stdout          io.Writer
	Stderr          io.Writer
	ProfilesPath    string
	DaemonStatePath string
	BuildVariant    string
	Version         string
	Env             func(string) string
}

func (i IO) normalize() IO {
	if i.Stdin == nil {
		i.Stdin = os.Stdin
	}
	if i.Stdout == nil {
		i.Stdout = os.Stdout
	}
	if i.Stderr == nil {
		i.Stderr = os.Stderr
	}
	if i.ProfilesPath == "" {
		i.ProfilesPath = hostclient.DefaultProfilesPath()
	}
	if i.DaemonStatePath == "" {
		i.DaemonStatePath = daemon.DefaultStatePath()
	}
	if i.BuildVariant == "" {
		i.BuildVariant = "headless"
	}
	if i.Version == "" {
		i.Version = "0.1.0"
	}
	if i.Env == nil {
		i.Env = os.Getenv
	}
	return i
}

type globalOpts struct {
	Host     string
	URI      string
	URIStdin bool
	JSON     bool
	Timeout  time.Duration
}

type positiveDurationValue struct {
	target *time.Duration
}

func (p *positiveDurationValue) String() string {
	if p == nil || p.target == nil || *p.target == 0 {
		return ""
	}
	return p.target.String()
}

func (p *positiveDurationValue) Set(raw string) error {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 {
		return fmt.Errorf("invalid --timeout %q (use e.g. 30s, 2m)", raw)
	}
	*p.target = d
	return nil
}

func newSubFlagSet(name string, g *globalOpts, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	if g != nil {
		fs.StringVar(&g.Host, "host", g.Host, "target saved host ID or name")
		fs.StringVar(&g.URI, "uri", g.URI, "ephemeral pairing URI")
		fs.BoolVar(&g.URIStdin, "uri-stdin", g.URIStdin, "read pairing URI from stdin")
		fs.BoolVar(&g.JSON, "json", g.JSON, "emit JSON output")
		fs.Var(&positiveDurationValue{target: &g.Timeout}, "timeout", "RPC/connect timeout (e.g. 30s)")
	}
	return fs
}

type cmdHandler func(ctx context.Context, g globalOpts, args []string, stdio IO) int

func commandTable() map[string]cmdHandler {
	return map[string]cmdHandler{
		"-h":        func(_ context.Context, _ globalOpts, a []string, s IO) int { return cmdHelp(a, s) },
		"--help":    func(_ context.Context, _ globalOpts, a []string, s IO) int { return cmdHelp(a, s) },
		"help":      func(_ context.Context, _ globalOpts, a []string, s IO) int { return cmdHelp(a, s) },
		"--skill":   func(_ context.Context, _ globalOpts, _ []string, s IO) int { fmt.Fprint(s.Stdout, skillDocText); return ExitOK },
		"version":   func(_ context.Context, g globalOpts, a []string, s IO) int { return cmdVersion(g, a, s) },
		"--version": func(_ context.Context, g globalOpts, a []string, s IO) int { return cmdVersion(g, a, s) },
		"info":      cmdInfo,
		"doctor":    cmdDoctor,
		"token":     cmdToken,
		"cp":        cmdCopy,
		"mcp":       cmdMCP,
		"hosts":     func(_ context.Context, g globalOpts, a []string, s IO) int { return cmdHosts(g, a, s) },
		"host":      func(_ context.Context, g globalOpts, a []string, s IO) int { return cmdHost(g, a, s) },
		"ls":        cmdList,
		"list":      cmdList,
		"ask":       cmdAsk,
		"task":      cmdTask,
		"new":       cmdNew,
		"kill":      cmdKill,
		"rm":        cmdRemove,
		"exec":      cmdExec,
		"read":      cmdRead,
		"send":      cmdSend,
		"keys":      cmdKeys,
		"interrupt": cmdInterrupt,
		"wait":      cmdWait,
		"history":   cmdHistory,
		"abort":     cmdAbort,
		"respond":   cmdRespond,
	}
}

// Run executes a tea-hc client CLI subcommand and returns an exit code (0..4).
func Run(ctx context.Context, args []string, stdio IO) int {
	stdio = stdio.normalize()
	g, rest, err := extractLeadingGlobalArgs(args)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc: %v\nRun 'tea-hc --help' for usage.\n", err)
		return ExitUsage
	}
	if len(rest) == 0 {
		fmt.Fprint(stdio.Stdout, rootHelpText)
		return ExitOK
	}
	h, ok := commandTable()[rest[0]]
	if !ok {
		fmt.Fprintf(stdio.Stderr, "tea-hc: unknown command %q\nRun 'tea-hc --help' for available commands.\n", rest[0])
		return ExitUsage
	}
	return h(ctx, g, rest[1:], stdio)
}

// extractLeadingGlobalArgs parses global flags that appear BEFORE the subcommand token.
// Global flags appearing after the subcommand are parsed by each subcommand's FlagSet so
// value-taking subcommand flags (e.g. --output --json) and trailing argv are never stolen.
func extractLeadingGlobalArgs(args []string) (globalOpts, []string, error) {
	var g globalOpts
	i := 0
	for i < len(args) {
		consumed, err := parseGlobalFlag(args, i, &g)
		if err != nil {
			return g, nil, err
		}
		if consumed == 0 {
			break
		}
		i += consumed
	}
	return g, args[i:], nil
}

func parseGlobalFlag(args []string, i int, g *globalOpts) (int, error) {
	switch args[i] {
	case "--json":
		g.JSON = true
		return 1, nil
	case "--uri-stdin":
		g.URIStdin = true
		return 1, nil
	}
	return parseGlobalValueFlag(args, i, g)
}

func parseGlobalValueFlag(args []string, i int, g *globalOpts) (int, error) {
	if val, n, ok, err := matchValueFlag(args, i, "--host"); ok || err != nil {
		g.Host = val
		return n, err
	}
	if val, n, ok, err := matchValueFlag(args, i, "--uri"); ok || err != nil {
		g.URI = val
		return n, err
	}
	val, n, ok, err := matchValueFlag(args, i, "--timeout")
	if !ok || err != nil {
		return n, err
	}
	pv := positiveDurationValue{target: &g.Timeout}
	if serr := pv.Set(val); serr != nil {
		return 0, serr
	}
	return n, nil
}

func matchValueFlag(args []string, i int, name string) (string, int, bool, error) {
	a := args[i]
	if a == name {
		if i+1 >= len(args) {
			return "", 0, false, fmt.Errorf("%s requires a value", name)
		}
		return args[i+1], 2, true, nil
	}
	if strings.HasPrefix(a, name+"=") {
		return strings.TrimPrefix(a, name+"="), 1, true, nil
	}
	return "", 0, false, nil
}

func cmdHelp(args []string, stdio IO) int {
	if len(args) > 0 {
		if text, ok := subcommandHelp[args[0]]; ok {
			fmt.Fprint(stdio.Stdout, text)
			return ExitOK
		}
	}
	fmt.Fprint(stdio.Stdout, rootHelpText)
	return ExitOK
}

func cmdVersion(g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["version"])
		return ExitOK
	}
	fs := newSubFlagSet("version", &g, stdio.Stderr)
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc version: unexpected argument %q\n", pos[0])
		}
		return ExitUsage
	}
	if g.JSON {
		return writeJSON(stdio.Stdout, map[string]any{
			"version": stdio.Version,
			"variant": stdio.BuildVariant,
		})
	}
	fmt.Fprintf(stdio.Stdout, "tea-hc %s (%s)\n", stdio.Version, stdio.BuildVariant)
	return ExitOK
}

func cmdMCP(ctx context.Context, g globalOpts, args []string, stdio IO) int {
	if hasHelpFlag(args) {
		fmt.Fprint(stdio.Stdout, subcommandHelp["mcp"])
		return ExitOK
	}
	fs := newSubFlagSet("mcp", &g, stdio.Stderr)
	pos, err := parseFlexFlags(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(stdio.Stderr, "tea-hc mcp: unexpected argument %q\n", pos[0])
		}
		return ExitUsage
	}
	if g.URIStdin {
		fmt.Fprintln(stdio.Stderr, "tea-hc mcp: --uri-stdin cannot be used because stdin carries MCP JSON-RPC; use TEA_HC_PAIR_URI or --host")
		return ExitUsage
	}
	prof, secrets, code, err := resolveTarget(stdio, g)
	if err != nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc mcp: %s\n", scrubSecrets(err.Error(), secrets))
		return code
	}
	srv := mcp.NewServer(prof, stdio.Version, stdio.Stdin, stdio.Stdout, stdio.Stderr)
	srv.SetSecrets(secrets)
	if g.Timeout > 0 {
		srv.SetTimeout(g.Timeout)
	}
	if err := srv.Run(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(stdio.Stderr, "tea-hc mcp: %s\n", scrubSecrets(err.Error(), secrets))
		return ExitError
	}
	return ExitOK
}

// parseFlexFlags parses flags whether placed before or after positional arguments,
// stopping flag scanning at "--" so trailing argv is preserved verbatim.
func parseFlexFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	flagArgs := make([]string, 0, len(args))
	pos := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		name, hasEq := splitFlagName(a)
		f := fs.Lookup(name)
		flagArgs = append(flagArgs, a)
		if f != nil && !hasEq && !isBoolFlag(f) && i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	if err := fs.Parse(flagArgs); err != nil {
		return nil, err
	}
	return append(fs.Args(), pos...), nil
}

func splitFlagName(arg string) (string, bool) {
	trimmed := strings.TrimLeft(arg, "-")
	if idx := strings.IndexByte(trimmed, '='); idx >= 0 {
		return trimmed[:idx], true
	}
	return trimmed, false
}

func isBoolFlag(f *flag.Flag) bool {
	type boolFlagger interface{ IsBoolFlag() bool }
	bf, ok := f.Value.(boolFlagger)
	return ok && bf.IsBoolFlag()
}
