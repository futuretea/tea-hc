# Roadmap (`tea-relay` & `tea-hc`)

`tea-relay`, `tea-hc`, and `@futuretea/tea` form a zero-plaintext, E2E-encrypted remote control stack for both humans and AI agents:

- **`tea-relay`** (public VPS): blind ciphertext multiplexer + shared Go crypto (`pkg/e2e`, `pkg/relayclient`). Never sees `connectCode`, plaintext JSON/PTY/files, or user accounts.
- **`tea-hc`** (inner-network host + multi-surface clients): host daemon bridging `hc` (`herdr-core`) and optional `@futuretea/tea`, headless static CLI, desktop MyGo client, and future PWA/MCP adapters.
- **`@futuretea/tea`** (optional): structured AI coding session & approval protocol over local Unix `hc-bridge`.

## Phased Delivery Plan

### Phase 1 — Engineering Closure & Real-World Deployment (Current)
- Publish `github.com/futuretea/tea-relay v0.1.0` and decouple `tea-hc` from local `go.work`.
- Automate CI (`go-headless`, `web`, `go-desktop`) and multi-arch GitHub Releases (`linux/amd64`, `linux/arm64`, `darwin/arm64` + `SHA256SUMS`).
- Ship one-line checksum-verifying `scripts/install.sh`, `systemd`/`launchd` daemon templates, and `tea-hc doctor` (both host and remote client diagnostics).

### Phase 2 — Scoped Agent Authorization & Remote Tooling
- Scoped pairing tokens managed on `tea-hc daemon` (`tea-hc token create|ls|revoke`) with `readonly` / `agent` / `admin` roles, `allowedRoots`, `allowExec`, `allowApprove`, and TTL — zero changes to `tea-relay`'s blind relay model.
- `0600` symlink-safe JSONL audit log (redacted, never logs secrets or raw payloads).
- Chunked E2E file transfer (`tea-hc cp`) and thin stdio MCP server (`tea-hc mcp`).

### Phase 3 — Mobile Browser Direct H5 / PWA & Push Loop
- Implement `TeaHcTransport` over browser WebCrypto (`web-e2e.ts`) connecting directly to `wss://tea-relay` (keeping desktop MyGo WebView isolated from `connectCode`).
- `#fragment` zero-leak pairing, optional static hosting, and webhook presets (`ntfy` / Bark / Telegram) for one-tap mobile approvals.

### Phase 4 — Desktop Polish & Long-Term Ops
- Desktop system tray + OS native notifications + multi-host overview.
- Hot `connectCode` rotation without restarting active `hc` terminals, interactive `tea-hc attach`, and optional `tea-relay` `/metrics` + rate limiting.
