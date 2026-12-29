import { describe, expect, it, vi } from "vitest";
import { MyGoTransport } from "./mygo";

describe("MyGoTransport IPC bridge", () => {
  it("serializes requests, parses subscribed events, and round-trips PTY base64 frames", async () => {
    const channels: Array<{
      onmessage: ((v: unknown) => void) | null;
      onclose: (() => void) | null;
      closed: boolean;
      close: ReturnType<typeof vi.fn>;
    }> = [];

    const callMock = vi.fn(async (method: string, ..._args: unknown[]) => {
      if (method === "DesktopAPI.ListHosts") {
        return [{ id: "local", name: "Local", isLocal: true }];
      }
      if (method === "DesktopAPI.Request") {
        return JSON.stringify({ ok: true, count: 2 });
      }
      if (method === "DesktopAPI.OpenPTY") {
        return { termChannelId: 7, cols: 100, rows: 30 };
      }
      return undefined;
    });

    const rt = {
      call: callMock as <T = unknown>(method: string, ...args: unknown[]) => Promise<T>,
      channel<T = unknown>(onmessage?: (value: T) => void) {
        const ch = {
          onmessage: (onmessage as ((v: unknown) => void) | null) ?? null,
          onclose: null as (() => void) | null,
          closed: false,
          close: vi.fn(() => {
            ch.closed = true;
          }),
        };
        channels.push(ch);
        return ch;
      },
    };

    const transport = new MyGoTransport(rt);
    expect(await transport.listHosts()).toEqual([{ id: "local", name: "Local", isLocal: true }]);

    const res = await transport.request<{ ok: boolean; count: number }>("local", "sessions.list", { all: true });
    expect(res).toEqual({ ok: true, count: 2 });
    expect(callMock).toHaveBeenCalledWith("DesktopAPI.Request", "local", "sessions.list", JSON.stringify({ all: true }));

    // SubscribeEvents parses JSON dataJSON payloads and cleans up on unsubscribe.
    const seenEvents: unknown[] = [];
    const unsub = transport.subscribeEvents((ev) => seenEvents.push(ev));
    channels[0]?.onmessage?.({ hostId: "local", event: "session.upsert", seq: 3, dataJSON: `{"id":"hc:t1"}` });
    expect(seenEvents).toEqual([{ hostId: "local", event: "session.upsert", seq: 3, data: { id: "hc:t1" } }]);
    unsub();
    expect(channels[0]?.close).toHaveBeenCalled();

    // attachPTY decodes base64 output, encodes UTF-8 input, resizes, and detaches cleanly.
    const ptyChunks: string[] = [];
    let closedCount = 0;
    const pty = await transport.attachPTY(
      "local",
      "hc:t1",
      100,
      30,
      (bytes) => ptyChunks.push(new TextDecoder().decode(bytes)),
      () => {
        closedCount += 1;
      },
    );
    expect(pty.termChannelId).toBe(7);

    // Deliver base64 UTF-8 payload ("你好") + closed signal.
    const helloB64 = btoa(String.fromCharCode(...new TextEncoder().encode("你好")));
    channels[1]?.onmessage?.({ hostId: "local", termChannelId: 7, dataBase64: helloB64, closed: true });
    expect(ptyChunks).toEqual(["你好"]);
    expect(closedCount).toBe(1);

    pty.write("hi");
    expect(callMock).toHaveBeenCalledWith("DesktopAPI.WritePTY", "local", 7, btoa("hi"));
    pty.resize(120, 40);
    expect(callMock).toHaveBeenCalledWith("DesktopAPI.ResizePTY", "local", 7, 120, 40);

    await pty.detach();
    expect(channels[1]?.close).toHaveBeenCalled();
    expect(callMock).toHaveBeenCalledWith("DesktopAPI.DetachPTY", "local", 7);
  });
});
