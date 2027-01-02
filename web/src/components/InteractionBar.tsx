import { useState } from "react";
import type { InteractionRequest, PlanApproachOption, QuestionSpec } from "../transport/types";
import { IconChevronRight } from "./Icons";
import { MarkdownContent } from "./MarkdownContent";

interface InteractionBarProps {
  interactions: InteractionRequest[];
  onRespond: (requestId: string, response: unknown) => Promise<void>;
}

function toErrText(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

export function InteractionBar({ interactions, onRespond }: InteractionBarProps) {
  if (interactions.length === 0) return null;
  const active = interactions[0]!;

  return (
    <section className="interaction-bar" aria-label="Pending interaction" data-testid="interaction-bar">
      {interactions.length > 1 && (
        <div className="interaction-queue-bar mono" data-testid="interaction-queue-badge">
          Pending interaction 1 of {interactions.length}
        </div>
      )}
      {active.kind === "confirm" && <ConfirmCard key={active.requestId} req={active} onRespond={onRespond} />}
      {active.kind === "plan_review" && (
        <PlanReviewCard key={active.requestId} req={active} onRespond={onRespond} />
      )}
      {active.kind === "question" && <QuestionCard key={active.requestId} req={active} onRespond={onRespond} />}
    </section>
  );
}

function ConfirmCard({
  req,
  onRespond,
}: {
  req: Extract<InteractionRequest, { kind: "confirm" }>;
  onRespond: (requestId: string, response: unknown) => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const submit = async (kind: "approved" | "denied") => {
    setBusy(true);
    setError("");
    try {
      await onRespond(req.requestId, { kind });
    } catch (err) {
      setError(toErrText(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="interaction-card">
      <div className="interaction-header">
        <span className="interaction-badge">Confirm: {req.category}</span>
        <strong className="interaction-title">{req.title}</strong>
      </div>
      <p className="interaction-message">{req.message}</p>
      {req.command && <pre className="interaction-code mono">{req.command}</pre>}
      {error && <p className="field-error" role="alert">{error}</p>}
      <div className="interaction-actions">
        <button type="button" className="btn-primary btn-sm" disabled={busy} onClick={() => void submit("approved")}>
          Approve
        </button>
        <button type="button" className="btn-danger btn-sm" disabled={busy} onClick={() => void submit("denied")}>
          Deny
        </button>
      </div>
    </div>
  );
}

function PlanApproachFieldset({
  requestId,
  options,
  selectedOption,
  onSelect,
}: {
  requestId: string;
  options: PlanApproachOption[];
  selectedOption: string;
  onSelect: (label: string) => void;
}) {
  return (
    <fieldset className="option-group">
      <legend className="option-group-legend">Select Approach</legend>
      {options.map((opt) => (
        <label key={opt.label} className={`option-row ${selectedOption === opt.label ? "selected" : ""}`}>
          <input
            type="radio"
            name={`plan-${requestId}`}
            value={opt.label}
            checked={selectedOption === opt.label}
            onChange={() => onSelect(opt.label)}
          />
          <span className="option-copy">
            <span className="option-title">{opt.label}</span>
            {opt.description && <span className="option-desc">{opt.description}</span>}
          </span>
        </label>
      ))}
    </fieldset>
  );
}

function PlanReviewActions({
  busy,
  revising,
  canRevise,
  onApprove,
  onStartRevise,
  onSubmitRevise,
  onClose,
}: {
  busy: boolean;
  revising: boolean;
  canRevise: boolean;
  onApprove: () => void;
  onStartRevise: () => void;
  onSubmitRevise: () => void;
  onClose: () => void;
}) {
  return (
    <div className="interaction-actions">
      <button type="button" className="btn-primary btn-sm" disabled={busy} onClick={onApprove}>
        Approve Plan
      </button>
      {!revising ? (
        <button type="button" className="btn-secondary btn-sm" disabled={busy} onClick={onStartRevise}>
          Request Revision
        </button>
      ) : (
        <button type="button" className="btn-secondary btn-sm" disabled={busy || !canRevise} onClick={onSubmitRevise}>
          Submit Revision
        </button>
      )}
      <button type="button" className="btn-ghost btn-sm" disabled={busy} onClick={onClose}>
        Close
      </button>
    </div>
  );
}

function PlanPreviewDetails({ content }: { content: string }) {
  return (
    <details className="plan-preview">
      <summary className="plan-preview-summary">
        <IconChevronRight size={13} className="process-chevron" />
        <span>View plan document</span>
      </summary>
      <div className="plan-preview-body">
        <MarkdownContent source={content} />
      </div>
    </details>
  );
}

function useInteractionResponder(
  requestId: string,
  onRespond: (requestId: string, response: unknown) => Promise<void>,
) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const send = async (payload: unknown) => {
    setBusy(true);
    setError("");
    try {
      await onRespond(requestId, payload);
    } catch (err) {
      setError(toErrText(err));
    } finally {
      setBusy(false);
    }
  };
  return { busy, error, send };
}

function PlanReviewCard({
  req,
  onRespond,
}: {
  req: Extract<InteractionRequest, { kind: "plan_review" }>;
  onRespond: (requestId: string, response: unknown) => Promise<void>;
}) {
  const [selectedOption, setSelectedOption] = useState<string>(req.options?.[0]?.label ?? "");
  const [feedback, setFeedback] = useState("");
  const [revising, setRevising] = useState(false);
  const { busy, error, send } = useInteractionResponder(req.requestId, onRespond);
  const approvePayload = {
    kind: "approve",
    ...(req.options && selectedOption ? { selectedOptionLabel: selectedOption } : {}),
  };

  return (
    <div className="interaction-card">
      <div className="interaction-header">
        <span className="interaction-badge">Plan Rev {req.revision}</span>
        <strong className="interaction-title">{req.title}</strong>
      </div>
      {req.summary && <p className="interaction-summary">{req.summary}</p>}
      <PlanPreviewDetails content={req.content} />
      {req.options && req.options.length > 0 && (
        <PlanApproachFieldset requestId={req.requestId} options={req.options} selectedOption={selectedOption} onSelect={setSelectedOption} />
      )}
      {revising && (
        <textarea
          className="text-input revision-textarea"
          rows={3}
          placeholder="Describe requested changes to the plan..."
          value={feedback}
          onChange={(e) => setFeedback(e.target.value)}
          autoFocus
        />
      )}
      {error && <p className="field-error" role="alert">{error}</p>}
      <PlanReviewActions
        busy={busy}
        revising={revising}
        canRevise={Boolean(feedback.trim())}
        onApprove={() => void send(approvePayload)}
        onStartRevise={() => setRevising(true)}
        onSubmitRevise={() => void send({ kind: "revise", feedback: feedback.trim() })}
        onClose={() => void send({ kind: "close" })}
      />
    </div>
  );
}

function QuestionItemBlock({
  requestId,
  q,
  selected,
  other,
  onToggle,
  onOtherChange,
}: {
  requestId: string;
  q: QuestionSpec;
  selected: string[];
  other: string;
  onToggle: (optId: string) => void;
  onOtherChange: (val: string) => void;
}) {
  return (
    <div className="question-block">
      <p className="question-prompt">{q.question}</p>
      <div className="option-group option-group-plain">
        {q.options.map((opt) => {
          const checked = selected.includes(opt.id);
          return (
            <label key={opt.id} className={`option-row ${checked ? "selected" : ""}`}>
              <input
                type={q.selectionMode === "single" ? "radio" : "checkbox"}
                name={`q-${requestId}-${q.id}`}
                checked={checked}
                onChange={() => onToggle(opt.id)}
              />
              <span className="option-copy">
                <span className="option-title">
                  {opt.label}
                  {opt.recommended && <span className="rec-tag">Recommended</span>}
                </span>
                {opt.description && <span className="option-desc">{opt.description}</span>}
              </span>
            </label>
          );
        })}
      </div>
      <input
        className="text-input"
        placeholder="Other (optional)..."
        value={other}
        onChange={(e) => onOtherChange(e.target.value)}
      />
    </div>
  );
}

function isQuestionAnswered(q: QuestionSpec, sel: string[], other: string): boolean {
  const total = sel.length + (other.trim() ? 1 : 0);
  return total > 0 && (q.selectionMode === "multiple" || total === 1);
}

function nextSelectionForToggle(cur: string[], mode: QuestionSpec["selectionMode"], optId: string): string[] {
  if (mode === "single") return [optId];
  return cur.includes(optId) ? cur.filter((x) => x !== optId) : [...cur, optId];
}

function buildQuestionAnswers(
  questions: QuestionSpec[],
  selectedByQ: Record<string, string[]>,
  otherByQ: Record<string, string>,
) {
  return questions.map((q) => {
    const otherText = (otherByQ[q.id] ?? "").trim();
    return { questionId: q.id, selectedOptionIds: selectedByQ[q.id] ?? [], ...(otherText ? { otherText } : {}) };
  });
}

function useQuestionFormState(questions: QuestionSpec[]) {
  const [selectedByQ, setSelectedByQ] = useState<Record<string, string[]>>({});
  const [otherByQ, setOtherByQ] = useState<Record<string, string>>({});

  const toggleOption = (q: QuestionSpec, optId: string) => {
    if (q.selectionMode === "single") setOtherByQ((o) => ({ ...o, [q.id]: "" }));
    setSelectedByQ((prev) => ({
      ...prev,
      [q.id]: nextSelectionForToggle(prev[q.id] ?? [], q.selectionMode, optId),
    }));
  };

  const updateOther = (q: QuestionSpec, value: string) => {
    setOtherByQ((prev) => ({ ...prev, [q.id]: value }));
    if (q.selectionMode === "single" && value.trim()) {
      setSelectedByQ((prev) => ({ ...prev, [q.id]: [] }));
    }
  };

  const canSubmit = questions.every((q) => isQuestionAnswered(q, selectedByQ[q.id] ?? [], otherByQ[q.id] ?? ""));
  return { selectedByQ, otherByQ, toggleOption, updateOther, canSubmit };
}

function QuestionCard({
  req,
  onRespond,
}: {
  req: Extract<InteractionRequest, { kind: "question" }>;
  onRespond: (requestId: string, response: unknown) => Promise<void>;
}) {
  const form = useQuestionFormState(req.questions);
  const { busy, error, send } = useInteractionResponder(req.requestId, onRespond);

  return (
    <div className="interaction-card">
      <div className="interaction-header">
        <span className="interaction-badge">Question</span>
        <strong className="interaction-title">{req.title ?? "Input Required"}</strong>
      </div>
      {req.questions.map((q) => (
        <QuestionItemBlock
          key={q.id}
          requestId={req.requestId}
          q={q}
          selected={form.selectedByQ[q.id] ?? []}
          other={form.otherByQ[q.id] ?? ""}
          onToggle={(optId) => form.toggleOption(q, optId)}
          onOtherChange={(v) => form.updateOther(q, v)}
        />
      ))}
      {error && <p className="field-error" role="alert">{error}</p>}
      <div className="interaction-actions">
        <button
          type="button"
          className="btn-primary btn-sm"
          disabled={busy || !form.canSubmit}
          onClick={() => void send({ kind: "submitted", answers: buildQuestionAnswers(req.questions, form.selectedByQ, form.otherByQ) })}
        >
          Submit Answer
        </button>
        <button type="button" className="btn-ghost btn-sm" disabled={busy} onClick={() => void send({ kind: "cancelled" })}>
          Cancel
        </button>
      </div>
    </div>
  );
}
