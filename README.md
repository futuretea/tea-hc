# tea-hc

Dedicated host daemon (`tea-hc daemon`), headless CLI (`tea-hc <cmd>`), and MyGo WebView desktop client (`tea-hc`) for E2E-encrypted remote control of `hc` (`herdr-core`) and optional `@futuretea/tea`.

See [docs/ROADMAP.md](docs/ROADMAP.md) for the multi-phase roadmap across `tea-relay` and `tea-hc`.

## Quick Install (Headless Static Binary)

Works on Linux (`amd64`/`arm64`, including ephemeral ChatGPT/Dots Linux shells and inner-network hosts) and macOS (`arm64`), verifying `SHA256SUMS` before installing:

```bash
curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh
```

## Features

- **Host daemon (`tea-hc daemon`)**: bridges `hc` (`herdr-core` OpenRPC + framed binary `events.subscribe` / `terminal.attach`) and optionally `@futuretea/tea`'s local `hc-bridge` Unix socket (`0700`/`0600` + OS Peer UID check) over one unified E2E-encrypted WebSocket protocol (Local / LAN / `tea-relay`). Works with `hc` alone (`@futuretea/tea` is optional); pass `--disable-exec` to disable `host.exec`.
- **Headless static CLI (`-tags headless`, `CGO_ENABLED=0`)**: zero-GUI static binary supporting stateless `TEA_HC_PAIR_URI` targeting, `--json`, deterministic exit codes (`0/1/2/3/4`), `tea-hc doctor`, `tea-hc --skill`, `herdr`-native RPCs (`exec`, `read`, `send`, `keys`, `interrupt`, `wait`, `new`, `kill`), and structured `tea` commands (`history`, `abort`, `respond`).
- **Desktop client (`tea-hc`)**: built on `github.com/egoist/mygo` WebView mode with an embedded React + TypeScript + `xterm.js` frontend decoupled via `TeaHcTransport`.
- **Pairing (`tea-hc pair`)**: prints or rotates (`--rotate`) `tea-hc://connect?u=...&k=...` URIs backed by `0600` symlink-safe `daemon.json`.

## Inner-Network Host Setup (`herdr` only, `@futuretea/tea` optional)

```bash
# 1. Start host daemon connecting outbound to your public tea-relay
tea-hc daemon --relay wss://relay.example.com

# 2. Verify local hc socket, daemon state, and relay /healthz
tea-hc doctor

# 3. Print pairing URI for remote CLI or desktop clients
tea-hc pair
```

For persistent background operation, see [deploy/tea-hc-daemon.service](deploy/tea-hc-daemon.service) (Linux user `systemd`) and [deploy/com.futuretea.tea-hc.daemon.plist](deploy/com.futuretea.tea-hc.daemon.plist) (macOS `launchd`).

## Ephemeral Agent / ChatGPT Linux Shell Quickstart

For ChatGPT Skills, Codex, Claude, or other AI agents, use the bundled Agent Skill at [skills/tea-hc/SKILL.md](skills/tea-hc/SKILL.md) (also packaged as `tea-hc-skill.zip` via `make skill-zip` / GitHub Releases, and embedded verbatim in `tea-hc --skill`).

```bash
export TEA_HC_PAIR_URI='tea-hc://connect?...'

tea-hc doctor --json
tea-hc info --json
tea-hc exec --cwd /srv/app -- git status -s
tea-hc ls --json
tea-hc new --cwd /srv/app --name tests -- go test ./...
tea-hc wait hc:t1 --timeout 180s --json
tea-hc read hc:tests --lines 50
tea-hc kill hc:t1 --yes
tea-hc --skill
```

## Build from Source & Testing

```bash
# Desktop GUI + daemon + CLI (default build)
make build

# Static headless binary (no MyGo / WebView / CGO required)
make build-headless

# Cross-compile static Linux binaries (dist/tea-hc-linux-{amd64,arm64})
make build-linux-headless

# Run vet, race tests (desktop + headless), installer syntax check, and tea-guard
make check
cd web && pnpm run typecheck && pnpm test && pnpm build

# Full isolated cross-repo E2E (requires hc, node, built ../tea, and ../tea-relay)
TEA_HC_E2E=1 go test -race ./tests/e2e/...
```

> Local co-development against an unreleased sibling `../tea-relay`: run `go work init . ../tea-relay` (ignored by `.gitignore`).
