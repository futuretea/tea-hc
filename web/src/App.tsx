import { useCallback, useEffect, useMemo, useReducer, useState } from "react";
import { ChatView } from "./components/ChatView";
import { InboxSidebar } from "./components/InboxSidebar";
import { PairHostModal } from "./components/PairHostModal";
import { TerminalView } from "./components/TerminalView";
import { ConnectionBanner, EmptyWorkspace, WorkspaceHeader } from "./components/WorkspaceChrome";
import {
  type AppAction,
  type SessionChatState,
  appReducer,
  chatKey,
  emptyChatState,
  initialAppState,
} from "./state/reducer";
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

function getInitialTheme(): "dark" | "light" {
  if (typeof window !== "undefined" && window.matchMedia?.("(prefers-color-scheme: light)").matches) {
    return "light";
  }
  return "dark";
}

function useSessionSync(
  transport: TeaHcTransport,
  activeHostId: string,
  activeSession: SessionItem | undefined,
  hostConnected: boolean,
  dispatch: React.Dispatch<AppAction>,
  setModelsBySession: React.Dispatch<React.SetStateAction<Record<string, ModelInfo[]>>>,
) {
  const sessionId = activeSession?.id ?? "";
  const teaBound = Boolean(activeSession?.teaBound);
  const leafId = activeSession?.leafId ?? "";

  useEffect(() => {
    if (!activeHostId || !teaBound || !hostConnected || !sessionId) return;
    let cancelled = false;
    void transport
      .request<TranscriptPage>(activeHostId, "session.history", { sessionId, limit: 50 })
      .then((page) => {
        if (cancelled || !page) return;
        dispatch({
          type: "set_history",
          hostId: activeHostId,
          sessionId,
          entries: page.entries ?? [],
          hasMore: Boolean(page.hasMore),
          nextCursor: page.nextCursor,
          leafId: page.leafId,
        });
      })
      .catch(() => undefined);

    void transport
      .request<{ models?: ModelInfo[] }>(activeHostId, "session.models", { sessionId })
      .then((res) => {
        if (cancelled || !res?.models) return;
        setModelsBySession((prev) => ({ ...prev, [chatKey(activeHostId, sessionId)]: res.models! }));
      })
      .catch(() => undefined);

    return () => {
      cancelled = true;
    };
  }, [transport, activeHostId, sessionId, teaBound, leafId, hostConnected, dispatch, setModelsBySession]);
}

function useHostBootstrap(
  transport: TeaHcTransport,
  dispatch: React.Dispatch<AppAction>,
  setHosts: React.Dispatch<React.SetStateAction<PublicHostProfile[]>>,
  setActiveHostId: React.Dispatch<React.SetStateAction<string>>,
) {
  const loadHostData = useCallback(
    async (hostId: string) => {
      try {
        const status = await transport.getHostStatus(hostId);
        dispatch({ type: "set_status", status });
        if (status.state === "connected") {
          const res = await transport.request<{ sessions?: SessionItem[] }>(hostId, "sessions.list");
          dispatch({ type: "set_sessions", hostId, sessions: res?.sessions ?? [] });
        }
      } catch (err) {
        dispatch({
          type: "set_status",
          status: {
            hostId,
            state: "offline",
            transport: "",
            rttMs: 0,
            lastError: err instanceof Error ? err.message : String(err),
          },
        });
      }
    },
    [transport, dispatch],
  );

  useEffect(() => {
    let active = true;
    void transport.listHosts().then((list) => {
      if (!active) return;
      setHosts(list);
      setActiveHostId((cur) => cur || list[0]?.id || "");
      for (const h of list) void loadHostData(h.id);
    });
    const unsub = transport.subscribeEvents((ev) => dispatch({ type: "host_event", ev }));
    return () => {
      active = false;
      unsub();
    };
  }, [transport, loadHostData, dispatch, setHosts, setActiveHostId]);

  return loadHostData;
}

function ActiveSessionPane({
  transport,
  hostId,
  hostConnected,
  session,
  chat,
  models,
  viewMode,
  theme,
  dispatch,
  onCreateSession,
  onOpenPairModal,
  onLoadMore,
}: {
  transport: TeaHcTransport;
  hostId: string;
  hostConnected: boolean;
  session?: SessionItem;
  chat: SessionChatState;
  models: ModelInfo[];
  viewMode: "chat" | "screen";
  theme: "dark" | "light";
  dispatch: React.Dispatch<AppAction>;
  onCreateSession: (kind: "tea" | "shell") => Promise<void>;
  onOpenPairModal: () => void;
  onLoadMore: () => Promise<void>;
}) {
  if (!session) {
    return (
      <EmptyWorkspace
        hostConnected={hostConnected}
        onCreateSession={onCreateSession}
        onOpenPairModal={onOpenPairModal}
      />
    );
  }
  if (viewMode !== "chat" || !session.teaBound) {
    return <TerminalView transport={transport} hostId={hostId} sessionId={session.id} theme={theme} />;
  }
  return (
    <ChatView
      session={session}
      chat={chat}
      models={models}
      disabled={!hostConnected}
      onLoadMore={onLoadMore}
      onSendPrompt={async (text, deliverAs) => {
        dispatch({ type: "append_local_user", hostId, sessionId: session.id, text });
        await transport.request(hostId, "session.prompt", {
          sessionId: session.id,
          text,
          ...(deliverAs ? { deliverAs } : {}),
        });
      }}
      onAbort={() => transport.request(hostId, "session.abort", { sessionId: session.id }).then(() => undefined)}
      onSelectModel={(provider, modelId) =>
        transport.request(hostId, "session.set_model", { sessionId: session.id, provider, modelId }).then(() => undefined)
      }
      onSelectThinking={(level) =>
        transport.request(hostId, "session.set_thinking", { sessionId: session.id, level }).then(() => undefined)
      }
      onRespondInteraction={async (requestId, response) => {
        await transport.request(hostId, "interaction.respond", { sessionId: session.id, requestId, response });
      }}
    />
  );
}

function useSessionActions(
  transport: TeaHcTransport,
  activeHostId: string,
  effectiveSessionId: string,
  nextCursor: string | undefined,
  dispatch: React.Dispatch<AppAction>,
  setActiveSessionId: React.Dispatch<React.SetStateAction<string>>,
  setViewMode: React.Dispatch<React.SetStateAction<"chat" | "screen">>,
) {
  const createSession = async (kind: "tea" | "shell", cwd?: string) => {
    if (!activeHostId) return;
    const res = await transport.request<{ session?: SessionItem }>(activeHostId, "session.create", {
      kind,
      ...(cwd ? { cwd } : {}),
    });
    if (res?.session) {
      setActiveSessionId(res.session.id);
      setViewMode(kind === "tea" ? "chat" : "screen");
    }
  };

  const killSession = async (sessionId: string) => {
    if (!activeHostId) return;
    await transport.request(activeHostId, "session.kill", { sessionId }).catch(() => undefined);
    if (effectiveSessionId === sessionId) setActiveSessionId("");
  };

  const loadMore = async () => {
    if (!activeHostId || !effectiveSessionId || !nextCursor) return;
    const page = await transport.request<TranscriptPage>(activeHostId, "session.history", {
      sessionId: effectiveSessionId,
      beforeCursor: nextCursor,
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

  return { createSession, killSession, loadMore };
}

function useHostActions(
  transport: TeaHcTransport,
  activeHostId: string,
  loadHostData: (hostId: string) => Promise<void>,
  setHosts: React.Dispatch<React.SetStateAction<PublicHostProfile[]>>,
  setActiveHostId: React.Dispatch<React.SetStateAction<string>>,
  setActiveSessionId: React.Dispatch<React.SetStateAction<string>>,
) {
  const selectHost = (id: string) => {
    setActiveHostId(id);
    setActiveSessionId("");
    void loadHostData(id);
  };

  const addHost = async (name: string, uri: string) => {
    const created = await transport.addHostByURI(name, uri);
    setHosts((prev) => [...prev, created]);
    setActiveHostId(created.id);
    setActiveSessionId("");
    await loadHostData(created.id);
  };

  const removeHost = async (hostId: string) => {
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

  return { selectHost, addHost, removeHost };
}

function useWorkbenchController(transport: TeaHcTransport) {
  const [state, dispatch] = useReducer(appReducer, initialAppState);
  const [hosts, setHosts] = useState<PublicHostProfile[]>([]);
  const [activeHostId, setActiveHostId] = useState("");
  const [activeSessionId, setActiveSessionId] = useState("");
  const [viewMode, setViewMode] = useState<"chat" | "screen">("chat");
  const [modelsBySession, setModelsBySession] = useState<Record<string, ModelInfo[]>>({});

  const loadHostData = useHostBootstrap(transport, dispatch, setHosts, setActiveHostId);
  const sessions = state.sessionsByHost[activeHostId] ?? [];
  const activeStatus = state.statusByHost[activeHostId];
  const hostConnected = activeStatus?.state === "connected";
  const activeSession = useMemo(
    () => (sessions.length === 0 ? undefined : sessions.find((s) => s.id === activeSessionId) ?? sessions[0]),
    [sessions, activeSessionId],
  );
  const effectiveSessionId = activeSession?.id ?? "";
  const effectiveViewMode = activeSession && !activeSession.teaBound ? "screen" : viewMode;
  const activeChat =
    activeHostId && effectiveSessionId
      ? state.chatByKey[chatKey(activeHostId, effectiveSessionId)] ?? emptyChatState()
      : emptyChatState();

  useSessionSync(transport, activeHostId, activeSession, hostConnected, dispatch, setModelsBySession);
  const hostActions = useHostActions(transport, activeHostId, loadHostData, setHosts, setActiveHostId, setActiveSessionId);
  const sessionActions = useSessionActions(
    transport,
    activeHostId,
    effectiveSessionId,
    activeChat.nextCursor,
    dispatch,
    setActiveSessionId,
    setViewMode,
  );

  const selectSession = (sid: string) => {
    setActiveSessionId(sid);
    const target = sessions.find((s) => s.id === sid);
    if (target) setViewMode(target.teaBound ? "chat" : "screen");
  };

  return {
    hosts,
    activeHostId,
    activeHostName: hosts.find((h) => h.id === activeHostId)?.name ?? "",
    activeStatus,
    hostConnected,
    sessions,
    activeSession,
    effectiveSessionId,
    effectiveViewMode,
    activeChat,
    models: activeSession ? modelsBySession[chatKey(activeHostId, activeSession.id)] ?? [] : [],
    dispatch,
    setViewMode,
    selectSession,
    ...hostActions,
    ...sessionActions,
  };
}

export function App({ transport: injectedTransport }: AppProps) {
  const transport = useMemo(() => injectedTransport ?? createDefaultTransport(), [injectedTransport]);
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [pairOpen, setPairOpen] = useState(false);
  const [theme, setTheme] = useState<"dark" | "light">(getInitialTheme);
  const wb = useWorkbenchController(transport);

  useEffect(() => {
    document.documentElement.dataset.theme = theme;
  }, [theme]);

  return (
    <div className="workbench-shell">
      <InboxSidebar
        hosts={wb.hosts}
        activeHostId={wb.activeHostId}
        status={wb.activeStatus}
        sessions={wb.sessions}
        activeSessionId={wb.effectiveSessionId}
        defaultCwd={wb.activeSession?.cwd ?? ""}
        open={sidebarOpen}
        hostConnected={wb.hostConnected}
        theme={theme}
        onSelectHost={wb.selectHost}
        onOpenPairModal={() => setPairOpen(true)}
        onRemoveHost={wb.removeHost}
        onSelectSession={(sid) => {
          wb.selectSession(sid);
          setSidebarOpen(false);
        }}
        onCreateSession={wb.createSession}
        onKillSession={wb.killSession}
        onToggleTheme={() => setTheme((t) => (t === "dark" ? "light" : "dark"))}
        onCloseMobile={() => setSidebarOpen(false)}
      />

      <main className="main-panel">
        <ConnectionBanner status={wb.activeStatus} />
        <WorkspaceHeader
          hostName={wb.activeHostName}
          activeSession={wb.activeSession}
          effectiveViewMode={wb.effectiveViewMode}
          onToggleSidebar={() => setSidebarOpen((o) => !o)}
          onChangeViewMode={wb.setViewMode}
          onKillSession={wb.killSession}
        />
        <ActiveSessionPane
          transport={transport}
          hostId={wb.activeHostId}
          hostConnected={wb.hostConnected}
          session={wb.activeSession}
          chat={wb.activeChat}
          models={wb.models}
          viewMode={wb.effectiveViewMode}
          theme={theme}
          dispatch={wb.dispatch}
          onCreateSession={(kind) => wb.createSession(kind)}
          onOpenPairModal={() => setPairOpen(true)}
          onLoadMore={wb.loadMore}
        />
      </main>

      <PairHostModal open={pairOpen} onClose={() => setPairOpen(false)} onAddHost={wb.addHost} />
    </div>
  );
}
