import type {
  HostEvent,
  HostStatus,
  InteractionRequest,
  SessionItem,
  TaskSummary,
  ToolActivity,
  TranscriptEntry,
} from "../transport/types";

export interface SessionChatState {
  entries: TranscriptEntry[];
  hasMore: boolean;
  nextCursor?: string;
  leafId?: string;
  inFlightText: string;
  inFlightMessageId?: string;
  liveTools: ToolActivity[];
  loaded: boolean;
}

export interface AppState {
  statusByHost: Record<string, HostStatus>;
  sessionsByHost: Record<string, SessionItem[]>;
  tasksByHost: Record<string, TaskSummary[]>;
  chatByKey: Record<string, SessionChatState>;
}

export function chatKey(hostId: string, sessionId: string): string {
  return `${hostId}::${sessionId}`;
}

export function emptyChatState(): SessionChatState {
  return {
    entries: [],
    hasMore: false,
    inFlightText: "",
    liveTools: [],
    loaded: false,
  };
}

export const initialAppState: AppState = {
  statusByHost: {},
  sessionsByHost: {},
  tasksByHost: {},
  chatByKey: {},
};

export type AppAction =
  | { type: "host_event"; ev: HostEvent }
  | { type: "set_status"; status: HostStatus }
  | { type: "set_sessions"; hostId: string; sessions: SessionItem[] }
  | { type: "set_tasks"; hostId: string; tasks: TaskSummary[] }
  | { type: "remove_host"; hostId: string }
  | {
      type: "set_history";
      hostId: string;
      sessionId: string;
      entries: TranscriptEntry[];
      hasMore: boolean;
      nextCursor?: string;
      leafId?: string;
      prepend?: boolean;
    }
  | { type: "append_local_user"; hostId: string; sessionId: string; text: string; entryId?: string }
  | { type: "remove_local_user"; hostId: string; sessionId: string; entryId: string };

function upsertSession(list: SessionItem[], next: SessionItem): SessionItem[] {
  const idx = list.findIndex((s) => s.id === next.id);
  const updated = idx >= 0 ? list.map((s, i) => (i === idx ? next : s)) : [next, ...list];
  return updated.sort((a, b) => {
    if (a.teaBound !== b.teaBound) return a.teaBound ? -1 : 1;
    return a.id.localeCompare(b.id);
  });
}

function updateChat(
  state: AppState,
  hostId: string,
  sessionId: string,
  updater: (prev: SessionChatState) => SessionChatState,
): AppState {
  const k = chatKey(hostId, sessionId);
  const prev = state.chatByKey[k] ?? emptyChatState();
  return {
    ...state,
    chatByKey: { ...state.chatByKey, [k]: updater(prev) },
  };
}

function reconcileIdleChats(
  chatByKey: Record<string, SessionChatState>,
  hostId: string,
  sessions: SessionItem[],
): Record<string, SessionChatState> {
  let nextChats: Record<string, SessionChatState> | null = null;
  for (const s of sessions) {
    if (s.status !== "idle") continue;
    const k = chatKey(hostId, s.id);
    const prev = chatByKey[k];
    if (!prev || (!prev.inFlightText && prev.liveTools.length === 0)) continue;
    if (!nextChats) nextChats = { ...chatByKey };
    nextChats[k] = { ...prev, inFlightText: "", inFlightMessageId: undefined, liveTools: [] };
  }
  return nextChats ?? chatByKey;
}

function removeHostState(state: AppState, hostId: string): AppState {
  const statusByHost = { ...state.statusByHost };
  delete statusByHost[hostId];
  const sessionsByHost = { ...state.sessionsByHost };
  delete sessionsByHost[hostId];
  const tasksByHost = { ...state.tasksByHost };
  delete tasksByHost[hostId];
  const prefix = `${hostId}::`;
  const chatByKey: Record<string, SessionChatState> = {};
  for (const [k, v] of Object.entries(state.chatByKey)) {
    if (!k.startsWith(prefix)) chatByKey[k] = v;
  }
  return { statusByHost, sessionsByHost, tasksByHost, chatByKey };
}

function upsertTask(list: TaskSummary[], next: TaskSummary): TaskSummary[] {
  const idx = list.findIndex((t) => t.id === next.id);
  const updated = idx >= 0 ? list.map((t, i) => (i === idx ? next : t)) : [next, ...list];
  return updated.sort((a, b) => b.createdAt.localeCompare(a.createdAt) || b.id.localeCompare(a.id));
}

function prependUniqueEntries(older: TranscriptEntry[], existing: TranscriptEntry[]): TranscriptEntry[] {
  const seen = new Set(existing.map((e) => e.id));
  const uniqueOlder = older.filter((e) => !seen.has(e.id));
  return [...uniqueOlder, ...existing];
}

function applySetHistory(
  state: AppState,
  action: Extract<AppAction, { type: "set_history" }>,
): AppState {
  return updateChat(state, action.hostId, action.sessionId, (prev) => ({
    ...prev,
    entries: action.prepend ? prependUniqueEntries(action.entries, prev.entries) : action.entries,
    hasMore: action.hasMore,
    nextCursor: action.nextCursor,
    leafId: action.leafId ?? prev.leafId,
    loaded: true,
  }));
}

function applyAppendLocalUser(
  state: AppState,
  action: Extract<AppAction, { type: "append_local_user" }>,
): AppState {
  const entry: TranscriptEntry = {
    id: action.entryId ?? `local-${Date.now()}-${Math.random().toString(16).slice(2, 6)}`,
    type: "message",
    role: "user",
    text: action.text,
    timestamp: new Date().toISOString(),
  };
  return updateChat(state, action.hostId, action.sessionId, (prev) => ({
    ...prev,
    entries: [...prev.entries, entry],
    liveTools: [],
  }));
}

export function appReducer(state: AppState, action: AppAction): AppState {
  switch (action.type) {
    case "set_status":
      return { ...state, statusByHost: { ...state.statusByHost, [action.status.hostId]: action.status } };
    case "set_sessions":
      return {
        ...state,
        sessionsByHost: { ...state.sessionsByHost, [action.hostId]: action.sessions },
        chatByKey: reconcileIdleChats(state.chatByKey, action.hostId, action.sessions),
      };
    case "set_tasks":
      return { ...state, tasksByHost: { ...state.tasksByHost, [action.hostId]: action.tasks } };
    case "remove_host":
      return removeHostState(state, action.hostId);
    case "set_history":
      return applySetHistory(state, action);
    case "append_local_user":
      return applyAppendLocalUser(state, action);
    case "remove_local_user":
      return updateChat(state, action.hostId, action.sessionId, (prev) => ({
        ...prev,
        entries: prev.entries.filter((e) => e.id !== action.entryId),
      }));
    case "host_event":
      return applyHostEvent(state, action.ev);
  }
}

type EventHandler = (state: AppState, hostId: string, data: Record<string, unknown>) => AppState;

function getSessionPayload(data: Record<string, unknown>): {
  sid: string;
  payload: Record<string, unknown>;
} | null {
  const sid = typeof data.sessionId === "string" ? data.sessionId : "";
  if (!sid) return null;
  return { sid, payload: (data.payload ?? {}) as Record<string, unknown> };
}

const onHostStatus: EventHandler = (state, _hostId, data) => {
  const st = data as unknown as HostStatus;
  if (!st.hostId) return state;
  return { ...state, statusByHost: { ...state.statusByHost, [st.hostId]: st } };
};

const onSessionsSnapshot: EventHandler = (state, hostId, data) => {
  const sessions = Array.isArray(data.sessions) ? (data.sessions as SessionItem[]) : [];
  return {
    ...state,
    sessionsByHost: { ...state.sessionsByHost, [hostId]: sessions },
    chatByKey: reconcileIdleChats(state.chatByKey, hostId, sessions),
  };
};

const onSessionUpsert: EventHandler = (state, hostId, data) => {
  const item = data as unknown as SessionItem;
  if (!item.id) return state;
  const cur = state.sessionsByHost[hostId] ?? [];
  return { ...state, sessionsByHost: { ...state.sessionsByHost, [hostId]: upsertSession(cur, item) } };
};

const onSessionRemoved: EventHandler = (state, hostId, data) => {
  const sid = typeof data.sessionId === "string" ? data.sessionId : "";
  if (!sid) return state;
  const cur = state.sessionsByHost[hostId] ?? [];
  const k = chatKey(hostId, sid);
  const nextChats = k in state.chatByKey ? { ...state.chatByKey } : state.chatByKey;
  if (nextChats !== state.chatByKey) delete nextChats[k];
  return {
    ...state,
    sessionsByHost: { ...state.sessionsByHost, [hostId]: cur.filter((s) => s.id !== sid) },
    chatByKey: nextChats,
  };
};

const onBlockUpdate: EventHandler = (state, hostId, data) => {
  const parsed = getSessionPayload(data);
  if (!parsed) return state;
  const text = typeof parsed.payload.text === "string" ? parsed.payload.text : "";
  const msgId = typeof parsed.payload.messageId === "string" ? parsed.payload.messageId : undefined;
  return updateChat(state, hostId, parsed.sid, (prev) => ({
    ...prev,
    inFlightText: text,
    inFlightMessageId: msgId ?? prev.inFlightMessageId,
  }));
};

const onToolEvent: EventHandler = (state, hostId, data) => {
  const parsed = getSessionPayload(data);
  if (!parsed || typeof parsed.payload.toolCallId !== "string") return state;
  const nextTool: ToolActivity = {
    toolCallId: parsed.payload.toolCallId,
    toolName: typeof parsed.payload.toolName === "string" ? parsed.payload.toolName : "tool",
    phase: (parsed.payload.phase as ToolActivity["phase"]) ?? "update",
    summary: typeof parsed.payload.summary === "string" ? parsed.payload.summary : "",
    isError: Boolean(parsed.payload.isError),
  };
  return updateChat(state, hostId, parsed.sid, (prev) => {
    const idx = prev.liveTools.findIndex((t) => t.toolCallId === nextTool.toolCallId);
    const liveTools =
      idx >= 0 ? prev.liveTools.map((t, i) => (i === idx ? nextTool : t)) : [...prev.liveTools, nextTool];
    return { ...prev, liveTools };
  });
};

const onChatSettled: EventHandler = (state, hostId, data) => {
  const parsed = getSessionPayload(data);
  if (!parsed) return state;
  const text = typeof parsed.payload.text === "string" ? parsed.payload.text : "";
  const errText = typeof parsed.payload.error === "string" ? parsed.payload.error : "";
  const leafId = typeof parsed.payload.leafId === "string" ? parsed.payload.leafId : undefined;
  const finalText = errText ? `${text}\n\n**Error:** ${errText}`.trim() : text;

  return updateChat(state, hostId, parsed.sid, (prev) => {
    const nextEntries = mergeSettledEntry(prev.entries, finalText, leafId ?? prev.leafId);
    return {
      ...prev,
      entries: nextEntries,
      inFlightText: "",
      inFlightMessageId: undefined,
      leafId: leafId ?? prev.leafId,
    };
  });
};

function mergeSettledEntry(entries: TranscriptEntry[], finalText: string, leafId?: string): TranscriptEntry[] {
  if (!finalText) return entries;
  const nextEntries = [...entries];
  const entryId = leafId || `settled-${Date.now()}`;
  const settledEntry: TranscriptEntry = {
    id: entryId,
    type: "message",
    role: "assistant",
    text: finalText,
    timestamp: new Date().toISOString(),
  };
  const existingIdx = nextEntries.findIndex((e) => e.id === entryId);
  if (existingIdx >= 0) {
    nextEntries[existingIdx] = settledEntry;
  } else {
    nextEntries.push(settledEntry);
  }
  return nextEntries;
}

const onInteractionOpen: EventHandler = (state, hostId, data) => {
  const parsed = getSessionPayload(data);
  const req = parsed?.payload.request as InteractionRequest | undefined;
  if (!parsed || !req?.requestId) return state;
  const updated = (state.sessionsByHost[hostId] ?? []).map((s) => {
    if (s.id !== parsed.sid) return s;
    const filtered = (s.pendingInteractions ?? []).filter((r) => r.requestId !== req.requestId);
    return { ...s, status: "blocked" as const, pendingInteractions: [...filtered, req] };
  });
  return { ...state, sessionsByHost: { ...state.sessionsByHost, [hostId]: updated } };
};

const onInteractionClosed: EventHandler = (state, hostId, data) => {
  const parsed = getSessionPayload(data);
  const reqId = typeof parsed?.payload.requestId === "string" ? parsed.payload.requestId : "";
  if (!parsed || !reqId) return state;
  const updated = (state.sessionsByHost[hostId] ?? []).map((s) => {
    if (s.id !== parsed.sid) return s;
    const remaining = (s.pendingInteractions ?? []).filter((r) => r.requestId !== reqId);
    return {
      ...s,
      status: remaining.length > 0 ? ("blocked" as const) : ("idle" as const),
      pendingInteractions: remaining,
    };
  });
  return { ...state, sessionsByHost: { ...state.sessionsByHost, [hostId]: updated } };
};

const onTaskUpsert: EventHandler = (state, hostId, data) => {
  const item = data as unknown as TaskSummary;
  if (!item.id) return state;
  const cur = state.tasksByHost[hostId] ?? [];
  return { ...state, tasksByHost: { ...state.tasksByHost, [hostId]: upsertTask(cur, item) } };
};

const onTaskRemoved: EventHandler = (state, hostId, data) => {
  const tid = typeof data.taskId === "string" ? data.taskId : "";
  if (!tid) return state;
  const cur = state.tasksByHost[hostId] ?? [];
  return { ...state, tasksByHost: { ...state.tasksByHost, [hostId]: cur.filter((t) => t.id !== tid) } };
};

const HOST_EVENT_HANDLERS: Record<string, EventHandler> = {
  "host.status": onHostStatus,
  "sessions.snapshot": onSessionsSnapshot,
  "session.upsert": onSessionUpsert,
  "session.removed": onSessionRemoved,
  "task.upsert": onTaskUpsert,
  "task.removed": onTaskRemoved,
  "chat.block_update": onBlockUpdate,
  "chat.tool_event": onToolEvent,
  "chat.settled": onChatSettled,
  "interaction.open": onInteractionOpen,
  "interaction.closed": onInteractionClosed,
};

function applyHostEvent(state: AppState, ev: HostEvent): AppState {
  const handler = HOST_EVENT_HANDLERS[ev.event];
  if (!handler) return state;
  return handler(state, ev.hostId, (ev.data ?? {}) as Record<string, unknown>);
}
