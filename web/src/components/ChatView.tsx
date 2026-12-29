import { useCallback, useEffect, useRef, useState } from "react";
import { type SessionChatState, chatKey } from "../state/reducer";
import type { ModelInfo, SessionItem, ToolActivity, TranscriptEntry } from "../transport/types";
import { ComposerDock } from "./ComposerDock";
import { IconArrowDown, IconChevronRight, IconTea } from "./Icons";
import { InteractionBar } from "./InteractionBar";
import { MarkdownContent } from "./MarkdownContent";

interface ChatViewProps {
  hostId: string;
  session: SessionItem;
  chat: SessionChatState;
  models: ModelInfo[];
  disabled: boolean;
  onLoadMore: () => Promise<void>;
  onSendPrompt: (text: string, deliverAs?: "steer" | "followUp") => Promise<void>;
  onAbort: () => Promise<void>;
  onSelectModel: (provider: string, modelId: string) => Promise<void>;
  onSelectThinking: (level: string) => Promise<void>;
  onRespondInteraction: (requestId: string, response: unknown) => Promise<void>;
}

function ToolResultEntry({ entry }: { entry: TranscriptEntry }) {
  return (
    <details className={`process-block ${entry.isError ? "is-error" : ""}`} open={Boolean(entry.isError)}>
      <summary className="process-summary">
        <IconChevronRight size={13} className="process-chevron" />
        <span className="process-name mono">{entry.toolName || "tool"}</span>
        <span className={`process-pill ${entry.isError ? "pill-error" : "pill-done"}`}>
          {entry.isError ? "failed" : "done"}
        </span>
      </summary>
      {entry.text && <pre className="process-output mono">{entry.text}</pre>}
    </details>
  );
}

function TimelineEntryView({ entry }: { entry: TranscriptEntry }) {
  if (entry.type === "compaction" || entry.type === "branch_summary") {
    return (
      <div className="timeline-divider">
        <span className="timeline-divider-label">{entry.type.replace("_", " ")}</span>
        {entry.summary && <p className="timeline-divider-summary">{entry.summary}</p>}
      </div>
    );
  }
  if (entry.role === "toolResult") return <ToolResultEntry entry={entry} />;
  if (entry.role === "user") {
    return (
      <article className="turn-intent">
        <div className="turn-intent-label">You</div>
        {entry.text && <MarkdownContent source={entry.text} />}
      </article>
    );
  }
  return (
    <article className="turn-delivery">
      <div className="turn-delivery-header">
        <span className="delivery-author">Tea</span>
        {entry.toolCalls && entry.toolCalls.length > 0 && (
          <div className="tool-call-chips">
            {entry.toolCalls.map((tc) => (
              <span key={tc.id} className="tool-chip mono">{tc.name}</span>
            ))}
          </div>
        )}
      </div>
      {entry.text && <MarkdownContent source={entry.text} />}
    </article>
  );
}

function LiveToolsList({ tools }: { tools: ToolActivity[] }) {
  if (tools.length === 0) return null;
  return (
    <div className="live-tools-group">
      {tools.map((t) => {
        const pillClass = t.isError ? "pill-error" : t.phase === "end" ? "pill-done" : "pill-running";
        const pillText = t.isError ? "failed" : t.phase === "end" ? "done" : "running";
        return (
          <details key={t.toolCallId} className={`process-block ${t.isError ? "is-error" : ""}`} open={t.isError}>
            <summary className="process-summary">
              <IconChevronRight size={13} className="process-chevron" />
              <span className="process-name mono">{t.toolName}</span>
              <span className={`process-pill ${pillClass}`}>{pillText}</span>
            </summary>
            {t.summary && <pre className="process-output mono">{t.summary}</pre>}
          </details>
        );
      })}
    </div>
  );
}

function ChatTimelineContent({
  chat,
  loadingMore,
  onLoadMore,
  bottomRef,
}: {
  chat: SessionChatState;
  loadingMore: boolean;
  onLoadMore: () => void;
  bottomRef: React.RefObject<HTMLDivElement | null>;
}) {
  const isEmpty = chat.entries.length === 0 && !chat.inFlightText && chat.liveTools.length === 0;
  return (
    <div className="chat-column">
      {chat.hasMore && (
        <div className="load-more-row">
          <button type="button" className="btn-subtle btn-xs" disabled={loadingMore} onClick={onLoadMore}>
            {loadingMore ? "Loading..." : "Load older messages"}
          </button>
        </div>
      )}
      {isEmpty && (
        <div className="chat-empty">
          <div className="empty-icon-wrap">
            <IconTea size={22} />
          </div>
          <h3>Start a task with Tea</h3>
          <p>Delegate coding, debugging, or planning tasks below. Tool output stays folded until you inspect it.</p>
        </div>
      )}
      {chat.entries.map((entry) => (
        <TimelineEntryView key={entry.id} entry={entry} />
      ))}
      <LiveToolsList tools={chat.liveTools} />
      {chat.inFlightText && (
        <article className="turn-delivery is-streaming" data-testid="streaming-bubble">
          <div className="turn-delivery-header">
            <span className="delivery-author">Tea</span>
            <span className="streaming-pill">
              <span className="running-pulse" />
              <span>streaming</span>
            </span>
          </div>
          <MarkdownContent source={chat.inFlightText} />
        </article>
      )}
      <div ref={bottomRef} className="timeline-bottom-anchor" />
    </div>
  );
}

function buildLiveAnnouncement(session: SessionItem, entriesCount: number): string {
  const pending = session.pendingInteractions;
  if (pending && pending.length > 0) return `Action required: ${pending[0]?.kind ?? "interaction"}`;
  if (session.status === "idle" && entriesCount > 0) return "Response complete";
  return "";
}

function useTimelineScroll(draftKey: string, chat: SessionChatState) {
  const [pinnedToBottom, setPinnedToBottom] = useState(true);
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const bottomRef = useRef<HTMLDivElement | null>(null);

  const handleScroll = useCallback(() => {
    const el = scrollRef.current;
    if (!el) return;
    setPinnedToBottom(el.scrollHeight - el.scrollTop - el.clientHeight <= 72);
  }, []);

  const scrollToBottom = useCallback((smooth = false) => {
    bottomRef.current?.scrollIntoView({ behavior: smooth ? "smooth" : "auto" });
    setPinnedToBottom(true);
  }, []);

  useEffect(() => {
    if (pinnedToBottom) bottomRef.current?.scrollIntoView({ behavior: "auto" });
  }, [chat.entries.length, chat.inFlightText, chat.liveTools.length, pinnedToBottom]);

  useEffect(() => {
    setPinnedToBottom(true);
    bottomRef.current?.scrollIntoView({ behavior: "auto" });
  }, [draftKey]);

  return { pinnedToBottom, setPinnedToBottom, scrollRef, bottomRef, handleScroll, scrollToBottom };
}

export function ChatView(props: ChatViewProps) {
  const { hostId, session, chat, models, disabled } = props;
  const draftKey = chatKey(hostId, session.id);
  const [loadingMore, setLoadingMore] = useState(false);
  const [draftsByKey, setDraftsByKey] = useState<Record<string, string>>({});
  const scroll = useTimelineScroll(draftKey, chat);

  useEffect(() => {
    setLoadingMore(false);
  }, [draftKey]);

  const handleLoadMore = useCallback(() => {
    if (loadingMore) return;
    setLoadingMore(true);
    void props.onLoadMore().catch(() => undefined).finally(() => setLoadingMore(false));
  }, [loadingMore, props.onLoadMore]);

  return (
    <div className="chat-pane">
      <div className="sr-only" aria-live="polite" aria-atomic="true">
        {buildLiveAnnouncement(session, chat.entries.length)}
      </div>
      <div ref={scroll.scrollRef} className="chat-scroll" role="log" aria-live="off" aria-label="Conversation timeline" onScroll={scroll.handleScroll}>
        <ChatTimelineContent chat={chat} loadingMore={loadingMore} onLoadMore={handleLoadMore} bottomRef={scroll.bottomRef} />
      </div>
      <div className="chat-dock-region">
        {!scroll.pinnedToBottom && (
          <button type="button" className="jump-bottom-btn" onClick={() => scroll.scrollToBottom(true)} aria-label="Jump to latest message">
            <IconArrowDown size={13} />
            <span>Latest</span>
          </button>
        )}
        <InteractionBar interactions={session.pendingInteractions ?? []} onRespond={props.onRespondInteraction} />
        <ComposerDock
          key={draftKey}
          session={session}
          models={models}
          disabled={disabled}
          draft={draftsByKey[draftKey] ?? ""}
          onDraftChange={(next) => setDraftsByKey((prev) => ({ ...prev, [draftKey]: next }))}
          onRestoreDraft={(text) => setDraftsByKey((prev) => (prev[draftKey] ? prev : { ...prev, [draftKey]: text }))}
          onSendPrompt={props.onSendPrompt}
          onAbort={props.onAbort}
          onSelectModel={props.onSelectModel}
          onSelectThinking={props.onSelectThinking}
          onBeforeSend={() => scroll.setPinnedToBottom(true)}
        />
      </div>
    </div>
  );
}
