import { useMemo, useState } from "react";
import type { HostStatus, LocalHostServiceSnapshot, PublicHostProfile, SessionItem } from "../transport/types";
import { IconClose, IconPlus, IconTea, IconTerminal } from "./Icons";
import { LocalHostStatusStrip, NewSessionDrawer, SidebarFooter, SidebarHostSection, SidebarToolbar } from "./SidebarControls";

interface InboxSidebarProps {
  hosts: PublicHostProfile[];
  activeHostId: string;
  status?: HostStatus;
  sessions: SessionItem[];
  activeSessionId: string;
  defaultCwd: string;
  open: boolean;
  hostConnected: boolean;
  theme: "dark" | "light";
  localService?: LocalHostServiceSnapshot | null;
  onOpenHostControl?: () => void;
  onSelectHost: (hostId: string) => void;
  onOpenPairModal: () => void;
  onRemoveHost: (hostId: string) => Promise<void>;
  onSelectSession: (sessionId: string) => void;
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
  if (s.status === "running") {
    return <span className="running-pulse" title="Running" />;
  }
  return null;
}

function SessionListRow({
  session: s,
  active,
  onSelect,
  onKill,
}: {
  session: SessionItem;
  active: boolean;
  onSelect: (id: string) => void;
  onKill: (id: string) => Promise<void>;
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
          <button
            type="button"
            className="session-kill-btn"
            title={`Close ${s.title}`}
            aria-label={`Close session ${s.title}`}
            onClick={(e) => {
              e.stopPropagation();
              void onKill(s.id);
            }}
          >
            <IconClose size={13} />
          </button>
        )}
      </div>
    </li>
  );
}

function SessionGroupSection({
  label,
  sessions,
  activeSessionId,
  onSelect,
  onKill,
}: {
  label: string;
  sessions: SessionItem[];
  activeSessionId: string;
  onSelect: (id: string) => void;
  onKill: (id: string) => Promise<void>;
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
          <SessionListRow key={s.id} session={s} active={s.id === activeSessionId} onSelect={onSelect} onKill={onKill} />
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
  if (teaSessions.length === 0 && terminalSessions.length === 0) {
    const emptyText = !hostConnected
      ? "Host disconnected."
      : hasQuery
        ? "No sessions match your filter."
        : "No active sessions yet.";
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
  return (
    <div role="listbox" aria-label="Active sessions">
      <SessionGroupSection label="Tea Sessions" sessions={teaSessions} activeSessionId={activeSessionId} onSelect={onSelectSession} onKill={onKillSession} />
      <SessionGroupSection label="Terminals" sessions={terminalSessions} activeSessionId={activeSessionId} onSelect={onSelectSession} onKill={onKillSession} />
    </div>
  );
}

function filterSessionsByQuery(sessions: SessionItem[], query: string): SessionItem[] {
  const q = query.trim().toLowerCase();
  if (!q) return sessions;
  return sessions.filter(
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

export function InboxSidebar(props: InboxSidebarProps) {
  const [query, setQuery] = useState("");
  const creator = useSessionCreator(props.defaultCwd, props.hostConnected, props.onCreateSession, props.onCloseMobile);

  const filtered = useMemo(() => filterSessionsByQuery(props.sessions, query), [props.sessions, query]);
  const teaSessions = useMemo(() => filtered.filter((s) => s.teaBound), [filtered]);
  const terminalSessions = useMemo(() => filtered.filter((s) => !s.teaBound), [filtered]);

  return (
    <>
      {props.open && <div className="sidebar-backdrop" onClick={props.onCloseMobile} aria-hidden="true" />}
      <aside className={`inbox-sidebar ${props.open ? "open" : ""}`} aria-label="Workspace sidebar">
        <SidebarHostSection
          hosts={props.hosts}
          activeHostId={props.activeHostId}
          status={props.status}
          onSelectHost={props.onSelectHost}
          onOpenPairModal={props.onOpenPairModal}
          onRemoveHost={props.onRemoveHost}
        />
        <SidebarToolbar query={query} hostConnected={props.hostConnected} onQueryChange={setQuery} onOpenCreator={creator.open} />
        {creator.creating && (
          <NewSessionDrawer
            kind={creator.kind}
            cwd={creator.cwd}
            busy={creator.busy}
            error={creator.error}
            hostConnected={props.hostConnected}
            onKindChange={creator.setKind}
            onCwdChange={creator.setCwd}
            onSubmit={creator.submit}
            onCancel={() => creator.setCreating(false)}
          />
        )}
        <div className="sidebar-scroll">
          <SessionListBody
            teaSessions={teaSessions}
            terminalSessions={terminalSessions}
            activeSessionId={props.activeSessionId}
            hostConnected={props.hostConnected}
            hasQuery={query.trim().length > 0}
            onSelectSession={props.onSelectSession}
            onKillSession={props.onKillSession}
            onOpenNewTea={() => creator.open("tea")}
          />
        </div>
        {props.onOpenHostControl && (
          <LocalHostStatusStrip
            snapshot={props.localService ?? null}
            onOpenHostControl={props.onOpenHostControl}
          />
        )}
        <SidebarFooter theme={props.theme} onToggleTheme={props.onToggleTheme} />
      </aside>
    </>
  );
}
