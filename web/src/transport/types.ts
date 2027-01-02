export interface PublicHostProfile {
  id: string;
  name: string;
  relayUrl?: string;
  lanUrl?: string;
  localUrl?: string;
  isLocal?: boolean;
}

export interface HostStatus {
  hostId: string;
  state: "connecting" | "connected" | "reconnecting" | "offline" | "auth_failed";
  transport: "local" | "lan" | "relay" | "";
  rttMs: number;
  lastError?: string;
}

export interface ModelInfo {
  provider: string;
  id: string;
  name: string;
  reasoning?: boolean;
}

export interface QuestionOptionSpec {
  id: string;
  label: string;
  description?: string;
  recommended: boolean;
}

export interface QuestionSpec {
  id: string;
  header?: string;
  question: string;
  description?: string;
  selectionMode: "single" | "multiple";
  options: QuestionOptionSpec[];
}

export interface PlanApproachOption {
  label: string;
  description?: string;
}

export type InteractionRequest =
  | {
      kind: "question";
      requestId: string;
      title?: string;
      questions: QuestionSpec[];
    }
  | {
      kind: "confirm";
      requestId: string;
      category: string;
      title: string;
      message: string;
      command?: string;
    }
  | {
      kind: "plan_review";
      requestId: string;
      planId: string;
      revision: number;
      title: string;
      summary?: string;
      content: string;
      options?: PlanApproachOption[];
    };

export interface TerminalStatus {
  state: string;
  kind?: string;
  app?: string;
  title?: string;
  msg?: string;
  progress?: number;
}

export interface SessionItem {
  id: string;
  kind: "tea" | "terminal";
  hcTerminalId?: string;
  title: string;
  cwd: string;
  cols?: number;
  rows?: number;
  status: "idle" | "running" | "blocked" | "exited";
  hcStatus?: TerminalStatus;
  keep?: boolean;
  hasPty: boolean;
  teaBound: boolean;
  sessionId?: string;
  sessionFile?: string;
  sessionName?: string;
  leafId?: string;
  model?: ModelInfo;
  thinkingLevel?: string;
  pendingInteractions?: InteractionRequest[];
}

export interface TranscriptEntry {
  id: string;
  parentId?: string | null;
  type: string;
  timestamp?: string;
  role?: string;
  text?: string;
  toolCalls?: Array<{ id: string; name: string }>;
  toolCallId?: string;
  toolName?: string;
  isError?: boolean;
  summary?: string;
}

export interface TranscriptPage {
  entries: TranscriptEntry[];
  nextCursor?: string;
  hasMore: boolean;
  leafId?: string;
}

export interface ToolActivity {
  toolCallId: string;
  toolName: string;
  phase: "start" | "update" | "end";
  summary: string;
  isError: boolean;
}

export interface HostEvent {
  hostId: string;
  event: string;
  seq?: number;
  data: unknown;
}

export interface AttachedPTY {
  termChannelId: number;
  cols: number;
  rows: number;
  write(data: string): void;
  resize(cols: number, rows: number): void;
  detach(): Promise<void>;
}

export interface HostServiceStatus {
  platform: string;
  supported: boolean;
  installed: boolean;
  running: boolean;
  pid?: number;
  binaryPath?: string;
  servicePath?: string;
  envPath?: string;
  statePath?: string;
  auditLogPath?: string;
  logPath?: string;
  errLogPath?: string;
  localUrl?: string;
  relayUrl?: string;
  relayTokenSet: boolean;
  webhookUrl?: string;
  webhookSet: boolean;
  preventSleep: boolean;
  desktopNotify: boolean;
  hcInstalled: boolean;
  hcPath?: string;
  lingerChecked?: boolean;
  lingerEnabled?: boolean;
  lingerHint?: string;
}

export interface LocalHostInfo {
  hostId: string;
  hostname: string;
  hcConnected: boolean;
  teaCount: number;
  terminalCount: number;
  activeTasks?: number;
  activeClients?: number;
  version: string;
}

export type TaskStatus =
  | "queued"
  | "running"
  | "pending_interaction"
  | "succeeded"
  | "failed"
  | "canceled"
  | "timed_out"
  | "interrupted";

export interface TaskSummary {
  id: string;
  agent: string;
  backend?: string;
  protocol?: string;
  status: TaskStatus;
  cwd?: string;
  model?: string;
  sessionId?: string;
  nativeSessionId?: string;
  hcTerminalId?: string;
  teaSessionId?: string;
  pendingRequestId?: string;
  pendingDetail?: string;
  approvalSupported: boolean;
  sessionSupported: boolean;
  cancelSupported: boolean;
  keep?: boolean;
  timeoutSec: number;
  exitCode?: number;
  error?: string;
  tokenId?: string;
  idempotencyKey?: string;
  createdAt: string;
  startedAt?: string;
  updatedAt: string;
  finishedAt?: string;
  logBytes: number;
}

export interface TaskDetail extends TaskSummary {
  reply?: string;
  pendingInteraction?: unknown;
}

export interface TaskLogsResult {
  taskId: string;
  content: string;
  offset: number;
  nextOffset: number;
  size: number;
  eof: boolean;
  truncated?: boolean;
}

export interface LocalHostServiceSnapshot {
  service: HostServiceStatus;
  hostInfo?: LocalHostInfo;
}

export interface ConfigureLocalHostInput {
  relayUrl: string;
  relayAuthToken?: string;
  clearRelayToken?: boolean;
  webhookUrl: string;
  preventSleep: boolean;
  desktopNotify: boolean;
}

export interface DoctorCheck {
  name: string;
  status: "pass" | "warn" | "fail" | "info";
  detail: string;
  hint?: string;
  rttMs?: number;
}

export interface DoctorReport {
  mode: string;
  ok: boolean;
  checks: DoctorCheck[];
}

export interface TokenSummary {
  id: string;
  label: string;
  role: "readonly" | "agent" | "admin";
  allowedRoots?: string[];
  allowExec: boolean;
  allowTerminal?: boolean;
  allowWrite?: boolean;
  allowAgent?: boolean;
  allowApprove: boolean;
  capabilities?: string[];
  createdAt: string;
  expiresAt?: string;
  expired?: boolean;
}

export interface CreateAgentTokenInput {
  label: string;
  role: "readonly" | "agent" | "admin";
  hostAlias?: string;
  allowedRoots?: string[];
  allowExec: boolean;
  allowTerminal?: boolean;
  allowWrite?: boolean;
  allowAgent?: boolean;
  allowApprove: boolean;
  ttlSeconds?: number;
}

export interface CreateAgentTokenCopyResult {
  token: TokenSummary;
  copied: boolean;
  offline?: boolean;
  message: string;
}

export interface CopyPairingURIResult {
  copied: boolean;
  rotated?: boolean;
  message: string;
}

export interface PendingApprovalItem {
  hostId: string;
  hostName: string;
  sessionId: string;
  sessionTitle: string;
  kind: InteractionRequest["kind"];
  count: number;
}

export interface AuditEntry {
  ts: string;
  clientId: string;
  tokenId: string;
  role: string;
  method: string;
  sessionId?: string;
  path?: string;
  cwd?: string;
  command?: string;
  ok: boolean;
  errorCode?: string;
  ms: number;
}

export interface LocalHostControlAPI {
  getService(): Promise<LocalHostServiceSnapshot>;
  configureService(input: ConfigureLocalHostInput): Promise<LocalHostServiceSnapshot>;
  controlService(action: "start" | "stop" | "restart"): Promise<LocalHostServiceSnapshot>;
  runDoctor(): Promise<DoctorReport>;
  listTokens(): Promise<TokenSummary[]>;
  createAgentTokenAndCopy(input: CreateAgentTokenInput): Promise<CreateAgentTokenCopyResult>;
  copyDevicePairingURI(rotate: boolean): Promise<CopyPairingURIResult>;
  revokeToken(tokenId: string): Promise<void>;
  listAudit(limit: number, onlyErrors: boolean, tokenId?: string): Promise<AuditEntry[]>;
  readLogs(maxLines: number): Promise<string>;
}

/**
 * TeaHcTransport decouples the entire React UI from MyGo desktop IPC.
 * Desktop uses MyGoTransport; tests use MockTransport; future mobile H5/PWA
 * swaps in a browser WebCrypto WebSocket implementation reusing 100% of the UI.
 */
export interface TeaHcTransport {
  listHosts(): Promise<PublicHostProfile[]>;
  addHostByURI(name: string, uri: string): Promise<PublicHostProfile>;
  removeHost(hostId: string): Promise<void>;
  getHostStatus(hostId: string): Promise<HostStatus>;
  request<T = unknown>(hostId: string, method: string, params?: unknown): Promise<T>;
  subscribeEvents(onEvent: (ev: HostEvent) => void): () => void;
  attachPTY(
    hostId: string,
    sessionId: string,
    cols: number,
    rows: number,
    onData: (chunk: Uint8Array) => void,
    onClose: () => void,
  ): Promise<AttachedPTY>;
  hostControl?: LocalHostControlAPI;
}
