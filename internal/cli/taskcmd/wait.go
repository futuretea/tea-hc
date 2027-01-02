package taskcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/futuretea/tea-hc/internal/hostclient"
	"github.com/futuretea/tea-hc/internal/proto"
)

func runLogs(ctx context.Context, args []string, d Deps) int {
	fs := newFlags("task logs", d)
	offset := fs.Int64("offset", 0, "byte offset to read from")
	limit := fs.Int("limit", 65536, "maximum bytes per chunk")
	tail := fs.Int("tail", 0, "read trailing N lines")
	follow := fs.Bool("follow", false, "poll until task reaches terminal or pending_interaction state")
	pos, err := parseFlex(fs, args)
	if err != nil || len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		if err == nil {
			fmt.Fprintln(d.Stderr, "tea-hc task logs: single <taskId> required")
		}
		return ExitUsage
	}
	taskID := strings.TrimSpace(pos[0])
	if *follow && d.IsJSON() {
		fmt.Fprintln(d.Stderr, "tea-hc task logs: --follow cannot be combined with --json")
		return ExitUsage
	}
	client, secrets, code := d.Connect(ctx)
	if code != ExitOK {
		return code
	}
	defer client.Close()

	if !*follow {
		return fetchLogsOnce(ctx, client, secrets, proto.TaskLogsParams{
			TaskID: taskID, Offset: *offset, Limit: *limit, TailLines: *tail,
		}, d)
	}
	return followTaskLogs(ctx, client, secrets, taskID, *offset, *limit, *tail, d)
}

func fetchLogsOnce(ctx context.Context, client *hostclient.Client, secrets []string, params proto.TaskLogsParams, d Deps) int {
	rctx, cancel := rpcCtx(ctx, d, defaultRPCTimeout)
	raw, err := client.Request(rctx, "task.logs", params)
	cancel()
	if err != nil {
		return d.ReportRPCError(d.Stderr, err, secrets)
	}
	var res proto.TaskLogsResult
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintf(d.Stderr, "tea-hc task logs: invalid response: %v\n", err)
		return ExitError
	}
	if d.IsJSON() {
		return writeJSON(d.Stdout, res)
	}
	_, _ = fmt.Fprint(d.Stdout, res.Content)
	return ExitOK
}

func followTaskLogs(ctx context.Context, client *hostclient.Client, secrets []string, taskID string, offset int64, limit, tail int, d Deps) int {
	curOffset := offset
	first := true
	var doneCode int
	var done bool
	for {
		// Only an EOF observed after the stopping status includes the final output.
		if !done {
			doneCode, done = checkFollowFinished(ctx, client, taskID)
		}
		logRes, code := fetchNextLogChunk(ctx, client, secrets, taskID, curOffset, limit, tail, first, d)
		if code != ExitOK {
			return code
		}
		first = false
		curOffset = logRes.NextOffset
		if done && logRes.EOF {
			return doneCode
		}
		if !sleepCtx(ctx, followPollInterval) {
			return ExitError
		}
	}
}

func fetchNextLogChunk(ctx context.Context, client *hostclient.Client, secrets []string, taskID string, offset int64, limit, tail int, first bool, d Deps) (proto.TaskLogsResult, int) {
	params := proto.TaskLogsParams{TaskID: taskID, Offset: offset, Limit: limit}
	if first && tail > 0 && offset == 0 {
		params.TailLines = tail
	}
	rctx, cancel := context.WithTimeout(ctx, defaultRPCTimeout)
	raw, err := client.Request(rctx, "task.logs", params)
	cancel()
	if err != nil {
		return proto.TaskLogsResult{}, d.ReportRPCError(d.Stderr, err, secrets)
	}
	var logRes proto.TaskLogsResult
	if json.Unmarshal(raw, &logRes) == nil && logRes.Content != "" {
		_, _ = fmt.Fprint(d.Stdout, logRes.Content)
	}
	return logRes, ExitOK
}

func checkFollowFinished(ctx context.Context, client *hostclient.Client, taskID string) (int, bool) {
	sctx, scancel := context.WithTimeout(ctx, defaultRPCTimeout)
	sraw, err := client.Request(sctx, "task.status", proto.TaskIDParams{TaskID: taskID})
	scancel()
	if err != nil {
		return ExitOK, false
	}
	var detail proto.TaskDetail
	if json.Unmarshal(sraw, &detail) != nil {
		return ExitOK, false
	}
	if proto.IsTerminalTaskStatus(detail.Status) || detail.Status == proto.TaskStatusPendingInteraction {
		return exitCodeForTaskStatus(detail.Status), true
	}
	return ExitOK, false
}

func runWait(ctx context.Context, args []string, d Deps) int {
	taskID, code := parseSingleTaskID("task wait", args, d)
	if code != ExitOK {
		return code
	}
	budget := defaultWaitBudget
	if t := d.Timeout(); t > 0 {
		budget = t
	}
	return waitTaskLoop(ctx, taskID, budget, d)
}

func waitTaskLoop(ctx context.Context, taskID string, budget time.Duration, d Deps) int {
	deadline := time.Now().Add(budget)
	var client *hostclient.Client
	var secrets []string
	defer func() {
		if client != nil {
			_ = client.Close()
		}
	}()

	for {
		var code int
		client, secrets, code = ensureWaitClient(ctx, client, secrets, deadline, d)
		if code != ExitOK {
			return code
		}
		if time.Until(deadline) <= 0 {
			return emitWaitTimeout(ctx, client, taskID, d)
		}
		res, done, drop, errCode := pollWaitChunk(ctx, client, secrets, taskID, deadline, d)
		if errCode >= 0 {
			return errCode
		}
		if drop {
			_ = client.Close()
			client = nil
			if !sleepCtx(ctx, waitReconnectBackoff) {
				return ExitError
			}
			continue
		}
		if done {
			return emitWaitDone(res, d)
		}
	}
}

func ensureWaitClient(ctx context.Context, cur *hostclient.Client, secrets []string, deadline time.Time, d Deps) (*hostclient.Client, []string, int) {
	if cur != nil {
		return cur, secrets, ExitOK
	}
	for {
		client, sec, code := d.Connect(ctx)
		if code == ExitOK {
			return client, sec, ExitOK
		}
		if code != ExitError || !time.Now().Before(deadline) || !sleepCtx(ctx, waitReconnectBackoff) {
			return nil, nil, code
		}
	}
}

func pollWaitChunk(ctx context.Context, client *hostclient.Client, secrets []string, taskID string, deadline time.Time, d Deps) (proto.TaskWaitResult, bool, bool, int) {
	chunkSec := max(1.0, min(time.Until(deadline).Seconds(), maxWaitChunkSec))
	wctx, cancel := context.WithTimeout(ctx, time.Duration(chunkSec*float64(time.Second))+10*time.Second)
	raw, err := client.Request(wctx, "task.wait", proto.TaskWaitParams{TaskID: taskID, TimeoutSec: chunkSec})
	cancel()
	if err != nil {
		return handleWaitChunkErr(ctx, err, secrets, deadline, d)
	}
	var res proto.TaskWaitResult
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintf(d.Stderr, "tea-hc task wait: invalid response: %v\n", err)
		return proto.TaskWaitResult{}, false, false, ExitError
	}
	done := res.Done || res.Task.Status == proto.TaskStatusPendingInteraction || !res.TimedOut
	return res, done, false, -1
}

func handleWaitChunkErr(ctx context.Context, err error, secrets []string, deadline time.Time, d Deps) (proto.TaskWaitResult, bool, bool, int) {
	if ctx.Err() != nil {
		fmt.Fprintln(d.Stderr, "tea-hc task wait: canceled")
		return proto.TaskWaitResult{}, false, false, ExitError
	}
	if isRPCError(err) {
		return proto.TaskWaitResult{}, false, false, d.ReportRPCError(d.Stderr, err, secrets)
	}
	if time.Now().Before(deadline) {
		return proto.TaskWaitResult{}, false, true, -1
	}
	return proto.TaskWaitResult{}, false, false, d.ReportRPCError(d.Stderr, err, secrets)
}

func emitWaitDone(res proto.TaskWaitResult, d Deps) int {
	if d.IsJSON() {
		if code := writeJSON(d.Stdout, res); code != ExitOK {
			return code
		}
		if res.TimedOut {
			return ExitPendingOrTimeout
		}
		return exitCodeForTaskStatus(res.Task.Status)
	}
	return emitTaskResultPlain(res.Task, d)
}

func emitWaitTimeout(ctx context.Context, client *hostclient.Client, taskID string, d Deps) int {
	var detail proto.TaskDetail
	if client != nil {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if raw, err := client.Request(sctx, "task.status", proto.TaskIDParams{TaskID: taskID}); err == nil {
			_ = json.Unmarshal(raw, &detail)
		}
		cancel()
	}
	if proto.IsTerminalTaskStatus(detail.Status) || detail.Status == proto.TaskStatusPendingInteraction {
		return emitWaitDone(proto.TaskWaitResult{
			Task: detail,
			Done: proto.IsTerminalTaskStatus(detail.Status),
		}, d)
	}
	if d.IsJSON() {
		_ = writeJSON(d.Stdout, proto.TaskWaitResult{Task: detail, Done: false, TimedOut: true})
		return ExitPendingOrTimeout
	}
	fmt.Fprintf(d.Stderr, "tea-hc task wait: timed out waiting for %s (status=%s)\n", taskID, detail.Status)
	return ExitPendingOrTimeout
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	select {
	case <-ctx.Done():
		t.Stop()
		return false
	case <-t.C:
		return true
	}
}
