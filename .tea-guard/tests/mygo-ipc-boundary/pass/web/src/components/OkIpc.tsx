import type { TeaHcTransport } from "../transport/types";

export function okCall(t: TeaHcTransport) {
  return t.listHosts();
}
