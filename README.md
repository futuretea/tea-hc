# tea-hc

Dedicated host daemon (`tea-hc daemon`), headless CLI (`tea-hc <cmd>`), and MyGo WebView desktop client (`tea-hc`) for E2E-encrypted remote control of `hc` (`herdr-core`) and optional `@futuretea/tea`.

See [docs/ROADMAP.md](docs/ROADMAP.md) for the multi-phase roadmap across `tea-relay` and `tea-hc`.

## Quick Install (Headless Static Binary)

Works on Linux (`amd64`/`arm64`, including ephemeral ChatGPT/Dots Linux shells and inner-network hosts) and macOS (`arm64`), verifying `SHA256SUMS` before installing:

```bash
curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh
```

## Features

- **Host daemon (`tea-hc daemon`)**: bridges `hc` (`herdr-core` OpenRPC + framed binary `events.subscribe` / `terminal.attach`) and optionally `@futuretea/tea`'s local `hc-bridge` Unix socket (`0700`/`0600` + OS Peer UID check) over one unified E2E-encrypted WebSocket protocol (Local / LAN / `tea-relay`). Supports scoped revocable pairing tokens (`tea-hc token create|ls|revoke` with `readonly`/`agent`/`admin` roles, `allowedRoots`, `--no-exec`, `--allow-approve`, and `--ttl`), `0600` rotated JSONL audit logging (`--audit-log`), and chunked SHA-256 verified file transfers (`tea-hc cp`).
- **Headless static CLI & MCP (`-tags headless`, `CGO_ENABLED=0`)**: zero-GUI static binary supporting stateless `TEA_HC_PAIR_URI` targeting, `--json`, deterministic exit codes (`0/1/2/3/4`), `tea-hc doctor`, `tea-hc cp`, `tea-hc mcp` (thin stdio MCP server), `tea-hc --skill`, `herdr`-native RPCs (`exec`, `read`, `send`, `keys`, `interrupt`, `wait`, `new`, `kill`), and structured `tea` commands (`history`, `abort`, `respond`).
- **Desktop client (`tea-hc`)**: built on `github.com/egoist/mygo` WebView mode with an embedded React + TypeScript + `xterm.js` frontend decoupled via `TeaHcTransport`.
- **Pairing (`tea-hc pair`)**: prints or rotates (`--rotate`) `tea-hc://connect?u=...&k=...` URIs backed by `0600` symlink-safe `daemon.json`.

## Host Machine Setup (`herdr` only, `@futuretea/tea` optional)

### Option A: Desktop App (Zero Terminal Required)

Open `tea-hc` on your host machine and click **Local Daemon → Manage** in the bottom-left sidebar:
- **Service & Relay**: configure your Relay URL / token, macOS idle-sleep guard (`caffeinate -i`), and native approval notifications; install/start/restart/stop the OS background service (`launchd` / `systemd --user`); run inline **Doctor** diagnostics.
- **Access & Pairing**: copy a device pairing URI for your other machines, or 1-click **Create & Copy Agent Prompt** for ChatGPT / AI Agents (secrets never enter the WebView).
- **Activity & Logs**: inspect redacted audit entries and recent daemon logs.

### Option B: CLI (macOS or Headless Linux)

```bash
# 1. Interactive 3-step setup wizard (or scriptable via --relay / --relay-token-stdin)
#    Installs launchd (macOS) or systemd --user (Linux) + 0600 daemon.env and runs doctor
tea-hc daemon install

# 2. Daily host operations
tea-hc daemon status
tea-hc daemon logs -f
tea-hc audit -n 25
tea-hc doctor

# 3. Pair another device or generate a one-paste onboarding prompt for an AI Agent
tea-hc pair
tea-hc token create --label chatgpt --role agent --root /srv/work --ttl 168h --prompt --copy
tea-hc token ls
tea-hc token revoke <tokenId> --yes
```

> **Security boundary note**: `allowedRoots` is enforced strictly on `file.stat`/`file.get`/`file.put`, `host.exec` `cwd`, and `session.create` `cwd`. Because `hc` runs processes under the host OS user (not a container/chroot), use `--role readonly` (or OS-level user isolation) when strict filesystem sandboxing is required.

Upgrading a running host daemon in place: `curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh -s -- --restart`. Manual service templates remain available in [deploy/tea-hc-daemon.service](deploy/tea-hc-daemon.service) and [deploy/com.futuretea.tea-hc.daemon.plist](deploy/com.futuretea.tea-hc.daemon.plist).

## Ephemeral Agent / ChatGPT Linux Shell Quickstart

For ChatGPT Skills, Codex, Claude, or other AI agents, use the bundled Agent Skill at [skills/tea-hc/SKILL.md](skills/tea-hc/SKILL.md) (also packaged as `tea-hc-skill.zip` via `make skill-zip` / GitHub Releases, and embedded verbatim in `tea-hc --skill`).

```bash
# Save default host once (idempotent; persists 0600 hosts.json across subshells)
printf '%s' 'tea-hc://connect?...' | tea-hc host add main --uri-stdin >/dev/null

tea-hc info --json
tea-hc exec --cwd /srv/app -- git status -s
tea-hc ask --cwd /srv/app "Summarize failing tests and propose a minimal fix"
tea-hc cp ./patch.diff :/srv/app/patch.diff --overwrite --json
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
