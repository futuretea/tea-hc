import { useEffect, useState } from "react";
import { IconClose } from "./Icons";

interface PairHostModalProps {
  open: boolean;
  onClose: () => void;
  onAddHost: (name: string, uri: string) => Promise<void>;
}

function PairHostHeader({ onClose }: { onClose: () => void }) {
  return (
    <div className="modal-header">
      <div>
        <h2 className="modal-title">Pair Remote Host</h2>
        <p className="field-helper">
          On the remote machine, copy the pairing URI from <strong>Local Daemon → Manage → Access &amp; Pairing</strong>{" "}
          (or run <code className="inline-code mono">tea-hc pair</code>). The pairing secret stays in local Go storage.
        </p>
      </div>
      <button type="button" className="icon-btn" aria-label="Close pairing dialog" onClick={onClose}>
        <IconClose size={15} />
      </button>
    </div>
  );
}

function PairHostFields({
  pairName,
  pairURI,
  pairError,
  onNameChange,
  onURIChange,
}: {
  pairName: string;
  pairURI: string;
  pairError: string;
  onNameChange: (v: string) => void;
  onURIChange: (v: string) => void;
}) {
  return (
    <>
      <div className="form-field">
        <label className="field-label" htmlFor="pair-name">
          Host Name
        </label>
        <input
          id="pair-name"
          className="text-input"
          placeholder="Work MacBook"
          value={pairName}
          onChange={(e) => onNameChange(e.target.value)}
          autoFocus
        />
      </div>
      <div className="form-field">
        <label className="field-label" htmlFor="pair-uri">
          Pairing URI
        </label>
        <input
          id="pair-uri"
          className="text-input mono"
          placeholder="tea-hc://connect?u=wss://...&k=..."
          value={pairURI}
          onChange={(e) => onURIChange(e.target.value)}
          required
        />
      </div>
      {pairError && (
        <p className="field-error" role="alert">
          {pairError}
        </p>
      )}
    </>
  );
}

function useEscapeClose(open: boolean, onClose: () => void) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);
}

function usePairHostForm(open: boolean, onClose: () => void, onAddHost: (name: string, uri: string) => Promise<void>) {
  const [pairName, setPairName] = useState("");
  const [pairURI, setPairURI] = useState("");
  const [pairError, setPairError] = useState("");
  const [submitting, setSubmitting] = useState(false);

  useEffect(() => {
    if (!open) {
      setPairName("");
      setPairURI("");
      setPairError("");
    }
  }, [open]);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setPairError("");
    setSubmitting(true);
    try {
      await onAddHost(pairName, pairURI);
      onClose();
    } catch (err) {
      setPairError(err instanceof Error ? err.message : String(err));
    } finally {
      setSubmitting(false);
    }
  };

  return { pairName, setPairName, pairURI, setPairURI, pairError, submitting, handleSubmit };
}

export function PairHostModal({ open, onClose, onAddHost }: PairHostModalProps) {
  useEscapeClose(open, onClose);
  const form = usePairHostForm(open, onClose, onAddHost);
  if (!open) return null;

  return (
    <div
      className="modal-backdrop"
      role="dialog"
      aria-modal="true"
      aria-label="Pair remote host"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <form className="modal-card" onSubmit={form.handleSubmit}>
        <PairHostHeader onClose={onClose} />
        <PairHostFields
          pairName={form.pairName}
          pairURI={form.pairURI}
          pairError={form.pairError}
          onNameChange={form.setPairName}
          onURIChange={form.setPairURI}
        />
        <div className="modal-actions">
          <button type="button" className="btn-ghost" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn-primary" disabled={form.submitting}>
            {form.submitting ? "Pairing..." : "Pair Host"}
          </button>
        </div>
      </form>
    </div>
  );
}
