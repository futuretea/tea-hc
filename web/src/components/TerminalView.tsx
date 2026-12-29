import { useEffect, useRef, useState } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import type { AttachedPTY, TeaHcTransport } from "../transport/types";

interface TerminalViewProps {
  transport: TeaHcTransport;
  hostId: string;
  sessionId: string;
  theme: "dark" | "light";
}

function terminalTheme(theme: "dark" | "light") {
  return theme === "dark"
    ? { background: "#0d1117", foreground: "#e6edf3", cursor: "#2dd4bf" }
    : { background: "#ffffff", foreground: "#1f2328", cursor: "#0d9488" };
}

export function TerminalView({ transport, hostId, sessionId, theme }: TerminalViewProps) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const themeRef = useRef(theme);
  themeRef.current = theme;
  const [statusMsg, setStatusMsg] = useState("Connecting terminal...");

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    const term = new Terminal({
      cursorBlink: true,
      fontFamily: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace",
      fontSize: 13,
      theme: terminalTheme(themeRef.current),
    });
    termRef.current = term;
    const fitAddon = new FitAddon();
    term.loadAddon(fitAddon);
    term.open(el);
    fitAddon.fit();

    let attached: AttachedPTY | null = null;
    let disposed = false;

    const onDataDisp = term.onData((data) => {
      attached?.write(data);
    });

    const cols = Math.max(20, term.cols || 80);
    const rows = Math.max(8, term.rows || 24);
    setStatusMsg(`Attaching ${sessionId} (${cols}x${rows})...`);

    void transport
      .attachPTY(
        hostId,
        sessionId,
        cols,
        rows,
        (chunk) => {
          if (!disposed) term.write(chunk);
        },
        () => {
          if (!disposed) setStatusMsg("Terminal disconnected");
        },
      )
      .then((handle) => {
        if (disposed) {
          void handle.detach();
          return;
        }
        attached = handle;
        setStatusMsg(`Attached ${sessionId} (${handle.cols}x${handle.rows})`);
      })
      .catch((err) => {
        if (!disposed) {
          setStatusMsg(`Terminal attach failed: ${err instanceof Error ? err.message : String(err)}`);
        }
      });

    let resizeTimer: ReturnType<typeof setTimeout> | null = null;
    const ro = new ResizeObserver(() => {
      if (resizeTimer) clearTimeout(resizeTimer);
      resizeTimer = setTimeout(() => {
        if (disposed) return;
        fitAddon.fit();
        if (attached && term.cols > 0 && term.rows > 0) {
          attached.resize(term.cols, term.rows);
          setStatusMsg(`Attached ${sessionId} (${term.cols}x${term.rows})`);
        }
      }, 60);
    });
    ro.observe(el);

    return () => {
      disposed = true;
      if (resizeTimer) clearTimeout(resizeTimer);
      ro.disconnect();
      onDataDisp.dispose();
      if (attached) void attached.detach();
      termRef.current = null;
      term.dispose();
    };
  }, [transport, hostId, sessionId]);

  useEffect(() => {
    if (termRef.current) {
      termRef.current.options.theme = terminalTheme(theme);
    }
  }, [theme]);

  return (
    <div className="terminal-pane" data-testid="terminal-pane">
      <div className="terminal-statusbar mono">{statusMsg}</div>
      <div className="terminal-canvas" ref={containerRef} />
    </div>
  );
}
