# tea-hc

Dedicated host daemon (`tea-hc daemon`), headless CLI (`tea-hc <cmd>`), and MyGo WebView desktop client (`tea-hc`) for E2E-encrypted remote control of `hc` (`herdr-core`) and `@futuretea/tea`.

## Features

- **Host daemon (`tea-hc daemon`)**: bridges `hc` (`herdr-core` OpenRPC + framed binary `events.subscribe` / `terminal.attach`) and optionally `@futuretea/tea`'s local `hc-bridge` Unix socket (`0700`/`0600` + OS Peer UID check) over one unified E2E-encrypted WebSocket protocol (Local / LAN / `tea-relay`). Works with `hc` alone (`@futuretea/tea` is optional); pass `--disable-exec` to disable `host.exec`.
- **Headless static CLI (`-tags headless`, `CGO_ENABLED=0`)**: zero-GUI static Linux/macOS binary for inner-network hosts and ephemeral AI/agent shells (such as ChatGPT Linux shells, Dots cloud, or CI). Supports stateless `TEA_HC_PAIR_URI` targeting, `--json`, deterministic exit codes (`0/1/2/3/4`), `tea-hc --skill`, `herdr`-native RPCs (`exec`, `read`, `send`, `keys`, `interrupt`, `wait`, `new`, `kill`), and structured `tea` commands (`history`, `abort`, `respond`).
- **Desktop client (`tea-hc`)**: built on `github.com/egoist/mygo` WebView mode with an embedded React + TypeScript + `xterm.js` frontend decoupled via `TeaHcTransport`.
- **Pairing (`tea-hc pair`)**: prints or rotates (`--rotate`) `tea-hc://connect?u=...&k=...` URIs backed by `0600` symlink-safe `daemon.json`.

## Build & Run

```bash
# Desktop GUI + daemon + CLI (default build)
make build

# Static headless binary (no MyGo / WebView / CGO required)
make build-headless

# Cross-compile static Linux binaries (dist/tea-hc-linux-{amd64,arm64})
make build-linux-headless
```

### Inner-Network Machine (`herdr` only, `@futuretea/tea` optional)

```bash
# 1. Start host daemon connecting outbound to your public tea-relay
./tea-hc daemon --relay wss://relay.example.com

# 2. Print pairing URI for remote CLI or desktop clients
./tea-hc pair
```

### Ephemeral Agent / ChatGPT Linux Shell Quickstart

```bash
export TEA_HC_PAIR_URI='tea-hc://connect?...'

./tea-hc info --json
./tea-hc exec --cwd /srv/app -- git status -s
./tea-hc ls --json
./tea-hc new --cwd /srv/app --name tests -- go test ./...
./tea-hc wait hc:tests --timeout 180s --json
./tea-hc read hc:tests --lines 50
./tea-hc kill hc:tests --yes
./tea-hc --skill
```

## Testing

```bash
make check
cd web && pnpm run typecheck && pnpm test && pnpm build
# Full isolated cross-repo E2E (requires hc, node, built ../tea, and ../tea-relay)
TEA_HC_E2E=1 go test -race ./tests/e2e/...
```
