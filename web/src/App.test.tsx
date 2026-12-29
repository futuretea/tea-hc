import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { renderSafeMarkdown } from "./lib/markdown";
import { appReducer, chatKey, initialAppState } from "./state/reducer";
import { App } from "./App";
import { InteractionBar } from "./components/InteractionBar";
import { createDemoTransport } from "./transport/demo";
import type { InteractionRequest } from "./transport/types";

describe("renderSafeMarkdown XSS defenses (R6)", () => {
  it("escapes raw HTML tags and strips javascript:/data: links", () => {
    const hostile = [
      `<script>window.mygo.call("DesktopAPI.RemoveHost","x")</script>`,
      `<img src=x onerror="alert(1)">`,
      `[Click me](javascript:alert(1))`,
      `[Data link](data:text/html,<script>alert(1)</script>)`,
      `[Safe](https://example.com/docs)`,
    ].join("\n\n");

    const html = renderSafeMarkdown(hostile);
    const container = document.createElement("div");
    container.innerHTML = html;
    expect(container.querySelector("script")).toBeNull();
    expect(container.querySelector("img")).toBeNull();
    const links = [...container.querySelectorAll("a")];
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe("https://example.com/docs");
    expect(links[0]?.getAttribute("rel")).toBe("noopener noreferrer");
  });
});

describe("appReducer reconnect reconciliation and streaming replacement", () => {
  it("reconciles sessions.snapshot dropping closed interactions and replaces in-flight block text", () => {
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

    // Block update replaces accumulated text rather than blindly appending unredacted fragments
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
    expect(state.chatByKey[chatKey("h1", "hc:t7")]?.inFlightText).toBe("token [REDACTED]");

    // Reconnect snapshot without req-1 drops stale card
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
  });
});

describe("App interactive plan approval and offline feedback", () => {
  it("submits selected plan option B and shows offline banner when switching to offline host", async () => {
    const demo = createDemoTransport();
    const reqSpy = vi.spyOn(demo, "request");

    render(<App transport={demo} />);

    // Plan review card with Option A & Option B should appear for initial Tea session
    const optB = await screen.findByLabelText(/Option B: P-256/);
    fireEvent.click(optB);
    fireEvent.click(screen.getByRole("button", { name: "Approve Plan" }));

    expect(reqSpy).toHaveBeenCalledWith("local-dev", "interaction.respond", {
      sessionId: "hc:t7",
      requestId: "req-plan-1",
      response: { kind: "approve", selectedOptionLabel: "Option B: P-256" },
    });

    // Switch to offline host and verify offline banner renders
    fireEvent.change(screen.getByLabelText("Select host"), { target: { value: "remote-offline" } });
    expect(await screen.findByTestId("connection-banner")).toHaveTextContent(/Host offline/i);
  });

  it("resets selected plan option state when consecutive plan_review requests replace each other", async () => {
    const onRespond = vi.fn().mockResolvedValue(undefined);
    const plan1: InteractionRequest = {
      kind: "plan_review",
      requestId: "plan-req-1",
      planId: "p1",
      revision: 1,
      title: "Plan Rev 1",
      content: "# Rev 1",
      options: [{ label: "Option A" }, { label: "Option B" }],
    };
    const plan2: InteractionRequest = {
      kind: "plan_review",
      requestId: "plan-req-2",
      planId: "p1",
      revision: 2,
      title: "Plan Rev 2",
      content: "# Rev 2",
      options: [{ label: "Option X" }, { label: "Option Y" }],
    };

    const { rerender } = render(<InteractionBar interactions={[plan1]} onRespond={onRespond} />);
    fireEvent.click(screen.getByLabelText(/Option B/));

    // Replace with rev 2 having completely different option labels (P1-9).
    rerender(<InteractionBar interactions={[plan2]} onRespond={onRespond} />);
    fireEvent.click(screen.getByRole("button", { name: "Approve Plan" }));

    expect(onRespond).toHaveBeenCalledWith("plan-req-2", {
      kind: "approve",
      selectedOptionLabel: "Option X",
    });
    await Promise.resolve();
  });

  it("renders fenced code blocks with language header and copy button without allowing XSS", () => {
    const html = renderSafeMarkdown("```go\nfmt.Println(\"<script>alert(1)</script>\")\n```");
    const container = document.createElement("div");
    container.innerHTML = html;
    expect(container.querySelector("script")).toBeNull();
    expect(container.querySelector(".md-code-lang")?.textContent).toBe("go");
    expect(container.querySelector("button[data-copy-code]")?.textContent).toBe("Copy");
  });

  it("filters sessions in sidebar and supports creating a Tea session with custom cwd", async () => {
    const demo = createDemoTransport();
    const reqSpy = vi.spyOn(demo, "request");

    render(<App transport={demo} />);
    const listbox = await screen.findByRole("listbox", { name: "Active sessions" });
    expect(within(listbox).getByText("tea-relay implementation")).toBeInTheDocument();

    const filterInput = screen.getByLabelText("Filter sessions");
    fireEvent.change(filterInput, { target: { value: "zsh" } });
    expect(within(listbox).queryByText("tea-relay implementation")).toBeNull();
    expect(within(listbox).getByText("zsh (/workspace/tea)")).toBeInTheDocument();

    fireEvent.change(filterInput, { target: { value: "" } });
    fireEvent.click(screen.getByTitle("New Tea session"));
    const cwdInput = screen.getByLabelText("Working directory");
    fireEvent.change(cwdInput, { target: { value: "/workspace/custom" } });
    fireEvent.click(screen.getByRole("button", { name: "Start Tea" }));

    expect(reqSpy).toHaveBeenCalledWith("local-dev", "session.create", {
      kind: "tea",
      cwd: "/workspace/custom",
    });
  });
});
