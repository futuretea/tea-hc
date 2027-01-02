import { describe, expect, it } from "vitest";
import { appReducer, chatKey, initialAppState } from "./reducer";

describe("appReducer state transitions and cleanup", () => {
  it("reconciles sessions.snapshot dropping closed interactions and clearing stale streaming on idle sessions", () => {
    let state = appReducer(initialAppState, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "sessions.snapshot",
        data: {
          sessions: [
            {
              id: "hc:t7",
              kind: "tea",
              title: "tea",
              cwd: "/repo",
              status: "blocked",
              hasPty: true,
              teaBound: true,
              pendingInteractions: [
                {
                  kind: "confirm",
                  requestId: "req-1",
                  category: "git-write-auth",
                  title: "Push",
                  message: "Allow push?",
                },
              ],
            },
          ],
        },
      },
    });
    expect(state.sessionsByHost["h1"]?.[0]?.pendingInteractions).toHaveLength(1);

    // Block update replaces accumulated text rather than appending fragments.
    state = appReducer(state, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "chat.block_update",
        data: { sessionId: "hc:t7", payload: { messageId: "m1", text: "token ghp_abc" } },
      },
    });
    state = appReducer(state, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "chat.block_update",
        data: { sessionId: "hc:t7", payload: { messageId: "m1", text: "token [REDACTED]" } },
      },
    });
    state = appReducer(state, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "chat.tool_event",
        data: {
          sessionId: "hc:t7",
          payload: { toolCallId: "tc-1", toolName: "bash", phase: "start", summary: "go test", isError: false },
        },
      },
    });
    expect(state.chatByKey[chatKey("h1", "hc:t7")]?.inFlightText).toBe("token [REDACTED]");
    expect(state.chatByKey[chatKey("h1", "hc:t7")]?.liveTools).toHaveLength(1);

    // Reconnect snapshot reporting idle clears stale pendingInteractions, inFlightText, and liveTools.
    state = appReducer(state, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "sessions.snapshot",
        data: {
          sessions: [
            {
              id: "hc:t7",
              kind: "tea",
              title: "tea",
              cwd: "/repo",
              status: "idle",
              hasPty: true,
              teaBound: true,
              pendingInteractions: [],
            },
          ],
        },
      },
    });
    expect(state.sessionsByHost["h1"]?.[0]?.pendingInteractions).toHaveLength(0);
    expect(state.chatByKey[chatKey("h1", "hc:t7")]?.inFlightText).toBe("");
    expect(state.chatByKey[chatKey("h1", "hc:t7")]?.liveTools).toHaveLength(0);
  });

  it("rolls back failed optimistic user message and prunes chat state on session.removed and remove_host", () => {
    let state = appReducer(initialAppState, {
      type: "append_local_user",
      hostId: "h1",
      sessionId: "hc:t1",
      text: "optimistic prompt",
      entryId: "tmp-1",
    });
    expect(state.chatByKey[chatKey("h1", "hc:t1")]?.entries).toHaveLength(1);

    state = appReducer(state, {
      type: "remove_local_user",
      hostId: "h1",
      sessionId: "hc:t1",
      entryId: "tmp-1",
    });
    expect(state.chatByKey[chatKey("h1", "hc:t1")]?.entries).toHaveLength(0);

    // Populate two hosts and verify session.removed and remove_host isolate cleanup cleanly.
    state = appReducer(state, {
      type: "set_status",
      status: { hostId: "h1", state: "connected", transport: "relay", rttMs: 12 },
    });
    state = appReducer(state, {
      type: "set_status",
      status: { hostId: "h2", state: "connected", transport: "local", rttMs: 1 },
    });
    state = appReducer(state, {
      type: "append_local_user",
      hostId: "h2",
      sessionId: "hc:t2",
      text: "keep h2",
      entryId: "keep-1",
    });

    state = appReducer(state, {
      type: "host_event",
      ev: { hostId: "h1", event: "session.removed", data: { sessionId: "hc:t1" } },
    });
    expect(state.chatByKey[chatKey("h1", "hc:t1")]).toBeUndefined();

    state = appReducer(state, {
      type: "append_local_user",
      hostId: "h1",
      sessionId: "hc:t9",
      text: "drop with host",
      entryId: "drop-1",
    });
    state = appReducer(state, { type: "remove_host", hostId: "h1" });
    expect(state.statusByHost["h1"]).toBeUndefined();
    expect(state.sessionsByHost["h1"]).toBeUndefined();
    expect(state.chatByKey[chatKey("h1", "hc:t9")]).toBeUndefined();
    expect(state.statusByHost["h2"]?.state).toBe("connected");
    expect(state.chatByKey[chatKey("h2", "hc:t2")]?.entries).toHaveLength(1);
  });

  it("handles chat.settled with error and interaction open/close status transitions", () => {
    let state = appReducer(initialAppState, {
      type: "set_sessions",
      hostId: "h1",
      sessions: [
        {
          id: "hc:t1",
          kind: "tea",
          title: "tea",
          cwd: "/repo",
          status: "running",
          hasPty: true,
          teaBound: true,
          pendingInteractions: [],
        },
      ],
    });
    state = appReducer(state, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "interaction.open",
        data: {
          sessionId: "hc:t1",
          payload: {
            request: {
              kind: "confirm",
              requestId: "r-1",
              category: "git-write-auth",
              title: "Commit",
              message: "Allow?",
            },
          },
        },
      },
    });
    expect(state.sessionsByHost["h1"]?.[0]?.status).toBe("blocked");

    state = appReducer(state, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "interaction.closed",
        data: { sessionId: "hc:t1", payload: { requestId: "r-1" } },
      },
    });
    expect(state.sessionsByHost["h1"]?.[0]?.status).toBe("idle");

    state = appReducer(state, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "chat.settled",
        data: {
          sessionId: "hc:t1",
          payload: { text: "Partial reply", error: "upstream timeout", leafId: "leaf-5" },
        },
      },
    });
    const chat = state.chatByKey[chatKey("h1", "hc:t1")];
    expect(chat?.leafId).toBe("leaf-5");
    expect(chat?.entries[0]?.text).toContain("Partial reply");
    expect(chat?.entries[0]?.text).toContain("**Error:** upstream timeout");
  });

  it("handles task.upsert and task.removed events cleanly", () => {
    let state = appReducer(initialAppState, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "task.upsert",
        data: {
          id: "task-001122334455",
          agent: "codex",
          status: "running",
          approvalSupported: false,
          sessionSupported: true,
          cancelSupported: true,
          timeoutSec: 1800,
          createdAt: "2027-01-02T08:00:00Z",
          updatedAt: "2027-01-02T08:00:01Z",
          logBytes: 12,
        },
      },
    });
    expect(state.tasksByHost["h1"]?.[0]?.status).toBe("running");

    state = appReducer(state, {
      type: "host_event",
      ev: {
        hostId: "h1",
        event: "task.removed",
        data: { taskId: "task-001122334455" },
      },
    });
    expect(state.tasksByHost["h1"]).toHaveLength(0);
  });
});
