import type {
  AttachedPTY,
  HostEvent,
  HostStatus,
  InteractionRequest,
  ModelInfo,
  PublicHostProfile,
  SessionItem,
  TaskDetail,
  TeaHcTransport,
  TranscriptEntry,
  TranscriptPage,
} from "./types";
import { createDemoHostControl } from "./demoHostControl";

const DEMO_MODELS: ModelInfo[] = [
  { provider: "anthropic", id: "claude-sonnet-4", name: "Claude Sonnet 4", reasoning: true },
  { provider: "openai", id: "gpt-5.2", name: "GPT-5.2", reasoning: true },
];

interface DemoState {
  hosts: PublicHostProfile[];
  statuses: Record<string, HostStatus>;
  sessionsByHost: Record<string, SessionItem[]>;
  tasksByHost: Record<string, TaskDetail[]>;
  historyBySession: Record<string, TranscriptEntry[]>;
  emit: (hostId: string, event: string, data: unknown) => void;
}

function createDemoPlanInteraction(): InteractionRequest {
  return {
    kind: "plan_review",
    requestId: "req-plan-1",
    planId: "plan-relay",
    revision: 1,
    title: "Select Relay Crypto Curve",
    summary: "Choose the key exchange curve for E2E sessions.",
    content:
      "## Plan Overview\n\nImplement X25519 or P-256 handshake with strict monotonic nonces.\n\n```go\nhkdf.Key(sha256.New, shared, connectCode, transcript, 128)\n```",
    options: [
      { label: "Option A: X25519", description: "32-byte raw keys, modern WebCrypto" },
      { label: "Option B: P-256", description: "Legacy Safari 15/16 WebCrypto support" },
    ],
  };
}

function createInitialSessions(): Record<string, SessionItem[]> {
  return {
    "local-dev": [
      {
        id: "hc:t7",
        kind: "tea",
        hcTerminalId: "t7",
        title: "tea-relay implementation",
        cwd: "/workspace/tea-relay",
        cols: 120,
        rows: 36,
        status: "blocked",
        hasPty: true,
        teaBound: true,
        sessionId: "sess-t7",
        leafId: "e2",
        model: DEMO_MODELS[0],
        thinkingLevel: "medium",
        pendingInteractions: [createDemoPlanInteraction()],
      },
      {
        id: "hc:t8",
        kind: "terminal",
        hcTerminalId: "t8",
        title: "zsh (/workspace/tea)",
        cwd: "/workspace/tea",
        cols: 100,
        rows: 30,
        status: "idle",
        hasPty: true,
        teaBound: false,
      },
    ],
    "remote-offline": [],
  };
}

function createInitialDemoTasks(): Record<string, TaskDetail[]> {
  return {
    "local-dev": [
      {
        id: "task-a1b2c3d4e5f6",
        agent: "codex",
        protocol: "cli-json",
        status: "succeeded",
        cwd: "/workspace/tea-hc",
        sessionId: "th-demo-1",
        approvalSupported: false,
        sessionSupported: true,
        cancelSupported: true,
        timeoutSec: 1800,
        createdAt: "2027-01-02T08:00:00Z",
        updatedAt: "2027-01-02T08:05:12Z",
        finishedAt: "2027-01-02T08:05:12Z",
        logBytes: 128,
        reply: "Verified async task store persistence and strict parser checks.",
      },
    ],
    "remote-offline": [],
  };
}

function createInitialDemoState(emit: DemoState["emit"]): DemoState {
  return {
    emit,
    hosts: [
      { id: "local-dev", name: "This Mac (Local)", localUrl: "ws://127.0.0.1:9443/ws", isLocal: true },
      { id: "remote-offline", name: "Lab Linux Box", relayUrl: "wss://relay.example.com" },
    ],
    statuses: {
      "local-dev": { hostId: "local-dev", state: "connected", transport: "local", rttMs: 2 },
      "remote-offline": {
        hostId: "remote-offline",
        state: "offline",
        transport: "",
        rttMs: 0,
        lastError: "host_offline: remote daemon is not connected",
      },
    },
    sessionsByHost: createInitialSessions(),
    tasksByHost: createInitialDemoTasks(),
    historyBySession: {
      "hc:t7": [
        {
          id: "e1",
          type: "message",
          role: "user",
          text: "Draft the E2E relay protocol and wait for plan approval.",
          timestamp: "2026-12-29T09:00:00Z",
        },
        {
          id: "e2",
          type: "message",
          role: "assistant",
          text: "Prepared the protocol plan with **two curve options**. Review the card below to pick Option A or Option B.",
          toolCalls: [{ id: "tc-1", name: "plan_submit" }],
          timestamp: "2026-12-29T09:00:04Z",
        },
      ],
    },
  };
}

function addDemoHost(state: DemoState, name: string, uri: string): PublicHostProfile {
  if (!uri.startsWith("tea-hc://connect?")) {
    throw new Error("Invalid pairing URI: must start with tea-hc://connect?");
  }
  const parsed = new URL(uri);
  const relayUrl = parsed.searchParams.get("u") ?? undefined;
  const lanUrl = parsed.searchParams.get("lan") ?? undefined;
  const key = parsed.searchParams.get("k") ?? "";
  if (!relayUrl || key.length !== 43) {
    throw new Error("Invalid pairing URI: missing relay URL or 43-char key");
  }
  const profile: PublicHostProfile = {
    id: `remote-${state.hosts.length + 1}`,
    name: name.trim() || "Paired Host",
    relayUrl,
    ...(lanUrl ? { lanUrl } : {}),
  };
  state.hosts.push(profile);
  state.statuses[profile.id] = { hostId: profile.id, state: "connected", transport: "relay", rttMs: 28 };
  state.sessionsByHost[profile.id] = [];
  state.emit(profile.id, "host.status", state.statuses[profile.id]);
  return profile;
}

type DemoMethodHandler = (state: DemoState, hostId: string, p: Record<string, unknown>) => unknown;

const DEMO_HANDLERS: Record<string, DemoMethodHandler> = {
  "sessions.list": (st, hostId) => ({ sessions: st.sessionsByHost[hostId] ?? [] }),
  "task.list": (st, hostId) => ({ tasks: st.tasksByHost[hostId] ?? [] }),
  "task.status": (st, hostId, p) => (st.tasksByHost[hostId] ?? []).find((t) => t.id === p.taskId) ?? {},
  "task.logs": (_st, _hostId, p) => ({ taskId: String(p.taskId ?? ""), content: "[stderr] running checks...\ncompleted cleanly\n", offset: 0, nextOffset: 44, size: 44, eof: true }),
  "task.cancel": (st, hostId, p) => {
    const task = (st.tasksByHost[hostId] ?? []).find((t) => t.id === p.taskId);
    if (task) {
      task.status = "canceled";
      st.emit(hostId, "task.upsert", { ...task });
    }
    return { ok: true, task };
  },
  "session.models": () => ({ models: DEMO_MODELS }),
  "session.abort": () => ({ ok: true }),
  "session.history": (st, _hostId, p) => {
    const entries = st.historyBySession[String(p.sessionId ?? "")] ?? [];
    const page: TranscriptPage = { entries, hasMore: false, leafId: entries[entries.length - 1]?.id };
    return page;
  },
  "session.set_model": (st, hostId, p) => {
    const sess = (st.sessionsByHost[hostId] ?? []).find((s) => s.id === String(p.sessionId ?? ""));
    const model = DEMO_MODELS.find((x) => x.provider === p.provider && x.id === p.modelId);
    if (sess && model) {
      sess.model = model;
      st.emit(hostId, "session.upsert", { ...sess });
    }
    return { ok: true };
  },
  "session.set_thinking": (st, hostId, p) => {
    const sess = (st.sessionsByHost[hostId] ?? []).find((s) => s.id === String(p.sessionId ?? ""));
    if (sess) {
      sess.thinkingLevel = String(p.level ?? "medium");
      st.emit(hostId, "session.upsert", { ...sess });
    }
    return { ok: true };
  },
  "session.kill": (st, hostId, p) => {
    const sid = String(p.sessionId ?? "");
    st.sessionsByHost[hostId] = (st.sessionsByHost[hostId] ?? []).filter((s) => s.id !== sid);
    delete st.historyBySession[sid];
    st.emit(hostId, "session.removed", { sessionId: sid });
    return { ok: true };
  },
  "session.create": handleDemoCreateSession,
  "session.prompt": handleDemoPrompt,
  "interaction.respond": handleDemoInteractionRespond,
};

function handleDemoCreateSession(st: DemoState, hostId: string, p: Record<string, unknown>) {
  const list = st.sessionsByHost[hostId] ?? [];
  const kind = p.kind === "shell" ? "terminal" : "tea";
  const id = `hc:t${list.length + 10}`;
  const created: SessionItem = {
    id,
    kind,
    hcTerminalId: id.slice(3),
    title: kind === "tea" ? "New Tea Session" : "zsh",
    cwd: String(p.cwd ?? "/workspace"),
    cols: 100,
    rows: 30,
    status: "idle",
    hasPty: true,
    teaBound: kind === "tea",
    sessionId: kind === "tea" ? `sess-${id}` : undefined,
    model: kind === "tea" ? DEMO_MODELS[0] : undefined,
    thinkingLevel: kind === "tea" ? "medium" : undefined,
  };
  list.push(created);
  st.sessionsByHost[hostId] = list;
  st.historyBySession[id] = [];
  st.emit(hostId, "session.upsert", created);
  return { session: created };
}

function handleDemoPrompt(st: DemoState, hostId: string, p: Record<string, unknown>) {
  const sid = String(p.sessionId ?? "");
  const text = String(p.text ?? "");
  const entries = st.historyBySession[sid] ?? [];
  entries.push({ id: `u-${Date.now()}`, type: "message", role: "user", text, timestamp: new Date().toISOString() });
  st.historyBySession[sid] = entries;

  const sess = (st.sessionsByHost[hostId] ?? []).find((s) => s.id === sid);
  const msgId = `m-${Date.now()}`;
  const replyText = `Received: \`${text}\`\n\n- Running checks cleanly\n- Ready for next step`;
  st.emit(hostId, "chat.block_update", {
    sessionId: sid,
    payload: { messageId: msgId, blockIndex: 0, text: replyText, done: true },
  });
  entries.push({ id: msgId, type: "message", role: "assistant", text: replyText, timestamp: new Date().toISOString() });
  if (sess) {
    sess.status = "idle";
    st.emit(hostId, "session.upsert", { ...sess });
  }
  st.emit(hostId, "chat.settled", {
    sessionId: sid,
    payload: { aborted: false, text: replyText, hasAssistantReply: true, leafId: msgId },
  });
  return { ok: true };
}

function handleDemoInteractionRespond(st: DemoState, hostId: string, p: Record<string, unknown>) {
  const sid = String(p.sessionId ?? "");
  const reqId = String(p.requestId ?? "");
  const resp = (p.response ?? {}) as Record<string, unknown>;
  const sess = (st.sessionsByHost[hostId] ?? []).find((s) => s.id === sid);
  if (sess) {
    sess.pendingInteractions = (sess.pendingInteractions ?? []).filter((r) => r.requestId !== reqId);
    sess.status = "idle";
    st.emit(hostId, "session.upsert", { ...sess });
  }
  st.emit(hostId, "interaction.closed", { sessionId: sid, payload: { requestId: reqId, reason: "resolved_by_external" } });
  const label = typeof resp.selectedOptionLabel === "string" ? ` (${resp.selectedOptionLabel})` : "";
  const ack = `Interaction resolved: **${String(resp.kind ?? "ok")}**${label}`;
  const aid = `a-${Date.now()}`;
  const entries = st.historyBySession[sid] ?? [];
  entries.push({ id: aid, type: "message", role: "assistant", text: ack });
  st.historyBySession[sid] = entries;
  st.emit(hostId, "chat.settled", {
    sessionId: sid,
    payload: { aborted: false, text: ack, hasAssistantReply: true, leafId: aid },
  });
  return { ok: true };
}

/**
 * Interactive in-memory transport used when web/ runs in a regular browser
 * outside MyGo (e.g. Vite preview and headless browser UX verification).
 */
export function createDemoTransport(): TeaHcTransport {
  const listeners = new Set<(ev: HostEvent) => void>();
  let seq = 0;
  let nextPtyChan = 10;

  const state = createInitialDemoState((hostId, event, data) => {
    seq += 1;
    for (const fn of listeners) {
      fn({ hostId, event, seq, data });
    }
  });

  return {
    hostControl: createDemoHostControl(),
    listHosts: async () => [...state.hosts],
    addHostByURI: async (name, uri) => addDemoHost(state, name, uri),
    removeHost: async (hostId) => {
      const idx = state.hosts.findIndex((h) => h.id === hostId);
      if (idx >= 0) state.hosts.splice(idx, 1);
      delete state.statuses[hostId];
      delete state.sessionsByHost[hostId];
    },
    getHostStatus: async (hostId) =>
      state.statuses[hostId] ?? { hostId, state: "offline", transport: "", rttMs: 0 },
    request: async <T = unknown>(hostId: string, method: string, params?: unknown): Promise<T> => {
      const handler = DEMO_HANDLERS[method];
      return (handler ? handler(state, hostId, (params ?? {}) as Record<string, unknown>) : { ok: true }) as T;
    },
    subscribeEvents: (onEvent) => {
      listeners.add(onEvent);
      return () => {
        listeners.delete(onEvent);
      };
    },
    attachPTY: async (_hostId, sessionId, cols, rows, onData, onClose): Promise<AttachedPTY> => {
      const termChannelId = nextPtyChan++;
      const enc = new TextEncoder();
      setTimeout(() => {
        onData(enc.encode(`\x1b[36m[tea-hc screen ${sessionId} ${cols}x${rows}]\x1b[0m\r\n$ `));
      }, 10);
      return {
        termChannelId,
        cols,
        rows,
        write: (data) => onData(enc.encode(data === "\r" ? "\r\n$ " : data)),
        resize: (c, r) => onData(enc.encode(`\r\n\x1b[90m[resized ${c}x${r}]\x1b[0m\r\n$ `)),
        detach: async () => onClose(),
      };
    },
  };
}
