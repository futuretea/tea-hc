import { useCallback, useEffect, useState } from "react";
import type { TaskDetail, TaskLogsResult, TaskSummary, TeaHcTransport } from "../transport/types";
import { MarkdownContent } from "./MarkdownContent";

interface TaskDetailViewProps {
  transport: TeaHcTransport;
  hostId: string;
  task: TaskSummary;
  hostConnected: boolean;
  onCancelTask: (taskId: string) => Promise<void>;
  onOpenTeaSession: (sessionId: string) => void;
}

function isActiveStatus(status: TaskSummary["status"]): boolean {
  return status === "queued" || status === "running" || status === "pending_interaction";
}

function TaskApprovalBanner({
  detail,
  onOpenTeaSession,
}: {
  detail: TaskDetail;
  onOpenTeaSession: (sessionId: string) => void;
}) {
  if (detail.status !== "pending_interaction") return null;
  return (
    <div className="task-banner task-banner-warn" role="status">
      <div>
        <strong>Waiting for approval</strong>
        <p>{detail.pendingDetail || "The remote agent requires confirmation before continuing."}</p>
      </div>
      {detail.approvalSupported && detail.teaSessionId ? (
        <button type="button" className="btn-primary btn-xs" onClick={() => onOpenTeaSession(detail.teaSessionId!)}>
          Open Approval Session
        </button>
      ) : (
        <span className="muted-note">Interactive approval unsupported for {detail.agent}</span>
      )}
    </div>
  );
}

function TaskMetaGrid({ detail }: { detail: TaskDetail }) {
  return (
    <dl className="task-meta-grid">
      <div><dt>Working Dir</dt><dd className="mono">{detail.cwd || "-"}</dd></div>
      <div><dt>Session ID</dt><dd className="mono">{detail.sessionId || "-"}</dd></div>
      <div><dt>Timeout</dt><dd>{Math.round(detail.timeoutSec)}s</dd></div>
      <div><dt>Approval</dt><dd>{detail.approvalSupported ? "Interactive (tea)" : "Escalation only"}</dd></div>
      <div><dt>Created</dt><dd className="mono">{detail.createdAt}</dd></div>
      <div><dt>Finished</dt><dd className="mono">{detail.finishedAt || "In progress"}</dd></div>
    </dl>
  );
}

function TaskHeaderBar({
  detail,
  hostConnected,
  canCancel,
  busyCancel,
  onRefresh,
  onCancel,
}: {
  detail: TaskDetail;
  hostConnected: boolean;
  canCancel: boolean;
  busyCancel: boolean;
  onRefresh: () => void;
  onCancel: () => void;
}) {
  const protoTag = detail.protocol ? ` · ${detail.protocol}` : "";
  return (
    <div className="task-detail-header">
      <div className="task-detail-title-group">
        <span className={`task-status-pill status-${detail.status}`}>{detail.status.replace("_", " ")}</span>
        <h2 className="mono">{detail.id}</h2>
        <span className="task-agent-badge">{detail.agent}{protoTag}</span>
      </div>
      <div className="task-detail-actions">
        <button type="button" className="btn-subtle btn-xs" onClick={onRefresh} disabled={!hostConnected}>
          Refresh
        </button>
        {canCancel && (
          <button type="button" className="btn-danger btn-xs" onClick={onCancel} disabled={busyCancel}>
            {busyCancel ? "Canceling..." : "Cancel Task"}
          </button>
        )}
      </div>
    </div>
  );
}

function useTaskDetailData(transport: TeaHcTransport, hostId: string, task: TaskSummary, hostConnected: boolean) {
  const [detail, setDetail] = useState<TaskDetail>(task);
  const [logs, setLogs] = useState<TaskLogsResult | null>(null);
  const [errorMsg, setErrorMsg] = useState("");

  const refresh = useCallback(async () => {
    if (!hostConnected) return;
    try {
      const [st, lg] = await Promise.all([
        transport.request<TaskDetail>(hostId, "task.status", { taskId: task.id }),
        transport.request<TaskLogsResult>(hostId, "task.logs", { taskId: task.id, tailLines: 120 }),
      ]);
      if (st?.id) setDetail(st);
      if (lg) setLogs(lg);
      setErrorMsg("");
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : String(err));
    }
  }, [transport, hostId, task.id, hostConnected]);

  useEffect(() => {
    setDetail(task);
    void refresh();
  }, [task.id, task.updatedAt, task.status, refresh]);

  return { detail, logs, errorMsg, setErrorMsg, refresh };
}

export function TaskDetailView({
  transport,
  hostId,
  task,
  hostConnected,
  onCancelTask,
  onOpenTeaSession,
}: TaskDetailViewProps) {
  const { detail, logs, errorMsg, setErrorMsg, refresh } = useTaskDetailData(transport, hostId, task, hostConnected);
  const [busyCancel, setBusyCancel] = useState(false);

  const handleCancel = async () => {
    setBusyCancel(true);
    setErrorMsg("");
    try {
      await onCancelTask(task.id);
      await refresh();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyCancel(false);
    }
  };

  const canCancel = hostConnected && isActiveStatus(detail.status) && !detail.finishedAt;
  const logSize = logs ? logs.size : detail.logBytes;

  return (
    <section className="task-detail-view" aria-label={`Task ${detail.id}`} data-testid="task-detail-view">
      <TaskHeaderBar
        detail={detail}
        hostConnected={hostConnected}
        canCancel={canCancel}
        busyCancel={busyCancel}
        onRefresh={() => void refresh()}
        onCancel={() => void handleCancel()}
      />
      <TaskApprovalBanner detail={detail} onOpenTeaSession={onOpenTeaSession} />
      {errorMsg && <div className="task-banner task-banner-err">{errorMsg}</div>}
      {detail.error && <div className="task-banner task-banner-err"><strong>Error:</strong> {detail.error}</div>}
      <TaskMetaGrid detail={detail} />
      {detail.reply && (
        <div className="task-section">
          <h3>Result</h3>
          <div className="task-reply-card">
            <MarkdownContent source={detail.reply} />
          </div>
        </div>
      )}
      <div className="task-section">
        <h3>Logs ({logSize} B)</h3>
        <pre className="task-log-pre">{logs?.content || "(no log output yet)"}</pre>
      </div>
    </section>
  );
}
