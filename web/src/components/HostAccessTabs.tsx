import { useMemo, useState } from "react";
import type {
  AuditEntry,
  CopyPairingURIResult,
  CreateAgentTokenCopyResult,
  CreateAgentTokenInput,
  TokenSummary,
} from "../transport/types";

const TTL_OPTIONS = [
  { label: "24 hours", seconds: 86400 },
  { label: "7 days", seconds: 604800 },
  { label: "30 days", seconds: 2592000 },
  { label: "No expiry", seconds: 0 },
];

function TokenPrimaryInputs({
  label,
  role,
  ttlSeconds,
  onLabel,
  onRole,
  onTTL,
}: {
  label: string;
  role: "readonly" | "agent" | "admin";
  ttlSeconds: number;
  onLabel: (v: string) => void;
  onRole: (v: "readonly" | "agent" | "admin") => void;
  onTTL: (v: number) => void;
}) {
  return (
    <div className="token-form-row">
      <div className="form-field">
        <label className="field-label" htmlFor="tok-label">Agent Label</label>
        <input id="tok-label" className="text-input" value={label} onChange={(e) => onLabel(e.target.value)} placeholder="chatgpt" required />
      </div>
      <div className="form-field">
        <label className="field-label" htmlFor="tok-role">Role</label>
        <select id="tok-role" className="text-input" value={role} onChange={(e) => onRole(e.target.value as "readonly" | "agent" | "admin")}>
          <option value="agent">agent (read + run + tea)</option>
          <option value="readonly">readonly (inspect only)</option>
          <option value="admin">admin (full host control)</option>
        </select>
      </div>
      <div className="form-field">
        <label className="field-label" htmlFor="tok-ttl">Expires In</label>
        <select id="tok-ttl" className="text-input" value={ttlSeconds} onChange={(e) => onTTL(Number(e.target.value))}>
          {TTL_OPTIONS.map((o) => <option key={o.seconds} value={o.seconds}>{o.label}</option>)}
        </select>
      </div>
    </div>
  );
}

function resolveTokenRoleCaps(role: "readonly" | "agent" | "admin", allowExec: boolean, allowApprove: boolean) {
  if (role === "readonly") return { exec: false, approve: false, editable: false, rootsDisabled: false };
  if (role === "admin") return { exec: true, approve: true, editable: false, rootsDisabled: true };
  return { exec: allowExec, approve: allowApprove, editable: true, rootsDisabled: false };
}

function TokenCreateForm({
  busy,
  hasRelay,
  onCreate,
}: {
  busy: boolean;
  hasRelay: boolean;
  onCreate: (input: CreateAgentTokenInput) => Promise<void>;
}) {
  const [label, setLabel] = useState("chatgpt");
  const [role, setRole] = useState<"readonly" | "agent" | "admin">("agent");
  const [rootsRaw, setRootsRaw] = useState("");
  const [ttlSeconds, setTtlSeconds] = useState(604800);
  const [allowExec, setAllowExec] = useState(true);
  const [allowApprove, setAllowApprove] = useState(false);
  const caps = resolveTokenRoleCaps(role, allowExec, allowApprove);

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    const allowedRoots = caps.rootsDisabled ? [] : rootsRaw.split(",").map((s) => s.trim()).filter(Boolean);
    void onCreate({ label: label.trim() || "agent", role, allowedRoots, allowExec: caps.exec, allowApprove: caps.approve, ttlSeconds });
  };

  return (
    <form className="token-create-card" onSubmit={submit}>
      <TokenPrimaryInputs label={label} role={role} ttlSeconds={ttlSeconds} onLabel={setLabel} onRole={setRole} onTTL={setTtlSeconds} />
      <div className="form-field">
        <label className="field-label" htmlFor="tok-roots">Allowed Root Directories (Optional, comma-separated)</label>
        <input
          id="tok-roots"
          className="text-input mono"
          value={caps.rootsDisabled ? "" : rootsRaw}
          disabled={caps.rootsDisabled}
          onChange={(e) => setRootsRaw(e.target.value)}
          placeholder={caps.rootsDisabled ? "Not applicable — admin tokens have full host access" : "/Users/me/dev/project"}
        />
      </div>
      <div className="token-form-footer">
        <div className="token-perms-row">
          <label className="checkbox-inline">
            <input type="checkbox" checked={caps.exec} disabled={!caps.editable} onChange={(e) => setAllowExec(e.target.checked)} />
            <span>Allow exec</span>
          </label>
          <label className="checkbox-inline">
            <input type="checkbox" checked={caps.approve} disabled={!caps.editable} onChange={(e) => setAllowApprove(e.target.checked)} />
            <span>Allow approvals</span>
          </label>
        </div>
        <button type="submit" className="btn-primary btn-sm" disabled={busy || !hasRelay}>
          {busy ? "Creating..." : "Create & Copy Agent Prompt"}
        </button>
      </div>
      {!hasRelay && <p className="field-helper">Configure a Relay URL in Service & Relay first so remote agents can connect.</p>}
    </form>
  );
}

function TokenRow({
  token: t,
  confirming,
  busy,
  onStartConfirm,
  onRevoke,
}: {
  token: TokenSummary;
  confirming: boolean;
  busy: boolean;
  onStartConfirm: () => void;
  onRevoke: () => void;
}) {
  const caps = [t.allowExec ? "exec" : "", t.allowApprove ? "approve" : ""].filter(Boolean).join(",") || "read";
  const roots = t.allowedRoots?.length ? t.allowedRoots.join(", ") : "*";
  return (
    <tr>
      <td>
        <div className="cell-strong">{t.label}</div>
        <div className="cell-sub mono">{t.id}</div>
      </td>
      <td className="mono">{t.role}</td>
      <td className="mono">{caps}</td>
      <td className="mono cell-trunc" title={roots}>{roots}</td>
      <td className="mono">{t.expiresAt ? t.expiresAt.slice(0, 10) : "never"}</td>
      <td className="cell-actions">
        {confirming ? (
          <button type="button" className="btn-danger btn-xs" disabled={busy} onClick={onRevoke}>
            Confirm
          </button>
        ) : (
          <button type="button" className="btn-ghost btn-xs" disabled={busy} onClick={onStartConfirm}>
            Revoke
          </button>
        )}
      </td>
    </tr>
  );
}

function DevicePairingCard({
  hasRelay,
  busy,
  lastDeviceCopy,
  onCopyDeviceURI,
}: {
  hasRelay: boolean;
  busy: boolean;
  lastDeviceCopy: CopyPairingURIResult | null;
  onCopyDeviceURI: (rotate: boolean) => Promise<void>;
}) {
  const [confirmRotate, setConfirmRotate] = useState(false);
  return (
    <div className="device-pair-card" data-testid="device-pair-card">
      <div className="device-pair-head">
        <div>
          <div className="section-mini-title">Pair Another Device (Admin)</div>
          <p className="field-helper">
            Copy this machine&apos;s pairing URI directly to your clipboard for another desktop or CLI client.
          </p>
        </div>
        <div className="host-action-left">
          <button type="button" className="btn-secondary btn-sm" disabled={busy || !hasRelay} onClick={() => void onCopyDeviceURI(false)}>
            Copy Pairing URI
          </button>
          {confirmRotate ? (
            <button
              type="button"
              className="btn-danger btn-sm"
              disabled={busy || !hasRelay}
              onClick={() => { setConfirmRotate(false); void onCopyDeviceURI(true); }}
            >
              Confirm Rotate
            </button>
          ) : (
            <button type="button" className="btn-ghost btn-sm" disabled={busy || !hasRelay} onClick={() => setConfirmRotate(true)}>
              Rotate Key
            </button>
          )}
        </div>
      </div>
      {confirmRotate && (
        <p className="field-helper">
          Rotating invalidates existing paired devices and restarts the daemon.{" "}
          <button type="button" className="link-btn" onClick={() => setConfirmRotate(false)}>Cancel</button>
        </p>
      )}
      {lastDeviceCopy && (
        <div className="host-callout callout-ok" role="status" data-testid="device-copy-banner">
          <span>{lastDeviceCopy.message}</span>
        </div>
      )}
    </div>
  );
}

export function AgentAccessTab({
  tokens,
  hasRelay,
  busy,
  lastCopy,
  lastDeviceCopy,
  onCopyDeviceURI,
  onCreate,
  onRevoke,
}: {
  tokens: TokenSummary[];
  hasRelay: boolean;
  busy: boolean;
  lastCopy: CreateAgentTokenCopyResult | null;
  lastDeviceCopy: CopyPairingURIResult | null;
  onCopyDeviceURI: (rotate: boolean) => Promise<void>;
  onCreate: (input: CreateAgentTokenInput) => Promise<void>;
  onRevoke: (tokenId: string) => Promise<void>;
}) {
  const [confirmId, setConfirmId] = useState("");
  return (
    <div className="host-tab-body">
      <DevicePairingCard hasRelay={hasRelay} busy={busy} lastDeviceCopy={lastDeviceCopy} onCopyDeviceURI={onCopyDeviceURI} />
      <div className="section-mini-title">AI Agent Access (Scoped Tokens)</div>
      <TokenCreateForm busy={busy} hasRelay={hasRelay} onCreate={onCreate} />
      {lastCopy && (
        <div className="host-callout callout-ok" role="status" data-testid="token-copy-banner">
          <span>{lastCopy.message}</span>
        </div>
      )}
      <div className="section-mini-title">Active Scoped Tokens ({tokens.length})</div>
      {tokens.length === 0 ? (
        <p className="field-helper">No active agent tokens yet. Create one above to generate a paste-ready prompt.</p>
      ) : (
        <div className="host-table-wrap">
          <table className="host-table">
            <thead>
              <tr><th>Label</th><th>Role</th><th>Caps</th><th>Roots</th><th>Expires</th><th /></tr>
            </thead>
            <tbody>
              {tokens.map((t) => (
                <TokenRow
                  key={t.id}
                  token={t}
                  confirming={confirmId === t.id}
                  busy={busy}
                  onStartConfirm={() => setConfirmId(t.id)}
                  onRevoke={() => { setConfirmId(""); void onRevoke(t.id); }}
                />
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}

function formatAuditShortTime(ts: string): string {
  const idx = ts.indexOf("T");
  if (idx >= 0 && ts.length >= idx + 9) return ts.slice(idx + 1, idx + 9);
  return ts;
}

function describeAuditActor(e: AuditEntry, tokenLabels: Record<string, string>) {
  const label = e.tokenId ? tokenLabels[e.tokenId] : undefined;
  const actor = label || e.tokenId || e.role;
  const title = label && e.tokenId ? `${label} (${e.tokenId})` : actor;
  return { actor, title };
}

function AuditRow({ entry: e, tokenLabels }: { entry: AuditEntry; tokenLabels: Record<string, string> }) {
  const target = e.command || e.path || e.sessionId || "-";
  const status = e.ok ? "ok" : e.errorCode || "err";
  const { actor, title } = describeAuditActor(e, tokenLabels);
  return (
    <tr>
      <td>{formatAuditShortTime(e.ts)}</td>
      <td className="cell-trunc" title={title}>{actor}</td>
      <td>{e.method}</td>
      <td className="cell-trunc" title={target}>{target}</td>
      <td className={e.ok ? "status-ok-text" : "status-err-text"}>{status}</td>
      <td>{e.ms}</td>
    </tr>
  );
}

export function ActivityLogsTab({
  entries,
  tokens,
  logs,
  onlyErrors,
  busy,
  onToggleErrors,
  onRefresh,
}: {
  entries: AuditEntry[];
  tokens: TokenSummary[];
  logs: string;
  onlyErrors: boolean;
  busy: boolean;
  onToggleErrors: (next: boolean) => void;
  onRefresh: () => void;
}) {
  const tokenLabels = useMemo(() => {
    const m: Record<string, string> = {};
    for (const t of tokens) m[t.id] = t.label;
    return m;
  }, [tokens]);
  return (
    <div className="host-tab-body">
      <div className="activity-toolbar">
        <label className="checkbox-inline">
          <input type="checkbox" checked={onlyErrors} onChange={(e) => onToggleErrors(e.target.checked)} />
          <span>Errors & denied only</span>
        </label>
        <button type="button" className="btn-subtle btn-xs" disabled={busy} onClick={onRefresh}>
          {busy ? "Refreshing..." : "Refresh"}
        </button>
      </div>
      <div className="section-mini-title">Audit Trail (Redacted)</div>
      {entries.length === 0 ? (
        <p className="field-helper">No matching audit entries recorded yet.</p>
      ) : (
        <div className="host-table-wrap">
          <table className="host-table mono">
            <thead>
              <tr><th>Time</th><th>Actor</th><th>Method</th><th>Target</th><th>Status</th><th>ms</th></tr>
            </thead>
            <tbody>
              {entries.map((e, i) => <AuditRow key={`${e.ts}-${i}`} entry={e} tokenLabels={tokenLabels} />)}
            </tbody>
          </table>
        </div>
      )}
      <div className="section-mini-title">Daemon Logs (Recent)</div>
      <pre className="daemon-log-pre mono">{logs || "(no daemon logs yet)"}</pre>
    </div>
  );
}
