# tea-hc

Dedicated host daemon (`tea-hc daemon`) and MyGo WebView desktop client (`tea-hc`) for remote-controlling `@futuretea/tea` over `hc` (`herdr-core`).

## Features

- **Host daemon (`tea-hc daemon`)**: bridges `hc 0.1.23` (OpenRPC + framed binary `events.subscribe` / `terminal.attach`), `@futuretea/tea`'s local `hc-bridge` Unix socket (`0700`/`0600` + OS Peer UID check), and Pi tree-structured JSONL history (`leafId -> parentId`) over one unified E2E-encrypted WebSocket protocol (Local / LAN / `tea-relay`).
- **Desktop client (`tea-hc`)**: built on upstream `github.com/egoist/mygo` WebView mode with an embedded React + TypeScript + `xterm.js` frontend decoupled via `TeaHcTransport` (ready for future mobile H5/PWA reuse).
- **Pairing (`tea-hc pair`)**: prints or rotates (`--rotate`) `tea-hc://connect?u=...&k=...` URIs backed by `0600` symlink-safe `daemon.json`.

## Build & Run

```bash
# 1. Build embedded web frontend first
cd web && pnpm install && pnpm build && cd ..

# 2. Build tea-hc single binary
go build -o tea-hc ./cmd/tea-hc

# 3. Start host daemon (optionally with --relay wss://... and --relay-token / TEA_RELAY_AUTH_TOKEN)
./tea-hc daemon --relay wss://relay.example.com

# 4. Print pairing URI for remote clients
./tea-hc pair

# 5. Launch desktop GUI
./tea-hc
```

## Testing

```bash
go test -race ./...
cd web && pnpm run typecheck && pnpm test && pnpm build
# Full isolated cross-repo E2E (requires hc, node, built ../tea, and ../tea-relay)
TEA_HC_E2E=1 go test -race ./tests/e2e/...
```
