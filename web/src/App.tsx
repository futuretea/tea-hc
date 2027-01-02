import { useCallback, useEffect, useMemo, useState } from "react";
import { ChatView } from "./components/ChatView";
import { HostControlModal } from "./components/HostControlModal";
import { InboxSidebar } from "./components/InboxSidebar";
import { PairHostModal } from "./components/PairHostModal";
import { TaskDetailView } from "./components/TaskDetailView";
import { TerminalView } from "./components/TerminalView";
import { ConnectionBanner, EmptyWorkspace, WorkspaceHeader } from "./components/WorkspaceChrome";
import type { AppAction, SessionChatState } from "./state/reducer";
import { useWorkbenchController } from "./state/useWorkbench";
import { createDefaultTransport } from "./transport/mygo";
import type { HostStatus, LocalHostServiceSnapshot, ModelInfo, PublicHostProfile, SessionItem, TeaHcTransport } from "./transport/types";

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
  activeHost?: PublicHostProfile;
  activeStatus?: HostStatus;
  hostConnected: boolean;
  session?: SessionItem;
  chat: SessionChatState;
  models: ModelInfo[];
  viewMode: "chat" | "screen";
  theme: "dark" | "light";
  dispatch: React.Dispatch<AppAction>;
  onCreateSession: (kind: "tea" | "shell") => Promise<void>;
  onRetryHost: () => void;
  onOpenPairModal: () => void;
  onOpenHostControl?: () => void;
  onLoadMore: () => Promise<void>;
}

function ActiveSessionPane(props: ActiveSessionPaneProps) {
  const { transport, hostId, hostConnected, session, viewMode, theme, dispatch } = props;
  if (!session) {
    return (
      <EmptyWorkspace
        hostConnected={hostConnected}
        activeHost={props.activeHost}
        activeStatus={props.activeStatus}
        onCreateSession={props.onCreateSession}
        onRetryHost={props.onRetryHost}
        onOpenPairModal={props.onOpenPairModal}
        onOpenHostControl={props.onOpenHostControl}
      />
    );
  }
  if (viewMode !== "chat" || !session.teaBound) {
    return <TerminalView transport={transport} hostId={hostId} sessionId={session.id} hostConnected={hostConnected} theme={theme} />;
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
          await transport.request(hostId, "session.prompt", { sessionId: session.id, text, ...(deliverAs ? { deliverAs } : {}) });
        } catch (err) {
          dispatch({ type: "remove_local_user", hostId, sessionId: session.id, entryId });
          throw err;
        }
      }}
      onAbort={() => transport.request(hostId, "session.abort", { sessionId: session.id }).then(() => undefined)}
      onSelectModel={(provider, modelId) => transport.request(hostId, "session.set_model", { sessionId: session.id, provider, modelId }).then(() => undefined)}
      onSelectThinking={(level) => transport.request(hostId, "session.set_thinking", { sessionId: session.id, level }).then(() => undefined)}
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
  onOpenHostControl,
}: {
  transport: TeaHcTransport;
  wb: ReturnType<typeof useWorkbenchController>;
  theme: "dark" | "light";
  onToggleSidebar: () => void;
  onOpenPairModal: () => void;
  onOpenHostControl?: () => void;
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
      {wb.activeTask ? (
        <TaskDetailView
          transport={transport}
          hostId={wb.activeHostId}
          task={wb.activeTask}
          hostConnected={wb.hostConnected}
          onCancelTask={wb.cancelTask}
          onOpenTeaSession={(sid) => wb.selectSession(sid)}
        />
      ) : (
        <ActiveSessionPane
          transport={transport}
          hostId={wb.activeHostId}
          activeHost={wb.activeHost}
          activeStatus={wb.activeStatus}
          hostConnected={wb.hostConnected}
          session={wb.activeSession}
          chat={wb.activeChat}
          models={wb.models}
          viewMode={wb.effectiveViewMode}
          theme={theme}
          dispatch={wb.dispatch}
          onCreateSession={(kind) => wb.createSession(kind)}
          onRetryHost={wb.retryActiveHost}
          onOpenPairModal={onOpenPairModal}
          onOpenHostControl={onOpenHostControl}
          onLoadMore={wb.loadMore}
        />
      )}
    </main>
  );
}

function useLocalHostService(transport: TeaHcTransport, localStatusState: string) {
  const [localService, setLocalService] = useState<LocalHostServiceSnapshot | null>(null);
  const fetchService = useCallback(() => {
    if (!transport.hostControl) return;
    void transport.hostControl.getService().then(setLocalService).catch(() => undefined);
  }, [transport]);

  useEffect(() => {
    fetchService();
  }, [fetchService, localStatusState]);

  useEffect(() => {
    if (!transport.hostControl) return;
    const onFocus = () => fetchService();
    const onVis = () => { if (document.visibilityState === "visible") fetchService(); };
    window.addEventListener("focus", onFocus);
    document.addEventListener("visibilitychange", onVis);
    return () => {
      window.removeEventListener("focus", onFocus);
      document.removeEventListener("visibilitychange", onVis);
    };
  }, [transport, fetchService]);

  return { localService, setLocalService };
}

export function App({ transport: injectedTransport }: AppProps) {
  const transport = useMemo(() => injectedTransport ?? createDefaultTransport(), [injectedTransport]);
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [pairOpen, setPairOpen] = useState(false);
  const [hostModalOpen, setHostModalOpen] = useState(false);
  const [theme, setTheme] = useState<"dark" | "light">(getInitialTheme);
  const wb = useWorkbenchController(transport);
  const { localService, setLocalService } = useLocalHostService(transport, wb.localStatusState);

  useEffect(() => { document.documentElement.dataset.theme = theme; }, [theme]);

  const handleServiceChanged = useCallback(
    (snap: LocalHostServiceSnapshot) => { setLocalService(snap); void wb.refreshHosts(); },
    [setLocalService, wb.refreshHosts],
  );
  const openHostControl = transport.hostControl ? () => setHostModalOpen(true) : undefined;

  return (
    <div className="workbench-shell">
      <InboxSidebar
        hosts={wb.hosts}
        activeHostId={wb.activeHostId}
        status={wb.activeStatus}
        sessions={wb.sessions}
        tasks={wb.tasks}
        pendingApprovals={wb.pendingApprovals}
        activeSessionId={wb.effectiveSessionId}
        activeTaskId={wb.activeTaskId}
        defaultCwd={wb.activeSession?.cwd ?? ""}
        open={sidebarOpen}
        hostConnected={wb.hostConnected}
        theme={theme}
        localService={localService}
        onOpenHostControl={openHostControl}
        onJumpToApproval={wb.jumpToSession}
        onSelectHost={wb.selectHost}
        onOpenPairModal={() => setPairOpen(true)}
        onRemoveHost={wb.removeHost}
        onSelectSession={(sid) => { wb.selectSession(sid); setSidebarOpen(false); }}
        onSelectTask={(tid) => { wb.selectTask(tid); setSidebarOpen(false); }}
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
        onOpenHostControl={openHostControl}
      />
      <PairHostModal open={pairOpen} onClose={() => setPairOpen(false)} onAddHost={wb.addHost} />
      {transport.hostControl && (
        <HostControlModal open={hostModalOpen} hostControl={transport.hostControl} onClose={() => setHostModalOpen(false)} onServiceChanged={handleServiceChanged} />
      )}
    </div>
  );
}
