import { useCallback, useEffect, useMemo, useReducer, useState } from "react";
import { ChatView } from "./components/ChatView";
import { HostBar } from "./components/HostBar";
import { InboxSidebar } from "./components/InboxSidebar";
import { TerminalView } from "./components/TerminalView";
import { appReducer, chatKey, emptyChatState, initialAppState } from "./state/reducer";
import { createDefaultTransport } from "./transport/mygo";
import type {
  ModelInfo,
  PublicHostProfile,
  SessionItem,
  TeaHcTransport,
  TranscriptPage,
} from "./transport/types";

interface AppProps {
  transport?: TeaHcTransport;
}

export function App({ transport: injectedTransport }: AppProps) {
  const transport = useMemo(() => injectedTransport ?? createDefaultTransport(), [injectedTransport]);
  const [state, dispatch] = useReducer(appReducer, initialAppState);
  const [hosts, setHosts] = useState<PublicHostProfile[]>([]);
  const [activeHostId, setActiveHostId] = useState("");
  const [activeSessionId, setActiveSessionId] = useState("");
  const [viewMode, setViewMode] = useState<"chat" | "screen">("chat");
  const [modelsBySession, setModelsBySession] = useState<Record<string, ModelInfo[]>>({});
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [theme, setTheme] = useState<"dark" | "light">(() => {
    if (typeof window !== "undefined" && window.matchMedia?.("(prefers-color-scheme: light)").matches) {
      return "light";
    }
    return "dark";
  });

  useEffect(() => {
    document.documentElement.dataset.theme = theme;
  }, [theme]);

  const loadHostData = useCallback(
    async (hostId: string) => {
      try {
        const status = await transport.getHostStatus(hostId);
        dispatch({ type: "set_status", status });
        if (status.state === "connected") {
          const res = await transport.request<{ sessions?: SessionItem[] }>(hostId, "sessions.list");
          dispatch({ type: "set_sessions", hostId, sessions: res?.sessions ?? [] });
        }
      } catch {
        // Status banner reflects offline/reconnecting state
      }
    },
    [transport],
  );

  // Initial host list + global event subscription
  useEffect(() => {
    let active = true;
    void transport.listHosts().then((list) => {
      if (!active) return;
      setHosts(list);
      const firstId = list[0]?.id ?? "";
      setActiveHostId((cur) => cur || firstId);
      for (const h of list) {
        void loadHostData(h.id);
      }
    });

    const unsub = transport.subscribeEvents((ev) => {
      dispatch({ type: "host_event", ev });
    });
    return () => {
      active = false;
      unsub();
    };
  }, [transport, loadHostData]);

  const sessions = state.sessionsByHost[activeHostId] ?? [];
  const activeStatus = state.statusByHost[activeHostId];
  const hostConnected = activeStatus?.state === "connected";

  const activeSession = useMemo(() => {
    if (sessions.length === 0) return undefined;
    return sessions.find((s) => s.id === activeSessionId) ?? sessions[0];
  }, [sessions, activeSessionId]);

  const effectiveSessionId = activeSession?.id ?? "";
  const effectiveViewMode = activeSession && !activeSession.teaBound ? "screen" : viewMode;

  // Load branch history + available models whenever active Tea session or its leafId changes
  const activeLeafId = activeSession?.leafId ?? "";
  useEffect(() => {
    if (!activeHostId || !activeSession?.teaBound || !hostConnected) return;
    let cancelled = false;
    void transport
      .request<TranscriptPage>(activeHostId, "session.history", {
        sessionId: activeSession.id,
        limit: 50,
      })
      .then((page) => {
        if (cancelled || !page) return;
        dispatch({
          type: "set_history",
          hostId: activeHostId,
          sessionId: activeSession.id,
          entries: page.entries ?? [],
          hasMore: Boolean(page.hasMore),
          nextCursor: page.nextCursor,
          leafId: page.leafId,
        });
      })
      .catch(() => {});

    void transport
      .request<{ models?: ModelInfo[] }>(activeHostId, "session.models", {
        sessionId: activeSession.id,
      })
      .then((res) => {
        if (cancelled || !res?.models) return;
        setModelsBySession((prev) => ({
          ...prev,
          [chatKey(activeHostId, activeSession.id)]: res.models!,
        }));
      })
      .catch(() => {});

    return () => {
      cancelled = true;
    };
  }, [transport, activeHostId, activeSession?.id, activeSession?.teaBound, activeLeafId, hostConnected]);

  const activeChat =
    activeHostId && effectiveSessionId
      ? state.chatByKey[chatKey(activeHostId, effectiveSessionId)] ?? emptyChatState()
      : emptyChatState();

  const handleAddHost = async (name: string, uri: string) => {
    const created = await transport.addHostByURI(name, uri);
    setHosts((prev) => [...prev, created]);
    setActiveHostId(created.id);
    setActiveSessionId("");
    await loadHostData(created.id);
  };

  const handleRemoveHost = async (hostId: string) => {
    await transport.removeHost(hostId);
    setHosts((prev) => {
      const next = prev.filter((h) => h.id !== hostId);
      if (activeHostId === hostId) {
        setActiveHostId(next[0]?.id ?? "");
        setActiveSessionId("");
      }
      return next;
    });
  };

  const handleCreateSession = async (kind: "tea" | "shell") => {
    if (!activeHostId) return;
    const res = await transport.request<{ session?: SessionItem }>(activeHostId, "session.create", {
      kind,
    });
    if (res?.session) {
      setActiveSessionId(res.session.id);
      setViewMode(kind === "tea" ? "chat" : "screen");
    }
  };

  const handleLoadMore = async () => {
    if (!activeHostId || !effectiveSessionId || !activeChat.nextCursor) return;
    const page = await transport.request<TranscriptPage>(activeHostId, "session.history", {
      sessionId: effectiveSessionId,
      beforeCursor: activeChat.nextCursor,
      limit: 50,
    });
    dispatch({
      type: "set_history",
      hostId: activeHostId,
      sessionId: effectiveSessionId,
      entries: page?.entries ?? [],
      hasMore: Boolean(page?.hasMore),
      nextCursor: page?.nextCursor,
      leafId: page?.leafId,
      prepend: true,
    });
  };

  const handleSendPrompt = async (text: string, deliverAs?: "steer" | "followUp") => {
    if (!activeHostId || !effectiveSessionId) return;
    dispatch({ type: "append_local_user", hostId: activeHostId, sessionId: effectiveSessionId, text });
    await transport.request(activeHostId, "session.prompt", {
      sessionId: effectiveSessionId,
      text,
      ...(deliverAs ? { deliverAs } : {}),
    });
  };

  const handleRespondInteraction = async (requestId: string, response: unknown) => {
    if (!activeHostId || !effectiveSessionId) return;
    await transport.request(activeHostId, "interaction.respond", {
      sessionId: effectiveSessionId,
      requestId,
      response,
    });
  };

  return (
    <div className="app-shell">
      <HostBar
        hosts={hosts}
        activeHostId={activeHostId}
        status={activeStatus}
        theme={theme}
        onSelectHost={(id) => {
          setActiveHostId(id);
          setActiveSessionId("");
          void loadHostData(id);
        }}
        onAddHost={handleAddHost}
        onRemoveHost={handleRemoveHost}
        onToggleTheme={() => setTheme((t) => (t === "dark" ? "light" : "dark"))}
        onToggleSidebar={() => setSidebarOpen((o) => !o)}
      />

      <div className="workspace-body">
        <InboxSidebar
          sessions={sessions}
          activeSessionId={effectiveSessionId}
          open={sidebarOpen}
          hostConnected={hostConnected}
          onSelectSession={(sid) => {
            setActiveSessionId(sid);
            const target = sessions.find((s) => s.id === sid);
            if (target) setViewMode(target.teaBound ? "chat" : "screen");
            setSidebarOpen(false);
          }}
          onCreateSession={handleCreateSession}
        />

        <main className="main-panel">
          {!activeSession ? (
            <div className="empty-workspace">
              <h2>{hostConnected ? "Select or create a session" : "Waiting for host"}</h2>
              <p>
                {hostConnected
                  ? "Use + Tea in the inbox to start a structured Tea session, or + Shell for a raw terminal."
                  : "Start tea-hc daemon on the host machine or switch to another host above."}
              </p>
            </div>
          ) : (
            <>
              <div className="session-tabs">
                <div className="session-heading">
                  <strong>{activeSession.title}</strong>
                  <span className={`dot dot-${activeSession.status}`} />
                  <span className="status-text">{activeSession.status}</span>
                </div>
                <div className="tab-group" role="tablist" aria-label="Session view mode">
                  {activeSession.teaBound && (
                    <button
                      type="button"
                      role="tab"
                      aria-selected={effectiveViewMode === "chat"}
                      className={`tab-btn ${effectiveViewMode === "chat" ? "active" : ""}`}
                      onClick={() => setViewMode("chat")}
                    >
                      Chat
                    </button>
                  )}
                  {activeSession.hasPty && (
                    <button
                      type="button"
                      role="tab"
                      aria-selected={effectiveViewMode === "screen"}
                      className={`tab-btn ${effectiveViewMode === "screen" ? "active" : ""}`}
                      onClick={() => setViewMode("screen")}
                    >
                      Screen
                    </button>
                  )}
                </div>
              </div>

              {effectiveViewMode === "chat" && activeSession.teaBound ? (
                <ChatView
                  session={activeSession}
                  chat={activeChat}
                  models={modelsBySession[chatKey(activeHostId, activeSession.id)] ?? []}
                  disabled={!hostConnected}
                  onLoadMore={handleLoadMore}
                  onSendPrompt={handleSendPrompt}
                  onAbort={() =>
                    transport.request(activeHostId, "session.abort", { sessionId: activeSession.id }).then(() => {})
                  }
                  onSelectModel={(provider, modelId) =>
                    transport
                      .request(activeHostId, "session.set_model", {
                        sessionId: activeSession.id,
                        provider,
                        modelId,
                      })
                      .then(() => {})
                  }
                  onSelectThinking={(level) =>
                    transport
                      .request(activeHostId, "session.set_thinking", {
                        sessionId: activeSession.id,
                        level,
                      })
                      .then(() => {})
                  }
                  onRespondInteraction={handleRespondInteraction}
                />
              ) : (
                <TerminalView
                  transport={transport}
                  hostId={activeHostId}
                  sessionId={activeSession.id}
                  theme={theme}
                />
              )}
            </>
          )}
        </main>
      </div>
    </div>
  );
}
