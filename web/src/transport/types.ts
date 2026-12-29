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

export interface SessionItem {
  id: string;
  kind: "tea" | "terminal";
  hcTerminalId?: string;
  title: string;
  cwd: string;
  cols?: number;
  rows?: number;
  status: "idle" | "running" | "blocked" | "exited";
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
}
