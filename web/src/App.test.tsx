import { describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { renderSafeMarkdown } from "./lib/markdown";
import { App } from "./App";
import { InteractionBar } from "./components/InteractionBar";
import { PairHostModal } from "./components/PairHostModal";
import { TerminalView } from "./components/TerminalView";
import { createDemoTransport } from "./transport/demo";
import type { AttachedPTY, InteractionRequest, TeaHcTransport } from "./transport/types";

vi.mock("@xterm/xterm", () => ({
  Terminal: class MockTerminal {
    cols = 80;
    rows = 24;
    options: Record<string, unknown> = {};
    loadAddon() {}
    open() {}
    write() {}
    onData() {
      return { dispose: () => {} };
    }
    dispose() {}
  },
}));

vi.mock("@xterm/addon-fit", () => ({
  FitAddon: class MockFitAddon {
    fit() {}
  },
}));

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

  it("renders fenced code blocks with language header and copy button without allowing XSS", () => {
    const html = renderSafeMarkdown("```go\nfmt.Println(\"<script>alert(1)</script>\")\n```");
    const container = document.createElement("div");
    container.innerHTML = html;
    expect(container.querySelector("script")).toBeNull();
    expect(container.querySelector(".md-code-lang")?.textContent).toBe("go");
    expect(container.querySelector("button[data-copy-code]")?.textContent).toBe("Copy");
  });
});

describe("InteractionBar cards and error handling", () => {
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
    rerender(<InteractionBar interactions={[plan2]} onRespond={onRespond} />);
    fireEvent.click(screen.getByRole("button", { name: "Approve Plan" }));

    await waitFor(() => {
      expect(onRespond).toHaveBeenCalledWith("plan-req-2", {
        kind: "approve",
        selectedOptionLabel: "Option X",
      });
    });
  });

  it("surfaces inline error on ConfirmCard failure and submits QuestionCard answers", async () => {
    const failRespond = vi.fn().mockRejectedValue(new Error("host disconnected"));
    const confirmReq: InteractionRequest = {
      kind: "confirm",
      requestId: "c-1",
      category: "git-write-auth",
      title: "Git push",
      message: "Push to origin?",
      command: "git push origin main",
    };

    const { rerender } = render(<InteractionBar interactions={[confirmReq]} onRespond={failRespond} />);
    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("host disconnected");

    const okRespond = vi.fn().mockResolvedValue(undefined);
    const qReq: InteractionRequest = {
      kind: "question",
      requestId: "q-1",
      title: "Deployment choice",
      questions: [
        {
          id: "env",
          question: "Target environment?",
          selectionMode: "single",
          options: [
            { id: "staging", label: "Staging", recommended: true },
            { id: "prod", label: "Production", recommended: false },
          ],
        },
      ],
    };
    rerender(<InteractionBar interactions={[qReq]} onRespond={okRespond} />);
    const submitBtn = screen.getByRole("button", { name: "Submit Answer" });
    expect(submitBtn).toBeDisabled();

    fireEvent.click(screen.getByLabelText(/Staging/));
    expect(submitBtn).toBeEnabled();
    fireEvent.click(submitBtn);

    await waitFor(() => {
      expect(okRespond).toHaveBeenCalledWith("q-1", {
        kind: "submitted",
        answers: [{ questionId: "env", selectedOptionIds: ["staging"] }],
      });
    });
  });
});

describe("App interactive workflows, draft safety, and host management", () => {
  it("submits selected plan option B and shows offline banner when switching to offline host", async () => {
    const demo = createDemoTransport();
    const reqSpy = vi.spyOn(demo, "request");

    render(<App transport={demo} />);

    const optB = await screen.findByLabelText(/Option B: P-256/);
    fireEvent.click(optB);
    fireEvent.click(screen.getByRole("button", { name: "Approve Plan" }));

    await waitFor(() => {
      expect(reqSpy).toHaveBeenCalledWith("local-dev", "interaction.respond", {
        sessionId: "hc:t7",
        requestId: "req-plan-1",
        response: { kind: "approve", selectedOptionLabel: "Option B: P-256" },
      });
    });

    fireEvent.change(screen.getByLabelText("Select host"), { target: { value: "remote-offline" } });
    expect(await screen.findByTestId("connection-banner")).toHaveTextContent(/Host offline/i);
  });

  it("restores draft, rolls back optimistic bubble, and displays alert when session.prompt fails", async () => {
    const demo = createDemoTransport();
    const origRequest = demo.request.bind(demo);
    vi.spyOn(demo, "request").mockImplementation(async (hostId, method, params) => {
      if (method === "session.prompt") {
        throw new Error("rpc session.prompt (tea_unavailable): disconnected");
      }
      return origRequest(hostId, method, params);
    });

    render(<App transport={demo} />);
    const composer = await screen.findByPlaceholderText(/Message Tea/i);
    fireEvent.change(composer, { target: { value: "do not lose my prompt" } });
    fireEvent.click(screen.getByRole("button", { name: "Send" }));

    expect(await screen.findByTestId("composer-error")).toHaveTextContent("tea_unavailable");
    expect((composer as HTMLTextAreaElement).value).toBe("do not lose my prompt");
    expect(screen.queryByText("do not lose my prompt", { selector: ".turn-intent p" })).toBeNull();
  });

  it("preserves per-session drafts across session switches without leaking across repos", async () => {
    const demo = createDemoTransport();
    const origRequest = demo.request.bind(demo);
    vi.spyOn(demo, "request").mockImplementation(async (hostId, method, params) => {
      if (method === "sessions.list" && hostId === "local-dev") {
        return {
          sessions: [
            {
              id: "hc:t1",
              kind: "tea",
              title: "Repo Alpha",
              cwd: "/workspace/alpha",
              status: "idle",
              hasPty: true,
              teaBound: true,
            },
            {
              id: "hc:t2",
              kind: "tea",
              title: "Repo Beta",
              cwd: "/workspace/beta",
              status: "idle",
              hasPty: true,
              teaBound: true,
            },
          ],
        };
      }
      return origRequest(hostId, method, params);
    });

    render(<App transport={demo} />);
    const listbox = await screen.findByRole("listbox", { name: "Active sessions" });
    const composer = (await screen.findByPlaceholderText(/Message Tea/i)) as HTMLTextAreaElement;

    fireEvent.change(composer, { target: { value: "alpha draft" } });
    expect(composer.value).toBe("alpha draft");

    fireEvent.click(within(listbox).getByText("Repo Beta"));
    const betaComposer = (await screen.findByPlaceholderText(/Message Tea/i)) as HTMLTextAreaElement;
    expect(betaComposer.value).toBe("");

    fireEvent.click(within(listbox).getByText("Repo Alpha"));
    const alphaComposer = (await screen.findByPlaceholderText(/Message Tea/i)) as HTMLTextAreaElement;
    expect(alphaComposer.value).toBe("alpha draft");
  });

  it("isolates composer drafts across hosts even when both hosts share session ID hc:t1", async () => {
    const demo = createDemoTransport();
    const origRequest = demo.request.bind(demo);
    vi.spyOn(demo, "listHosts").mockResolvedValue([
      { id: "host-a", name: "Host A", isLocal: true },
      { id: "host-b", name: "Host B", relayUrl: "wss://relay.example.com" },
    ]);
    vi.spyOn(demo, "getHostStatus").mockImplementation(async (hostId) => ({
      hostId,
      state: "connected",
      transport: hostId === "host-a" ? "local" : "relay",
      rttMs: 5,
    }));
    vi.spyOn(demo, "request").mockImplementation(async (hostId, method, params) => {
      if (method === "sessions.list") {
        return {
          sessions: [
            {
              id: "hc:t1",
              kind: "tea",
              title: hostId === "host-a" ? "Alpha on A" : "Beta on B",
              cwd: "/repo",
              status: "idle",
              hasPty: true,
              teaBound: true,
            },
          ],
        };
      }
      return origRequest(hostId, method, params);
    });

    render(<App transport={demo} />);
    const composerA = (await screen.findByPlaceholderText(/Message Tea/i)) as HTMLTextAreaElement;
    fireEvent.change(composerA, { target: { value: "secret draft for host A" } });
    expect(composerA.value).toBe("secret draft for host A");

    fireEvent.change(screen.getByLabelText("Select host"), { target: { value: "host-b" } });
    await screen.findByRole("heading", { name: "Beta on B" });
    const composerB = (await screen.findByPlaceholderText(/Message Tea/i)) as HTMLTextAreaElement;
    expect(composerB.value).toBe("");
  });

  it("requires 2-step confirmation before removing a remote host", async () => {
    const demo = createDemoTransport();
    const removeSpy = vi.spyOn(demo, "removeHost");

    render(<App transport={demo} />);
    await screen.findByLabelText("Select host");
    fireEvent.change(screen.getByLabelText("Select host"), { target: { value: "remote-offline" } });

    const removeBtn = await screen.findByRole("button", { name: "Remove host" });
    fireEvent.click(removeBtn);
    expect(removeSpy).not.toHaveBeenCalled();

    const confirmBox = await screen.findByTestId("host-remove-confirm");
    fireEvent.click(within(confirmBox).getByRole("button", { name: "Cancel" }));
    expect(removeSpy).not.toHaveBeenCalled();

    fireEvent.click(removeBtn);
    const confirmBox2 = await screen.findByTestId("host-remove-confirm");
    fireEvent.click(within(confirmBox2).getByRole("button", { name: "Confirm" }));
    await waitFor(() => {
      expect(removeSpy).toHaveBeenCalledWith("remote-offline");
    });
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

    await waitFor(() => {
      expect(reqSpy).toHaveBeenCalledWith("local-dev", "session.create", {
        kind: "tea",
        cwd: "/workspace/custom",
      });
    });
  });
});

describe("PairHostModal and TerminalView reconnect behavior", () => {
  it("shows validation error on PairHostModal, clears pasted URI on close, and closes on Escape", async () => {
    const onClose = vi.fn();
    const onAddHost = vi.fn().mockRejectedValue(new Error("invalid pairing URI"));
    const { rerender } = render(<PairHostModal open={true} onClose={onClose} onAddHost={onAddHost} />);

    fireEvent.change(screen.getByLabelText("Pairing URI"), { target: { value: "tea-hc://connect?u=wss://x&k=secret" } });
    fireEvent.click(screen.getByRole("button", { name: "Pair Host" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("invalid pairing URI");

    fireEvent.keyDown(window, { key: "Escape" });
    expect(onClose).toHaveBeenCalled();

    rerender(<PairHostModal open={false} onClose={onClose} onAddHost={onAddHost} />);
    rerender(<PairHostModal open={true} onClose={onClose} onAddHost={onAddHost} />);
    expect((screen.getByLabelText("Pairing URI") as HTMLInputElement).value).toBe("");
  });

  it("reattaches TerminalView on manual Reconnect click and when host reconnects without prior close event", async () => {
    const closeRef: { current: (() => void) | null } = { current: null };
    const attachPTY = vi.fn(
      async (
        _hostId: string,
        _sessionId: string,
        cols: number,
        rows: number,
        _onData: (chunk: Uint8Array) => void,
        onClose: () => void,
      ): Promise<AttachedPTY> => {
        closeRef.current = onClose;
        return { termChannelId: 1, cols, rows, write: () => {}, resize: () => {}, detach: async () => {} };
      },
    );
    const transport = { ...createDemoTransport(), attachPTY } as TeaHcTransport;

    const { rerender } = render(
      <TerminalView transport={transport} hostId="h1" sessionId="hc:t1" hostConnected={true} theme="dark" />,
    );
    await waitFor(() => expect(attachPTY).toHaveBeenCalledTimes(1));

    // Simulate disconnect while host is still connected -> Reconnect button appears and reattaches on click.
    act(() => {
      closeRef.current?.();
    });
    const reconnectBtn = await screen.findByRole("button", { name: "Reconnect" });
    fireEvent.click(reconnectBtn);
    await waitFor(() => expect(attachPTY).toHaveBeenCalledTimes(2));

    // Simulate host flipping offline -> online even if onClose did not arrive beforehand -> auto-reattaches!
    rerender(<TerminalView transport={transport} hostId="h1" sessionId="hc:t1" hostConnected={false} theme="dark" />);
    rerender(<TerminalView transport={transport} hostId="h1" sessionId="hc:t1" hostConnected={true} theme="dark" />);
    await waitFor(() => expect(attachPTY).toHaveBeenCalledTimes(3));
  });
});

describe("Local Host Control (Local Daemon strip & 3-tab HostControlModal)", () => {
  it("manages local service with dirty-gating, 2-step stop, device pairing, audit labels, and tab reset", async () => {
    const demo = createDemoTransport();
    render(<App transport={demo} />);

    // Sidebar status strip appears with Local Daemon heading and opens modal.
    const strip = await screen.findByTestId("local-host-strip");
    expect(within(strip).getByText("Local Daemon")).toBeInTheDocument();
    expect(within(strip).getByText(/Host Online/i)).toBeInTheDocument();
    fireEvent.click(within(strip).getByTestId("manage-host-btn"));

    const modal = await screen.findByTestId("host-control-modal");
    expect(await within(modal).findByTestId("host-service-summary")).toHaveTextContent("Running (PID 48210)");

    // Save & Restart Service is disabled while form is clean, enabled after edit.
    const saveBtn = within(modal).getByRole("button", { name: "Save & Restart Service" });
    expect(saveBtn).toBeDisabled();
    fireEvent.change(within(modal).getByLabelText("Approval Webhook URL (Optional)"), {
      target: { value: "https://hooks.example.com/test" },
    });
    expect(saveBtn).not.toBeDisabled();

    // Run Doctor inside Service & Relay tab.
    fireEvent.click(within(modal).getByRole("button", { name: "Run Doctor" }));
    expect(await within(modal).findByTestId("host-doctor-results")).toHaveTextContent("daemon_state");

    // Stop Service requires 2-step confirmation before stopping.
    fireEvent.click(within(modal).getByRole("button", { name: "Stop Service" }));
    const stopConfirm = await within(modal).findByTestId("stop-service-confirm");
    fireEvent.click(within(stopConfirm).getByRole("button", { name: "Confirm Stop" }));
    await waitFor(() => {
      expect(within(modal).getByTestId("host-service-summary")).toHaveTextContent("Stopped");
    });

    // Switch to Access & Pairing tab: copy device URI, rotate key with 2-step confirm, create agent prompt, and revoke.
    fireEvent.click(within(modal).getByRole("tab", { name: "Access & Pairing" }));
    fireEvent.click(within(modal).getByRole("button", { name: "Copy Pairing URI" }));
    expect(await within(modal).findByTestId("device-copy-banner")).toHaveTextContent(/Copied device pairing URI/i);
    fireEvent.click(within(modal).getByRole("button", { name: "Rotate Key" }));
    fireEvent.click(within(modal).getByRole("button", { name: "Confirm Rotate" }));
    expect(await within(modal).findByTestId("device-copy-banner")).toHaveTextContent(/Rotated host key/i);

    expect(within(modal).getByText("chatgpt-sandbox")).toBeInTheDocument();
    fireEvent.click(within(modal).getByRole("button", { name: "Create & Copy Agent Prompt" }));
    expect(await within(modal).findByTestId("token-copy-banner")).toHaveTextContent(/Copied onboarding prompt/i);

    const revokeBtns = within(modal).getAllByRole("button", { name: "Revoke" });
    fireEvent.click(revokeBtns[0]!);
    fireEvent.click(within(modal).getByRole("button", { name: "Confirm" }));

    // Switch to Activity & Logs tab: verifies human-readable token label mapping + errors filter + daemon logs.
    fireEvent.click(within(modal).getByRole("tab", { name: "Activity & Logs" }));
    expect(within(modal).getAllByText("chatgpt-sandbox").length).toBeGreaterThanOrEqual(1);
    expect(within(modal).getByText("git status -sb")).toBeInTheDocument();
    expect(within(modal).getByText("forbidden")).toBeInTheDocument();
    fireEvent.click(within(modal).getByLabelText("Errors & denied only"));
    await waitFor(() => {
      expect(within(modal).queryByText("git status -sb")).toBeNull();
      expect(within(modal).getByText("forbidden")).toBeInTheDocument();
    });
    expect(within(modal).getByText(/relay room connected/i)).toBeInTheDocument();

    // Closing and reopening modal resets back to Service & Relay tab.
    fireEvent.click(within(modal).getByRole("button", { name: "Close host control dialog" }));
    fireEvent.click(within(strip).getByTestId("manage-host-btn"));
    const reopened = await screen.findByTestId("host-control-modal");
    expect(await within(reopened).findByTestId("host-service-summary")).toBeInTheDocument();
  });

  it("aggregates pending approvals across hosts, shows queue count, and requires 2-step confirmation to close sessions", async () => {
    const demo = createDemoTransport();
    const origRequest = demo.request.bind(demo);
    vi.spyOn(demo, "listHosts").mockResolvedValue([
      { id: "host-a", name: "Host A", isLocal: true },
      { id: "host-b", name: "Host B", relayUrl: "wss://relay.example.com" },
    ]);
    vi.spyOn(demo, "getHostStatus").mockImplementation(async (hostId) => ({
      hostId,
      state: "connected",
      transport: hostId === "host-a" ? "local" : "relay",
      rttMs: 4,
    }));
    const reqSpy = vi.spyOn(demo, "request").mockImplementation(async (hostId, method, params) => {
      if (method === "sessions.list" && hostId === "host-a") {
        return {
          sessions: [
            { id: "hc:a1", kind: "tea", title: "Local Idle", cwd: "/a", status: "idle", hasPty: true, teaBound: true },
          ],
        };
      }
      if (method === "sessions.list" && hostId === "host-b") {
        return {
          sessions: [
            {
              id: "hc:b1",
              kind: "tea",
              title: "Remote Approval Job",
              cwd: "/b",
              status: "blocked",
              hasPty: true,
              teaBound: true,
              pendingInteractions: [
                { kind: "confirm", requestId: "r1", category: "exec", title: "Run deploy", message: "Proceed?" },
                { kind: "confirm", requestId: "r2", category: "exec", title: "Second step", message: "Continue?" },
              ],
            },
          ],
        };
      }
      return origRequest(hostId, method, params);
    });

    render(<App transport={demo} />);
    const inbox = await screen.findByTestId("pending-approvals-inbox");
    expect(within(inbox).getByText("Remote Approval Job")).toBeInTheDocument();
    expect(within(inbox).getByText(/Host B/i)).toBeInTheDocument();

    // Clicking cross-host approval switches host & shows 1 of 2 queue counter.
    fireEvent.click(within(inbox).getByRole("button", { name: /Remote Approval Job/i }));
    expect(await screen.findByTestId("interaction-queue-badge")).toHaveTextContent("Pending interaction 1 of 2");

    // Closing session from header requires 2-step confirmation.
    fireEvent.click(screen.getByRole("button", { name: "Close active session" }));
    expect(reqSpy).not.toHaveBeenCalledWith("host-b", "session.kill", expect.anything());
    const killConfirm = await screen.findByTestId("header-kill-confirm");
    fireEvent.click(within(killConfirm).getByRole("button", { name: "Confirm Close" }));
    await waitFor(() => {
      expect(reqSpy).toHaveBeenCalledWith("host-b", "session.kill", { sessionId: "hc:b1" });
    });
  });

  it("tailors offline EmptyWorkspace CTA to remote vs local hosts and aligns token role checkboxes with backend policy", async () => {
    const demo = createDemoTransport();
    render(<App transport={demo} />);

    // Switching to offline remote host must NOT offer Configure This Machine.
    const select = await screen.findByLabelText("Select host");
    fireEvent.change(select, { target: { value: "remote-offline" } });
    expect(await screen.findByRole("heading", { name: "Lab Linux Box is offline" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Configure This Machine" })).toBeNull();
    expect(screen.getByRole("button", { name: "Retry Connection" })).toBeInTheDocument();

    // Token role checkboxes accurately reflect backend readonly/admin policy.
    fireEvent.click(screen.getByTestId("manage-host-btn"));
    const modal = await screen.findByTestId("host-control-modal");
    await within(modal).findByTestId("host-service-summary");
    fireEvent.click(within(modal).getByRole("tab", { name: "Access & Pairing" }));

    const roleSelect = within(modal).getByLabelText("Role");
    const execBox = within(modal).getByLabelText("Allow exec") as HTMLInputElement;
    const termBox = within(modal).getByLabelText("Terminals") as HTMLInputElement;
    const writeBox = within(modal).getByLabelText("File write") as HTMLInputElement;
    const agentBox = within(modal).getByLabelText("Agents") as HTMLInputElement;
    const approveBox = within(modal).getByLabelText("Allow approvals") as HTMLInputElement;
    const rootsInput = within(modal).getByLabelText(/Allowed Root Directories/i) as HTMLInputElement;

    // Unchecking Allow exec disables Terminals by default to prevent shell escape.
    fireEvent.click(execBox);
    expect(execBox.checked).toBe(false);
    expect(termBox.checked).toBe(false);

    fireEvent.change(roleSelect, { target: { value: "readonly" } });
    expect(execBox.checked).toBe(false);
    expect(execBox.disabled).toBe(true);
    expect(termBox.checked).toBe(false);
    expect(writeBox.checked).toBe(false);
    expect(agentBox.checked).toBe(false);
    expect(approveBox.checked).toBe(false);
    expect(approveBox.disabled).toBe(true);

    fireEvent.change(roleSelect, { target: { value: "admin" } });
    expect(execBox.checked).toBe(true);
    expect(execBox.disabled).toBe(true);
    expect(termBox.checked).toBe(true);
    expect(writeBox.checked).toBe(true);
    expect(agentBox.checked).toBe(true);
    expect(approveBox.checked).toBe(true);
    expect(approveBox.disabled).toBe(true);
    expect(rootsInput.disabled).toBe(true);
  });
});
