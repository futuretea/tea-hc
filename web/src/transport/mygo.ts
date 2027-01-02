import type {
  AttachedPTY,
  AuditEntry,
  ConfigureLocalHostInput,
  CopyPairingURIResult,
  CreateAgentTokenCopyResult,
  CreateAgentTokenInput,
  DoctorReport,
  HostEvent,
  HostStatus,
  LocalHostControlAPI,
  LocalHostServiceSnapshot,
  PublicHostProfile,
  TeaHcTransport,
  TokenSummary,
} from "./types";
import { createDemoTransport } from "./demo";

interface MyGoChannel<T = unknown> {
  onmessage: ((value: T) => void) | null;
  onclose: (() => void) | null;
  readonly closed: boolean;
  close(): void;
}

interface MyGoRuntime {
  call<T = unknown>(method: string, ...args: unknown[]): Promise<T>;
  channel<T = unknown>(onmessage?: (value: T) => void): MyGoChannel<T>;
}

declare global {
  interface Window {
    mygo?: MyGoRuntime;
  }
}

interface PTYBridgeEvent {
  hostId: string;
  termChannelId: number;
  dataBase64?: string;
  closed?: boolean;
}

function decodeBase64Bytes(b64: string): Uint8Array {
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) {
    out[i] = bin.charCodeAt(i);
  }
  return out;
}

function encodeUTF8Base64(text: string): string {
  const bytes = new TextEncoder().encode(text);
  let bin = "";
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin);
}

export class MyGoTransport implements TeaHcTransport {
  readonly hostControl: LocalHostControlAPI;

  constructor(private readonly rt: MyGoRuntime) {
    this.hostControl = {
      getService: () => this.rt.call<LocalHostServiceSnapshot>("DesktopAPI.GetLocalHostService"),
      configureService: (input: ConfigureLocalHostInput) =>
        this.rt.call<LocalHostServiceSnapshot>("DesktopAPI.ConfigureLocalHostService", input),
      controlService: (action) =>
        this.rt.call<LocalHostServiceSnapshot>("DesktopAPI.ControlLocalHostService", action),
      runDoctor: () => this.rt.call<DoctorReport>("DesktopAPI.RunLocalDoctor"),
      listTokens: () => this.rt.call<TokenSummary[]>("DesktopAPI.ListLocalTokens"),
      createAgentTokenAndCopy: (input: CreateAgentTokenInput) =>
        this.rt.call<CreateAgentTokenCopyResult>("DesktopAPI.CreateAgentTokenAndCopy", input),
      copyDevicePairingURI: (rotate: boolean) =>
        this.rt.call<CopyPairingURIResult>("DesktopAPI.CopyLocalPairingURI", rotate),
      revokeToken: (tokenId: string) => this.rt.call<void>("DesktopAPI.RevokeLocalToken", tokenId),
      listAudit: (limit: number, onlyErrors: boolean, tokenId = "") =>
        this.rt.call<AuditEntry[]>("DesktopAPI.ListLocalAudit", limit, onlyErrors, tokenId),
      readLogs: (maxLines: number) => this.rt.call<string>("DesktopAPI.ReadLocalDaemonLogs", maxLines),
    };
  }

  listHosts(): Promise<PublicHostProfile[]> {
    return this.rt.call<PublicHostProfile[]>("DesktopAPI.ListHosts");
  }

  addHostByURI(name: string, uri: string): Promise<PublicHostProfile> {
    return this.rt.call<PublicHostProfile>("DesktopAPI.AddHostByURI", name, uri);
  }

  removeHost(hostId: string): Promise<void> {
    return this.rt.call<void>("DesktopAPI.RemoveHost", hostId);
  }

  getHostStatus(hostId: string): Promise<HostStatus> {
    return this.rt.call<HostStatus>("DesktopAPI.GetHostStatus", hostId);
  }

  async request<T = unknown>(hostId: string, method: string, params?: unknown): Promise<T> {
    const paramsJSON = params === undefined ? "" : JSON.stringify(params);
    const raw = await this.rt.call<string>("DesktopAPI.Request", hostId, method, paramsJSON);
    return (raw ? JSON.parse(raw) : undefined) as T;
  }

  subscribeEvents(onEvent: (ev: HostEvent) => void): () => void {
    const ch = this.rt.channel<{ hostId: string; event: string; seq?: number; dataJSON?: string }>(
      (msg) => {
        let data: unknown = undefined;
        if (msg.dataJSON) {
          try {
            data = JSON.parse(msg.dataJSON);
          } catch {
            data = msg.dataJSON;
          }
        }
        onEvent({
          hostId: msg.hostId,
          event: msg.event,
          seq: msg.seq,
          data,
        });
      },
    );
    void this.rt.call("DesktopAPI.SubscribeEvents", ch).catch(() => {
      // Closed on window teardown
    });
    return () => {
      ch.close();
    };
  }

  async attachPTY(
    hostId: string,
    sessionId: string,
    cols: number,
    rows: number,
    onData: (chunk: Uint8Array) => void,
    onClose: () => void,
  ): Promise<AttachedPTY> {
    const meta = await this.rt.call<{ termChannelId: number; cols: number; rows: number }>(
      "DesktopAPI.OpenPTY",
      hostId,
      sessionId,
      cols,
      rows,
    );

    const ch = this.rt.channel<PTYBridgeEvent>((ev) => {
      if (ev.dataBase64) {
        onData(decodeBase64Bytes(ev.dataBase64));
      }
      if (ev.closed) {
        onClose();
      }
    });
    ch.onclose = () => onClose();
    void this.rt.call("DesktopAPI.StreamPTY", hostId, meta.termChannelId, ch).catch(() => {
      onClose();
    });

    return {
      termChannelId: meta.termChannelId,
      cols: meta.cols,
      rows: meta.rows,
      write: (data: string) => {
        void this.rt.call("DesktopAPI.WritePTY", hostId, meta.termChannelId, encodeUTF8Base64(data));
      },
      resize: (c: number, r: number) => {
        void this.rt.call("DesktopAPI.ResizePTY", hostId, meta.termChannelId, c, r);
      },
      detach: async () => {
        ch.close();
        await this.rt.call("DesktopAPI.DetachPTY", hostId, meta.termChannelId).catch(() => {});
      },
    };
  }
}

export function createDefaultTransport(): TeaHcTransport {
  if (typeof window !== "undefined" && window.mygo) {
    return new MyGoTransport(window.mygo);
  }
  return createDemoTransport();
}
