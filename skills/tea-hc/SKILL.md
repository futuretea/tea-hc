---
name: tea-hc
description: "Operate remote inner-network machines over E2E-encrypted WebSockets via tea-hc + tea-relay, controlling herdr (hc) terminals, one-shot host commands, and optional @futuretea/tea sessions. Use when the user asks to connect to a remote dev machine, run commands via tea-hc, inspect or drive remote hc/herdr terminals or coding agents, handle tea-hc pairing URIs (TEA_HC_PAIR_URI), or troubleshoot tea-hc connectivity."
---

# tea-hc Remote Host Control

Operate a remote machine running `herdr` (`hc`) + `tea-hc daemon` (with `@futuretea/tea` optional) over E2E-encrypted `wss://` through `tea-relay`. Works in ephemeral Linux shells (ChatGPT, Dots, CI) with zero config files.

## 1. Bootstrap & Pre-flight

1. **Ensure `tea-hc` is installed** (if missing on Linux `amd64`/`arm64` or macOS `arm64`):
   ```sh
   if ! command -v tea-hc >/dev/null 2>&1; then
     curl -fsSL https://raw.githubusercontent.com/futuretea/tea-hc/main/scripts/install.sh | sh
     export PATH="$HOME/.local/bin:$PATH"
   fi
   ```
   If outbound download is blocked by the shell sandbox, report the exact error and stop—never fabricate command results.

2. **Target via environment variable (preferred)**:
   - Use `TEA_HC_PAIR_URI` (already exported in the shell or supplied by the user) or pipe once via `--uri-stdin`.
   - **MUST NOT** echo, log, write to disk, or repeat `TEA_HC_PAIR_URI` or `connectCode` in command output or chat replies.

3. **Verify connectivity first**:
   ```sh
   tea-hc doctor --json
   ```
   - Exit `0`: relay `/healthz`, E2E handshake, and remote `hc` are healthy. Check `tea-hc info --json` for your token's `role` (`admin`/`agent`/`readonly`), `capabilities`, and `allowedRoots` (when `allowedRoots` is set, always pass `--cwd` inside those roots).
   - Exit `3`: pairing code invalid or rotated—ask the user for a fresh `tea-hc pair` URI.
   - Exit `1`: inspect the `checks` array (`relay_healthz` = container cannot reach relay `wss://443`; `e2e_connect` `close 4004` = remote `tea-hc daemon` is offline; `remote_hc` = `hc` not running on host).

## 2. Choose the Right Operation

Always pass `--json` on inspection commands (`doctor`, `info`, `ls`, `wait`, `history`) for machine-stable parsing, and always place `--` before remote command arguments so remote flags are not parsed by `tea-hc`.

### A. One-Shot Commands (Default for Inspection, Git, Short Scripts)
Use `exec` (`hc machine.exec`) whenever you do not need an interactive or long-lived terminal:
```sh
tea-hc exec --cwd /path/to/repo -- git status -s
tea-hc exec --cwd /path/to/repo --cmd 'rg -n "TODO" internal/ | head -n 40'
```
- Streams remote stdout/stderr cleanly and exits with the remote process exit code (`--json` returns structured `exitCode`, `stdout`, `stderr`, `timedOut`, `truncated`).
- Pipe multiline stdin via `--stdin` instead of fragile shell quoting.
- If the daemon returns `disabled` or `permission denied` (`--disable-exec` or `--no-exec` token), fall back to `tea-hc cp` for files or a tracked terminal if allowed.

### A2. File Transfer (`tea-hc cp`)
Transfer files up to 64 MiB with chunked E2E SHA-256 verification (prefix remote paths with `:`):
```sh
tea-hc cp ./patch.diff :/path/to/repo/patch.diff --overwrite --json
tea-hc cp :/path/to/repo/build.log ./build.log --json
```
Always use `tea-hc cp` instead of base64-encoding files through `exec`.

### B. Persistent Terminals & Interactive Agents (`herdr`-only, No `tea` Needed)
Use persistent terminals for builds, tests, dev servers, or interactive TUI/coding agents:
```sh
# 1. Start terminal and capture returned ID (e.g. hc:t1)
TID=$(tea-hc new --cwd /path/to/repo --name build -- go test ./...)

# 2. Wait for exit, status idle, or output substring
tea-hc wait "$TID" --timeout 180s --json

# 3. Read clean screen or scrollback text (not raw ANSI)
tea-hc read "$TID" --lines 80
```
Driving an existing terminal (`TeaBound: false` in `tea-hc ls --json`):
- **Read before acting**: run `tea-hc read <id> --lines 40` before sending input so you do not duplicate commands or collide with prompts.
- Send text: `tea-hc send <id> "ls -la" --wait --timeout 30s` (use `--stdin` for multiline text).
- Send named keys: `tea-hc keys <id> -- ctrl+c` (supports `enter`, `esc`, `tab`, `up`, `down`, `ctrl+c`, `alt+x`).
- Stop a stuck process: `tea-hc interrupt <id> --json`.
- Clean up finished terminals you created: `tea-hc kill <id> --yes` (only terminate terminals you created or the user explicitly asked to kill).

### C. Structured `@futuretea/tea` Sessions (When `teaBound: true`)
Check `tea-hc ls --json` for `"teaBound": true`:
```sh
# Start a new tea session (only when tea is installed on the host)
tea-hc new --kind tea --cwd /path/to/repo --json

# Send a structured prompt and wait for settle or approval check-in
tea-hc send hc:t2 "Summarize the failing tests" --wait --timeout 180s --json

# Read structured transcript or abort a running turn
tea-hc history hc:t2 --limit 30 --json
tea-hc abort hc:t2
```
- When `tea-hc send --wait` exits with code **`4`** (`"status": "pending_interaction"`), read `requestId` and the interaction payload, report the exact requested action to the user, and **wait for explicit user confirmation** before approving:
  ```sh
  # Approve ONLY after explicit user authorization:
  tea-hc respond hc:t2 <requestId> --approve --allow-approve --json
  # Deny / revise / cancel when directed:
  tea-hc respond hc:t2 <requestId> --deny --json
  tea-hc respond hc:t2 <requestId> --revise "Only touch internal/foo.go" --json
  tea-hc respond hc:t2 <requestId> --cancel --json
  ```

## 3. Safety Rules & Anti-Patterns

| Rule | Do This Instead |
| --- | --- |
| **MUST NOT** leak `TEA_HC_PAIR_URI`, `connectCode`, or remote secret files (`.env`, SSH keys, tokens) | Pass URI via env or `--uri-stdin`; redact or refuse to print secret contents. |
| **MUST NOT** pass `--allow-approve` on `tea-hc respond` autonomously | Stop on exit code `4`, summarize the pending request, and ask the user to confirm. |
| **MUST NOT** run destructive remote actions (`kill --yes` on user terminals, `rm -rf`, `git push --force`, system config edits) unprompted | Confirm target, scope, and impact with the user first. |
| **MUST NOT** pass remote flags before `--` | Always use `--` (`tea-hc exec -- git log --oneline`, `tea-hc keys hc:t1 -- ctrl+c`). |
| **SHOULD NOT** dump huge outputs (>1 MiB truncates to fit 2 MiB E2E frames) | Filter remotely with `rg`, `head`/`tail`, or `--lines N`; check `"truncated": true`. |

## 4. Exit Codes

| Code | Meaning | Next Step |
| --- | --- | --- |
| `0` | Success (non-JSON `exec` exits with remote process code) | Continue workflow. |
| `1` | Transport, relay/host offline, or remote command failure | Check stderr or run `tea-hc doctor --json`. |
| `2` | Usage error or missing safety flag (`--yes`, `--allow-approve`) | Fix arguments or check `tea-hc <cmd> --help`. |
| `3` | Authentication failed (`connectCode` invalid or rotated) | Request a new pairing URI from `tea-hc pair`. |
| `4` | Timed out or `pending_interaction` check-in | For timeout, run `tea-hc read <id>`; for pending interaction, ask the user before `respond`. |
