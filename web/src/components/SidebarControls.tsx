import { useEffect, useState } from "react";
import type { HostStatus, LocalHostServiceSnapshot, PublicHostProfile } from "../transport/types";
import { IconClose, IconMoon, IconPlus, IconSearch, IconServer, IconSun, IconTea, IconTerminal, IconTrash } from "./Icons";

function HostRemoveConfirm({
  hostName,
  busy,
  onConfirm,
  onCancel,
}: {
  hostName: string;
  busy: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  return (
    <div className="host-remove-confirm" role="alert" data-testid="host-remove-confirm">
      <span>Remove {hostName}?</span>
      <div className="host-remove-actions">
        <button type="button" className="btn-danger btn-xs" disabled={busy} onClick={onConfirm}>
          {busy ? "Removing..." : "Confirm"}
        </button>
        <button type="button" className="btn-ghost btn-xs" disabled={busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  );
}

function HostStatusPill({ status }: { status?: HostStatus }) {
  const stateLabel = status?.state ?? "connecting";
  const transportBadge = status?.transport ? status.transport.toUpperCase() : "";
  return (
    <div className="host-status-row">
      <span className={`status-pill status-${stateLabel}`} data-testid="host-status-pill">
        <span className="status-dot" />
        <span>{stateLabel}</span>
        {status?.state === "connected" && transportBadge && (
          <span className="status-meta mono">{transportBadge} {status.rttMs}ms</span>
        )}
      </span>
    </div>
  );
}

function useHostRemoval(activeHost: PublicHostProfile | undefined, onRemoveHost: (hostId: string) => Promise<void>) {
  const [confirmRemove, setConfirmRemove] = useState(false);
  const [removeBusy, setRemoveBusy] = useState(false);
  const [removeError, setRemoveError] = useState("");
  const hostId = activeHost?.id ?? "";

  useEffect(() => {
    setConfirmRemove(false);
    setRemoveError("");
  }, [hostId]);

  const confirmDelete = async () => {
    if (!activeHost || removeBusy) return;
    setRemoveBusy(true);
    setRemoveError("");
    try {
      await onRemoveHost(activeHost.id);
      setConfirmRemove(false);
    } catch (err) {
      setRemoveError(err instanceof Error ? err.message : String(err));
    } finally {
      setRemoveBusy(false);
    }
  };

  return { confirmRemove, setConfirmRemove, removeBusy, removeError, confirmDelete };
}

export function SidebarHostSection({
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
  const removal = useHostRemoval(activeHost, onRemoveHost);

  return (
    <div className="sidebar-host-section">
      <div className="host-picker-row">
        <div className="host-select-wrap">
          <IconServer size={14} className="host-select-icon" />
          <label className="sr-only" htmlFor="host-select">Select host</label>
          <select id="host-select" className="host-select" value={activeHostId} onChange={(e) => onSelectHost(e.target.value)}>
            {hosts.length === 0 && <option value="">No hosts paired</option>}
            {hosts.map((h) => (
              <option key={h.id} value={h.id}>{h.name}</option>
            ))}
          </select>
        </div>
        <button type="button" className="icon-btn" title="Pair remote host" aria-label="Pair remote host" onClick={onOpenPairModal}>
          <IconPlus size={15} />
        </button>
        {activeHost && !activeHost.isLocal && (
          <button
            type="button"
            className="icon-btn icon-btn-danger"
            title={`Remove ${activeHost.name}`}
            aria-label="Remove host"
            onClick={() => removal.setConfirmRemove((c) => !c)}
          >
            <IconTrash size={14} />
          </button>
        )}
      </div>

      {removal.confirmRemove && activeHost && (
        <HostRemoveConfirm
          hostName={activeHost.name}
          busy={removal.removeBusy}
          onConfirm={() => void removal.confirmDelete()}
          onCancel={() => removal.setConfirmRemove(false)}
        />
      )}
      {removal.removeError && <p className="field-error" role="alert">{removal.removeError}</p>}
      <HostStatusPill status={status} />
    </div>
  );
}

export function NewSessionDrawer({
  kind,
  cwd,
  busy,
  error,
  hostConnected,
  onKindChange,
  onCwdChange,
  onSubmit,
  onCancel,
}: {
  kind: "tea" | "shell";
  cwd: string;
  busy: boolean;
  error: string;
  hostConnected: boolean;
  onKindChange: (kind: "tea" | "shell") => void;
  onCwdChange: (cwd: string) => void;
  onSubmit: (e: React.FormEvent) => void;
  onCancel: () => void;
}) {
  return (
    <form className="new-session-drawer" onSubmit={onSubmit} onKeyDown={(e) => { if (e.key === "Escape") onCancel(); }}>
      <div className="new-session-head">
        <div className="segmented-mini" role="group" aria-label="Session type">
          <button type="button" className={kind === "tea" ? "active" : ""} onClick={() => onKindChange("tea")}>Tea</button>
          <button type="button" className={kind === "shell" ? "active" : ""} onClick={() => onKindChange("shell")}>Shell</button>
        </div>
        <button type="button" className="icon-btn" aria-label="Cancel new session" onClick={onCancel}>
          <IconClose size={13} />
        </button>
      </div>
      <label className="sr-only" htmlFor="new-session-cwd">Working directory</label>
      <input
        id="new-session-cwd"
        className="text-input mono drawer-input"
        placeholder="Working directory (host default)"
        value={cwd}
        onChange={(e) => onCwdChange(e.target.value)}
        autoFocus
      />
      {error && <p className="field-error" role="alert">{error}</p>}
      <div className="drawer-actions">
        <button type="submit" className="btn-primary btn-xs" disabled={busy || !hostConnected}>
          {busy ? "Starting..." : `Start ${kind === "tea" ? "Tea" : "Shell"}`}
        </button>
      </div>
    </form>
  );
}

export function SidebarToolbar({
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
        <button type="button" className="btn-subtle btn-xs" disabled={!hostConnected} onClick={() => onOpenCreator("tea")} title="New Tea session">
          <IconPlus size={12} />
          <span>Tea</span>
        </button>
        <button type="button" className="btn-subtle btn-xs" disabled={!hostConnected} onClick={() => onOpenCreator("shell")} title="New Shell terminal">
          <IconTerminal size={12} />
          <span>Shell</span>
        </button>
      </div>
    </div>
  );
}

function describeLocalHostStrip(snapshot: LocalHostServiceSnapshot | null) {
  const s = snapshot?.service;
  if (!s) return { dot: "is-idle", sub: "Checking host...", action: "Manage" };
  if (!s.installed) return { dot: "is-idle", sub: "Host Not Set Up", action: "Set Up" };
  if (!s.running) return { dot: "is-stopped", sub: "Host Stopped", action: "Manage" };
  const mode = s.relayUrl ? "Relay" : "Local";
  const clients = snapshot.hostInfo?.activeClients;
  const suffix = typeof clients === "number" ? ` · ${clients} client${clients === 1 ? "" : "s"}` : "";
  return { dot: "is-online", sub: `Host Online · ${mode}${suffix}`, action: "Manage" };
}

export function LocalHostStatusStrip({
  snapshot,
  onOpenHostControl,
}: {
  snapshot: LocalHostServiceSnapshot | null;
  onOpenHostControl: () => void;
}) {
  const info = describeLocalHostStrip(snapshot);
  return (
    <div className="local-host-strip" data-testid="local-host-strip">
      <div className="local-host-strip-meta">
        <span className={`local-host-dot ${info.dot}`} />
        <div className="local-host-strip-text">
          <div className="local-host-strip-title">Local Daemon</div>
          <div className="local-host-strip-sub">{info.sub}</div>
        </div>
      </div>
      <button type="button" className="btn-subtle btn-xs" onClick={onOpenHostControl} data-testid="manage-host-btn">
        {info.action}
      </button>
    </div>
  );
}

export function SidebarFooter({ theme, onToggleTheme }: { theme: "dark" | "light"; onToggleTheme: () => void }) {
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
