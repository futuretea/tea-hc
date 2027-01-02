package taskcmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

const (
	ExitOK               = 0
	ExitError            = 1
	ExitUsage            = 2
	ExitPendingOrTimeout = 4

	defaultRPCTimeout     = 20 * time.Second
	defaultWaitBudget     = 30 * time.Minute
	maxWaitChunkSec       = 60.0
	waitReconnectBackoff  = 2 * time.Second
	followPollInterval    = 500 * time.Millisecond
)

// Deps injects CLI target connection, global flags, and output formatting into taskcmd.
type Deps struct {
	Stdout         io.Writer
	Stderr         io.Writer
	IsJSON         func() bool
	Timeout        func() time.Duration
	BindGlobals    func(fs *flag.FlagSet)
	Connect        func(ctx context.Context) (*hostclient.Client, []string, int)
	ReportRPCError func(stderr io.Writer, err error, secrets []string) int
}

const HelpText = `Usage:
  tea-hc task ls [--active] [--status <st>] [--agent <name>] [--limit <N>] [--json]
  tea-hc task status <taskId> [--json]
  tea-hc task logs <taskId> [--offset <N>] [--limit <N>] [--tail <N>] [--follow] [--json]
  tea-hc task wait <taskId> [--timeout <dur>] [--json]
  tea-hc task result <taskId> [--json]
  tea-hc task cancel <taskId> --yes [--json]
  tea-hc task prune [--older-than <dur>] [--keep <N>] --yes [--json]
`

// Run dispatches `tea-hc task <subcommand> ...`.
func Run(ctx context.Context, args []string, d Deps) int {
	if len(args) == 0 || isHelpArg(args[0]) {
		fmt.Fprint(d.Stdout, HelpText)
		return ExitOK
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "ls", "list":
		return runList(ctx, rest, d)
	case "status", "get":
		return runStatus(ctx, rest, d, false)
	case "result":
		return runStatus(ctx, rest, d, true)
	case "logs":
		return runLogs(ctx, rest, d)
	case "wait":
		return runWait(ctx, rest, d)
	case "cancel":
		return runCancel(ctx, rest, d)
	case "prune":
		return runPrune(ctx, rest, d)
	default:
		fmt.Fprintf(d.Stderr, "tea-hc task: unknown subcommand %q\n%s", sub, HelpText)
		return ExitUsage
	}
}

func runList(ctx context.Context, args []string, d Deps) int {
	fs := newFlags("task ls", d)
	activeOnly := fs.Bool("active", false, "show only active (queued/running/pending_interaction) tasks")
	status := fs.String("status", "", "filter by task status")
	agent := fs.String("agent", "", "filter by agent name")
	limit := fs.Int("limit", 50, "maximum tasks to list")
	pos, err := parseFlex(fs, args)
	if err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(d.Stderr, "tea-hc task ls: unexpected argument %q\n", pos[0])
		}
		return ExitUsage
	}
	client, secrets, code := d.Connect(ctx)
	if code != ExitOK {
		return code
	}
	defer client.Close()

	params := proto.TaskListParams{
		All:    !*activeOnly && strings.TrimSpace(*status) == "",
		Status: strings.TrimSpace(*status),
		Agent:  strings.TrimSpace(*agent),
		Limit:  *limit,
	}
	if *activeOnly && params.Status == "" {
		params.Status = "active"
	}
	rctx, cancel := rpcCtx(ctx, d, defaultRPCTimeout)
	raw, err := client.Request(rctx, "task.list", params)
	cancel()
	if err != nil {
		return d.ReportRPCError(d.Stderr, err, secrets)
	}
	return emitTaskList(raw, d)
}

func emitTaskList(raw json.RawMessage, d Deps) int {
	var res proto.TaskListResult
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintf(d.Stderr, "tea-hc task ls: invalid response: %v\n", err)
		return ExitError
	}
	if d.IsJSON() {
		return writeJSON(d.Stdout, res)
	}
	if len(res.Tasks) == 0 {
		fmt.Fprintln(d.Stderr, "No tasks found. Submit one with 'tea-hc ask --async ...'.")
		return ExitOK
	}
	PrintTaskTable(d.Stdout, res.Tasks)
	return ExitOK
}

// PrintTaskTable renders a compact table of task summaries.
func PrintTaskTable(w io.Writer, tasks []proto.TaskSummary) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tAGENT\tSTATUS\tSESSION\tUPDATED")
	for _, t := range tasks {
		sess := t.SessionID
		if sess == "" {
			sess = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", t.ID, t.Agent, t.Status, sess, t.UpdatedAt)
	}
	_ = tw.Flush()
}

func runStatus(ctx context.Context, args []string, d Deps, resultMode bool) int {
	name, method := statusCommandMeta(resultMode)
	taskID, code := parseSingleTaskID(name, args, d)
	if code != ExitOK {
		return code
	}
	client, secrets, code := d.Connect(ctx)
	if code != ExitOK {
		return code
	}
	defer client.Close()

	rctx, cancel := rpcCtx(ctx, d, defaultRPCTimeout)
	raw, err := client.Request(rctx, method, proto.TaskIDParams{TaskID: taskID})
	cancel()
	if err != nil {
		return d.ReportRPCError(d.Stderr, err, secrets)
	}
	var detail proto.TaskDetail
	if err := json.Unmarshal(raw, &detail); err != nil {
		fmt.Fprintf(d.Stderr, "tea-hc %s: invalid response: %v\n", name, err)
		return ExitError
	}
	return emitTaskDetail(detail, resultMode, d)
}

func statusCommandMeta(resultMode bool) (string, string) {
	if resultMode {
		return "task result", "task.result"
	}
	return "task status", "task.status"
}

func parseSingleTaskID(cmdName string, args []string, d Deps) (string, int) {
	fs := newFlags(cmdName, d)
	pos, err := parseFlex(fs, args)
	if err != nil {
		return "", ExitUsage
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		fmt.Fprintf(d.Stderr, "tea-hc %s: single <taskId> required\n", cmdName)
		return "", ExitUsage
	}
	return strings.TrimSpace(pos[0]), ExitOK
}

func emitTaskDetail(detail proto.TaskDetail, resultMode bool, d Deps) int {
	if d.IsJSON() {
		if code := writeJSON(d.Stdout, detail); code != ExitOK {
			return code
		}
		if resultMode {
			return exitCodeForTaskStatus(detail.Status)
		}
		return ExitOK
	}
	if resultMode {
		return emitTaskResultPlain(detail, d)
	}
	emitTaskStatusPlain(detail, d)
	return ExitOK
}

func emitTaskStatusPlain(t proto.TaskDetail, d Deps) {
	fmt.Fprintf(d.Stdout, "id: %s\nagent: %s (%s)\nstatus: %s\n", t.ID, t.Agent, t.Protocol, t.Status)
	if t.Cwd != "" {
		fmt.Fprintf(d.Stdout, "cwd: %s\n", t.Cwd)
	}
	if t.SessionID != "" {
		fmt.Fprintf(d.Stdout, "sessionId: %s\n", t.SessionID)
	}
	if t.PendingRequestID != "" {
		fmt.Fprintf(d.Stdout, "pendingRequestId: %s\n", t.PendingRequestID)
	}
	if t.PendingDetail != "" {
		fmt.Fprintf(d.Stdout, "pendingDetail: %s\n", t.PendingDetail)
	}
	fmt.Fprintf(d.Stdout, "approvalSupported: %t\nlogBytes: %d\ncreatedAt: %s\nupdatedAt: %s\n",
		t.ApprovalSupported, t.LogBytes, t.CreatedAt, t.UpdatedAt)
	if t.FinishedAt != "" {
		fmt.Fprintf(d.Stdout, "finishedAt: %s\n", t.FinishedAt)
	}
	if t.Error != "" {
		fmt.Fprintf(d.Stdout, "error: %s\n", t.Error)
	}
}

func emitTaskResultPlain(t proto.TaskDetail, d Deps) int {
	if t.Error != "" {
		fmt.Fprintf(d.Stderr, "tea-hc task result (%s): %s\n", t.Status, t.Error)
	}
	if t.Status == proto.TaskStatusPendingInteraction {
		if t.TeaSessionID != "" && t.PendingRequestID != "" {
			fmt.Fprintf(d.Stderr, "tea-hc task (%s): pending interaction %s on %s; resolve with 'tea-hc respond %s %s ...'\n",
				t.ID, t.PendingRequestID, t.TeaSessionID, t.TeaSessionID, t.PendingRequestID)
		} else if t.PendingDetail != "" {
			fmt.Fprintf(d.Stderr, "tea-hc task (%s): pending approval/permission: %s\n", t.ID, t.PendingDetail)
		}
	}
	if t.Reply != "" {
		fmt.Fprintln(d.Stdout, t.Reply)
	}
	if t.SessionID != "" {
		fmt.Fprintf(d.Stderr, "session: %s (agent=%s, status=%s)\n", t.SessionID, t.Agent, t.Status)
	}
	return exitCodeForTaskStatus(t.Status)
}

func runCancel(ctx context.Context, args []string, d Deps) int {
	fs := newFlags("task cancel", d)
	yes := fs.Bool("yes", false, "confirm canceling the remote task")
	pos, err := parseFlex(fs, args)
	if err != nil || len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		if err == nil {
			fmt.Fprintln(d.Stderr, "tea-hc task cancel: usage: tea-hc task cancel <taskId> --yes")
		}
		return ExitUsage
	}
	if !*yes {
		fmt.Fprintf(d.Stderr, "tea-hc task cancel: refusing to cancel %q without --yes\n", pos[0])
		return ExitUsage
	}
	client, secrets, code := d.Connect(ctx)
	if code != ExitOK {
		return code
	}
	defer client.Close()

	rctx, cancel := rpcCtx(ctx, d, defaultRPCTimeout)
	raw, err := client.Request(rctx, "task.cancel", proto.TaskIDParams{TaskID: strings.TrimSpace(pos[0])})
	cancel()
	if err != nil {
		return d.ReportRPCError(d.Stderr, err, secrets)
	}
	if d.IsJSON() {
		fmt.Fprintf(d.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	fmt.Fprintf(d.Stdout, "canceled %s\n", strings.TrimSpace(pos[0]))
	return ExitOK
}

func runPrune(ctx context.Context, args []string, d Deps) int {
	params, code := parsePruneParams(args, d)
	if code != ExitOK {
		return code
	}
	client, secrets, code := d.Connect(ctx)
	if code != ExitOK {
		return code
	}
	defer client.Close()

	rctx, cancel := rpcCtx(ctx, d, defaultRPCTimeout)
	raw, err := client.Request(rctx, "task.prune", params)
	cancel()
	if err != nil {
		return d.ReportRPCError(d.Stderr, err, secrets)
	}
	if d.IsJSON() {
		fmt.Fprintf(d.Stdout, "%s\n", strings.TrimSpace(string(raw)))
		return ExitOK
	}
	var res proto.TaskPruneResult
	_ = json.Unmarshal(raw, &res)
	fmt.Fprintf(d.Stdout, "pruned %d task(s) (%d remaining)\n", res.Removed, res.Remaining)
	return ExitOK
}

func parsePruneParams(args []string, d Deps) (proto.TaskPruneParams, int) {
	fs := newFlags("task prune", d)
	olderThan := fs.String("older-than", "", "only remove terminal tasks older than duration (e.g. 24h, 168h)")
	keep := fs.Int("keep", 0, "keep at least N most recent terminal tasks")
	yes := fs.Bool("yes", false, "confirm deleting finished task records and logs")
	pos, err := parseFlex(fs, args)
	if err != nil {
		return proto.TaskPruneParams{}, ExitUsage
	}
	if len(pos) > 0 {
		fmt.Fprintf(d.Stderr, "tea-hc task prune: unexpected argument %q\n", pos[0])
		return proto.TaskPruneParams{}, ExitUsage
	}
	if !*yes {
		fmt.Fprintln(d.Stderr, "tea-hc task prune: refusing to delete task history without --yes")
		return proto.TaskPruneParams{}, ExitUsage
	}
	olderSec, code := parsePruneOlderThan(*olderThan, d.Stderr)
	if code != ExitOK {
		return proto.TaskPruneParams{}, code
	}
	return proto.TaskPruneParams{OlderThanSec: olderSec, KeepRecent: *keep}, ExitOK
}

func parsePruneOlderThan(raw string, stderr io.Writer) (int64, int) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, ExitOK
	}
	dur, err := time.ParseDuration(trimmed)
	if err != nil || dur < 0 {
		fmt.Fprintf(stderr, "tea-hc task prune: invalid --older-than %q\n", raw)
		return 0, ExitUsage
	}
	return int64(dur.Seconds()), ExitOK
}

func exitCodeForTaskStatus(status string) int {
	switch status {
	case proto.TaskStatusSucceeded:
		return ExitOK
	case proto.TaskStatusPendingInteraction, proto.TaskStatusTimedOut, proto.TaskStatusQueued, proto.TaskStatusRunning:
		return ExitPendingOrTimeout
	default:
		return ExitError
	}
}

func newFlags(name string, d Deps) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(d.Stderr)
	if d.BindGlobals != nil {
		d.BindGlobals(fs)
	}
	return fs
}

func rpcCtx(ctx context.Context, d Deps, fallback time.Duration) (context.Context, context.CancelFunc) {
	dur := fallback
	if t := d.Timeout(); t > 0 {
		dur = t
	}
	return context.WithTimeout(ctx, dur)
}

func isHelpArg(s string) bool {
	return s == "-h" || s == "--help" || s == "help"
}

func writeJSON(w io.Writer, v any) int {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ExitError
	}
	return ExitOK
}

func parseFlex(fs *flag.FlagSet, args []string) ([]string, error) {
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
		trimmed := strings.TrimLeft(a, "-")
		name, _, hasEq := strings.Cut(trimmed, "=")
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

func isBoolFlag(f *flag.Flag) bool {
	type boolFlagger interface{ IsBoolFlag() bool }
	bf, ok := f.Value.(boolFlagger)
	return ok && bf.IsBoolFlag()
}

func isRPCError(err error) bool {
	var re *hostclient.RPCError
	return errors.As(err, &re)
}
