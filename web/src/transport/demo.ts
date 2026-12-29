import type {
  AttachedPTY,
  HostEvent,
  HostStatus,
  InteractionRequest,
  ModelInfo,
  PublicHostProfile,
  SessionItem,
  TeaHcTransport,
  TranscriptEntry,
  TranscriptPage,
} from "./types";

const DEMO_MODELS: ModelInfo[] = [
  { provider: "anthropic", id: "claude-sonnet-4", name: "Claude Sonnet 4", reasoning: true },
  { provider: "openai", id: "gpt-5.2", name: "GPT-5.2", reasoning: true },
];

/**
 * Interactive in-memory transport used when web/ runs in a regular browser
 * outside MyGo (e.g. Vite preview and headless browser UX verification).
 */
export function createDemoTransport(): TeaHcTransport {
  const listeners = new Set<(ev: HostEvent) => void>();
  let seq = 0;

  const hosts: PublicHostProfile[] = [
    {
      id: "local-dev",
      name: "This Mac (Local)",
      localUrl: "ws://127.0.0.1:9443/ws",
      isLocal: true,
    },
    {
      id: "remote-offline",
      name: "Lab Linux Box",
      relayUrl: "wss://relay.example.com",
    },
  ];

  const statuses: Record<string, HostStatus> = {
    "local-dev": { hostId: "local-dev", state: "connected", transport: "local", rttMs: 2 },
    "remote-offline": {
      hostId: "remote-offline",
      state: "offline",
      transport: "",
      rttMs: 0,
      lastError: "host_offline: remote daemon is not connected",
    },
  };

  const planInteraction: InteractionRequest = {
    kind: "plan_review",
    requestId: "req-plan-1",
    planId: "plan-relay",
    revision: 1,
    title: "Select Relay Crypto Curve",
    summary: "Choose the key exchange curve for E2E sessions.",
    content: "## Plan Overview\n\nImplement X25519 or P-256 handshake with strict monotonic nonces.\n\n```go\nhkdf.Key(sha256.New, shared, connectCode, transcript, 128)\n```",
    options: [
      { label: "Option A: X25519", description: "32-byte raw keys, modern WebCrypto" },
      { label: "Option B: P-256", description: "Legacy Safari 15/16 WebCrypto support" },
    ],
  };

  const sessionsByHost: Record<string, SessionItem[]> = {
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
        pendingInteractions: [planInteraction],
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

  const historyBySession: Record<string, TranscriptEntry[]> = {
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
  };

  const emit = (hostId: string, event: string, data: unknown) => {
    seq += 1;
    for (const fn of listeners) {
      fn({ hostId, event, seq, data });
    }
  };

  let nextPtyChan = 10;

  return {
    async listHosts() {
      return [...hosts];
    },

    async addHostByURI(name: string, uri: string) {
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
        id: `remote-${hosts.length + 1}`,
        name: name.trim() || "Paired Host",
        relayUrl,
        ...(lanUrl ? { lanUrl } : {}),
      };
      hosts.push(profile);
      statuses[profile.id] = { hostId: profile.id, state: "connected", transport: "relay", rttMs: 28 };
      sessionsByHost[profile.id] = [];
      emit(profile.id, "host.status", statuses[profile.id]);
      return profile;
    },

    async removeHost(hostId: string) {
      const idx = hosts.findIndex((h) => h.id === hostId);
      if (idx >= 0) hosts.splice(idx, 1);
      delete statuses[hostId];
      delete sessionsByHost[hostId];
    },

    async getHostStatus(hostId: string) {
      return (
        statuses[hostId] ?? {
          hostId,
          state: "offline",
          transport: "",
          rttMs: 0,
        }
      );
    },

    async request<T = unknown>(hostId: string, method: string, params?: unknown): Promise<T> {
      const p = (params ?? {}) as Record<string, unknown>;
      const list = sessionsByHost[hostId] ?? [];

      if (method === "sessions.list") {
        return { sessions: list } as T;
      }
      if (method === "session.history") {
        const sid = String(p.sessionId ?? "");
        const entries = historyBySession[sid] ?? [];
        const page: TranscriptPage = {
          entries,
          hasMore: false,
          leafId: entries[entries.length - 1]?.id,
        };
        return page as T;
      }
      if (method === "session.models") {
        return { models: DEMO_MODELS } as T;
      }
      if (method === "session.set_model") {
        const sid = String(p.sessionId ?? "");
        const sess = list.find((s) => s.id === sid);
        const m = DEMO_MODELS.find((x) => x.provider === p.provider && x.id === p.modelId);
        if (sess && m) {
          sess.model = m;
          emit(hostId, "session.upsert", { ...sess });
        }
        return { ok: true } as T;
      }
      if (method === "session.set_thinking") {
        const sid = String(p.sessionId ?? "");
        const sess = list.find((s) => s.id === sid);
        if (sess) {
          sess.thinkingLevel = String(p.level ?? "medium");
          emit(hostId, "session.upsert", { ...sess });
        }
        return { ok: true } as T;
      }
      if (method === "session.create") {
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
        sessionsByHost[hostId] = list;
        historyBySession[id] = [];
        emit(hostId, "session.upsert", created);
        return { session: created } as T;
      }
      if (method === "session.prompt") {
        const sid = String(p.sessionId ?? "");
        const text = String(p.text ?? "");
        const entries = historyBySession[sid] ?? [];
        const userEntry: TranscriptEntry = {
          id: `u-${Date.now()}`,
          type: "message",
          role: "user",
          text,
          timestamp: new Date().toISOString(),
        };
        entries.push(userEntry);
        historyBySession[sid] = entries;

        const sess = list.find((s) => s.id === sid);
        if (sess) {
          sess.status = "running";
          emit(hostId, "session.upsert", { ...sess });
        }

        const msgId = `m-${Date.now()}`;
        const replyText = `Received: \`${text}\`\n\n- Running checks cleanly\n- Ready for next step`;
        emit(hostId, "chat.block_update", {
          sessionId: sid,
          payload: { messageId: msgId, blockIndex: 0, text: replyText, done: true },
        });
        entries.push({
          id: msgId,
          type: "message",
          role: "assistant",
          text: replyText,
          timestamp: new Date().toISOString(),
        });
        if (sess) {
          sess.status = "idle";
          emit(hostId, "session.upsert", { ...sess });
        }
        emit(hostId, "chat.settled", {
          sessionId: sid,
          payload: { aborted: false, text: replyText, hasAssistantReply: true, leafId: msgId },
        });
        return { ok: true } as T;
      }
      if (method === "interaction.respond") {
        const sid = String(p.sessionId ?? "");
        const reqId = String(p.requestId ?? "");
        const resp = (p.response ?? {}) as Record<string, unknown>;
        const sess = list.find((s) => s.id === sid);
        if (sess) {
          sess.pendingInteractions = (sess.pendingInteractions ?? []).filter((r) => r.requestId !== reqId);
          sess.status = "idle";
          emit(hostId, "session.upsert", { ...sess });
        }
        emit(hostId, "interaction.closed", {
          sessionId: sid,
          payload: { requestId: reqId, reason: "resolved_by_external" },
        });
        const label = typeof resp.selectedOptionLabel === "string" ? ` (${resp.selectedOptionLabel})` : "";
        const ack = `Interaction resolved: **${String(resp.kind ?? "ok")}**${label}`;
        const entries = historyBySession[sid] ?? [];
        const aid = `a-${Date.now()}`;
        entries.push({ id: aid, type: "message", role: "assistant", text: ack });
        historyBySession[sid] = entries;
        emit(hostId, "chat.settled", {
          sessionId: sid,
          payload: { aborted: false, text: ack, hasAssistantReply: true, leafId: aid },
        });
        return { ok: true } as T;
      }
      if (method === "session.abort") {
        return { ok: true } as T;
      }
      return { ok: true } as T;
    },

    subscribeEvents(onEvent: (ev: HostEvent) => void) {
      listeners.add(onEvent);
      return () => {
        listeners.delete(onEvent);
      };
    },

    async attachPTY(
      _hostId: string,
      sessionId: string,
      cols: number,
      rows: number,
      onData: (chunk: Uint8Array) => void,
      onClose: () => void,
    ): Promise<AttachedPTY> {
      const termChannelId = nextPtyChan++;
      const enc = new TextEncoder();
      setTimeout(() => {
        onData(enc.encode(`\x1b[36m[tea-hc screen ${sessionId} ${cols}x${rows}]\x1b[0m\r\n$ `));
      }, 10);
      return {
        termChannelId,
        cols,
        rows,
        write: (data: string) => {
          onData(enc.encode(data === "\r" ? "\r\n$ " : data));
        },
        resize: (c: number, r: number) => {
          onData(enc.encode(`\r\n\x1b[90m[resized ${c}x${r}]\x1b[0m\r\n$ `));
        },
        detach: async () => {
          onClose();
        },
      };
    },
  };
}
