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

    case "set_history": {
      const k = chatKey(action.hostId, action.sessionId);
      const prev = state.chatByKey[k] ?? emptyChatState();
      const entries = action.prepend ? [...action.entries, ...prev.entries] : action.entries;
      return {
        ...state,
        chatByKey: {
          ...state.chatByKey,
          [k]: {
            ...prev,
            entries,
            hasMore: action.hasMore,
            nextCursor: action.nextCursor,
            leafId: action.leafId ?? prev.leafId,
            loaded: true,
          },
        },
      };
    }

    case "append_local_user": {
      const k = chatKey(action.hostId, action.sessionId);
      const prev = state.chatByKey[k] ?? emptyChatState();
      const entry: TranscriptEntry = {
        id: `local-${Date.now()}-${Math.random().toString(16).slice(2, 6)}`,
        type: "message",
        role: "user",
        text: action.text,
        timestamp: new Date().toISOString(),
      };
      return {
        ...state,
        chatByKey: {
          ...state.chatByKey,
          [k]: { ...prev, entries: [...prev.entries, entry], liveTools: [] },
        },
      };
    }

    case "host_event":
      return applyHostEvent(state, action.ev);
  }
}

function applyHostEvent(state: AppState, ev: HostEvent): AppState {
  const data = (ev.data ?? {}) as Record<string, unknown>;
  switch (ev.event) {
    case "host.status": {
      const st = data as unknown as HostStatus;
      if (!st.hostId) return state;
      return {
        ...state,
        statusByHost: { ...state.statusByHost, [st.hostId]: st },
      };
    }

    case "sessions.snapshot": {
      const sessions = Array.isArray(data.sessions) ? (data.sessions as SessionItem[]) : [];
      return {
        ...state,
        sessionsByHost: { ...state.sessionsByHost, [ev.hostId]: sessions },
      };
    }

    case "session.upsert": {
      const item = data as unknown as SessionItem;
      if (!item.id) return state;
      const cur = state.sessionsByHost[ev.hostId] ?? [];
      return {
        ...state,
        sessionsByHost: { ...state.sessionsByHost, [ev.hostId]: upsertSession(cur, item) },
      };
    }

    case "session.removed": {
      const sid = typeof data.sessionId === "string" ? data.sessionId : "";
      if (!sid) return state;
      const cur = state.sessionsByHost[ev.hostId] ?? [];
      return {
        ...state,
        sessionsByHost: {
          ...state.sessionsByHost,
          [ev.hostId]: cur.filter((s) => s.id !== sid),
        },
      };
    }

    case "chat.block_update": {
      const sid = typeof data.sessionId === "string" ? data.sessionId : "";
      const payload = (data.payload ?? {}) as Record<string, unknown>;
      if (!sid) return state;
      const k = chatKey(ev.hostId, sid);
      const prev = state.chatByKey[k] ?? emptyChatState();
      const text = typeof payload.text === "string" ? payload.text : "";
      const msgId = typeof payload.messageId === "string" ? payload.messageId : prev.inFlightMessageId;
      return {
        ...state,
        chatByKey: {
          ...state.chatByKey,
          [k]: {
            ...prev,
            inFlightText: text,
            inFlightMessageId: msgId,
          },
        },
      };
    }

    case "chat.tool_event": {
      const sid = typeof data.sessionId === "string" ? data.sessionId : "";
      const payload = (data.payload ?? {}) as Record<string, unknown>;
      if (!sid || typeof payload.toolCallId !== "string") return state;
      const k = chatKey(ev.hostId, sid);
      const prev = state.chatByKey[k] ?? emptyChatState();
      const nextTool: ToolActivity = {
        toolCallId: payload.toolCallId,
        toolName: typeof payload.toolName === "string" ? payload.toolName : "tool",
        phase: (payload.phase as ToolActivity["phase"]) ?? "update",
        summary: typeof payload.summary === "string" ? payload.summary : "",
        isError: Boolean(payload.isError),
      };
      const idx = prev.liveTools.findIndex((t) => t.toolCallId === nextTool.toolCallId);
      const liveTools =
        idx >= 0
          ? prev.liveTools.map((t, i) => (i === idx ? nextTool : t))
          : [...prev.liveTools, nextTool];
      return {
        ...state,
        chatByKey: { ...state.chatByKey, [k]: { ...prev, liveTools } },
      };
    }

    case "chat.settled": {
      const sid = typeof data.sessionId === "string" ? data.sessionId : "";
      const payload = (data.payload ?? {}) as Record<string, unknown>;
      if (!sid) return state;
      const k = chatKey(ev.hostId, sid);
      const prev = state.chatByKey[k] ?? emptyChatState();
      const text = typeof payload.text === "string" ? payload.text : "";
      const errText = typeof payload.error === "string" ? payload.error : "";
      const leafId = typeof payload.leafId === "string" ? payload.leafId : prev.leafId;
      const finalText = errText ? `${text}\n\n**Error:** ${errText}`.trim() : text;
      const nextEntries = [...prev.entries];
      if (finalText) {
        const entryId = leafId || `settled-${Date.now()}`;
        const existingIdx = nextEntries.findIndex((e) => e.id === entryId);
        const settledEntry: TranscriptEntry = {
          id: entryId,
          type: "message",
          role: "assistant",
          text: finalText,
          timestamp: new Date().toISOString(),
        };
        if (existingIdx >= 0) {
          nextEntries[existingIdx] = settledEntry;
        } else {
          nextEntries.push(settledEntry);
        }
      }
      return {
        ...state,
        chatByKey: {
          ...state.chatByKey,
          [k]: {
            ...prev,
            entries: nextEntries,
            inFlightText: "",
            inFlightMessageId: undefined,
            leafId,
          },
        },
      };
    }

    case "interaction.open": {
      const sid = typeof data.sessionId === "string" ? data.sessionId : "";
      const payload = (data.payload ?? {}) as Record<string, unknown>;
      const req = payload.request as InteractionRequest | undefined;
      if (!sid || !req?.requestId) return state;
      const list = state.sessionsByHost[ev.hostId] ?? [];
      const updated = list.map((s) => {
        if (s.id !== sid) return s;
        const filtered = (s.pendingInteractions ?? []).filter((r) => r.requestId !== req.requestId);
        return { ...s, status: "blocked" as const, pendingInteractions: [...filtered, req] };
      });
      return {
        ...state,
        sessionsByHost: { ...state.sessionsByHost, [ev.hostId]: updated },
      };
    }

    case "interaction.closed": {
      const sid = typeof data.sessionId === "string" ? data.sessionId : "";
      const payload = (data.payload ?? {}) as Record<string, unknown>;
      const reqId = typeof payload.requestId === "string" ? payload.requestId : "";
      if (!sid || !reqId) return state;
      const list = state.sessionsByHost[ev.hostId] ?? [];
      const updated = list.map((s) => {
        if (s.id !== sid) return s;
        const remaining = (s.pendingInteractions ?? []).filter((r) => r.requestId !== reqId);
        return {
          ...s,
          status: remaining.length > 0 ? ("blocked" as const) : ("idle" as const),
          pendingInteractions: remaining,
        };
      });
      return {
        ...state,
        sessionsByHost: { ...state.sessionsByHost, [ev.hostId]: updated },
      };
    }

    default:
      return state;
  }
}
