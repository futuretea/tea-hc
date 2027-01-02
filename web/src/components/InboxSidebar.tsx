import { useEffect, useMemo, useState } from "react";
import type { HostStatus, LocalHostServiceSnapshot, PendingApprovalItem, PublicHostProfile, SessionItem, TaskSummary } from "../transport/types";
import { IconAlert, IconClose, IconPlus, IconTea, IconTerminal } from "./Icons";
import { LocalHostStatusStrip, NewSessionDrawer, SidebarFooter, SidebarHostSection, SidebarToolbar } from "./SidebarControls";

interface InboxSidebarProps {
  hosts: PublicHostProfile[];
  activeHostId: string;
  status?: HostStatus;
  sessions: SessionItem[];
  tasks?: TaskSummary[];
  pendingApprovals?: PendingApprovalItem[];
  activeSessionId: string;
  activeTaskId?: string;
  defaultCwd: string;
  open: boolean;
  hostConnected: boolean;
  theme: "dark" | "light";
  localService?: LocalHostServiceSnapshot | null;
  onOpenHostControl?: () => void;
  onJumpToApproval?: (hostId: string, sessionId: string) => void;
  onSelectHost: (hostId: string) => void;
  onOpenPairModal: () => void;
  onRemoveHost: (hostId: string) => Promise<void>;
  onSelectSession: (sessionId: string) => void;
  onSelectTask?: (taskId: string) => void;
  onCreateSession: (kind: "tea" | "shell", cwd?: string) => Promise<void>;
  onKillSession: (sessionId: string) => Promise<void>;
  onToggleTheme: () => void;
  onCloseMobile: () => void;
}

function formatShortCwd(cwd: string): string {
  if (!cwd) return "";
  const cleaned = cwd.replace(/\/+$/, "");
  const parts = cleaned.split("/").filter(Boolean);
  if (parts.length <= 2) return cleaned || "/";
  return `${parts[parts.length - 2]}/${parts[parts.length - 1]}`;
}

function SessionStatusIndicator({ session: s }: { session: SessionItem }) {
  const pendingCount = s.pendingInteractions?.length ?? 0;
  if (pendingCount > 0) {
    return (
      <span className="blocked-badge" title={`${pendingCount} pending action`}>
        {pendingCount}
      </span>
    );
  }
  if (s.status === "blocked") {
    const reason = s.hcStatus?.kind || s.hcStatus?.title || "blocked";
    return (
      <span className="blocked-badge" title={s.hcStatus?.msg ? `${reason}: ${s.hcStatus.msg}` : reason}>
        !
      </span>
    );
  }
  if (s.status === "running") {
    return <span className="running-pulse" title={s.hcStatus?.msg || "Running"} />;
  }
  return null;
}

function PendingApprovalsBanner({
  items,
  activeHostId,
  activeSessionId,
  onJump,
}: {
  items: PendingApprovalItem[];
  activeHostId: string;
  activeSessionId: string;
  onJump: (hostId: string, sessionId: string) => void;
}) {
  if (items.length === 0) return null;
  const total = items.reduce((sum, x) => sum + x.count, 0);
  return (
    <section className="pending-inbox" aria-label="Pending approvals" data-testid="pending-approvals-inbox">
      <div className="pending-inbox-head">
        <span className="pending-inbox-title">
          <IconAlert size={12} />
          <span>Needs Approval</span>
        </span>
        <span className="blocked-badge">{total}</span>
      </div>
      <ul className="pending-inbox-list">
        {items.map((item) => {
          const isCurrent = item.hostId === activeHostId && item.sessionId === activeSessionId;
          return (
            <li key={`${item.hostId}::${item.sessionId}`}>
              <button
                type="button"
                className={`pending-inbox-row ${isCurrent ? "active" : ""}`}
                onClick={() => onJump(item.hostId, item.sessionId)}
              >
                <span className="pending-inbox-session">{item.sessionTitle}</span>
                <span className="pending-inbox-meta">{item.hostName} · {item.kind.replace("_", " ")}</span>
              </button>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

function SessionKillControl({
  title,
  confirming,
  onRequestConfirm,
  onConfirm,
  onCancel,
}: {
  title: string;
  confirming: boolean;
  onRequestConfirm: () => void;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  if (confirming) {
    return (
      <span className="session-kill-confirm" onClick={(e) => e.stopPropagation()}>
        <button type="button" className="btn-danger btn-xs" onClick={onConfirm}>Kill</button>
        <button type="button" className="btn-ghost btn-xs" onClick={onCancel}>No</button>
      </span>
    );
  }
  return (
    <button
      type="button"
      className="session-kill-btn"
      title={`Close ${title}`}
      aria-label={`Close session ${title}`}
      onClick={(e) => {
        e.stopPropagation();
        onRequestConfirm();
      }}
    >
      <IconClose size={13} />
    </button>
  );
}

function SessionListRow({
  session: s,
  active,
  confirmKill,
  onSelect,
  onAskKill,
  onConfirmKill,
  onCancelKill,
}: {
  session: SessionItem;
  active: boolean;
  confirmKill: boolean;
  onSelect: (id: string) => void;
  onAskKill: (id: string) => void;
  onConfirmKill: (id: string) => Promise<void>;
  onCancelKill: () => void;
}) {
  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      onSelect(s.id);
    }
  };
  return (
    <li className="session-list-item">
      <div
        role="option"
        tabIndex={0}
        aria-selected={active}
        className={`session-row ${active ? "active" : ""}`}
        onClick={() => onSelect(s.id)}
        onKeyDown={handleKeyDown}
      >
        <span className={`session-icon ${s.teaBound ? "is-tea" : "is-term"}`}>
          {s.teaBound ? <IconTea size={14} /> : <IconTerminal size={14} />}
        </span>
        <div className="session-row-body">
          <div className="session-row-top">
            <span className="session-name" title={s.title}>{s.title}</span>
            <SessionStatusIndicator session={s} />
          </div>
          <div className="session-row-meta">
            <span className="session-id mono">{s.hcTerminalId ?? s.id}</span>
            {s.cwd && <span className="session-cwd mono" title={s.cwd}>{formatShortCwd(s.cwd)}</span>}
          </div>
        </div>
        {s.id.startsWith("hc:") && (
          <SessionKillControl
            title={s.title}
            confirming={confirmKill}
            onRequestConfirm={() => onAskKill(s.id)}
            onConfirm={() => { onCancelKill(); void onConfirmKill(s.id); }}
            onCancel={onCancelKill}
          />
        )}
      </div>
    </li>
  );
}

function SessionGroupSection({
  label,
  sessions,
  activeSessionId,
  confirmKillId,
  onSelect,
  onAskKill,
  onConfirmKill,
  onCancelKill,
}: {
  label: string;
  sessions: SessionItem[];
  activeSessionId: string;
  confirmKillId: string;
  onSelect: (id: string) => void;
  onAskKill: (id: string) => void;
  onConfirmKill: (id: string) => Promise<void>;
  onCancelKill: () => void;
}) {
  if (sessions.length === 0) return null;
  return (
    <section className="session-group">
      <div className="session-group-label">
        <span>{label}</span>
        <span className="group-count">{sessions.length}</span>
      </div>
      <ul className="session-list">
        {sessions.map((s) => (
          <SessionListRow
            key={s.id}
            session={s}
            active={s.id === activeSessionId}
            confirmKill={confirmKillId === s.id}
            onSelect={onSelect}
            onAskKill={onAskKill}
            onConfirmKill={onConfirmKill}
            onCancelKill={onCancelKill}
          />
        ))}
      </ul>
    </section>
  );
}

function SessionListBody({
  teaSessions,
  terminalSessions,
  activeSessionId,
  hostConnected,
  hasQuery,
  onSelectSession,
  onKillSession,
  onOpenNewTea,
}: {
  teaSessions: SessionItem[];
  terminalSessions: SessionItem[];
  activeSessionId: string;
  hostConnected: boolean;
  hasQuery: boolean;
  onSelectSession: (id: string) => void;
  onKillSession: (id: string) => Promise<void>;
  onOpenNewTea: () => void;
}) {
  const [confirmKillId, setConfirmKillId] = useState("");
  if (teaSessions.length === 0 && terminalSessions.length === 0) {
    const emptyText = !hostConnected ? "Host disconnected." : hasQuery ? "No sessions match your filter." : "No active sessions yet.";
    return (
      <div className="sidebar-empty">
        <p>{emptyText}</p>
        {hostConnected && !hasQuery && (
          <button type="button" className="btn-subtle btn-xs" onClick={onOpenNewTea}>
            <IconPlus size={12} />
            <span>New Tea Session</span>
          </button>
        )}
      </div>
    );
  }
  const shared = { activeSessionId, confirmKillId, onSelect: onSelectSession, onAskKill: setConfirmKillId, onConfirmKill: onKillSession, onCancelKill: () => setConfirmKillId("") };
  return (
    <div role="listbox" aria-label="Active sessions">
      <SessionGroupSection label="Tea Sessions" sessions={teaSessions} {...shared} />
      <SessionGroupSection label="Terminals" sessions={terminalSessions} {...shared} />
    </div>
  );
}

function filterSessionsByQuery(sessions: SessionItem[], query: string): SessionItem[] {
  const active = sessions.filter((s) => s.status !== "exited" || s.teaBound);
  const q = query.trim().toLowerCase();
  if (!q) return active;
  return active.filter(
    (s) =>
      s.title.toLowerCase().includes(q) ||
      s.cwd.toLowerCase().includes(q) ||
      (s.hcTerminalId ?? s.id).toLowerCase().includes(q),
  );
}

function useSessionCreator(
  defaultCwd: string,
  hostConnected: boolean,
  onCreateSession: (kind: "tea" | "shell", cwd?: string) => Promise<void>,
  onCloseMobile: () => void,
) {
  const [creating, setCreating] = useState(false);
  const [kind, setKind] = useState<"tea" | "shell">("tea");
  const [cwd, setCwd] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const open = (nextKind: "tea" | "shell") => {
    setKind(nextKind);
    setCwd(defaultCwd);
    setError("");
    setCreating(true);
  };

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!hostConnected || busy) return;
    setBusy(true);
    setError("");
    try {
      await onCreateSession(kind, cwd.trim() || undefined);
      setCreating(false);
      onCloseMobile();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  return { creating, setCreating, kind, setKind, cwd, setCwd, busy, error, open, submit };
}

function useEscapeCloseMobile(open: boolean, onClose: () => void) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") onClose(); };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);
}

function TaskGroupSection({ tasks, activeTaskId, onSelectTask }: { tasks: TaskSummary[]; activeTaskId: string; onSelectTask: (id: string) => void }) {
  if (tasks.length === 0) return null;
  return (
    <section className="session-group" aria-label="Async tasks">
      <div className="session-group-label"><span>Async Tasks</span><span className="group-count">{tasks.length}</span></div>
      <ul className="session-list">
        {tasks.map((t) => (
          <li key={t.id} className="session-list-item">
            <button type="button" className={`session-row ${t.id === activeTaskId ? "active" : ""}`} onClick={() => onSelectTask(t.id)}>
              <div className="session-row-body">
                <div className="session-row-top">
                  <span className="session-name mono">{t.agent} · {t.id.slice(5, 11)}</span>
                  <span className={`task-status-pill status-${t.status}`}>{t.status.replace("_", " ")}</span>
                </div>
                {t.cwd && <div className="session-row-meta"><span className="session-cwd mono">{formatShortCwd(t.cwd)}</span></div>}
              </div>
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}

function SidebarScrollBody({
  props,
  teaSessions,
  terminalSessions,
  hasQuery,
  onOpenNewTea,
}: {
  props: InboxSidebarProps;
  teaSessions: SessionItem[];
  terminalSessions: SessionItem[];
  hasQuery: boolean;
  onOpenNewTea: () => void;
}) {
  return (
    <div className="sidebar-scroll">
      <SessionListBody
        teaSessions={teaSessions}
        terminalSessions={terminalSessions}
        activeSessionId={props.activeTaskId ? "" : props.activeSessionId}
        hostConnected={props.hostConnected}
        hasQuery={hasQuery}
        onSelectSession={props.onSelectSession}
        onKillSession={props.onKillSession}
        onOpenNewTea={onOpenNewTea}
      />
      {props.onSelectTask && (
        <TaskGroupSection
          tasks={props.tasks ?? []}
          activeTaskId={props.activeTaskId ?? ""}
          onSelectTask={(tid) => { props.onSelectTask!(tid); props.onCloseMobile(); }}
        />
      )}
    </div>
  );
}

export function InboxSidebar(props: InboxSidebarProps) {
  const [query, setQuery] = useState("");
  const creator = useSessionCreator(props.defaultCwd, props.hostConnected, props.onCreateSession, props.onCloseMobile);
  const filtered = useMemo(() => filterSessionsByQuery(props.sessions, query), [props.sessions, query]);
  const teaSessions = useMemo(() => filtered.filter((s) => s.teaBound), [filtered]);
  const terminalSessions = useMemo(() => filtered.filter((s) => !s.teaBound), [filtered]);
  useEscapeCloseMobile(props.open, props.onCloseMobile);

  return (
    <>
      {props.open && <div className="sidebar-backdrop" onClick={props.onCloseMobile} aria-hidden="true" />}
      <aside className={`inbox-sidebar ${props.open ? "open" : ""}`} aria-label="Workspace sidebar">
        <SidebarHostSection hosts={props.hosts} activeHostId={props.activeHostId} status={props.status} onSelectHost={props.onSelectHost} onOpenPairModal={props.onOpenPairModal} onRemoveHost={props.onRemoveHost} />
        {props.onJumpToApproval && (
          <PendingApprovalsBanner items={props.pendingApprovals ?? []} activeHostId={props.activeHostId} activeSessionId={props.activeSessionId} onJump={(h, s) => { props.onJumpToApproval!(h, s); props.onCloseMobile(); }} />
        )}
        <SidebarToolbar query={query} hostConnected={props.hostConnected} onQueryChange={setQuery} onOpenCreator={creator.open} />
        {creator.creating && (
          <NewSessionDrawer kind={creator.kind} cwd={creator.cwd} busy={creator.busy} error={creator.error} hostConnected={props.hostConnected} onKindChange={creator.setKind} onCwdChange={creator.setCwd} onSubmit={creator.submit} onCancel={() => creator.setCreating(false)} />
        )}
        <SidebarScrollBody props={props} teaSessions={teaSessions} terminalSessions={terminalSessions} hasQuery={query.trim().length > 0} onOpenNewTea={() => creator.open("tea")} />
        {props.onOpenHostControl && <LocalHostStatusStrip snapshot={props.localService ?? null} onOpenHostControl={props.onOpenHostControl} />}
        <SidebarFooter theme={props.theme} onToggleTheme={props.onToggleTheme} />
      </aside>
    </>
  );
}
