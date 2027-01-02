---
name: tea-hc
description: "Operate remote inner-network machines over E2E-encrypted WebSockets via tea-hc + tea-relay, controlling herdr (hc) terminals, one-shot host commands, file transfers, and @futuretea/tea coding tasks. Use when the user asks to connect to a remote dev machine, run commands via tea-hc, delegate tasks with tea-hc ask, transfer files with tea-hc cp, or troubleshoot tea-hc connectivity."
---

# tea-hc Remote Host Control

Operate a remote machine running `herdr` (`hc`) + `tea-hc daemon` (with optional `@futuretea/tea`) over E2E-encrypted `wss://`.

## 1. Quick Decision Table

| Need | Preferred Command |
| --- | --- |
| Quick shell / git / read-only check | `tea-hc exec --cwd <dir> -- <cmd...>` |
| Delegate a coding/analysis task to remote `@futuretea/tea` | `tea-hc ask --cwd <dir> "<task>"` |
| Upload or download files (up to 64 MiB, SHA-256 verified) | `tea-hc cp <local> :<remote>` / `tea-hc cp :<remote> <local>` |
| Long-lived interactive shell / TUI agent | `tea-hc new` -> `send` -> `wait --output <marker>` -> `read` -> `kill --yes` |

Always pass `--json` on inspection commands (`doctor`, `info`, `ls`, `wait`, `history`) and always place `--` before remote command arguments.

## 2. Bootstrap & Pre-flight

1. **Install `tea-hc` if missing** (Linux `amd64`/`arm64` or macOS `arm64`):
   ```sh
   if ! command -v tea-hc >/dev/null 2>&1; then
     curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh
     export PATH="$HOME/.local/bin:$PATH"
   fi
   ```
2. **Persist once in ephemeral shells (recommended)** so subshells never lose the target:
   ```sh
   printf '%s' '<pairing-uri>' | tea-hc host add main --uri-stdin >/dev/null
   ```
   (Re-running `host add main` updates `main` in-place. Alternatively export `TEA_HC_PAIR_URI`.)
   **MUST NOT** echo, print, log, or commit the pairing URI or `connectCode`.
3. **Check connection & permissions**:
   ```sh
   tea-hc info --json
   ```
   Inspect `role` (`admin`/`agent`/`readonly`), `capabilities`, and `allowedRoots`. When `allowedRoots` is non-empty, always pass `--cwd` inside those roots. Run `tea-hc doctor --json` if connection fails.

## 3. Core Workflows

### A. One-Shot Commands (`exec`)
```sh
tea-hc exec --cwd /path/to/repo -- git status -s
tea-hc exec --cwd /path/to/repo --cmd 'rg -n "TODO" internal/ | head -n 40'
```
Pipe multiline input via `--stdin`.

### B. Delegate Coding Tasks to Remote `tea` (`ask`)
```sh
# Single command: starts tea, waits for hc-bridge bind & turn settle, prints final reply, cleans up
tea-hc ask --cwd /path/to/repo "Summarize failing tests and propose a minimal fix"

# Keep session alive for follow-up turns
tea-hc ask --cwd /path/to/repo --keep "Inspect internal/auth"
tea-hc ask --session hc:t2 "Now add unit tests for token expiry"
```
If `tea-hc ask` exits with code **`4`** (`pending_interaction`), the session is automatically kept alive—report `sessionId`, `requestId`, and the requested action to the user, and wait for explicit approval before calling `tea-hc respond`.

### C. File Transfer (`cp`)
```sh
tea-hc cp ./patch.diff :/path/to/repo/patch.diff --overwrite --json
tea-hc cp :/path/to/repo/build.log ./build.log --json
```

### D. Persistent Terminals (`new` / `send` / `wait` / `read` / `kill`)
```sh
TID=$(tea-hc new --cwd /path/to/repo --name build -- go test ./...)
tea-hc wait "$TID" --timeout 180s --json
tea-hc read "$TID" --lines 80
tea-hc kill "$TID" --yes
```
- **Plain shells (`zsh`/`bash`)**: use `tea-hc send <id> "..."` followed by `tea-hc wait <id> --output <marker>` or `tea-hc read <id>` (plain shells do not emit agent `idle` turns for `send --wait`).
- **Existing terminals**: always `tea-hc read <id> --lines 40` before sending input; use `tea-hc keys <id> -- ctrl+c` or `tea-hc interrupt <id>` to stop a stuck process.

### E. Responding to Pending `tea` Interactions (`respond`)
`tea-hc respond` automatically adapts to the pending interaction kind (`confirm`, `plan_review`, `question`) and verifies real resolution:
```sh
# Approve ONLY after explicit user confirmation:
tea-hc respond hc:t2 <requestId> --approve --allow-approve [--option "<label>"] --json
# Deny / close / revise / cancel:
tea-hc respond hc:t2 <requestId> --deny --json
tea-hc respond hc:t2 <requestId> --revise "Only touch internal/foo.go" --json
tea-hc respond hc:t2 <requestId> --cancel --json
```

## 4. Safety Rules & Exit Codes

- **MUST NOT** leak `TEA_HC_PAIR_URI`, `connectCode`, or remote secret files (`.env`, SSH keys, tokens).
- **MUST NOT** pass `--allow-approve` on `tea-hc respond` autonomously—always stop on exit code `4` and ask the user first.
- **MUST NOT** run destructive remote actions (`kill --yes` on user terminals, `rm -rf`, `git push --force`) without explicit confirmation.
- **Exit codes**: `0` ok (for non-JSON `exec`, remote exit code) · `1` transport/runtime/rejected error · `2` usage/safety flag error · `3` auth failed/expired · `4` timeout or `pending_interaction`.
