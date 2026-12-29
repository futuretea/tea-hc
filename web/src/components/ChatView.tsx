import { useEffect, useRef, useState } from "react";
import { renderSafeMarkdown } from "../lib/markdown";
import type { SessionChatState } from "../state/reducer";
import type { ModelInfo, SessionItem } from "../transport/types";
import { InteractionBar } from "./InteractionBar";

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

export function ChatView({
  session,
  chat,
  models,
  disabled,
  onLoadMore,
  onSendPrompt,
  onAbort,
  onSelectModel,
  onSelectThinking,
  onRespondInteraction,
}: ChatViewProps) {
  const [draft, setDraft] = useState("");
  const [sending, setSending] = useState(false);
  const bottomRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    bottomRef.current?.scrollIntoView({ behavior: "auto" });
  }, [chat.entries.length, chat.inFlightText]);

  const currentModelKey = session.model ? `${session.model.provider}/${session.model.id}` : "";
  const isRunning = session.status === "running";

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const text = draft.trim();
    if (!text || sending || disabled) return;
    setSending(true);
    setDraft("");
    try {
      await onSendPrompt(text, isRunning ? "steer" : undefined);
    } finally {
      setSending(false);
    }
  };

  return (
    <div className="chat-pane">
      <div className="chat-controls">
        <label className="control-group">
          <span className="control-label">Model</span>
          <select
            className="select-control"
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
            {models.map((m) => (
              <option key={`${m.provider}/${m.id}`} value={`${m.provider}/${m.id}`}>
                {m.name || m.id}
              </option>
            ))}
          </select>
        </label>

        <label className="control-group">
          <span className="control-label">Effort</span>
          <select
            className="select-control"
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

        <span className="session-cwd-pill mono" title={session.cwd}>
          {session.cwd}
        </span>
      </div>

      <div className="chat-timeline" role="log" aria-live="polite">
        {chat.hasMore && (
          <div className="load-more-row">
            <button type="button" className="btn-ghost" onClick={() => void onLoadMore()}>
              Load older messages
            </button>
          </div>
        )}

        {chat.entries.length === 0 && !chat.inFlightText && (
          <div className="empty-state">
            <p>No messages yet. Send a prompt to start this Tea session.</p>
          </div>
        )}

        {chat.entries.map((entry) => {
          if (entry.type === "compaction" || entry.type === "branch_summary") {
            return (
              <div key={entry.id} className="system-divider">
                <span>{entry.type}</span>
                {entry.summary && <p>{entry.summary}</p>}
              </div>
            );
          }
          if (entry.role === "toolResult") {
            return (
              <details key={entry.id} className={`tool-card ${entry.isError ? "tool-error" : ""}`}>
                <summary>
                  <span className="mono">{entry.toolName || "tool"}</span>
                  <span>{entry.isError ? "failed" : "completed"}</span>
                </summary>
                {entry.text && <pre className="tool-output">{entry.text}</pre>}
              </details>
            );
          }
          const isUser = entry.role === "user";
          return (
            <article key={entry.id} className={`msg-bubble ${isUser ? "msg-user" : "msg-assistant"}`}>
              <div className="msg-role">{isUser ? "You" : "Tea"}</div>
              {entry.text && (
                <div
                  className="markdown-body"
                  dangerouslySetInnerHTML={{ __html: renderSafeMarkdown(entry.text) }}
                />
              )}
              {entry.toolCalls && entry.toolCalls.length > 0 && (
                <div className="tool-call-chips">
                  {entry.toolCalls.map((tc) => (
                    <span key={tc.id} className="tool-chip mono">
                      {tc.name}
                    </span>
                  ))}
                </div>
              )}
            </article>
          );
        })}

        {chat.liveTools.length > 0 && (
          <div className="live-tools">
            {chat.liveTools.map((t) => (
              <details key={t.toolCallId} className={`tool-card ${t.isError ? "tool-error" : ""}`}>
                <summary>
                  <span className="mono">{t.toolName}</span>
                  <span className="tool-phase">{t.phase}</span>
                </summary>
                {t.summary && <pre className="tool-output">{t.summary}</pre>}
              </details>
            ))}
          </div>
        )}

        {chat.inFlightText && (
          <article className="msg-bubble msg-assistant msg-streaming" data-testid="streaming-bubble">
            <div className="msg-role">Tea · streaming</div>
            <div
              className="markdown-body"
              dangerouslySetInnerHTML={{ __html: renderSafeMarkdown(chat.inFlightText) }}
            />
          </article>
        )}
        <div ref={bottomRef} />
      </div>

      <InteractionBar
        interactions={session.pendingInteractions ?? []}
        onRespond={onRespondInteraction}
      />

      <form className="composer" onSubmit={handleSubmit}>
        <textarea
          className="composer-input"
          rows={2}
          placeholder={isRunning ? "Send a steer message..." : "Message Tea... (Cmd/Ctrl+Enter to send)"}
          value={draft}
          disabled={disabled}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
              e.preventDefault();
              void handleSubmit(e);
            }
          }}
        />
        <div className="composer-actions">
          {isRunning && (
            <button type="button" className="btn-danger" onClick={() => void onAbort()}>
              Stop
            </button>
          )}
          <button
            type="submit"
            className="btn-primary"
            disabled={disabled || sending || !draft.trim()}
          >
            {isRunning ? "Steer" : "Send"}
          </button>
        </div>
      </form>
    </div>
  );
}
