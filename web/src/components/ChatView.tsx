import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import type { SessionChatState } from "../state/reducer";
import type { ModelInfo, SessionItem, ToolActivity, TranscriptEntry } from "../transport/types";
import { IconArrowDown, IconChevronRight, IconSend, IconSpark, IconStop, IconTea } from "./Icons";
import { InteractionBar } from "./InteractionBar";
import { MarkdownContent } from "./MarkdownContent";

const THINKING_LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh"] as const;

interface ChatViewProps {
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

function TimelineEntryView({ entry }: { entry: TranscriptEntry }) {
  if (entry.type === "compaction" || entry.type === "branch_summary") {
    return (
      <div className="timeline-divider">
        <span className="timeline-divider-label">{entry.type.replace("_", " ")}</span>
        {entry.summary && <p className="timeline-divider-summary">{entry.summary}</p>}
      </div>
    );
  }
  if (entry.role === "toolResult") {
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
              <span key={tc.id} className="tool-chip mono">
                {tc.name}
              </span>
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

function ModelEffortControls({
  session,
  models,
  disabled,
  onSelectModel,
  onSelectThinking,
}: {
  session: SessionItem;
  models: ModelInfo[];
  disabled: boolean;
  onSelectModel: (provider: string, modelId: string) => Promise<void>;
  onSelectThinking: (level: string) => Promise<void>;
}) {
  const currentModelKey = session.model ? `${session.model.provider}/${session.model.id}` : "";
  return (
    <div className="composer-controls">
      <label className="composer-select-wrap" title="Model">
        <span className="sr-only">Model</span>
        <select
          className="composer-select"
          value={currentModelKey}
          disabled={disabled || models.length === 0}
          onChange={(e) => {
            const [provider, ...rest] = e.target.value.split("/");
            const id = rest.join("/");
            if (provider && id) void onSelectModel(provider, id);
          }}
        >
          {models.length === 0 && session.model && (
            <option value={currentModelKey}>{session.model.name || session.model.id}</option>
          )}
          {models.length === 0 && !session.model && <option value="">Default model</option>}
          {models.map((m) => (
            <option key={`${m.provider}/${m.id}`} value={`${m.provider}/${m.id}`}>
              {m.name || m.id}
            </option>
          ))}
        </select>
      </label>

      <label className="composer-select-wrap" title="Thinking effort">
        <IconSpark size={12} className="composer-select-icon" />
        <span className="sr-only">Effort</span>
        <select
          className="composer-select"
          value={session.thinkingLevel ?? "medium"}
          disabled={disabled}
          onChange={(e) => void onSelectThinking(e.target.value)}
        >
          {THINKING_LEVELS.map((lvl) => (
            <option key={lvl} value={lvl}>
              {lvl}
            </option>
          ))}
        </select>
      </label>
    </div>
  );
}

function ComposerSubmitActions({
  disabled,
  isRunning,
  sending,
  hasDraft,
  onAbort,
}: {
  disabled: boolean;
  isRunning: boolean;
  sending: boolean;
  hasDraft: boolean;
  onAbort: () => Promise<void>;
}) {
  return (
    <div className="composer-submit-group">
      {isRunning && hasDraft && (
        <button
          type="button"
          className="composer-stop-secondary"
          title="Stop generation"
          aria-label="Stop"
          onClick={() => void onAbort()}
        >
          <IconStop size={12} />
        </button>
      )}
      {isRunning && !hasDraft ? (
        <button
          type="button"
          className="composer-morph-btn is-stop"
          title="Stop generation"
          aria-label="Stop"
          onClick={() => void onAbort()}
        >
          <IconStop size={13} />
          <span>Stop</span>
        </button>
      ) : (
        <button
          type="submit"
          className="composer-morph-btn is-send"
          disabled={disabled || sending || !hasDraft}
          aria-label={isRunning ? "Steer" : "Send"}
        >
          <IconSend size={14} />
          <span>{isRunning ? "Steer" : "Send"}</span>
        </button>
      )}
    </div>
  );
}

function ComposerDock(props: {
  session: SessionItem;
  models: ModelInfo[];
  disabled: boolean;
  onSendPrompt: (text: string, deliverAs?: "steer" | "followUp") => Promise<void>;
  onAbort: () => Promise<void>;
  onSelectModel: (provider: string, modelId: string) => Promise<void>;
  onSelectThinking: (level: string) => Promise<void>;
  onBeforeSend: () => void;
}) {
  const [draft, setDraft] = useState("");
  const [sending, setSending] = useState(false);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const isRunning = props.session.status === "running";

  useLayoutEffect(() => {
    const ta = textareaRef.current;
    if (!ta) return;
    ta.style.height = "auto";
    ta.style.height = `${Math.min(160, Math.max(40, ta.scrollHeight))}px`;
  }, [draft]);

  const handleSubmit = async (e?: React.FormEvent) => {
    e?.preventDefault();
    const text = draft.trim();
    if (!text || sending || props.disabled) return;
    setSending(true);
    setDraft("");
    props.onBeforeSend();
    try {
      await props.onSendPrompt(text, isRunning ? "steer" : undefined);
    } finally {
      setSending(false);
    }
  };

  return (
    <form className="composer-dock" onSubmit={handleSubmit}>
      <textarea
        ref={textareaRef}
        className="composer-textarea"
        rows={1}
        placeholder={isRunning ? "Send a steer message while Tea works..." : "Message Tea... (Enter to send, Shift+Enter for newline)"}
        value={draft}
        disabled={props.disabled}
        onChange={(e) => setDraft(e.target.value)}
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing) return;
          if (e.key === "Enter" && (e.metaKey || e.ctrlKey || !e.shiftKey)) {
            e.preventDefault();
            void handleSubmit();
          }
        }}
      />
      <div className="composer-toolbar">
        <ModelEffortControls
          session={props.session}
          models={props.models}
          disabled={props.disabled}
          onSelectModel={props.onSelectModel}
          onSelectThinking={props.onSelectThinking}
        />
        <ComposerSubmitActions
          disabled={props.disabled}
          isRunning={isRunning}
          sending={sending}
          hasDraft={draft.trim().length > 0}
          onAbort={props.onAbort}
        />
      </div>
    </form>
  );
}

function ChatTimelineContent({
  chat,
  onLoadMore,
  bottomRef,
}: {
  chat: SessionChatState;
  onLoadMore: () => Promise<void>;
  bottomRef: React.RefObject<HTMLDivElement | null>;
}) {
  const isEmpty = chat.entries.length === 0 && !chat.inFlightText && chat.liveTools.length === 0;
  return (
    <div className="chat-column">
      {chat.hasMore && (
        <div className="load-more-row">
          <button type="button" className="btn-subtle btn-xs" onClick={() => void onLoadMore()}>
            Load older messages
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
  if (pending && pending.length > 0) {
    return `Action required: ${pending[0]?.kind ?? "interaction"}`;
  }
  if (session.status === "idle" && entriesCount > 0) {
    return "Response complete";
  }
  return "";
}

export function ChatView(props: ChatViewProps) {
  const { session, chat, models, disabled } = props;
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
  }, [session.id]);

  return (
    <div className="chat-pane">
      <div className="sr-only" aria-live="polite" aria-atomic="true">
        {buildLiveAnnouncement(session, chat.entries.length)}
      </div>
      <div ref={scrollRef} className="chat-scroll" role="log" aria-live="off" aria-label="Conversation timeline" onScroll={handleScroll}>
        <ChatTimelineContent chat={chat} onLoadMore={props.onLoadMore} bottomRef={bottomRef} />
      </div>
      <div className="chat-dock-region">
        {!pinnedToBottom && (
          <button type="button" className="jump-bottom-btn" onClick={() => scrollToBottom(true)} aria-label="Jump to latest message">
            <IconArrowDown size={13} />
            <span>Latest</span>
          </button>
        )}
        <InteractionBar interactions={session.pendingInteractions ?? []} onRespond={props.onRespondInteraction} />
        <ComposerDock
          session={session}
          models={models}
          disabled={disabled}
          onSendPrompt={props.onSendPrompt}
          onAbort={props.onAbort}
          onSelectModel={props.onSelectModel}
          onSelectThinking={props.onSelectThinking}
          onBeforeSend={() => setPinnedToBottom(true)}
        />
      </div>
    </div>
  );
}
