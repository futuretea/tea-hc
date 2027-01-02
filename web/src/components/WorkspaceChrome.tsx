import { useEffect, useState } from "react";
import type { HostStatus, PublicHostProfile, SessionItem } from "../transport/types";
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

function describeEmptyWorkspace(hostConnected: boolean, activeHost?: PublicHostProfile, activeStatus?: HostStatus) {
  if (hostConnected) {
    return {
      title: "Ready when you are",
      body: "Start a structured Tea agent session or open a raw Shell terminal on this host.",
      isRemote: false,
      isAuthFailed: false,
    };
  }
  const isRemote = Boolean(activeHost && !activeHost.isLocal);
  const isAuthFailed = activeStatus?.state === "auth_failed";
  if (isRemote && isAuthFailed) {
    return {
      title: `Re-pair ${activeHost!.name}`,
      body: `The pairing key for ${activeHost!.name} was rotated or rejected. Copy a fresh pairing URI on that host and pair again.`,
      isRemote: true,
      isAuthFailed: true,
    };
  }
  if (isRemote) {
    return {
      title: `${activeHost!.name} is offline`,
      body: `Ensure tea-hc daemon is running on ${activeHost!.name} (check with tea-hc daemon status), or retry connecting.`,
      isRemote: true,
      isAuthFailed: false,
    };
  }
  return {
    title: "Waiting for host",
    body: "Start tea-hc daemon on this machine, or pair and switch to another host in the sidebar.",
    isRemote: false,
    isAuthFailed: false,
  };
}

function EmptyWorkspaceActions({
  hostConnected,
  isRemote,
  isAuthFailed,
  busy,
  onStart,
  onRetryHost,
  onOpenPairModal,
  onOpenHostControl,
}: {
  hostConnected: boolean;
  isRemote: boolean;
  isAuthFailed: boolean;
  busy: boolean;
  onStart: (kind: "tea" | "shell") => void;
  onRetryHost?: () => void;
  onOpenPairModal: () => void;
  onOpenHostControl?: () => void;
}) {
  if (hostConnected) {
    return (
      <div className="empty-actions">
        <button type="button" className="btn-primary" disabled={busy} onClick={() => onStart("tea")}>
          <IconPlus size={14} />
          <span>New Tea Session</span>
        </button>
        <button type="button" className="btn-secondary" disabled={busy} onClick={() => onStart("shell")}>
          <IconTerminal size={14} />
          <span>New Shell</span>
        </button>
      </div>
    );
  }
  return (
    <div className="empty-actions">
      {!isRemote && onOpenHostControl && (
        <button type="button" className="btn-primary" onClick={onOpenHostControl}>
          <span>Configure This Machine</span>
        </button>
      )}
      {isRemote && !isAuthFailed && onRetryHost && (
        <button type="button" className="btn-primary" onClick={onRetryHost}>
          <span>Retry Connection</span>
        </button>
      )}
      <button type="button" className={isRemote && isAuthFailed ? "btn-primary" : "btn-secondary"} onClick={onOpenPairModal}>
        <IconPlus size={14} />
        <span>Pair Remote Host</span>
      </button>
    </div>
  );
}

export function EmptyWorkspace({
  hostConnected,
  activeHost,
  activeStatus,
  onCreateSession,
  onRetryHost,
  onOpenPairModal,
  onOpenHostControl,
}: {
  hostConnected: boolean;
  activeHost?: PublicHostProfile;
  activeStatus?: HostStatus;
  onCreateSession: (kind: "tea" | "shell") => Promise<void>;
  onRetryHost?: () => void;
  onOpenPairModal: () => void;
  onOpenHostControl?: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const copy = describeEmptyWorkspace(hostConnected, activeHost, activeStatus);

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
        <h2>{copy.title}</h2>
        <p>{copy.body}</p>
        {error && <p className="field-error" role="alert">{error}</p>}
        <EmptyWorkspaceActions
          hostConnected={hostConnected}
          isRemote={copy.isRemote}
          isAuthFailed={copy.isAuthFailed}
          busy={busy}
          onStart={startSession}
          onRetryHost={onRetryHost}
          onOpenPairModal={onOpenPairModal}
          onOpenHostControl={onOpenHostControl}
        />
      </div>
    </div>
  );
}
