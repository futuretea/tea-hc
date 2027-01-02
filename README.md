# tea-hc

Dedicated host daemon (`tea-hc daemon`), headless CLI (`tea-hc <cmd>`), and MyGo WebView desktop client (`tea-hc`) for E2E-encrypted remote control of `hc` (`herdr-core`) and optional `@futuretea/tea`.

See [docs/ROADMAP.md](docs/ROADMAP.md) for the multi-phase roadmap across `tea-relay` and `tea-hc`.

## Quick Install (Headless Static Binary)

Works on Linux (`amd64`/`arm64`, including ephemeral ChatGPT/Dots Linux shells and inner-network hosts) and macOS (`arm64`), verifying `SHA256SUMS` before installing:

```bash
curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh
```

## Features

- **Host daemon (`tea-hc daemon`)**: bridges `hc` (`herdr-core` OpenRPC + framed binary `events.subscribe` / `terminal.attach`), `@futuretea/tea`'s local `hc-bridge` Unix socket (`0700`/`0600` + OS Peer UID check), extensible coding agent adapters (`codex`, `kimi`, `agy`, `claude`, `acpx` ACP), and a **persistent async task engine** (`tasks.json` + scrubbed per-task streaming logs, up to 6h task timeouts, idempotent submission, per-token isolation, crash/restart `interrupted` recovery) over one unified E2E-encrypted WebSocket protocol (Local / LAN / `tea-relay`). Supports scoped revocable pairing tokens (`tea-hc token create|ls|revoke` with `readonly`/`agent`/`admin` roles, `allowedRoots`, fine-grained `--no-exec` / `--no-terminal` / `--no-write` / `--no-agent` / `--allow-approve`, and `--ttl`), `0600` rotated JSONL audit logging (`--audit-log`), and chunked SHA-256 verified file transfers (`tea-hc cp`).
- **Headless static CLI & MCP (`-tags headless`, `CGO_ENABLED=0`)**: zero-GUI static binary supporting multi-host aliases (`host add <alias> [--overwrite]`, explicit `--host <alias>`), stateless `TEA_HC_PAIR_URI` targeting, `--json`, deterministic exit codes (`0/1/2/3/4`), smart remote/local `tea-hc doctor`, `tea-hc cp`, `tea-hc mcp` (thin stdio MCP server including `ask(async:true)` and `task_*` tools), `tea-hc --skill`, `herdr`-native RPCs (`exec`, `read`, `send`, `keys`, `interrupt`, `wait`, `new`, `kill`), unified agent delegation (`ask --agent <tea|codex|kimi|agy|claude|acp:<name>|auto> [--async]`), and persistent task control (`task ls|status|logs|wait|result|cancel|prune`, `history`, `abort`, `respond`).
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
#    (--host-name defaults to sanitized hostname; use fine-grained flags as needed)
tea-hc pair
tea-hc token create --label chatgpt --role agent --root /srv/work --ttl 168h --host-name dev-linux --prompt --copy
tea-hc token create --label auditor --role readonly --root /srv/work --ttl 24h --prompt --copy
tea-hc token ls
tea-hc token revoke <tokenId> --yes
```

> **Security boundary note**:
> - `--role readonly` is **true read-only**: only `host.info`, `sessions.list`, `terminal.read`, `session.history`, `file.stat`, and `file.get` are allowed (zero file writes, zero `host.exec`, zero shell terminals/PTY input, zero agent runs).
> - On `--role agent`, capabilities (`exec`, `terminal`, `file.write`, `agent`, `approve`) are enforced consistently across Daemon RPC, CLI, MCP, and Desktop UI. `--no-exec` also disables shell terminal creation and PTY/input control unless `--allow-terminal` is explicitly granted.
> - `--root` (`allowedRoots`) is enforced strictly on `file.stat`/`file.get`/`file.put` (with symlink refusal) and as the required starting `cwd` for `host.exec`, `session.create`, and `agent.ask`. Because commands and agents run under the host OS user (not a chroot/container), use `--role readonly` (or `--no-exec --no-terminal --no-agent` / OS user isolation) when strict filesystem sandboxing is required.
> - **Host-owner Herdr Agy worktree trust (default off)**: only host-local daemon configuration opts specific canonical non-bare main Git repository roots into session-local `agy --settings '{"trustedWorkspaces":[<cwd>]}'` injection via `--agy-trusted-worktree-repo /srv/repos/app` (repeatable) or `TEA_HC_AGY_TRUSTED_WORKTREE_REPOS` in `0600` `daemon.env`. There is no remote RPC or token parameter to enable or widen it; it applies exclusively to `backend=herdr` `agent=agy` after verifying the requested `cwd`'s actual Git identity and registered worktree membership via sanitized read-only Git plumbing (rejecting symlinks and relative symlink/`..` traversal, bare repos, parent/prefix matches, subdirectories, forged `.git`, and missing/failing `git`), never modifies global Agy settings, and trust alone does not auto-approve tool permissions. Note: because `tea-hc` commands and agents execute under the same host OS user (not an OS sandbox), any token granted arbitrary `exec` or shell access can still modify host-user files such as `daemon.env` or repository metadata—disable `exec`/`terminal` or use separate OS user isolation when untrusted agents must not touch owner configuration.
> - **Separate host-owner Agy tool auto-approval (default off; high risk)**: an owner may explicitly enroll specific repository roots with `--agy-auto-approve-worktree-repo /srv/repos/app` (repeatable) or `TEA_HC_AGY_AUTO_APPROVE_WORKTREE_REPOS` in the local `0600` daemon environment. Only a newly started Herdr-backed Agy task in a verified linked worktree of a repository independently enrolled for both trust and tool auto-approval receives Agy's `--dangerously-skip-permissions`. Main checkouts, resumed conversations, unverified paths and other backends/agents retain normal behavior. This flag grants **all Agy tool approvals**, not merely Git or tests; a worktree is not an OS sandbox. Never use for untrusted code or agents; use OS-user/sandbox isolation when needed. No remote ask/RPC option changes the owner policy; existing tea-hc permissions still apply. No global Agy settings are edited.

Upgrading a running host daemon in place: `curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh -s -- --restart` (or pass `--min-version 0.5.0` to skip download when already up to date). Manual service templates remain available in [deploy/tea-hc-daemon.service](deploy/tea-hc-daemon.service) and [deploy/com.futuretea.tea-hc.daemon.plist](deploy/com.futuretea.tea-hc.daemon.plist).

## Ephemeral Agent / ChatGPT Linux Shell Quickstart (Multi-Host)

For ChatGPT Skills, Dots, Codex, Claude, or other AI agents, use the bundled Agent Skill at [skills/tea-hc/SKILL.md](skills/tea-hc/SKILL.md) (also packaged as `tea-hc-skill.zip` via `make skill-zip` / GitHub Releases, and embedded verbatim in `tea-hc --skill`).

```bash
# Save each host under a distinct alias (idempotent for same URI; refuses conflict without --overwrite)
printf '%s' 'tea-hc://connect?...' | tea-hc host add dev-mac --uri-stdin >/dev/null
printf '%s' 'tea-hc://connect?...' | tea-hc host add gpu-box --uri-stdin >/dev/null

# Always pass --host <alias> in multi-host setups
tea-hc hosts --json
tea-hc --host dev-mac doctor --json
tea-hc --host dev-mac info --json
tea-hc --host dev-mac exec --cwd /srv/app -- git status -s
tea-hc --host dev-mac ask --cwd /srv/app --json "Summarize failing tests and propose a minimal fix"
tea-hc --host dev-mac ask --async --agent codex --cwd /srv/app --timeout 30m --idempotency-key rev-1 --json "Refactor auth and run tests"
tea-hc --host dev-mac task wait <taskId> --timeout 30m --json
tea-hc --host dev-mac task logs <taskId> --tail 80
tea-hc --host dev-mac task result <taskId> --json
tea-hc --host dev-mac task ls --json
tea-hc --host dev-mac cp ./patch.diff :/srv/app/patch.diff --overwrite --json
tea-hc --host dev-mac ls --json            # active sessions only (--all includes finished)
tea-hc --host dev-mac new --cwd /srv/app --name tests -- go test ./...
tea-hc --host dev-mac wait hc:t1 --timeout 180s --json
tea-hc --host dev-mac read hc:tests --lines 50
tea-hc --host dev-mac kill hc:t1 --yes --rm
tea-hc --host dev-mac rm hc:t1 --yes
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
