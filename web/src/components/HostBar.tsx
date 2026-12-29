import { useState } from "react";
import type { HostStatus, PublicHostProfile } from "../transport/types";

interface HostBarProps {
  hosts: PublicHostProfile[];
  activeHostId: string;
  status?: HostStatus;
  theme: "dark" | "light";
  onSelectHost: (hostId: string) => void;
  onAddHost: (name: string, uri: string) => Promise<void>;
  onRemoveHost: (hostId: string) => Promise<void>;
  onToggleTheme: () => void;
  onToggleSidebar: () => void;
}

export function HostBar({
  hosts,
  activeHostId,
  status,
  theme,
  onSelectHost,
  onAddHost,
  onRemoveHost,
  onToggleTheme,
  onToggleSidebar,
}: HostBarProps) {
  const [pairOpen, setPairOpen] = useState(false);
  const [pairName, setPairName] = useState("");
  const [pairURI, setPairURI] = useState("");
  const [pairError, setPairError] = useState("");
  const [submitting, setSubmitting] = useState(false);

  const activeHost = hosts.find((h) => h.id === activeHostId);
  const stateLabel = status?.state ?? "connecting";
  const transportBadge = status?.transport ? status.transport.toUpperCase() : "NONE";

  const handlePairSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setPairError("");
    setSubmitting(true);
    try {
      await onAddHost(pairName, pairURI);
      setPairName("");
      setPairURI("");
      setPairOpen(false);
    } catch (err) {
      setPairError(err instanceof Error ? err.message : String(err));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <header className="host-bar">
      <div className="host-bar-left">
        <button
          type="button"
          className="btn-ghost mobile-menu-btn"
          onClick={onToggleSidebar}
          aria-label="Toggle sessions sidebar"
        >
          Sessions
        </button>
        <span className="brand-mark">tea-hc</span>
        <label className="sr-only" htmlFor="host-select">
          Select host
        </label>
        <select
          id="host-select"
          className="select-control"
          value={activeHostId}
          onChange={(e) => onSelectHost(e.target.value)}
        >
          {hosts.map((h) => (
            <option key={h.id} value={h.id}>
              {h.name}
            </option>
          ))}
        </select>

        <span className={`status-pill status-${stateLabel}`} data-testid="host-status-pill">
          <span className="status-dot" />
          {stateLabel}
          {status?.state === "connected" ? ` · ${transportBadge} ${status.rttMs}ms` : ""}
        </span>
      </div>

      <div className="host-bar-right">
        <button type="button" className="btn-secondary" onClick={() => setPairOpen(true)}>
          + Pair Host
        </button>
        {activeHost && !activeHost.isLocal && (
          <button
            type="button"
            className="btn-ghost"
            onClick={() => void onRemoveHost(activeHost.id)}
          >
            Remove
          </button>
        )}
        <button
          type="button"
          className="btn-ghost"
          onClick={onToggleTheme}
          aria-label="Toggle color theme"
        >
          {theme === "dark" ? "Light" : "Dark"}
        </button>
      </div>

      {status && (status.state === "offline" || status.state === "auth_failed" || status.state === "reconnecting") && (
        <div className="connection-banner" role="status" data-testid="connection-banner">
          {status.state === "auth_failed"
            ? "Pairing code mismatch or rotated. Re-pair this host using tea-hc pair."
            : status.state === "offline"
              ? `Host offline${status.lastError ? ` (${status.lastError})` : ""}. Waiting for host daemon to reconnect.`
              : "Reconnecting to host..."}
        </div>
      )}

      {pairOpen && (
        <div className="modal-backdrop" role="dialog" aria-modal="true" aria-label="Pair remote host">
          <form className="modal-card" onSubmit={handlePairSubmit}>
            <h2>Pair Remote Host</h2>
            <p className="field-helper">
              Run <code>tea-hc pair</code> on the host machine and paste the pairing URI below. The secret stays in local Go storage.
            </p>
            <label className="field-label" htmlFor="pair-name">
              Host Name
            </label>
            <input
              id="pair-name"
              className="text-input"
              placeholder="Work MacBook"
              value={pairName}
              onChange={(e) => setPairName(e.target.value)}
            />
            <label className="field-label" htmlFor="pair-uri">
              Pairing URI
            </label>
            <input
              id="pair-uri"
              className="text-input mono"
              placeholder="tea-hc://connect?u=wss://...&k=..."
              value={pairURI}
              onChange={(e) => setPairURI(e.target.value)}
              required
            />
            {pairError && (
              <p className="field-error" role="alert">
                {pairError}
              </p>
            )}
            <div className="modal-actions">
              <button type="button" className="btn-ghost" onClick={() => setPairOpen(false)}>
                Cancel
              </button>
              <button type="submit" className="btn-primary" disabled={submitting}>
                {submitting ? "Pairing..." : "Pair Host"}
              </button>
            </div>
          </form>
        </div>
      )}
    </header>
  );
}
