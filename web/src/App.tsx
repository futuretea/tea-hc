import { useEffect, useMemo, useState } from "react";
import { ChatView } from "./components/ChatView";
import { InboxSidebar } from "./components/InboxSidebar";
import { PairHostModal } from "./components/PairHostModal";
import { TerminalView } from "./components/TerminalView";
import { ConnectionBanner, EmptyWorkspace, WorkspaceHeader } from "./components/WorkspaceChrome";
import type { AppAction, SessionChatState } from "./state/reducer";
import { useWorkbenchController } from "./state/useWorkbench";
import { createDefaultTransport } from "./transport/mygo";
import type { ModelInfo, SessionItem, TeaHcTransport } from "./transport/types";

interface AppProps {
  transport?: TeaHcTransport;
}

function getInitialTheme(): "dark" | "light" {
  if (typeof window !== "undefined" && window.matchMedia?.("(prefers-color-scheme: light)").matches) {
    return "light";
  }
  return "dark";
}

function makeTempEntryId(): string {
  return `local-${Date.now()}-${Math.random().toString(16).slice(2, 6)}`;
}

interface ActiveSessionPaneProps {
  transport: TeaHcTransport;
  hostId: string;
  hostConnected: boolean;
  session?: SessionItem;
  chat: SessionChatState;
  models: ModelInfo[];
  viewMode: "chat" | "screen";
  theme: "dark" | "light";
  dispatch: React.Dispatch<AppAction>;
  onCreateSession: (kind: "tea" | "shell") => Promise<void>;
  onOpenPairModal: () => void;
  onLoadMore: () => Promise<void>;
}

function ActiveSessionPane(props: ActiveSessionPaneProps) {
  const { transport, hostId, hostConnected, session, viewMode, theme, dispatch } = props;
  if (!session) {
    return (
      <EmptyWorkspace
        hostConnected={hostConnected}
        onCreateSession={props.onCreateSession}
        onOpenPairModal={props.onOpenPairModal}
      />
    );
  }
  if (viewMode !== "chat" || !session.teaBound) {
    return (
      <TerminalView
        transport={transport}
        hostId={hostId}
        sessionId={session.id}
        hostConnected={hostConnected}
        theme={theme}
      />
    );
  }
  return (
    <ChatView
      hostId={hostId}
      session={session}
      chat={props.chat}
      models={props.models}
      disabled={!hostConnected}
      onLoadMore={props.onLoadMore}
      onSendPrompt={async (text, deliverAs) => {
        const entryId = makeTempEntryId();
        dispatch({ type: "append_local_user", hostId, sessionId: session.id, text, entryId });
        try {
          await transport.request(hostId, "session.prompt", {
            sessionId: session.id,
            text,
            ...(deliverAs ? { deliverAs } : {}),
          });
        } catch (err) {
          dispatch({ type: "remove_local_user", hostId, sessionId: session.id, entryId });
          throw err;
        }
      }}
      onAbort={() => transport.request(hostId, "session.abort", { sessionId: session.id }).then(() => undefined)}
      onSelectModel={(provider, modelId) =>
        transport.request(hostId, "session.set_model", { sessionId: session.id, provider, modelId }).then(() => undefined)
      }
      onSelectThinking={(level) =>
        transport.request(hostId, "session.set_thinking", { sessionId: session.id, level }).then(() => undefined)
      }
      onRespondInteraction={async (requestId, response) => {
        await transport.request(hostId, "interaction.respond", { sessionId: session.id, requestId, response });
      }}
    />
  );
}

function WorkbenchMainPanel({
  transport,
  wb,
  theme,
  onToggleSidebar,
  onOpenPairModal,
}: {
  transport: TeaHcTransport;
  wb: ReturnType<typeof useWorkbenchController>;
  theme: "dark" | "light";
  onToggleSidebar: () => void;
  onOpenPairModal: () => void;
}) {
  return (
    <main className="main-panel">
      <ConnectionBanner status={wb.activeStatus} />
      <WorkspaceHeader
        hostName={wb.activeHostName}
        activeSession={wb.activeSession}
        effectiveViewMode={wb.effectiveViewMode}
        onToggleSidebar={onToggleSidebar}
        onChangeViewMode={wb.setViewMode}
        onKillSession={wb.killSession}
      />
      <ActiveSessionPane
        transport={transport}
        hostId={wb.activeHostId}
        hostConnected={wb.hostConnected}
        session={wb.activeSession}
        chat={wb.activeChat}
        models={wb.models}
        viewMode={wb.effectiveViewMode}
        theme={theme}
        dispatch={wb.dispatch}
        onCreateSession={(kind) => wb.createSession(kind)}
        onOpenPairModal={onOpenPairModal}
        onLoadMore={wb.loadMore}
      />
    </main>
  );
}

export function App({ transport: injectedTransport }: AppProps) {
  const transport = useMemo(() => injectedTransport ?? createDefaultTransport(), [injectedTransport]);
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [pairOpen, setPairOpen] = useState(false);
  const [theme, setTheme] = useState<"dark" | "light">(getInitialTheme);
  const wb = useWorkbenchController(transport);

  useEffect(() => {
    document.documentElement.dataset.theme = theme;
  }, [theme]);

  return (
    <div className="workbench-shell">
      <InboxSidebar
        hosts={wb.hosts}
        activeHostId={wb.activeHostId}
        status={wb.activeStatus}
        sessions={wb.sessions}
        activeSessionId={wb.effectiveSessionId}
        defaultCwd={wb.activeSession?.cwd ?? ""}
        open={sidebarOpen}
        hostConnected={wb.hostConnected}
        theme={theme}
        onSelectHost={wb.selectHost}
        onOpenPairModal={() => setPairOpen(true)}
        onRemoveHost={wb.removeHost}
        onSelectSession={(sid) => {
          wb.selectSession(sid);
          setSidebarOpen(false);
        }}
        onCreateSession={wb.createSession}
        onKillSession={wb.killSession}
        onToggleTheme={() => setTheme((t) => (t === "dark" ? "light" : "dark"))}
        onCloseMobile={() => setSidebarOpen(false)}
      />
      <WorkbenchMainPanel
        transport={transport}
        wb={wb}
        theme={theme}
        onToggleSidebar={() => setSidebarOpen((o) => !o)}
        onOpenPairModal={() => setPairOpen(true)}
      />
      <PairHostModal open={pairOpen} onClose={() => setPairOpen(false)} onAddHost={wb.addHost} />
    </div>
  );
}
