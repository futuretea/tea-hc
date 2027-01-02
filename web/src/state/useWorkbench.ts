import { useCallback, useEffect, useMemo, useReducer, useState } from "react";
import type {
  ModelInfo,
  PendingApprovalItem,
  PublicHostProfile,
  SessionItem,
  TaskSummary,
  TeaHcTransport,
  TranscriptPage,
} from "../transport/types";
import { type AppAction, appReducer, chatKey, emptyChatState, initialAppState } from "./reducer";

function useHistorySync(
  transport: TeaHcTransport,
  activeHostId: string,
  sessionId: string,
  teaBound: boolean,
  leafId: string,
  hostConnected: boolean,
  dispatch: React.Dispatch<AppAction>,
) {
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
    return () => {
      cancelled = true;
    };
  }, [transport, activeHostId, sessionId, teaBound, leafId, hostConnected, dispatch]);
}

function useModelsSync(
  transport: TeaHcTransport,
  activeHostId: string,
  sessionId: string,
  teaBound: boolean,
  hostConnected: boolean,
  setModelsBySession: React.Dispatch<React.SetStateAction<Record<string, ModelInfo[]>>>,
) {
  useEffect(() => {
    if (!activeHostId || !teaBound || !hostConnected || !sessionId) return;
    let cancelled = false;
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
  }, [transport, activeHostId, sessionId, teaBound, hostConnected, setModelsBySession]);
}

function pickNextActiveHost(cur: string, list: PublicHostProfile[]): string {
  if (cur && list.some((h) => h.id === cur)) return cur;
  return list[0]?.id || "";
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
          const [res, taskRes] = await Promise.all([
            transport.request<{ sessions?: SessionItem[] }>(hostId, "sessions.list"),
            transport.request<{ tasks?: TaskSummary[] }>(hostId, "task.list", { all: true, limit: 30 }).catch(() => undefined),
          ]);
          dispatch({ type: "set_sessions", hostId, sessions: res?.sessions ?? [] });
          if (taskRes?.tasks) dispatch({ type: "set_tasks", hostId, tasks: taskRes.tasks });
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

  const refreshHosts = useCallback(async () => {
    const list = await transport.listHosts();
    setHosts(list);
    setActiveHostId((cur) => pickNextActiveHost(cur, list));
    for (const h of list) void loadHostData(h.id);
  }, [transport, loadHostData, setHosts, setActiveHostId]);

  useEffect(() => {
    void refreshHosts();
    return transport.subscribeEvents((ev) => dispatch({ type: "host_event", ev }));
  }, [transport, refreshHosts, dispatch]);

  return { loadHostData, refreshHosts };
}

async function fetchMoreHistoryPage(
  transport: TeaHcTransport,
  hostId: string,
  sessionId: string,
  beforeCursor: string,
  dispatch: React.Dispatch<AppAction>,
) {
  const page = await transport.request<TranscriptPage>(hostId, "session.history", {
    sessionId,
    beforeCursor,
    limit: 50,
  });
  dispatch({
    type: "set_history",
    hostId,
    sessionId,
    entries: page?.entries ?? [],
    hasMore: Boolean(page?.hasMore),
    nextCursor: page?.nextCursor,
    leafId: page?.leafId,
    prepend: true,
  });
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
    if (!res?.session) return;
    setActiveSessionId(res.session.id);
    setViewMode(kind === "tea" ? "chat" : "screen");
  };

  const killSession = async (sessionId: string) => {
    if (!activeHostId) return;
    await transport.request(activeHostId, "session.kill", { sessionId }).catch(() => undefined);
    if (effectiveSessionId === sessionId) setActiveSessionId("");
  };

  const loadMore = async () => {
    if (!activeHostId || !effectiveSessionId || !nextCursor) return;
    await fetchMoreHistoryPage(transport, activeHostId, effectiveSessionId, nextCursor, dispatch);
  };

  return { createSession, killSession, loadMore };
}

function pruneHostModels(
  prev: Record<string, ModelInfo[]>,
  hostId: string,
): Record<string, ModelInfo[]> {
  const prefix = `${hostId}::`;
  const next: Record<string, ModelInfo[]> = {};
  for (const [k, v] of Object.entries(prev)) {
    if (!k.startsWith(prefix)) next[k] = v;
  }
  return next;
}

function useHostActions(
  transport: TeaHcTransport,
  loadHostData: (hostId: string) => Promise<void>,
  dispatch: React.Dispatch<AppAction>,
  setHosts: React.Dispatch<React.SetStateAction<PublicHostProfile[]>>,
  setActiveHostId: React.Dispatch<React.SetStateAction<string>>,
  setActiveSessionId: React.Dispatch<React.SetStateAction<string>>,
  setModelsBySession: React.Dispatch<React.SetStateAction<Record<string, ModelInfo[]>>>,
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
    dispatch({ type: "remove_host", hostId });
    setModelsBySession((prev) => pruneHostModels(prev, hostId));
    setHosts((prev) => prev.filter((h) => h.id !== hostId));
  };

  return { selectHost, addHost, removeHost };
}

function resolveSessionView(
  sessions: SessionItem[],
  activeSessionId: string,
  viewMode: "chat" | "screen",
) {
  const activeSession = sessions.find((s) => s.id === activeSessionId) ?? sessions[0];
  const effectiveSessionId = activeSession ? activeSession.id : "";
  const effectiveViewMode = activeSession && !activeSession.teaBound ? ("screen" as const) : viewMode;
  return { activeSession, effectiveSessionId, effectiveViewMode };
}

function derivePendingApprovals(
  hosts: PublicHostProfile[],
  sessionsByHost: Record<string, SessionItem[]>,
): PendingApprovalItem[] {
  const hostNames = new Map(hosts.map((h) => [h.id, h.name]));
  const items: PendingApprovalItem[] = [];
  for (const [hostId, list] of Object.entries(sessionsByHost)) {
    for (const s of list) {
      const pending = s.pendingInteractions;
      if (!pending || pending.length === 0) continue;
      items.push({
        hostId,
        hostName: hostNames.get(hostId) ?? hostId,
        sessionId: s.id,
        sessionTitle: s.title,
        kind: pending[0]!.kind,
        count: pending.length,
      });
    }
  }
  return items;
}

function resolveActiveTask(tasks: TaskSummary[], activeTaskId: string) {
  const activeTask = activeTaskId ? tasks.find((t) => t.id === activeTaskId) : undefined;
  return { activeTask, activeTaskId: activeTask ? activeTask.id : "" };
}

function resolveChatAndModels(
  state: ReturnType<typeof appReducer>,
  modelsBySession: Record<string, ModelInfo[]>,
  hostId: string,
  sessionId: string,
) {
  if (!hostId || !sessionId) return { activeChat: emptyChatState(), models: [] as ModelInfo[] };
  const key = chatKey(hostId, sessionId);
  return { activeChat: state.chatByKey[key] ?? emptyChatState(), models: modelsBySession[key] ?? [] };
}

function deriveActiveView(
  state: ReturnType<typeof appReducer>,
  hosts: PublicHostProfile[],
  activeHostId: string,
  activeSessionId: string,
  activeTaskId: string,
  viewMode: "chat" | "screen",
  modelsBySession: Record<string, ModelInfo[]>,
) {
  const sessions = state.sessionsByHost[activeHostId] ?? [];
  const tasks = state.tasksByHost[activeHostId] ?? [];
  const activeStatus = state.statusByHost[activeHostId];
  const host = hosts.find((h) => h.id === activeHostId);
  const sessionView = resolveSessionView(sessions, activeSessionId, viewMode);
  return {
    activeHost: host,
    activeHostName: host ? host.name : "",
    activeStatus,
    localStatusState: state.statusByHost["local"]?.state ?? "",
    hostConnected: activeStatus?.state === "connected",
    sessions,
    tasks,
    ...resolveActiveTask(tasks, activeTaskId),
    pendingApprovals: derivePendingApprovals(hosts, state.sessionsByHost),
    ...sessionView,
    ...resolveChatAndModels(state, modelsBySession, activeHostId, sessionView.effectiveSessionId),
  };
}

function useEnsureValidActiveHost(
  hosts: PublicHostProfile[],
  activeHostId: string,
  setActiveHostId: React.Dispatch<React.SetStateAction<string>>,
  setActiveSessionId: React.Dispatch<React.SetStateAction<string>>,
) {
  useEffect(() => {
    if (!activeHostId || hosts.some((h) => h.id === activeHostId)) return;
    setActiveHostId(hosts[0]?.id ?? "");
    setActiveSessionId("");
  }, [hosts, activeHostId, setActiveHostId, setActiveSessionId]);
}

export function useWorkbenchController(transport: TeaHcTransport) {
  const [state, dispatch] = useReducer(appReducer, initialAppState);
  const [hosts, setHosts] = useState<PublicHostProfile[]>([]);
  const [activeHostId, setActiveHostId] = useState("");
  const [activeSessionId, setActiveSessionId] = useState("");
  const [activeTaskId, setActiveTaskId] = useState("");
  const [viewMode, setViewMode] = useState<"chat" | "screen">("chat");
  const [modelsBySession, setModelsBySession] = useState<Record<string, ModelInfo[]>>({});

  const { loadHostData, refreshHosts } = useHostBootstrap(transport, dispatch, setHosts, setActiveHostId);
  useEnsureValidActiveHost(hosts, activeHostId, setActiveHostId, setActiveSessionId);

  const view = useMemo(
    () => deriveActiveView(state, hosts, activeHostId, activeSessionId, activeTaskId, viewMode, modelsBySession),
    [state, hosts, activeHostId, activeSessionId, activeTaskId, viewMode, modelsBySession],
  );

  const teaBound = Boolean(view.activeSession?.teaBound);
  useHistorySync(transport, activeHostId, view.effectiveSessionId, teaBound, view.activeSession?.leafId ?? "", view.hostConnected, dispatch);
  useModelsSync(transport, activeHostId, view.effectiveSessionId, teaBound, view.hostConnected, setModelsBySession);

  const hostActions = useHostActions(transport, loadHostData, dispatch, setHosts, setActiveHostId, setActiveSessionId, setModelsBySession);
  const sessionActions = useSessionActions(transport, activeHostId, view.effectiveSessionId, view.activeChat.nextCursor, dispatch, setActiveSessionId, setViewMode);

  const selectSession = (sid: string) => {
    setActiveTaskId("");
    setActiveSessionId(sid);
    const target = view.sessions.find((s) => s.id === sid);
    if (target) setViewMode(target.teaBound ? "chat" : "screen");
  };

  const selectTask = (taskId: string) => {
    setActiveTaskId(taskId);
  };

  const cancelTask = async (taskId: string) => {
    if (!activeHostId) return;
    await transport.request(activeHostId, "task.cancel", { taskId });
  };

  const jumpToSession = (hostId: string, sid: string) => {
    setActiveTaskId("");
    if (hostId !== activeHostId) {
      setActiveHostId(hostId);
      void loadHostData(hostId);
    }
    setActiveSessionId(sid);
    setViewMode("chat");
  };

  const retryActiveHost = () => {
    if (activeHostId) void loadHostData(activeHostId);
  };

  return { hosts, activeHostId, ...view, dispatch, setViewMode, selectSession, selectTask, cancelTask, jumpToSession, retryActiveHost, refreshHosts, ...hostActions, ...sessionActions };
}
