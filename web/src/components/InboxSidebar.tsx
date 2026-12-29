import { useMemo, useState } from "react";
import type { HostStatus, PublicHostProfile, SessionItem } from "../transport/types";
import {
  IconClose,
  IconMoon,
  IconPlus,
  IconSearch,
  IconServer,
  IconSun,
  IconTea,
  IconTerminal,
  IconTrash,
} from "./Icons";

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

function SidebarHostSection({
  hosts,
  activeHostId,
  status,
  onSelectHost,
  onOpenPairModal,
  onRemoveHost,
}: {
  hosts: PublicHostProfile[];
  activeHostId: string;
  status?: HostStatus;
  onSelectHost: (hostId: string) => void;
  onOpenPairModal: () => void;
  onRemoveHost: (hostId: string) => Promise<void>;
}) {
  const activeHost = hosts.find((h) => h.id === activeHostId);
  const stateLabel = status?.state ?? "connecting";
  const transportBadge = status?.transport ? status.transport.toUpperCase() : "";

  return (
    <div className="sidebar-host-section">
      <div className="host-picker-row">
        <div className="host-select-wrap">
          <IconServer size={14} className="host-select-icon" />
          <label className="sr-only" htmlFor="host-select">
            Select host
          </label>
          <select
            id="host-select"
            className="host-select"
            value={activeHostId}
            onChange={(e) => onSelectHost(e.target.value)}
          >
            {hosts.length === 0 && <option value="">No hosts paired</option>}
            {hosts.map((h) => (
              <option key={h.id} value={h.id}>
                {h.name}
              </option>
            ))}
          </select>
        </div>
        <button
          type="button"
          className="icon-btn"
          title="Pair remote host"
          aria-label="Pair remote host"
          onClick={onOpenPairModal}
        >
          <IconPlus size={15} />
        </button>
        {activeHost && !activeHost.isLocal && (
          <button
            type="button"
            className="icon-btn icon-btn-danger"
            title={`Remove ${activeHost.name}`}
            aria-label="Remove host"
            onClick={() => void onRemoveHost(activeHost.id)}
          >
            <IconTrash size={14} />
          </button>
        )}
      </div>

      <div className="host-status-row">
        <span className={`status-pill status-${stateLabel}`} data-testid="host-status-pill">
          <span className="status-dot" />
          <span>{stateLabel}</span>
          {status?.state === "connected" && transportBadge && (
            <span className="status-meta mono">
              {transportBadge} {status.rttMs}ms
            </span>
          )}
        </span>
      </div>
    </div>
  );
}

function NewSessionDrawer({
  kind,
  cwd,
  busy,
  hostConnected,
  onKindChange,
  onCwdChange,
  onSubmit,
  onCancel,
}: {
  kind: "tea" | "shell";
  cwd: string;
  busy: boolean;
  hostConnected: boolean;
  onKindChange: (kind: "tea" | "shell") => void;
  onCwdChange: (cwd: string) => void;
  onSubmit: (e: React.FormEvent) => void;
  onCancel: () => void;
}) {
  return (
    <form
      className="new-session-drawer"
      onSubmit={onSubmit}
      onKeyDown={(e) => {
        if (e.key === "Escape") onCancel();
      }}
    >
      <div className="new-session-head">
        <div className="segmented-mini" role="group" aria-label="Session type">
          <button type="button" className={kind === "tea" ? "active" : ""} onClick={() => onKindChange("tea")}>
            Tea
          </button>
          <button type="button" className={kind === "shell" ? "active" : ""} onClick={() => onKindChange("shell")}>
            Shell
          </button>
        </div>
        <button type="button" className="icon-btn" aria-label="Cancel new session" onClick={onCancel}>
          <IconClose size={13} />
        </button>
      </div>
      <label className="sr-only" htmlFor="new-session-cwd">
        Working directory
      </label>
      <input
        id="new-session-cwd"
        className="text-input mono drawer-input"
        placeholder="Working directory (host default)"
        value={cwd}
        onChange={(e) => onCwdChange(e.target.value)}
        autoFocus
      />
      <div className="drawer-actions">
        <button type="submit" className="btn-primary btn-xs" disabled={busy || !hostConnected}>
          {busy ? "Starting..." : `Start ${kind === "tea" ? "Tea" : "Shell"}`}
        </button>
      </div>
    </form>
  );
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
  const pendingCount = s.pendingInteractions?.length ?? 0;
  const canKill = s.id.startsWith("hc:");

  return (
    <li className="session-list-item">
      <div
        role="option"
        tabIndex={0}
        aria-selected={active}
        className={`session-row ${active ? "active" : ""}`}
        onClick={() => onSelect(s.id)}
        onKeyDown={(e) => {
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            onSelect(s.id);
          }
        }}
      >
        <span className={`session-icon ${s.teaBound ? "is-tea" : "is-term"}`}>
          {s.teaBound ? <IconTea size={14} /> : <IconTerminal size={14} />}
        </span>
        <div className="session-row-body">
          <div className="session-row-top">
            <span className="session-name" title={s.title}>
              {s.title}
            </span>
            {pendingCount > 0 ? (
              <span className="blocked-badge" title={`${pendingCount} pending action`}>
                {pendingCount}
              </span>
            ) : s.status === "running" ? (
              <span className="running-pulse" title="Running" />
            ) : null}
          </div>
          <div className="session-row-meta">
            <span className="session-id mono">{s.hcTerminalId ?? s.id}</span>
            {s.cwd && (
              <span className="session-cwd mono" title={s.cwd}>
                {formatShortCwd(s.cwd)}
              </span>
            )}
          </div>
        </div>
        {canKill && (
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
      {teaSessions.length > 0 && (
        <section className="session-group">
          <div className="session-group-label">
            <span>Tea Sessions</span>
            <span className="group-count">{teaSessions.length}</span>
          </div>
          <ul className="session-list">
            {teaSessions.map((s) => (
              <SessionListRow
                key={s.id}
                session={s}
                active={s.id === activeSessionId}
                onSelect={onSelectSession}
                onKill={onKillSession}
              />
            ))}
          </ul>
        </section>
      )}
      {terminalSessions.length > 0 && (
        <section className="session-group">
          <div className="session-group-label">
            <span>Terminals</span>
            <span className="group-count">{terminalSessions.length}</span>
          </div>
          <ul className="session-list">
            {terminalSessions.map((s) => (
              <SessionListRow
                key={s.id}
                session={s}
                active={s.id === activeSessionId}
                onSelect={onSelectSession}
                onKill={onKillSession}
              />
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}

function SidebarToolbar({
  query,
  hostConnected,
  onQueryChange,
  onOpenCreator,
}: {
  query: string;
  hostConnected: boolean;
  onQueryChange: (q: string) => void;
  onOpenCreator: (kind: "tea" | "shell") => void;
}) {
  return (
    <div className="sidebar-toolbar">
      <div className="search-input-wrap">
        <IconSearch size={13} className="search-icon" />
        <input
          type="search"
          className="search-input"
          aria-label="Filter sessions"
          placeholder="Filter sessions..."
          value={query}
          onChange={(e) => onQueryChange(e.target.value)}
        />
        {query && (
          <button type="button" className="search-clear-btn" aria-label="Clear filter" onClick={() => onQueryChange("")}>
            <IconClose size={12} />
          </button>
        )}
      </div>
      <div className="new-session-triggers">
        <button
          type="button"
          className="btn-subtle btn-xs"
          disabled={!hostConnected}
          onClick={() => onOpenCreator("tea")}
          title="New Tea session"
        >
          <IconPlus size={12} />
          <span>Tea</span>
        </button>
        <button
          type="button"
          className="btn-subtle btn-xs"
          disabled={!hostConnected}
          onClick={() => onOpenCreator("shell")}
          title="New Shell terminal"
        >
          <IconTerminal size={12} />
          <span>Shell</span>
        </button>
      </div>
    </div>
  );
}

function SidebarFooter({ theme, onToggleTheme }: { theme: "dark" | "light"; onToggleTheme: () => void }) {
  return (
    <div className="sidebar-footer">
      <div className="brand-footer">
        <IconTea size={14} className="brand-icon" />
        <span className="brand-name">tea-hc</span>
      </div>
      <button
        type="button"
        className="icon-btn"
        onClick={onToggleTheme}
        title={theme === "dark" ? "Switch to light theme" : "Switch to dark theme"}
        aria-label="Toggle color theme"
      >
        {theme === "dark" ? <IconSun size={15} /> : <IconMoon size={15} />}
      </button>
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

export function InboxSidebar(props: InboxSidebarProps) {
  const [query, setQuery] = useState("");
  const [creating, setCreating] = useState(false);
  const [createKind, setCreateKind] = useState<"tea" | "shell">("tea");
  const [createCwd, setCreateCwd] = useState("");
  const [createBusy, setCreateBusy] = useState(false);

  const filtered = useMemo(() => filterSessionsByQuery(props.sessions, query), [props.sessions, query]);
  const teaSessions = useMemo(() => filtered.filter((s) => s.teaBound), [filtered]);
  const terminalSessions = useMemo(() => filtered.filter((s) => !s.teaBound), [filtered]);

  const openCreator = (kind: "tea" | "shell") => {
    setCreateKind(kind);
    setCreateCwd(props.defaultCwd);
    setCreating(true);
  };

  const handleCreateSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!props.hostConnected || createBusy) return;
    setCreateBusy(true);
    try {
      await props.onCreateSession(createKind, createCwd.trim() || undefined);
      setCreating(false);
      props.onCloseMobile();
    } finally {
      setCreateBusy(false);
    }
  };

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
        <SidebarToolbar query={query} hostConnected={props.hostConnected} onQueryChange={setQuery} onOpenCreator={openCreator} />
        {creating && (
          <NewSessionDrawer
            kind={createKind}
            cwd={createCwd}
            busy={createBusy}
            hostConnected={props.hostConnected}
            onKindChange={setCreateKind}
            onCwdChange={setCreateCwd}
            onSubmit={handleCreateSubmit}
            onCancel={() => setCreating(false)}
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
            onOpenNewTea={() => openCreator("tea")}
          />
        </div>
        <SidebarFooter theme={props.theme} onToggleTheme={props.onToggleTheme} />
      </aside>
    </>
  );
}
