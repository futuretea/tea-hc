import { useState } from "react";
import { renderSafeMarkdown } from "../lib/markdown";
import type { InteractionRequest, QuestionSpec } from "../transport/types";

interface InteractionBarProps {
  interactions: InteractionRequest[];
  onRespond: (requestId: string, response: unknown) => Promise<void>;
}

export function InteractionBar({ interactions, onRespond }: InteractionBarProps) {
  if (interactions.length === 0) return null;
  const active = interactions[0]!;

  return (
    <section className="interaction-bar" aria-label="Pending interaction" data-testid="interaction-bar">
      {active.kind === "confirm" && <ConfirmCard key={active.requestId} req={active} onRespond={onRespond} />}
      {active.kind === "plan_review" && <PlanReviewCard key={active.requestId} req={active} onRespond={onRespond} />}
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
  const submit = async (kind: "approved" | "denied") => {
    setBusy(true);
    try {
      await onRespond(req.requestId, { kind });
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="interaction-card">
      <div className="interaction-header">
        <span className="kind-badge kind-confirm">CONFIRM · {req.category}</span>
        <strong>{req.title}</strong>
      </div>
      <p className="interaction-message">{req.message}</p>
      {req.command && <pre className="interaction-code">{req.command}</pre>}
      <div className="interaction-actions">
        <button type="button" className="btn-primary" disabled={busy} onClick={() => void submit("approved")}>
          Approve
        </button>
        <button type="button" className="btn-danger" disabled={busy} onClick={() => void submit("denied")}>
          Deny
        </button>
      </div>
    </div>
  );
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
  const [busy, setBusy] = useState(false);

  const approve = async () => {
    setBusy(true);
    try {
      await onRespond(req.requestId, {
        kind: "approve",
        ...(req.options && selectedOption ? { selectedOptionLabel: selectedOption } : {}),
      });
    } finally {
      setBusy(false);
    }
  };

  const revise = async () => {
    if (!feedback.trim()) return;
    setBusy(true);
    try {
      await onRespond(req.requestId, { kind: "revise", feedback: feedback.trim() });
    } finally {
      setBusy(false);
    }
  };

  const closePlan = async () => {
    setBusy(true);
    try {
      await onRespond(req.requestId, { kind: "close" });
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="interaction-card">
      <div className="interaction-header">
        <span className="kind-badge kind-plan">PLAN REV {req.revision}</span>
        <strong>{req.title}</strong>
      </div>
      {req.summary && <p className="interaction-summary">{req.summary}</p>}
      <details className="plan-preview">
        <summary>View plan document</summary>
        <div
          className="markdown-body"
          dangerouslySetInnerHTML={{ __html: renderSafeMarkdown(req.content) }}
        />
      </details>

      {req.options && req.options.length > 0 && (
        <fieldset className="option-group">
          <legend className="field-label">Select Approach</legend>
          {req.options.map((opt) => (
            <label key={opt.label} className={`option-row ${selectedOption === opt.label ? "selected" : ""}`}>
              <input
                type="radio"
                name={`plan-${req.requestId}`}
                value={opt.label}
                checked={selectedOption === opt.label}
                onChange={() => setSelectedOption(opt.label)}
              />
              <span>
                <strong>{opt.label}</strong>
                {opt.description && <span className="option-desc"> — {opt.description}</span>}
              </span>
            </label>
          ))}
        </fieldset>
      )}

      {revising && (
        <textarea
          className="text-input"
          rows={3}
          placeholder="Describe requested changes to the plan..."
          value={feedback}
          onChange={(e) => setFeedback(e.target.value)}
        />
      )}

      <div className="interaction-actions">
        <button type="button" className="btn-primary" disabled={busy} onClick={() => void approve()}>
          Approve Plan
        </button>
        {!revising ? (
          <button type="button" className="btn-secondary" disabled={busy} onClick={() => setRevising(true)}>
            Request Revision
          </button>
        ) : (
          <button
            type="button"
            className="btn-secondary"
            disabled={busy || !feedback.trim()}
            onClick={() => void revise()}
          >
            Submit Revision
          </button>
        )}
        <button type="button" className="btn-ghost" disabled={busy} onClick={() => void closePlan()}>
          Close
        </button>
      </div>
    </div>
  );
}

function QuestionCard({
  req,
  onRespond,
}: {
  req: Extract<InteractionRequest, { kind: "question" }>;
  onRespond: (requestId: string, response: unknown) => Promise<void>;
}) {
  const [selectedByQ, setSelectedByQ] = useState<Record<string, string[]>>({});
  const [otherByQ, setOtherByQ] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);

  const toggleOption = (q: QuestionSpec, optId: string) => {
    setSelectedByQ((prev) => {
      const cur = prev[q.id] ?? [];
      if (q.selectionMode === "single") {
        setOtherByQ((o) => ({ ...o, [q.id]: "" }));
        return { ...prev, [q.id]: [optId] };
      }
      return {
        ...prev,
        [q.id]: cur.includes(optId) ? cur.filter((x) => x !== optId) : [...cur, optId],
      };
    });
  };

  const canSubmit = req.questions.every((q) => {
    const sel = selectedByQ[q.id] ?? [];
    const other = (otherByQ[q.id] ?? "").trim();
    const total = sel.length + (other ? 1 : 0);
    return total > 0 && (q.selectionMode === "multiple" || total === 1);
  });

  const submit = async () => {
    setBusy(true);
    try {
      const answers = req.questions.map((q) => {
        const selectedOptionIds = selectedByQ[q.id] ?? [];
        const otherText = (otherByQ[q.id] ?? "").trim();
        return {
          questionId: q.id,
          selectedOptionIds,
          ...(otherText ? { otherText } : {}),
        };
      });
      await onRespond(req.requestId, { kind: "submitted", answers });
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="interaction-card">
      <div className="interaction-header">
        <span className="kind-badge kind-question">QUESTION</span>
        <strong>{req.title ?? "Input Required"}</strong>
      </div>
      {req.questions.map((q) => (
        <div key={q.id} className="question-block">
          <p className="question-prompt">{q.question}</p>
          {q.options.map((opt) => {
            const checked = (selectedByQ[q.id] ?? []).includes(opt.id);
            return (
              <label key={opt.id} className={`option-row ${checked ? "selected" : ""}`}>
                <input
                  type={q.selectionMode === "single" ? "radio" : "checkbox"}
                  name={`q-${req.requestId}-${q.id}`}
                  checked={checked}
                  onChange={() => toggleOption(q, opt.id)}
                />
                <span>
                  <strong>{opt.label}</strong>
                  {opt.recommended && <span className="rec-tag">Recommended</span>}
                  {opt.description && <span className="option-desc"> — {opt.description}</span>}
                </span>
              </label>
            );
          })}
          <input
            className="text-input"
            placeholder="Other (optional)..."
            value={otherByQ[q.id] ?? ""}
            onChange={(e) => {
              const v = e.target.value;
              setOtherByQ((prev) => ({ ...prev, [q.id]: v }));
              if (q.selectionMode === "single" && v.trim()) {
                setSelectedByQ((prev) => ({ ...prev, [q.id]: [] }));
              }
            }}
          />
        </div>
      ))}
      <div className="interaction-actions">
        <button type="button" className="btn-primary" disabled={busy || !canSubmit} onClick={() => void submit()}>
          Submit Answer
        </button>
        <button
          type="button"
          className="btn-ghost"
          disabled={busy}
          onClick={() => void onRespond(req.requestId, { kind: "cancelled" })}
        >
          Cancel
        </button>
      </div>
    </div>
  );
}
