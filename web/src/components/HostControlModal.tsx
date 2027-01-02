import { useCallback, useEffect, useState } from "react";
import type {
  AuditEntry,
  ConfigureLocalHostInput,
  CopyPairingURIResult,
  CreateAgentTokenCopyResult,
  CreateAgentTokenInput,
  DoctorReport,
  LocalHostControlAPI,
  LocalHostServiceSnapshot,
  TokenSummary,
} from "../transport/types";
import { ActivityLogsTab, AgentAccessTab } from "./HostAccessTabs";
import { ServiceRelayTab } from "./HostControlTabs";
import { IconClose } from "./Icons";

type HostTab = "service" | "access" | "activity";

interface HostControlModalProps {
  open: boolean;
  hostControl: LocalHostControlAPI;
  onClose: () => void;
  onServiceChanged: (snapshot: LocalHostServiceSnapshot) => void;
}

function useHostControlData(
  open: boolean,
  hostControl: LocalHostControlAPI,
  onServiceChanged: (snapshot: LocalHostServiceSnapshot) => void,
) {
  const [snapshot, setSnapshot] = useState<LocalHostServiceSnapshot | null>(null);
  const [doctor, setDoctor] = useState<DoctorReport | null>(null);
  const [tokens, setTokens] = useState<TokenSummary[]>([]);
  const [entries, setEntries] = useState<AuditEntry[]>([]);
  const [logs, setLogs] = useState("");
  const [onlyErrors, setOnlyErrors] = useState(false);
  const [lastCopy, setLastCopy] = useState<CreateAgentTokenCopyResult | null>(null);
  const [lastDeviceCopy, setLastDeviceCopy] = useState<CopyPairingURIResult | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const refreshAll = useCallback(async (errFilter: boolean) => {
    setBusy(true);
    setError("");
    try {
      const [svc, toks, aud, logText] = await Promise.all([
        hostControl.getService(),
        hostControl.listTokens(),
        hostControl.listAudit(50, errFilter),
        hostControl.readLogs(80),
      ]);
      setSnapshot(svc);
      onServiceChanged(svc);
      setTokens(toks ?? []);
      setEntries(aud ?? []);
      setLogs(logText ?? "");
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }, [hostControl, onServiceChanged]);

  useEffect(() => {
    if (!open) return;
    setLastCopy(null);
    setLastDeviceCopy(null);
    void refreshAll(onlyErrors);
  }, [open, onlyErrors, refreshAll]);

  return {
    snapshot, setSnapshot, doctor, setDoctor, tokens, setTokens,
    entries, logs, onlyErrors, setOnlyErrors, lastCopy, setLastCopy,
    lastDeviceCopy, setLastDeviceCopy, busy, setBusy, error, setError, refreshAll,
  };
}

function HostModalTabsBar({ activeTab, onSelect }: { activeTab: HostTab; onSelect: (t: HostTab) => void }) {
  const tabs: Array<{ id: HostTab; label: string }> = [
    { id: "service", label: "Service & Relay" },
    { id: "access", label: "Access & Pairing" },
    { id: "activity", label: "Activity & Logs" },
  ];
  return (
    <div className="host-tabs" role="tablist" aria-label="Local host settings">
      {tabs.map((t) => (
        <button
          key={t.id}
          type="button"
          role="tab"
          aria-selected={activeTab === t.id}
          className={`host-tab-btn ${activeTab === t.id ? "active" : ""}`}
          onClick={() => onSelect(t.id)}
        >
          {t.label}
        </button>
      ))}
    </div>
  );
}

function useHostControlActions(
  hostControl: LocalHostControlAPI,
  data: ReturnType<typeof useHostControlData>,
  onServiceChanged: (snapshot: LocalHostServiceSnapshot) => void,
) {
  const runAction = async (fn: () => Promise<void>) => {
    data.setBusy(true);
    data.setError("");
    try {
      await fn();
    } catch (err) {
      data.setError(err instanceof Error ? err.message : String(err));
    } finally {
      data.setBusy(false);
    }
  };
  return {
    handleSave: (input: ConfigureLocalHostInput) =>
      runAction(async () => {
        const next = await hostControl.configureService(input);
        data.setSnapshot(next);
        onServiceChanged(next);
      }),
    handleControl: (action: "start" | "stop" | "restart") =>
      runAction(async () => {
        const next = await hostControl.controlService(action);
        data.setSnapshot(next);
        onServiceChanged(next);
      }),
    handleDoctor: () =>
      runAction(async () => {
        data.setDoctor(await hostControl.runDoctor());
      }),
    handleCreateToken: (input: CreateAgentTokenInput) =>
      runAction(async () => {
        const res = await hostControl.createAgentTokenAndCopy(input);
        data.setLastCopy(res);
        data.setTokens(await hostControl.listTokens());
      }),
    handleCopyDeviceURI: (rotate: boolean) =>
      runAction(async () => {
        const res = await hostControl.copyDevicePairingURI(rotate);
        data.setLastDeviceCopy(res);
        if (rotate) {
          const next = await hostControl.getService();
          data.setSnapshot(next);
          onServiceChanged(next);
        }
      }),
    handleRevokeToken: (tokenId: string) =>
      runAction(async () => {
        await hostControl.revokeToken(tokenId);
        data.setTokens(await hostControl.listTokens());
      }),
  };
}

function HostModalBody({
  tab,
  data,
  actions,
}: {
  tab: HostTab;
  data: ReturnType<typeof useHostControlData>;
  actions: ReturnType<typeof useHostControlActions>;
}) {
  if (!data.snapshot) {
    return <p className="field-helper">Loading local host status...</p>;
  }
  return (
    <div className="host-modal-scroll">
      {tab === "service" && (
        <ServiceRelayTab
          snapshot={data.snapshot}
          doctor={data.doctor}
          busy={data.busy}
          onSave={actions.handleSave}
          onControl={actions.handleControl}
          onRunDoctor={actions.handleDoctor}
        />
      )}
      {tab === "access" && (
        <AgentAccessTab
          tokens={data.tokens}
          defaultHostAlias={data.snapshot.hostInfo?.hostname ?? ""}
          hasRelay={Boolean(data.snapshot.service.relayUrl)}
          busy={data.busy}
          lastCopy={data.lastCopy}
          lastDeviceCopy={data.lastDeviceCopy}
          onCopyDeviceURI={actions.handleCopyDeviceURI}
          onCreate={actions.handleCreateToken}
          onRevoke={actions.handleRevokeToken}
        />
      )}
      {tab === "activity" && (
        <ActivityLogsTab
          entries={data.entries}
          tokens={data.tokens}
          logs={data.logs}
          onlyErrors={data.onlyErrors}
          busy={data.busy}
          onToggleErrors={data.setOnlyErrors}
          onRefresh={() => void data.refreshAll(data.onlyErrors)}
        />
      )}
    </div>
  );
}

export function HostControlModal({ open, hostControl, onClose, onServiceChanged }: HostControlModalProps) {
  const [tab, setTab] = useState<HostTab>("service");
  const data = useHostControlData(open, hostControl, onServiceChanged);
  const actions = useHostControlActions(hostControl, data, onServiceChanged);

  useEffect(() => {
    if (open) setTab("service");
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  if (!open) return null;

  return (
    <div
      className="modal-backdrop"
      role="dialog"
      aria-modal="true"
      aria-label="Local Daemon Host Control"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="modal-card modal-card-wide" data-testid="host-control-modal">
        <div className="modal-header">
          <div>
            <h2 className="modal-title">Local Daemon</h2>
            <p className="field-helper">
              Manage this machine&apos;s background service, device pairing, AI Agent tokens, and audit logs.
            </p>
          </div>
          <button type="button" className="icon-btn" aria-label="Close host control dialog" onClick={onClose}>
            <IconClose size={15} />
          </button>
        </div>
        <HostModalTabsBar activeTab={tab} onSelect={setTab} />
        {data.error && <p className="field-error" role="alert">{data.error}</p>}
        <HostModalBody tab={tab} data={data} actions={actions} />
      </div>
    </div>
  );
}
