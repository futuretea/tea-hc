import { useEffect, useState } from "react";
import type {
  ConfigureLocalHostInput,
  DoctorReport,
  HostServiceStatus,
  LocalHostServiceSnapshot,
} from "../transport/types";
import { IconAlert } from "./Icons";

function describeServiceState(s: HostServiceStatus): { cls: string; text: string } {
  if (s.running) return { cls: "is-running", text: `Running (PID ${s.pid ?? "?"})` };
  if (s.installed) return { cls: "is-stopped", text: "Stopped" };
  return { cls: "is-uninstalled", text: "Not Installed" };
}

function ServiceStatusWarnings({ service: s }: { service: HostServiceStatus }) {
  return (
    <>
      {!s.hcInstalled && (
        <div className="host-callout callout-warn" role="status">
          <IconAlert size={14} />
          <span>herdr (hc) was not found in PATH. Install herdr-core to bridge terminals and tea sessions.</span>
        </div>
      )}
      {s.lingerChecked && !s.lingerEnabled && s.lingerHint && (
        <div className="host-callout callout-warn" role="status">
          <IconAlert size={14} />
          <span className="mono">{s.lingerHint}</span>
        </div>
      )}
    </>
  );
}

function ServiceStatusSummary({ snapshot }: { snapshot: LocalHostServiceSnapshot }) {
  const { service: s, hostInfo: info } = snapshot;
  const badge = describeServiceState(s);
  return (
    <div className="host-summary-card" data-testid="host-service-summary">
      <div className="host-summary-top">
        <span className={`host-badge ${badge.cls}`}>
          <span className="status-dot" />
          <span>{badge.text}</span>
        </span>
        <span className="host-summary-meta mono">
          {s.relayUrl ? "Relay Enabled" : "Local Only"} · {s.platform}
        </span>
      </div>
      {info && (
        <div className="host-metrics-row mono">
          <span>hc: {info.hcConnected ? "connected" : "offline"}</span>
          <span>terminals: {info.terminalCount}</span>
          <span>tea: {info.teaCount}</span>
          <span>clients: {info.activeClients ?? 0}</span>
        </div>
      )}
      <p className="field-helper">Background service keeps running after you close this window.</p>
      <ServiceStatusWarnings service={s} />
    </div>
  );
}

function DoctorChecksList({ report }: { report: DoctorReport | null }) {
  if (!report) return null;
  return (
    <div className="doctor-results" data-testid="host-doctor-results">
      <div className="section-mini-title">Diagnostics ({report.ok ? "All Checks Passed" : "Issues Found"})</div>
      <ul className="doctor-list">
        {report.checks.map((c) => (
          <li key={c.name} className="doctor-item">
            <span className={`doctor-tag tag-${c.status}`}>{c.status}</span>
            <div className="doctor-body">
              <div className="doctor-head">
                <span className="mono">{c.name}</span>
                {c.rttMs ? <span className="doctor-rtt mono">{c.rttMs}ms</span> : null}
              </div>
              <div className="doctor-detail">{c.detail}</div>
              {c.hint && (c.status === "fail" || c.status === "warn") && (
                <div className="doctor-hint">{c.hint}</div>
              )}
            </div>
          </li>
        ))}
      </ul>
    </div>
  );
}

interface ServiceFormState {
  relayUrl: string;
  relayAuthToken: string;
  clearRelayToken: boolean;
  webhookUrl: string;
  preventSleep: boolean;
  desktopNotify: boolean;
}

function useServiceFormState(snapshot: LocalHostServiceSnapshot) {
  const [form, setForm] = useState<ServiceFormState>({
    relayUrl: snapshot.service.relayUrl ?? "",
    relayAuthToken: "",
    clearRelayToken: false,
    webhookUrl: snapshot.service.webhookUrl ?? "",
    preventSleep: snapshot.service.preventSleep,
    desktopNotify: snapshot.service.desktopNotify,
  });

  useEffect(() => {
    setForm({
      relayUrl: snapshot.service.relayUrl ?? "",
      relayAuthToken: "",
      clearRelayToken: false,
      webhookUrl: snapshot.service.webhookUrl ?? "",
      preventSleep: snapshot.service.preventSleep,
      desktopNotify: snapshot.service.desktopNotify,
    });
  }, [snapshot]);

  return { form, setForm };
}

function ServiceMacToggles({
  preventSleep,
  desktopNotify,
  onChange,
}: {
  preventSleep: boolean;
  desktopNotify: boolean;
  onChange: (patch: Partial<ServiceFormState>) => void;
}) {
  return (
    <div className="host-toggle-group">
      <label className="checkbox-inline">
        <input
          type="checkbox"
          checked={preventSleep}
          onChange={(e) => onChange({ preventSleep: e.target.checked })}
        />
        <span>Prevent Mac idle sleep while daemon runs (caffeinate -i, screen can still lock)</span>
      </label>
      <label className="checkbox-inline">
        <input
          type="checkbox"
          checked={desktopNotify}
          onChange={(e) => onChange({ desktopNotify: e.target.checked })}
        />
        <span>Show native macOS notification when an agent requests approval</span>
      </label>
    </div>
  );
}

function RelayTokenField({
  value,
  clearToken,
  tokenSet,
  onChange,
}: {
  value: string;
  clearToken: boolean;
  tokenSet: boolean;
  onChange: (patch: Partial<ServiceFormState>) => void;
}) {
  return (
    <div className="form-field">
      <label className="field-label" htmlFor="host-relay-token">Relay Auth Token</label>
      <input
        id="host-relay-token"
        type="password"
        className="text-input mono"
        placeholder={tokenSet ? "Saved in 0600 daemon.env (leave blank to keep)" : "Optional host bearer token"}
        value={value}
        disabled={clearToken}
        onChange={(e) => onChange({ relayAuthToken: e.target.value })}
      />
      {tokenSet && (
        <label className="checkbox-inline">
          <input
            type="checkbox"
            checked={clearToken}
            onChange={(e) => onChange({ clearRelayToken: e.target.checked, relayAuthToken: "" })}
          />
          <span>Clear saved relay token</span>
        </label>
      )}
    </div>
  );
}

function ServiceConfigFields({
  form,
  tokenSet,
  isMac,
  onChange,
}: {
  form: ServiceFormState;
  tokenSet: boolean;
  isMac: boolean;
  onChange: (patch: Partial<ServiceFormState>) => void;
}) {
  return (
    <div className="host-form-grid">
      <div className="form-field">
        <label className="field-label" htmlFor="host-relay-url">Relay URL</label>
        <input
          id="host-relay-url"
          className="text-input mono"
          placeholder="wss://relay.example.com (leave empty for local-only)"
          value={form.relayUrl}
          onChange={(e) => onChange({ relayUrl: e.target.value })}
        />
      </div>
      <RelayTokenField value={form.relayAuthToken} clearToken={form.clearRelayToken} tokenSet={tokenSet} onChange={onChange} />
      <div className="form-field">
        <label className="field-label" htmlFor="host-webhook-url">Approval Webhook URL (Optional)</label>
        <input
          id="host-webhook-url"
          className="text-input mono"
          placeholder="https://hooks.example.com/tea-hc"
          value={form.webhookUrl}
          onChange={(e) => onChange({ webhookUrl: e.target.value })}
        />
      </div>
      {isMac && <ServiceMacToggles preventSleep={form.preventSleep} desktopNotify={form.desktopNotify} onChange={onChange} />}
    </div>
  );
}

function isServiceFormDirty(form: ServiceFormState, s: HostServiceStatus): boolean {
  return (
    form.relayUrl.trim() !== (s.relayUrl ?? "").trim() ||
    form.relayAuthToken.trim() !== "" ||
    form.clearRelayToken ||
    form.webhookUrl.trim() !== (s.webhookUrl ?? "").trim() ||
    form.preventSleep !== s.preventSleep ||
    form.desktopNotify !== s.desktopNotify
  );
}

function StopServiceConfirm({
  remoteClients,
  busy,
  onConfirm,
  onCancel,
}: {
  remoteClients: number;
  busy: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const impact =
    remoteClients > 0
      ? `Stop background service? This will disconnect ${remoteClients} remote client${remoteClients === 1 ? "" : "s"}.`
      : "Stop background service? Remote clients will not be able to reach this machine until restarted.";
  return (
    <div className="host-callout callout-warn host-confirm-row" role="alert" data-testid="stop-service-confirm">
      <span>{impact}</span>
      <div className="host-action-left">
        <button type="button" className="btn-danger btn-xs" disabled={busy} onClick={onConfirm}>
          Confirm Stop
        </button>
        <button type="button" className="btn-ghost btn-xs" disabled={busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  );
}

function primaryServiceButtonLabel(busy: boolean, installed: boolean): string {
  if (busy) return "Applying...";
  return installed ? "Save & Restart Service" : "Install & Start Service";
}

function ServiceActionBar({
  service: s,
  isDirty,
  busy,
  confirmingStop,
  onControl,
  onRunDoctor,
  onAskStop,
}: {
  service: HostServiceStatus;
  isDirty: boolean;
  busy: boolean;
  confirmingStop: boolean;
  onControl: (action: "start" | "stop" | "restart") => Promise<void>;
  onRunDoctor: () => Promise<void>;
  onAskStop: () => void;
}) {
  const saveDisabled = busy || !s.supported || (s.installed && !isDirty);
  return (
    <div className="host-action-bar">
      <div className="host-action-left">
        <button type="submit" className="btn-primary btn-sm" disabled={saveDisabled}>
          {primaryServiceButtonLabel(busy, s.installed)}
        </button>
        {s.installed && (
          <button
            type="button"
            className="btn-secondary btn-sm"
            disabled={busy}
            onClick={() => void onControl(s.running ? "restart" : "start")}
          >
            {s.running ? "Restart" : "Start"}
          </button>
        )}
        <button type="button" className="btn-subtle btn-sm" disabled={busy} onClick={() => void onRunDoctor()}>
          Run Doctor
        </button>
      </div>
      {s.running && !confirmingStop && (
        <button type="button" className="btn-danger-ghost btn-sm" disabled={busy} onClick={onAskStop}>
          Stop Service
        </button>
      )}
    </div>
  );
}

export function ServiceRelayTab({
  snapshot,
  doctor,
  busy,
  onSave,
  onControl,
  onRunDoctor,
}: {
  snapshot: LocalHostServiceSnapshot;
  doctor: DoctorReport | null;
  busy: boolean;
  onSave: (input: ConfigureLocalHostInput) => Promise<void>;
  onControl: (action: "start" | "stop" | "restart") => Promise<void>;
  onRunDoctor: () => Promise<void>;
}) {
  const { form, setForm } = useServiceFormState(snapshot);
  const [confirmStop, setConfirmStop] = useState(false);
  const dirty = isServiceFormDirty(form, snapshot.service);
  const remoteClients = Math.max(0, (snapshot.hostInfo?.activeClients ?? 0) - 1);

  useEffect(() => {
    if (!snapshot.service.running) setConfirmStop(false);
  }, [snapshot.service.running]);

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    if (snapshot.service.installed && !dirty) return;
    void onSave({ ...form });
  };
  return (
    <form className="host-tab-body" onSubmit={handleSubmit}>
      <ServiceStatusSummary snapshot={snapshot} />
      <ServiceConfigFields
        form={form}
        tokenSet={snapshot.service.relayTokenSet}
        isMac={snapshot.service.platform === "darwin"}
        onChange={(patch) => setForm((prev) => ({ ...prev, ...patch }))}
      />
      <ServiceActionBar
        service={snapshot.service}
        isDirty={dirty}
        busy={busy}
        confirmingStop={confirmStop}
        onControl={onControl}
        onRunDoctor={onRunDoctor}
        onAskStop={() => setConfirmStop(true)}
      />
      {confirmStop && (
        <StopServiceConfirm
          remoteClients={remoteClients}
          busy={busy}
          onConfirm={() => { setConfirmStop(false); void onControl("stop"); }}
          onCancel={() => setConfirmStop(false)}
        />
      )}
      <DoctorChecksList report={doctor} />
    </form>
  );
}
