import { useEffect, useRef, useState } from "react";
import { Terminal, type ITheme } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import type { AttachedPTY, TeaHcTransport } from "../transport/types";

interface TerminalViewProps {
  transport: TeaHcTransport;
  hostId: string;
  sessionId: string;
  hostConnected: boolean;
  theme: "dark" | "light";
}

type TelemetryBadge = { text: string; state: "connecting" | "live" | "closed" };

function terminalTheme(theme: "dark" | "light"): ITheme {
  if (theme === "dark") {
    return {
      background: "#15171b",
      foreground: "#e4e7ee",
      cursor: "#14b8a6",
      cursorAccent: "#15171b",
      selectionBackground: "rgba(20, 184, 166, 0.28)",
      black: "#20242c",
      red: "#f87171",
      green: "#4ade80",
      yellow: "#facc15",
      blue: "#60a5fa",
      magenta: "#c084fc",
      cyan: "#2dd4bf",
      white: "#d4d8e1",
      brightBlack: "#68707d",
      brightRed: "#fca5a5",
      brightGreen: "#86efac",
      brightYellow: "#fde047",
      brightBlue: "#93c5fd",
      brightMagenta: "#d8b4fe",
      brightCyan: "#5eead4",
      brightWhite: "#f8fafc",
    };
  }
  return {
    background: "#fafaf9",
    foreground: "#1c1f24",
    cursor: "#0d8a7c",
    cursorAccent: "#fafaf9",
    selectionBackground: "rgba(13, 138, 124, 0.20)",
    black: "#27272a",
    red: "#dc2626",
    green: "#15803d",
    yellow: "#a16207",
    blue: "#2563eb",
    magenta: "#7e22ce",
    cyan: "#0f766e",
    white: "#d4d4d8",
    brightBlack: "#71717a",
    brightRed: "#ef4444",
    brightGreen: "#16a34a",
    brightYellow: "#ca8a04",
    brightBlue: "#3b82f6",
    brightMagenta: "#9333ea",
    brightCyan: "#0d9488",
    brightWhite: "#fafafa",
  };
}

function observeTerminalResize(
  el: HTMLDivElement,
  term: Terminal,
  fitAddon: FitAddon,
  shortId: string,
  getAttached: () => AttachedPTY | null,
  isDisposed: () => boolean,
  setBadge: (b: TelemetryBadge) => void,
): () => void {
  let resizeTimer: ReturnType<typeof setTimeout> | null = null;
  const ro = new ResizeObserver(() => {
    if (resizeTimer) clearTimeout(resizeTimer);
    resizeTimer = setTimeout(() => {
      if (isDisposed()) return;
      fitAddon.fit();
      const attached = getAttached();
      if (attached && term.cols > 0 && term.rows > 0) {
        attached.resize(term.cols, term.rows);
        setBadge({ text: `${shortId} ${term.cols}x${term.rows}`, state: "live" });
      }
    }, 60);
  });
  ro.observe(el);
  return () => {
    if (resizeTimer) clearTimeout(resizeTimer);
    ro.disconnect();
  };
}

function attachRemoteTerminal(
  transport: TeaHcTransport,
  hostId: string,
  sessionId: string,
  shortId: string,
  term: Terminal,
  isDisposed: () => boolean,
  onAttached: (h: AttachedPTY | null) => void,
  setBadge: (b: TelemetryBadge) => void,
) {
  const cols = Math.max(20, term.cols || 80);
  const rows = Math.max(8, term.rows || 24);
  setBadge({ text: `${shortId} ${cols}x${rows}`, state: "connecting" });
  void transport
    .attachPTY(
      hostId,
      sessionId,
      cols,
      rows,
      (chunk) => {
        if (!isDisposed()) term.write(chunk);
      },
      () => {
        onAttached(null);
        if (!isDisposed()) setBadge({ text: `${shortId} disconnected`, state: "closed" });
      },
    )
    .then((handle) => {
      if (isDisposed()) {
        void handle.detach();
        return;
      }
      onAttached(handle);
      setBadge({ text: `${shortId} ${handle.cols}x${handle.rows}`, state: "live" });
    })
    .catch((err) => {
      onAttached(null);
      if (!isDisposed()) {
        setBadge({ text: `Attach failed: ${err instanceof Error ? err.message : String(err)}`, state: "closed" });
      }
    });
}

function mountAttachedTerminal(
  el: HTMLDivElement,
  transport: TeaHcTransport,
  hostId: string,
  sessionId: string,
  initialTheme: "dark" | "light",
  setBadge: (b: TelemetryBadge) => void,
): { term: Terminal; dispose: () => void } {
  const term = new Terminal({
    cursorBlink: true,
    fontFamily: '"SF Mono", ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace',
    fontSize: 13,
    lineHeight: 1.35,
    theme: terminalTheme(initialTheme),
  });
  const fitAddon = new FitAddon();
  term.loadAddon(fitAddon);
  term.open(el);
  fitAddon.fit();

  let attached: AttachedPTY | null = null;
  let disposed = false;
  const shortId = sessionId.replace(/^hc:/, "");
  const onDataDisp = term.onData((data) => attached?.write(data));
  attachRemoteTerminal(transport, hostId, sessionId, shortId, term, () => disposed, (h) => { attached = h; }, setBadge);
  const stopResize = observeTerminalResize(el, term, fitAddon, shortId, () => attached, () => disposed, setBadge);

  return {
    term,
    dispose: () => {
      disposed = true;
      stopResize();
      onDataDisp.dispose();
      if (attached) void attached.detach();
      term.dispose();
    },
  };
}

export function TerminalView({ transport, hostId, sessionId, hostConnected, theme }: TerminalViewProps) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const themeRef = useRef(theme);
  themeRef.current = theme;
  const prevConnectedRef = useRef(hostConnected);
  const [badge, setBadge] = useState<TelemetryBadge>({ text: "Connecting...", state: "connecting" });
  const [attachSeq, setAttachSeq] = useState(0);

  useEffect(() => {
    const wasConnected = prevConnectedRef.current;
    prevConnectedRef.current = hostConnected;
    if (!wasConnected && hostConnected) {
      setAttachSeq((n) => n + 1);
    }
  }, [hostConnected]);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const mounted = mountAttachedTerminal(el, transport, hostId, sessionId, themeRef.current, setBadge);
    termRef.current = mounted.term;
    return () => {
      termRef.current = null;
      mounted.dispose();
    };
  }, [transport, hostId, sessionId, attachSeq]);

  useEffect(() => {
    if (termRef.current) termRef.current.options.theme = terminalTheme(theme);
  }, [theme]);

  return (
    <div className="terminal-pane" data-testid="terminal-pane">
      <div className="terminal-canvas" ref={containerRef} />
      <div className={`terminal-telemetry mono telemetry-${badge.state}`} aria-live="polite">
        <span>{badge.text}</span>
        {badge.state === "closed" && hostConnected && (
          <button
            type="button"
            className="terminal-reconnect-btn"
            onClick={() => setAttachSeq((n) => n + 1)}
          >
            Reconnect
          </button>
        )}
      </div>
    </div>
  );
}
