import { useState } from "react";
import type {
  AuditEntry,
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

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    const allowedRoots = rootsRaw.split(",").map((s) => s.trim()).filter(Boolean);
    void onCreate({ label: label.trim() || "agent", role, allowedRoots, allowExec, allowApprove, ttlSeconds });
  };

  return (
    <form className="token-create-card" onSubmit={submit}>
      <TokenPrimaryInputs label={label} role={role} ttlSeconds={ttlSeconds} onLabel={setLabel} onRole={setRole} onTTL={setTtlSeconds} />
      <div className="form-field">
        <label className="field-label" htmlFor="tok-roots">Allowed Root Directories (Optional, comma-separated)</label>
        <input id="tok-roots" className="text-input mono" value={rootsRaw} onChange={(e) => setRootsRaw(e.target.value)} placeholder="/Users/me/dev/project" />
      </div>
      <div className="token-form-footer">
        <div className="token-perms-row">
          <label className="checkbox-inline">
            <input type="checkbox" checked={allowExec} disabled={role === "readonly"} onChange={(e) => setAllowExec(e.target.checked)} />
            <span>Allow exec</span>
          </label>
          <label className="checkbox-inline">
            <input type="checkbox" checked={allowApprove} disabled={role === "readonly"} onChange={(e) => setAllowApprove(e.target.checked)} />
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

export function AgentAccessTab({
  tokens,
  hasRelay,
  busy,
  lastCopy,
  onCreate,
  onRevoke,
}: {
  tokens: TokenSummary[];
  hasRelay: boolean;
  busy: boolean;
  lastCopy: CreateAgentTokenCopyResult | null;
  onCreate: (input: CreateAgentTokenInput) => Promise<void>;
  onRevoke: (tokenId: string) => Promise<void>;
}) {
  const [confirmId, setConfirmId] = useState("");
  return (
    <div className="host-tab-body">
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

function AuditRow({ entry: e }: { entry: AuditEntry }) {
  const target = e.command || e.path || e.sessionId || "-";
  const status = e.ok ? "ok" : e.errorCode || "err";
  return (
    <tr>
      <td>{formatAuditShortTime(e.ts)}</td>
      <td>{e.tokenId || e.role}</td>
      <td>{e.method}</td>
      <td className="cell-trunc" title={target}>{target}</td>
      <td className={e.ok ? "status-ok-text" : "status-err-text"}>{status}</td>
      <td>{e.ms}</td>
    </tr>
  );
}

export function ActivityLogsTab({
  entries,
  logs,
  onlyErrors,
  busy,
  onToggleErrors,
  onRefresh,
}: {
  entries: AuditEntry[];
  logs: string;
  onlyErrors: boolean;
  busy: boolean;
  onToggleErrors: (next: boolean) => void;
  onRefresh: () => void;
}) {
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
              {entries.map((e, i) => <AuditRow key={`${e.ts}-${i}`} entry={e} />)}
            </tbody>
          </table>
        </div>
      )}
      <div className="section-mini-title">Daemon Logs (Recent)</div>
      <pre className="daemon-log-pre mono">{logs || "(no daemon logs yet)"}</pre>
    </div>
  );
}
