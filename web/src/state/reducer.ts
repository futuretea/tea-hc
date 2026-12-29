import type {
  HostEvent,
  HostStatus,
  InteractionRequest,
  SessionItem,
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
  chatByKey: {},
};

export type AppAction =
  | { type: "host_event"; ev: HostEvent }
  | { type: "set_status"; status: HostStatus }
  | { type: "set_sessions"; hostId: string; sessions: SessionItem[] }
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
  | { type: "append_local_user"; hostId: string; sessionId: string; text: string };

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

export function appReducer(state: AppState, action: AppAction): AppState {
  switch (action.type) {
    case "set_status":
      return {
        ...state,
        statusByHost: { ...state.statusByHost, [action.status.hostId]: action.status },
      };

    case "set_sessions":
      return {
        ...state,
        sessionsByHost: { ...state.sessionsByHost, [action.hostId]: action.sessions },
      };

    case "set_history":
      return updateChat(state, action.hostId, action.sessionId, (prev) => ({
        ...prev,
        entries: action.prepend ? [...action.entries, ...prev.entries] : action.entries,
        hasMore: action.hasMore,
        nextCursor: action.nextCursor,
        leafId: action.leafId ?? prev.leafId,
        loaded: true,
      }));

    case "append_local_user": {
      const entry: TranscriptEntry = {
        id: `local-${Date.now()}-${Math.random().toString(16).slice(2, 6)}`,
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
  return { ...state, sessionsByHost: { ...state.sessionsByHost, [hostId]: sessions } };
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
  return {
    ...state,
    sessionsByHost: { ...state.sessionsByHost, [hostId]: cur.filter((s) => s.id !== sid) },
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

const HOST_EVENT_HANDLERS: Record<string, EventHandler> = {
  "host.status": onHostStatus,
  "sessions.snapshot": onSessionsSnapshot,
  "session.upsert": onSessionUpsert,
  "session.removed": onSessionRemoved,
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
