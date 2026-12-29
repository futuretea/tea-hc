import type { SessionItem } from "../transport/types";

interface InboxSidebarProps {
  sessions: SessionItem[];
  activeSessionId: string;
  open: boolean;
  hostConnected: boolean;
  onSelectSession: (sessionId: string) => void;
  onCreateSession: (kind: "tea" | "shell") => Promise<void>;
}

export function InboxSidebar({
  sessions,
  activeSessionId,
  open,
  hostConnected,
  onSelectSession,
  onCreateSession,
}: InboxSidebarProps) {
  return (
    <aside className={`inbox-sidebar ${open ? "open" : ""}`} aria-label="Sessions">
      <div className="sidebar-header">
        <span className="sidebar-title">Inbox ({sessions.length})</span>
        <div className="sidebar-actions">
          <button
            type="button"
            className="btn-primary btn-xs"
            disabled={!hostConnected}
            onClick={() => void onCreateSession("tea")}
          >
            + Tea
          </button>
          <button
            type="button"
            className="btn-secondary btn-xs"
            disabled={!hostConnected}
            onClick={() => void onCreateSession("shell")}
          >
            + Shell
          </button>
        </div>
      </div>

      {sessions.length === 0 ? (
        <div className="empty-state">
          <p>{hostConnected ? "No active sessions on this host." : "Host disconnected."}</p>
        </div>
      ) : (
        <ul className="session-list" role="listbox" aria-label="Active sessions">
          {sessions.map((s) => {
            const pendingCount = s.pendingInteractions?.length ?? 0;
            const active = s.id === activeSessionId;
            return (
              <li key={s.id}>
                <button
                  type="button"
                  role="option"
                  aria-selected={active}
                  className={`session-row ${active ? "active" : ""}`}
                  onClick={() => onSelectSession(s.id)}
                >
                  <div className="session-row-top">
                    <span className={`kind-badge kind-${s.kind}`}>
                      {s.teaBound ? "TEA" : "TERM"}
                    </span>
                    <span className="session-name" title={s.title}>
                      {s.title}
                    </span>
                    {pendingCount > 0 && (
                      <span className="blocked-badge" title="Action required">
                        {pendingCount}
                      </span>
                    )}
                  </div>
                  <div className="session-row-meta">
                    <span className={`dot dot-${s.status}`} />
                    <span className="mono">{s.hcTerminalId ?? s.id}</span>
                    <span className="session-cwd" title={s.cwd}>
                      {s.cwd}
                    </span>
                  </div>
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </aside>
  );
}
