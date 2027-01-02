import { useEffect, useState } from "react";
import type { HostStatus, SessionItem } from "../transport/types";
import { IconAlert, IconChat, IconFolder, IconMenu, IconPlus, IconTea, IconTerminal, IconTrash } from "./Icons";

export function ConnectionBanner({ status }: { status?: HostStatus }) {
  if (!status) return null;
  if (status.state !== "offline" && status.state !== "auth_failed" && status.state !== "reconnecting") {
    return null;
  }
  const message =
    status.state === "auth_failed"
      ? "Pairing code mismatch or rotated. Re-pair this host using tea-hc pair."
      : status.state === "offline"
        ? `Host offline${status.lastError ? ` (${status.lastError})` : ""}. Waiting for host daemon to reconnect.`
        : "Reconnecting to host...";

  return (
    <div className={`connection-banner banner-${status.state}`} role="status" data-testid="connection-banner">
      <IconAlert size={14} />
      <span>{message}</span>
    </div>
  );
}

function HeaderViewTabs({
  effectiveViewMode,
  onChangeViewMode,
}: {
  effectiveViewMode: "chat" | "screen";
  onChangeViewMode: (mode: "chat" | "screen") => void;
}) {
  return (
    <div className="segmented-tabs" role="tablist" aria-label="Session view mode">
      <button
        type="button"
        role="tab"
        aria-selected={effectiveViewMode === "chat"}
        className={`seg-tab ${effectiveViewMode === "chat" ? "active" : ""}`}
        onClick={() => onChangeViewMode("chat")}
      >
        <IconChat size={13} />
        <span>Chat</span>
      </button>
      <button
        type="button"
        role="tab"
        aria-selected={effectiveViewMode === "screen"}
        className={`seg-tab ${effectiveViewMode === "screen" ? "active" : ""}`}
        onClick={() => onChangeViewMode("screen")}
      >
        <IconTerminal size={13} />
        <span>Screen</span>
      </button>
    </div>
  );
}

function ActiveSessionTitle({ activeSession, hostName }: { activeSession?: SessionItem; hostName: string }) {
  if (!activeSession) {
    return <span className="workspace-title-muted">{hostName || "tea-hc"}</span>;
  }
  return (
    <>
      <span className={`header-kind-icon ${activeSession.teaBound ? "is-tea" : "is-term"}`}>
        {activeSession.teaBound ? <IconTea size={15} /> : <IconTerminal size={15} />}
      </span>
      <h1 className="workspace-title" title={activeSession.title}>
        {activeSession.title}
      </h1>
      <span className={`session-status-badge status-badge-${activeSession.status}`}>
        {activeSession.status}
      </span>
      {activeSession.cwd && (
        <span className="cwd-chip mono" title={activeSession.cwd}>
          <IconFolder size={12} />
          <span>{activeSession.cwd}</span>
        </span>
      )}
    </>
  );
}

function HeaderKillButton({
  sessionId,
  onKillSession,
}: {
  sessionId: string;
  onKillSession: (sessionId: string) => Promise<void>;
}) {
  const [confirming, setConfirming] = useState(false);
  useEffect(() => { setConfirming(false); }, [sessionId]);

  if (confirming) {
    return (
      <span className="header-kill-confirm" data-testid="header-kill-confirm">
        <button type="button" className="btn-danger btn-xs" onClick={() => { setConfirming(false); void onKillSession(sessionId); }}>
          Confirm Close
        </button>
        <button type="button" className="btn-ghost btn-xs" onClick={() => setConfirming(false)}>
          Cancel
        </button>
      </span>
    );
  }
  return (
    <button
      type="button"
      className="icon-btn icon-btn-danger"
      title="Close terminal"
      aria-label="Close active session"
      onClick={() => setConfirming(true)}
    >
      <IconTrash size={14} />
    </button>
  );
}

export function WorkspaceHeader({
  hostName,
  activeSession,
  effectiveViewMode,
  onToggleSidebar,
  onChangeViewMode,
  onKillSession,
}: {
  hostName: string;
  activeSession?: SessionItem;
  effectiveViewMode: "chat" | "screen";
  onToggleSidebar: () => void;
  onChangeViewMode: (mode: "chat" | "screen") => void;
  onKillSession: (sessionId: string) => Promise<void>;
}) {
  return (
    <header className="workspace-header">
      <div className="workspace-header-left">
        <button
          type="button"
          className="icon-btn mobile-menu-btn"
          onClick={onToggleSidebar}
          aria-label="Toggle sessions sidebar"
        >
          <IconMenu size={16} />
        </button>
        <ActiveSessionTitle activeSession={activeSession} hostName={hostName} />
      </div>

      <div className="workspace-header-right">
        {activeSession?.teaBound && activeSession.hasPty && (
          <HeaderViewTabs effectiveViewMode={effectiveViewMode} onChangeViewMode={onChangeViewMode} />
        )}
        {activeSession?.id.startsWith("hc:") && (
          <HeaderKillButton sessionId={activeSession.id} onKillSession={onKillSession} />
        )}
      </div>
    </header>
  );
}

function EmptyWorkspaceActions({
  hostConnected,
  busy,
  onStart,
  onOpenPairModal,
  onOpenHostControl,
}: {
  hostConnected: boolean;
  busy: boolean;
  onStart: (kind: "tea" | "shell") => void;
  onOpenPairModal: () => void;
  onOpenHostControl?: () => void;
}) {
  return (
    <div className="empty-actions">
      {hostConnected ? (
        <>
          <button type="button" className="btn-primary" disabled={busy} onClick={() => onStart("tea")}>
            <IconPlus size={14} />
            <span>New Tea Session</span>
          </button>
          <button type="button" className="btn-secondary" disabled={busy} onClick={() => onStart("shell")}>
            <IconTerminal size={14} />
            <span>New Shell</span>
          </button>
        </>
      ) : (
        <>
          {onOpenHostControl && (
            <button type="button" className="btn-primary" onClick={onOpenHostControl}>
              <span>Configure This Machine</span>
            </button>
          )}
          <button type="button" className="btn-secondary" onClick={onOpenPairModal}>
            <IconPlus size={14} />
            <span>Pair Remote Host</span>
          </button>
        </>
      )}
    </div>
  );
}

export function EmptyWorkspace({
  hostConnected,
  onCreateSession,
  onOpenPairModal,
  onOpenHostControl,
}: {
  hostConnected: boolean;
  onCreateSession: (kind: "tea" | "shell") => Promise<void>;
  onOpenPairModal: () => void;
  onOpenHostControl?: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const startSession = (kind: "tea" | "shell") => {
    if (busy) return;
    setBusy(true);
    setError("");
    void onCreateSession(kind)
      .catch((err) => setError(err instanceof Error ? err.message : String(err)))
      .finally(() => setBusy(false));
  };

  return (
    <div className="empty-workspace">
      <div className="empty-workspace-inner">
        <div className="empty-icon-wrap">
          <IconTea size={24} />
        </div>
        <h2>{hostConnected ? "Ready when you are" : "Waiting for host"}</h2>
        <p>
          {hostConnected
            ? "Start a structured Tea agent session or open a raw Shell terminal on this host."
            : "Start tea-hc daemon on the host machine, or pair and switch to another host in the sidebar."}
        </p>
        {error && <p className="field-error" role="alert">{error}</p>}
        <EmptyWorkspaceActions
          hostConnected={hostConnected}
          busy={busy}
          onStart={startSession}
          onOpenPairModal={onOpenPairModal}
          onOpenHostControl={onOpenHostControl}
        />
      </div>
    </div>
  );
}
