---
name: tea-hc
description: "Operate one or more remote inner-network machines over E2E-encrypted WebSockets via tea-hc + tea-relay, controlling herdr (hc) terminals, one-shot commands, file transfers, and remote coding agents (tea, codex, kimi, agy, claude, acpx). Use when connecting to remote dev machines, managing multiple hosts, delegating tasks with tea-hc ask --agent, transferring files with tea-hc cp, or troubleshooting tea-hc connectivity."
---

# tea-hc Remote Host Control

Operate one or more remote machines running `herdr` (`hc`) + `tea-hc daemon` (with optional `@futuretea/tea`, `codex`, `kimi`, `agy`, `claude`, or `acpx`) over E2E-encrypted `wss://`.

## 1. Quick Decision Table

| Need | Preferred Command |
| --- | --- |
| List configured remote machines | `tea-hc hosts --json` |
| Diagnose remote relay + E2E link | `tea-hc --host <alias> doctor --json` |
| Inspect role, capabilities, roots & installed agents | `tea-hc --host <alias> info --json` |
| Quick shell / git / read-only check | `tea-hc --host <alias> exec --cwd <dir> -- <cmd...>` |
| Delegate a quick coding/analysis task (sync, <= 5m) | `tea-hc --host <alias> ask --cwd <dir> "<task>"` |
| Dispatch a long-running coding task (async, up to 6h, reconnectable) | `tea-hc --host <alias> ask --async --timeout 30m --cwd <dir> --json "<task>"` |
| Track, inspect logs, wait, fetch result, or cancel async tasks | `tea-hc --host <alias> task ls\|status\|logs\|wait\|result\|cancel\|prune` |
| Upload or download files (up to 64 MiB, SHA-256 verified) | `tea-hc --host <alias> cp <local> :<remote>` / `:<remote> <local>` |
| Long-lived interactive shell / TUI | `tea-hc --host <alias> new` -> `send` -> `wait --output <marker>` -> `read` -> `kill --yes` |

Always pass `--host <alias>` on every command when managing multiple machines, pass `--json` on inspection commands (`hosts`, `doctor`, `info`, `ls`, `wait`, `history`), and place `--` before remote command arguments.

## 2. Bootstrap, Version Check & Multi-Host Pre-flight

1. **Install or upgrade `tea-hc`** (Linux `amd64`/`arm64` or macOS `arm64`, POSIX-safe):
   ```sh
   MIN_VER="0.5.0"
   export PATH="$HOME/.local/bin:$PATH"
   ver_lt() { awk -v a="$1" -v b="$2" 'BEGIN{sub(/^v/,"",a);sub(/^v/,"",b);pa=(index(a,"-")>0);pb=(index(b,"-")>0);sub(/-.*/,"",a);sub(/-.*/,"",b);split(a,x,".");split(b,y,".");for(i=1;i<=3;i++){if(x[i]+0<y[i]+0)exit 0;if(x[i]+0>y[i]+0)exit 1}if(pa&&!pb)exit 0;exit 1}'; }
   CUR_VER="$(tea-hc version --json 2>/dev/null | sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"v*\([^"]*\)".*/\1/p' || true)"
   if ! command -v tea-hc >/dev/null 2>&1 || [ -z "$CUR_VER" ] || ver_lt "$CUR_VER" "$MIN_VER"; then
     curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh
   fi
   ```
2. **Register each machine under a distinct alias** (defaults to hostname; refuses silent overwrite on conflict):
   ```sh
   printf '%s' '<pairing-uri>' | tea-hc host add '<alias>' --uri-stdin >/dev/null
   ```
   - Re-adding the **same** pairing URI under the same alias is a safe no-op.
   - Adding a **different** host/token under an existing alias exits `2` (`alias conflict`). Pick a new alias (e.g. `mac-work`, `gpu-box`) or ask the user before passing `--overwrite`.
   - **MUST NOT** echo, print, log, or commit any pairing URI or `connectCode`.
3. **Verify target connectivity & permissions**:
   ```sh
   tea-hc --host '<alias>' doctor --json
   tea-hc --host '<alias>' info --json
   ```
   Check `role`, `capabilities`, `allowedRoots`, and `availableAgents`. When `allowedRoots` is non-empty, always pass `--cwd` inside those roots.
   - On pure client machines (no local `daemon.json`), `tea-hc doctor` auto-targets the sole saved remote host, or lists configured aliases when multiple hosts exist (`--local` forces local host diagnostics).

## 3. Core Workflows

### A. One-Shot Commands (`exec`)
```sh
tea-hc --host <alias> exec --cwd /path/to/repo -- git status -s
tea-hc --host <alias> exec --cwd /path/to/repo --cmd 'rg -n "TODO" internal/ | head -n 40'
```
Pipe multiline input via `--stdin`.

### B. Delegate Coding Tasks (`ask` & Persistent Async `task`)
```sh
# Sync mode (short tasks <= 5m): --agent auto picks tea when installed (interactive approvals), else first available CLI agent
tea-hc --host <alias> ask --cwd /path/to/repo --json "Summarize failing tests and propose a minimal fix"

# Persistent async mode (recommended for tasks > 2m, up to 6h; survives client disconnect)
# Pass --backend herdr for live Herdr-visible interactive agy tasks (tracked via OSC 7501), or --backend cli-json for headless JSON
TASK_ID=$(tea-hc --host <alias> ask --async --agent agy --backend herdr --cwd /path/to/repo --timeout 30m --idempotency-key fix-auth-1 --json "Implement OAuth refresh and run full tests")
tea-hc --host <alias> task status "$TASK_ID" --json
tea-hc --host <alias> task logs "$TASK_ID" --tail 80
tea-hc --host <alias> task wait "$TASK_ID" --timeout 30m --json   # reconnects automatically across drops
tea-hc --host <alias> task result "$TASK_ID" --json
tea-hc --host <alias> task cancel "$TASK_ID" --yes --json
tea-hc --host <alias> task ls --json                              # recent tasks (--active for in-flight only)
tea-hc --host <alias> task prune --older-than 168h --keep 20 --yes --json

# Resume a previous agent session/thread (use nativeSessionId/sessionId returned by ask / task result)
tea-hc --host <alias> ask --async --agent codex --backend cli-json --cwd /path/to/repo --session <sessionId> "Apply review feedback"

# Keep tea session alive for follow-up turns
tea-hc --host <alias> ask --agent tea --cwd /path/to/repo --keep "Inspect internal/auth"
tea-hc --host <alias> ask --session hc:t2 "Now add unit tests for token expiry"
```
- **Explicit identities on task records**: `id` (persistent task/run ID), `backend` (`herdr` | `cli-json` | `acp`), `hcTerminalId` (Herdr terminal address when `backend=herdr`, addressable as `hc:<id>` / `hc attach <id>`), and `nativeSessionId` (agent conversation/thread ID when verified; never conflated with `hcTerminalId`).
- **Unified task state machine**: `queued` -> `running` -> (`pending_interaction` <-> `running`) -> `succeeded` | `failed` | `canceled` | `timed_out` | `interrupted`.
  - On daemon restart, in-flight tasks transition to `interrupted` (preserving `hcTerminalId`) and are **never** silently re-executed; inspect `task logs`, `hcTerminalId`, and `nativeSessionId` before deciding whether to resume or re-submit.
  - Strict verified signaling: headless `cli-json` rejects exit 0 with empty/unrecognized output; Herdr `hc-osc7501` completes ONLY on verified OSC 7501 `done` after `working` (never silence, terminal title, stale output, `idle`, or exit 0 alone).
- **Approvals & exit code `4`**:
  - `--agent tea` supports full interactive approvals (`approvalSupported: true`): on exit code `4` (`pending_interaction`), `teaSessionId` and `pendingRequestId` are returned and the session stays alive—report the requested action to the user and wait for explicit approval before running `tea-hc --host <alias> respond <teaSessionId> <pendingRequestId> ...`, then continue `task wait`.
  - Herdr-backed `--agent agy --backend herdr` reports `approvalSupported: false`: on OSC 7501 `blocked` (e.g., workspace trust or tool permission), the task enters `pending_interaction` (exit `4`) with `hcTerminalId` + structured `pendingInteraction` metadata and stays alive so a human can inspect/confirm in Herdr Desktop (`hc attach <hcTerminalId>`), after which OSC 7501 `working` automatically resumes the task to `running`.
  - Headless CLI/ACP adapters (`codex`, `kimi`, `agy --backend cli-json`, `claude`, `acp:*`) report `approvalSupported: false` and NEVER auto-approve; if an adapter hits a permission gate it returns `status: "pending_interaction"` (exit `4`) with `pendingDetail` so you can escalate to the user.
- **Task isolation**: `role=agent` tokens can only list, view, wait on, cancel, or prune tasks they created (within `allowedRoots`); `role=readonly` can inspect tasks/logs within `allowedRoots` but cannot create, cancel, or prune.

### C. File Transfer (`cp`)
```sh
tea-hc --host <alias> cp ./patch.diff :/path/to/repo/patch.diff --overwrite --json
tea-hc --host <alias> cp :/path/to/repo/build.log ./build.log --json
```

### D. Persistent Terminals (`new` / `send` / `wait` / `read` / `kill` / `rm`)
```sh
TID=$(tea-hc --host <alias> new --cwd /path/to/repo --name build -- go test ./...)
tea-hc --host <alias> ls --json            # active sessions only (pass --all for finished)
tea-hc --host <alias> wait "$TID" --timeout 180s --json
tea-hc --host <alias> read "$TID" --lines 80
tea-hc --host <alias> kill "$TID" --yes --rm   # terminate and remove finished record
tea-hc --host <alias> rm hc:t1 --yes           # remove an already-finished terminal record
```
- `ls --json` includes OSC 7501 `hcStatus` (`state`, `kind`: `permission`/`question`/`auth`, `app`, `title`, `msg`, `progress`) when reported by terminal programs. Note: top-level `ls` `status` collapses non-working/non-blocked live states (including `hcStatus.state: "done"`) to `idle`, whereas `send --if idle` checks herdr-core's exact raw status (`idle`, not `done`); inspect `hcStatus.state` before relying on `--if idle`.
- Plain shells (`zsh`/`bash`): `wait --output` watches new stream output after subscribing; for quick commands prefer `exec` or follow `send` directly with `read <id>`.
- Existing terminals: always `read <id> --lines 40` before sending input; use `keys <id> -- ctrl+c` or `interrupt <id>` to stop a stuck process.

### E. Responding to Pending `tea` Interactions (`respond`)
```sh
# Approve confirm / plan_review ONLY after explicit user confirmation:
tea-hc --host <alias> respond hc:t2 <requestId> --approve --allow-approve [--option "<label>"] --json
# Answer a question interaction ONLY after user confirmation:
tea-hc --host <alias> respond hc:t2 <requestId> --response-json '{"kind":"submitted","answers":[{"questionId":"q1","selectedOptionIds":["opt1"]}]}' --allow-approve --json
# Deny / close / revise / cancel:
tea-hc --host <alias> respond hc:t2 <requestId> --deny --json
tea-hc --host <alias> respond hc:t2 <requestId> --revise "Only touch internal/foo.go" --json
tea-hc --host <alias> respond hc:t2 <requestId> --cancel --json
```

## 4. Permission Boundaries, Recovery & Exit Codes

- **True read-only (`role=readonly`)**: only `info`, `ls`, `read`, `history`, `file.stat`, and `cp` download (`file.get`) are permitted; all writes, `exec`, shell terminals, agents, and approvals are denied.
- **Fine-grained `role=agent` capabilities**: tokens may disable `exec`, `terminal`, `file.write`, `agent`, or `approve` independently (`--no-exec` also disables raw shell terminals by default). Always inspect `capabilities` in `info --json` before acting.
- **Root boundary (`allowedRoots`)**: strictly enforced on file ops (`cp`) and starting `cwd` (`exec`/`new`/`ask`), not an OS chroot.
- **Disconnect / error recovery**:
  - `host offline` / transient relay drop: wait briefly and re-run `tea-hc --host <alias> doctor --json` before retrying idempotent commands.
  - Exit `3` (`auth failed` / `token_expired`): ask the user for a fresh onboarding prompt/token, then re-register with `--overwrite` after confirmation.
  - Exit `1` (`permission denied`): check `tea-hc --host <alias> info --json` (`capabilities` and `allowedRoots`) instead of retrying blindly.
- **Safety rules**:
  - **MUST NOT** leak `TEA_HC_PAIR_URI`, `connectCode`, or remote secret files (`.env`, SSH keys, tokens).
  - **MUST NOT** pass `--allow-approve` on `respond` autonomously—always stop on exit `4` and ask the user first.
  - Agy Herdr tasks may be launched without Agy's tool confirmations only by a separate, default-off host-owner repo policy described in the README. Never change that policy autonomously, pass arbitrary agent flags to bypass a pending approval, or treat Git worktrees as OS sandboxes. Existing tea-hc approval and role checks are unchanged.
  - **MUST NOT** run destructive remote actions (`kill --yes` on user terminals, `rm -rf`, `git push --force`) without explicit confirmation.
- **Exit codes**: `0` ok (non-JSON `exec` returns remote exit code) · `1` runtime/transport/permission error · `2` usage or host-alias conflict · `3` auth failed/expired · `4` timeout or `pending_interaction`.
