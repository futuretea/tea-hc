package taskcmd

import (
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/futuretea/tea-hc/internal/proto"
)

// PrintTaskTable renders a compact table of task summaries.
func PrintTaskTable(w io.Writer, tasks []proto.TaskSummary) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tAGENT\tBACKEND\tSTATUS\tTERMINAL\tSESSION\tUPDATED")
	for _, t := range tasks {
		backend := t.Backend
		if backend == "" {
			backend = "-"
		}
		term := "-"
		if t.HCTerminalID != "" {
			term = "hc:" + t.HCTerminalID
		}
		sess := t.NativeSessionID
		if sess == "" && t.SessionID != "" && (t.HCTerminalID == "" || t.SessionID != "hc:"+t.HCTerminalID) {
			sess = t.SessionID
		}
		if sess == "" {
			sess = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Agent, backend, t.Status, term, sess, t.UpdatedAt)
	}
	_ = tw.Flush()
}

func emitTaskStatusPlain(t proto.TaskDetail, d Deps) {
	fmt.Fprintf(d.Stdout, "id: %s\nagent: %s (%s)\nstatus: %s\n", t.ID, t.Agent, t.Protocol, t.Status)
	writeOptLine(d.Stdout, "backend", t.Backend)
	writeOptLine(d.Stdout, "cwd", t.Cwd)
	if t.HCTerminalID != "" {
		fmt.Fprintf(d.Stdout, "hcTerminalId: %s (hc:%s)\n", t.HCTerminalID, t.HCTerminalID)
	}
	writeOptLine(d.Stdout, "nativeSessionId", t.NativeSessionID)
	if t.SessionID != t.NativeSessionID {
		writeOptLine(d.Stdout, "sessionId", t.SessionID)
	}
	writeOptLine(d.Stdout, "pendingRequestId", t.PendingRequestID)
	writeOptLine(d.Stdout, "pendingDetail", t.PendingDetail)
	fmt.Fprintf(d.Stdout, "approvalSupported: %t\nlogBytes: %d\ncreatedAt: %s\nupdatedAt: %s\n",
		t.ApprovalSupported, t.LogBytes, t.CreatedAt, t.UpdatedAt)
	writeOptLine(d.Stdout, "finishedAt", t.FinishedAt)
	writeOptLine(d.Stdout, "error", t.Error)
}

func writeOptLine(w io.Writer, key, val string) {
	if val != "" {
		fmt.Fprintf(w, "%s: %s\n", key, val)
	}
}

func emitTaskResultPlain(t proto.TaskDetail, d Deps) int {
	if t.Error != "" {
		fmt.Fprintf(d.Stderr, "tea-hc task result (%s): %s\n", t.Status, t.Error)
	}
	emitPendingTaskNotice(t, d.Stderr)
	if t.Reply != "" {
		fmt.Fprintln(d.Stdout, t.Reply)
	}
	emitTaskIdentityFooter(t, d.Stderr)
	return exitCodeForTaskStatus(t.Status)
}

func emitPendingTaskNotice(t proto.TaskDetail, stderr io.Writer) {
	if t.Status != proto.TaskStatusPendingInteraction {
		return
	}
	if t.TeaSessionID != "" && t.PendingRequestID != "" {
		fmt.Fprintf(stderr, "tea-hc task (%s): pending interaction %s on %s; resolve with 'tea-hc respond %s %s ...'\n",
			t.ID, t.PendingRequestID, t.TeaSessionID, t.TeaSessionID, t.PendingRequestID)
	} else if t.HCTerminalID != "" {
		fmt.Fprintf(stderr, "tea-hc task (%s): pending interaction in Herdr terminal hc:%s (%s); inspect/respond in Herdr Desktop (hc attach %s)\n",
			t.ID, t.HCTerminalID, t.PendingDetail, t.HCTerminalID)
	} else if t.PendingDetail != "" {
		fmt.Fprintf(stderr, "tea-hc task (%s): pending approval/permission: %s\n", t.ID, t.PendingDetail)
	}
}

func emitTaskIdentityFooter(t proto.TaskDetail, stderr io.Writer) {
	if t.HCTerminalID != "" {
		fmt.Fprintf(stderr, "terminal: hc:%s (agent=%s, backend=%s, status=%s)\n", t.HCTerminalID, t.Agent, t.Backend, t.Status)
	}
	sess := t.NativeSessionID
	if sess == "" && t.SessionID != "" && (t.HCTerminalID == "" || t.SessionID != "hc:"+t.HCTerminalID) {
		sess = t.SessionID
	}
	if sess != "" {
		fmt.Fprintf(stderr, "session: %s (agent=%s, status=%s)\n", sess, t.Agent, t.Status)
	}
}
