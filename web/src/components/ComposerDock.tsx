import { useLayoutEffect, useRef, useState } from "react";
import type { ModelInfo, SessionItem } from "../transport/types";
import { IconClose, IconSend, IconSpark, IconStop } from "./Icons";

const THINKING_LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh"] as const;

export interface ComposerDockProps {
  session: SessionItem;
  models: ModelInfo[];
  disabled: boolean;
  draft: string;
  onDraftChange: (next: string) => void;
  onRestoreDraft: (text: string) => void;
  onSendPrompt: (text: string, deliverAs?: "steer" | "followUp") => Promise<void>;
  onAbort: () => Promise<void>;
  onSelectModel: (provider: string, modelId: string) => Promise<void>;
  onSelectThinking: (level: string) => Promise<void>;
  onBeforeSend: () => void;
}

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

function renderModelOptions(session: SessionItem, models: ModelInfo[], currentModelKey: string) {
  if (models.length > 0) {
    return models.map((m) => (
      <option key={`${m.provider}/${m.id}`} value={`${m.provider}/${m.id}`}>
        {m.name || m.id}
      </option>
    ));
  }
  if (session.model) {
    return <option value={currentModelKey}>{session.model.name || session.model.id}</option>;
  }
  return <option value="">Default model</option>;
}

function ModelEffortControls({
  session,
  models,
  disabled,
  onSelectModel,
  onSelectThinking,
  onActionError,
}: {
  session: SessionItem;
  models: ModelInfo[];
  disabled: boolean;
  onSelectModel: (provider: string, modelId: string) => Promise<void>;
  onSelectThinking: (level: string) => Promise<void>;
  onActionError: (msg: string) => void;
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
            if (provider && id) void onSelectModel(provider, id).catch((err) => onActionError(errorMessage(err)));
          }}
        >
          {renderModelOptions(session, models, currentModelKey)}
        </select>
      </label>

      <label className="composer-select-wrap" title="Thinking effort">
        <IconSpark size={12} className="composer-select-icon" />
        <span className="sr-only">Effort</span>
        <select
          className="composer-select"
          value={session.thinkingLevel ?? "medium"}
          disabled={disabled}
          onChange={(e) => void onSelectThinking(e.target.value).catch((err) => onActionError(errorMessage(err)))}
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
  onAbort: () => void;
}) {
  return (
    <div className="composer-submit-group">
      {isRunning && hasDraft && (
        <button type="button" className="composer-stop-secondary" title="Stop generation" aria-label="Stop" onClick={onAbort}>
          <IconStop size={12} />
        </button>
      )}
      {isRunning && !hasDraft ? (
        <button type="button" className="composer-morph-btn is-stop" title="Stop generation" aria-label="Stop" onClick={onAbort}>
          <IconStop size={13} />
          <span>Stop</span>
        </button>
      ) : (
        <button type="submit" className="composer-morph-btn is-send" disabled={disabled || sending || !hasDraft} aria-label={isRunning ? "Steer" : "Send"}>
          <IconSend size={14} />
          <span>{isRunning ? "Steer" : "Send"}</span>
        </button>
      )}
    </div>
  );
}

function ComposerErrorAlert({ message, onDismiss }: { message: string; onDismiss: () => void }) {
  if (!message) return null;
  return (
    <div className="composer-error" role="alert" data-testid="composer-error">
      <span>{message}</span>
      <button type="button" className="icon-btn" aria-label="Dismiss error" onClick={onDismiss}>
        <IconClose size={12} />
      </button>
    </div>
  );
}

function isComposerSubmitKey(e: React.KeyboardEvent<HTMLTextAreaElement>): boolean {
  return !e.nativeEvent.isComposing && e.key === "Enter" && (e.metaKey || e.ctrlKey || !e.shiftKey);
}

function useComposerSubmit(props: ComposerDockProps, isRunning: boolean) {
  const [sending, setSending] = useState(false);
  const [error, setError] = useState("");

  const submit = async (e?: React.FormEvent) => {
    e?.preventDefault();
    const text = props.draft.trim();
    if (!text || sending || props.disabled) return;
    setSending(true);
    setError("");
    props.onDraftChange("");
    props.onBeforeSend();
    try {
      await props.onSendPrompt(text, isRunning ? "steer" : undefined);
    } catch (err) {
      props.onRestoreDraft(text);
      setError(errorMessage(err));
    } finally {
      setSending(false);
    }
  };

  return { sending, error, setError, submit };
}

export function ComposerDock(props: ComposerDockProps) {
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const isRunning = props.session.status === "running";
  const { sending, error, setError, submit } = useComposerSubmit(props, isRunning);

  useLayoutEffect(() => {
    const ta = textareaRef.current;
    if (!ta) return;
    ta.style.height = "auto";
    ta.style.height = `${Math.min(160, Math.max(40, ta.scrollHeight))}px`;
  }, [props.draft]);

  const placeholder = isRunning
    ? "Send a steer message while Tea works..."
    : "Message Tea... (Enter to send, Shift+Enter for newline)";

  return (
    <form className="composer-dock" onSubmit={submit}>
      <ComposerErrorAlert message={error} onDismiss={() => setError("")} />
      <textarea
        ref={textareaRef}
        className="composer-textarea"
        rows={1}
        placeholder={placeholder}
        value={props.draft}
        disabled={props.disabled}
        onChange={(e) => props.onDraftChange(e.target.value)}
        onKeyDown={(e) => {
          if (isComposerSubmitKey(e)) {
            e.preventDefault();
            void submit();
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
          onActionError={setError}
        />
        <ComposerSubmitActions
          disabled={props.disabled}
          isRunning={isRunning}
          sending={sending}
          hasDraft={props.draft.trim().length > 0}
          onAbort={() => void props.onAbort().catch((err) => setError(errorMessage(err)))}
        />
      </div>
    </form>
  );
}
