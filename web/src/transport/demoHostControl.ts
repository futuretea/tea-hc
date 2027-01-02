import type {
  AuditEntry,
  ConfigureLocalHostInput,
  CreateAgentTokenInput,
  LocalHostControlAPI,
  LocalHostServiceSnapshot,
  TokenSummary,
} from "./types";

function initialDemoHostSnapshot(): LocalHostServiceSnapshot {
  return {
    service: {
      platform: "darwin",
      supported: true,
      installed: true,
      running: true,
      pid: 48210,
      relayUrl: "wss://relay.example.com",
      relayTokenSet: true,
      webhookUrl: "",
      webhookSet: false,
      preventSleep: false,
      desktopNotify: true,
      hcInstalled: true,
      hcPath: "/opt/homebrew/bin/hc",
    },
    hostInfo: {
      hostId: "host-demo",
      hostname: "dev-macbook.local",
      hcConnected: true,
      teaCount: 1,
      terminalCount: 2,
      activeClients: 1,
      version: "0.3.0",
    },
  };
}

const DEMO_AUDIT_ENTRIES: AuditEntry[] = [
  {
    ts: "2026-12-29T09:02:14Z",
    clientId: "c1",
    tokenId: "tok_demo01",
    role: "agent",
    method: "host.exec",
    command: "git status -sb",
    ok: true,
    ms: 42,
  },
  {
    ts: "2026-12-29T09:04:08Z",
    clientId: "c1",
    tokenId: "tok_demo01",
    role: "agent",
    method: "interaction.respond",
    sessionId: "hc:t7",
    ok: false,
    errorCode: "forbidden",
    ms: 2,
  },
];

function applyDemoHostConfig(prev: LocalHostServiceSnapshot, input: ConfigureLocalHostInput): LocalHostServiceSnapshot {
  const relayTokenSet = input.clearRelayToken
    ? false
    : Boolean(input.relayAuthToken?.trim() || prev.service.relayTokenSet);
  return {
    ...prev,
    service: {
      ...prev.service,
      installed: true,
      running: true,
      pid: 48215,
      relayUrl: input.relayUrl.trim(),
      relayTokenSet,
      webhookUrl: input.webhookUrl.trim(),
      webhookSet: Boolean(input.webhookUrl.trim()),
      preventSleep: input.preventSleep,
      desktopNotify: input.desktopNotify,
    },
  };
}

function resolveDemoTokenCaps(input: CreateAgentTokenInput) {
  if (input.role === "readonly") {
    return { allowExec: false, allowTerminal: false, allowWrite: false, allowAgent: false, allowApprove: false };
  }
  if (input.role === "admin") {
    return { allowExec: true, allowTerminal: true, allowWrite: true, allowAgent: true, allowApprove: true };
  }
  return {
    allowExec: input.allowExec,
    allowTerminal: input.allowTerminal ?? input.allowExec,
    allowWrite: input.allowWrite ?? true,
    allowAgent: input.allowAgent ?? true,
    allowApprove: input.allowApprove,
  };
}

function makeDemoToken(input: CreateAgentTokenInput): TokenSummary {
  return {
    id: `tok_${Math.random().toString(16).slice(2, 8)}`,
    label: input.label.trim() || "agent",
    role: input.role,
    allowedRoots: input.allowedRoots,
    ...resolveDemoTokenCaps(input),
    createdAt: new Date().toISOString(),
    ...(input.ttlSeconds ? { expiresAt: new Date(Date.now() + input.ttlSeconds * 1000).toISOString() } : {}),
  };
}

const DEMO_DOCTOR_REPORT = {
  mode: "host",
  ok: true,
  checks: [
    { name: "daemon_state", status: "pass" as const, detail: "daemon.json valid (0600)" },
    { name: "hc_socket", status: "pass" as const, detail: "connected to herdr-core (2 terminals)", rttMs: 3 },
    { name: "relay_healthz", status: "pass" as const, detail: "wss://relay.example.com reachable", rttMs: 24 },
  ],
};

const DEMO_INITIAL_TOKENS: TokenSummary[] = [
  {
    id: "tok_demo01",
    label: "chatgpt-sandbox",
    role: "agent",
    allowedRoots: ["/workspace"],
    allowExec: true,
    allowApprove: false,
    createdAt: "2026-12-29T08:40:00Z",
    expiresAt: "2027-01-05T08:40:00Z",
  },
];

export function createDemoHostControl(): LocalHostControlAPI {
  let snapshot = initialDemoHostSnapshot();
  let tokens: TokenSummary[] = [...DEMO_INITIAL_TOKENS];
  const clone = (): LocalHostServiceSnapshot => ({
    service: { ...snapshot.service },
    ...(snapshot.hostInfo ? { hostInfo: { ...snapshot.hostInfo } } : {}),
  });
  return {
    getService: async () => clone(),
    configureService: async (input) => { snapshot = applyDemoHostConfig(snapshot, input); return clone(); },
    controlService: async (action) => {
      const running = action !== "stop";
      snapshot = {
        service: { ...snapshot.service, running, pid: running ? 48219 : undefined },
        ...(running ? { hostInfo: snapshot.hostInfo ?? initialDemoHostSnapshot().hostInfo } : {}),
      };
      return clone();
    },
    runDoctor: async () => DEMO_DOCTOR_REPORT,
    listTokens: async () => [...tokens],
    createAgentTokenAndCopy: async (input) => {
      const created = makeDemoToken(input);
      tokens = [created, ...tokens];
      const alias = input.hostAlias?.trim() || "dev-macbook";
      return {
        token: created,
        copied: true,
        message: `Copied onboarding prompt for "${created.label}" (host alias "${alias}") to clipboard. Paste it into ChatGPT or your AI Agent.`,
      };
    },
    copyDevicePairingURI: async (rotate) => ({
      copied: true,
      rotated: rotate,
      message: rotate
        ? "Rotated host key and copied new pairing URI to clipboard. Existing paired devices must re-pair."
        : "Copied device pairing URI to clipboard. Paste it into Pair Remote Host on your other device.",
    }),
    revokeToken: async (id) => { tokens = tokens.filter((t) => t.id !== id); },
    listAudit: async (limit, onlyErrors, tokenId) =>
      DEMO_AUDIT_ENTRIES.filter((e) => (!onlyErrors || !e.ok) && (!tokenId || e.tokenId === tokenId)).slice(-limit),
    readLogs: async () =>
      'time=2026-12-29T09:00:01Z level=INFO msg="tea-hc daemon started" relay_enabled=true\ntime=2026-12-29T09:00:02Z level=INFO msg="relay room connected"',
  };
}
