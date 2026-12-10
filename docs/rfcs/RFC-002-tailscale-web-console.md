# RFC-002: Tailscale-Hardened Mobile & Desktop Web Console

- **RFC:** RFC-002
- **Title:** Tailscale-Hardened Mobile & Desktop Web Console
- **Status:** `Accepted — Ready for Implementation`
- **Authors:** FlightDeck Architecture & Engineering (`FD-FlightDeck`)
- **Date:** 2026-12-10
- **Baseline:** `RFC-001` (`475ce81` / `internal/flightdeck/`, `internal/dash/`, `internal/rexosc/`, `internal/ledger/`)
- **Module:** `github.com/gofastercloud/FlightDeck` (Go `1.24`, stdlib-only, `CGO_ENABLED=0` across `darwin/arm64`, `linux/amd64`, `linux/arm64`)
- **Primary Deployment Targets:** macOS workstation (`launchd` + `tailscale serve`) and `hobby-pi` ARM64 Linux (`systemd --user` + `tailscale serve`) over `https://<host>.<tailnet>.ts.net`

---

## Executive Summary

FlightDeck coordinates multi-host agentic software engineering across `PM → CoS → CTO → Builders` using Rex (`rex 1.0.1`), append-only run ledgers (`.flightdeck/ledger.jsonl`), and terminal dashboards (`flightdeck dash`, `flightdeck prs`, `flightdeck tests`). Today, however, operator interaction is tethered to an active terminal session over SSH or Rex attach:

- Responding to a blocked `permission`, `question`, or `auth` prompt (OSC 7501 `state=blocked`) or a CTO/Critic/Watchdog 4-line Escalation Card requires opening a laptop or SSH client.
- Reading CTO specs, Acceptance Contracts (`.flightdeck/contracts/*.json`), Critic Verdicts (`.flightdeck/verdicts/*.json`), or checking Fleet Board messages (`FD-PM` ↔ `CoS`) from a phone is cumbersome over raw terminal scrollback.
- When a laptop lid closes or a terminal detaches, operators receive zero out-of-band push notifications for blocked agents or pending `human-approval` merges.

**RFC-002** specifies a zero-dependency, always-on Progressive Web App (PWA) and REST/SSE control plane served by `flightdeck web serve` on loopback (`127.0.0.1:19501`) behind `tailscale serve` (`https://<host>.<tailnet>.ts.net`). It delivers:

1. **24/7 Reachability:** Runs as an independent OS service (`launchd` on macOS, `systemd --user` on Linux/`hobby-pi`)—never auto-spawned inside `FD-PM`—so mobile and desktop clients stay connected even when interactive sessions are idle or a laptop is asleep.
2. **Dual-Channel Unified Approvals:** Consolidates Rex OSC 7501 `state=blocked` prompts and CTO/Critic/Watchdog 4-line Escalation Cards into a single optimistic-locked approval queue with anti-flap grace, deterministic IDs, and `head_sha` TOCTOU guards.
3. **Pure-Stdlib Web Push (RFC 8292 + RFC 8291 + RFC 8188):** Delivers encrypted Declarative Web Push (`"web_push": 8030`) notifications directly to iOS Safari standalone PWAs and desktop browsers using Go `1.24` stdlib only (`crypto/ecdh`, `crypto/hkdf`, `crypto/aes`, `crypto/cipher`).
4. **Read-Only Spec/Contract/Verdict Browser & CoS/PM Chat Bridge:** Exposes symlink-safe, secret-redacted repository docs and `.flightdeck/` artefacts alongside a `MsgID`-idempotent chat bridge over `FleetBoard` and `ExtractLastAssistantResponse`.
5. **Opt-In Zero-CBOR WebAuthn (`PR-W3A`):** Optional Face ID / Touch ID step-up or session gating using browser `getPublicKey()` SPKI DER and `crypto/ecdsa.VerifyASN1` without a single third-party CBOR or WebAuthn library.

---

## 1. Locked Constraints & Non-Goals

### 1.1 Locked Architectural Constraints

Every implementation PR under RFC-002 MUST satisfy all five constraints below:

1. **Always-On Independent Daemon:** `flightdeck web serve` MUST run as an independent OS-managed service (`launchd` on macOS or `systemd --user` on Linux/`hobby-pi`), **not** auto-spawned inside `FD-PM` or `flightdeck up`. This guarantees the PWA remains reachable 24/7 over `https://<host>.<tailnet>.ts.net` even when a developer's laptop lid is closed or no `FD-PM` session is active.
2. **Zero External Go Dependencies:** `go.mod` MUST remain pure Go `1.24` standard library (`CGO_ENABLED=0` across `darwin/arm64`, `linux/amd64`, `linux/arm64`). No third-party HTTP routers, WebSocket libraries, Web Push SDKs, or CBOR/WebAuthn packages may be added.
3. **Zero Node/NPM/Vite/React Build Toolchain:** Frontend assets MUST be vanilla HTML, CSS, and ES modules embedded directly into the `flightdeck` binary via `//go:embed`. There is no `package.json`, bundler, or transpiler step.
4. **Zero Buried Magic Numbers:** All tuneables (listen address, poll interval, anti-flap grace window, push TTL, SSE keepalive, WebAuthn enforcement) MUST be registered in `internal/flightdeck/config.go` and resolved via the standard 4-tier precedence:
   `CLI flag → FLIGHTDECK_* env → per-repo .flightdeck.env → documented default`.
5. **Australian Spelling:** All prose, code comments, UI copy, and documentation MUST use Australian spelling (e.g., `authorisation`, `serialised`, `sanitise`, `behaviour`, `normalise`, `minimise`, `artefact`, `colour`).

### 1.2 Explicit Non-Goals & Deliberate Exclusions

- **Public Internet Exposure / Tailscale Funnel:** FlightDeck Web Console is strictly tailnet-private. Tailscale Funnel (`tailscale funnel`) MUST remain disabled; `flightdeck doctor` actively fails if Funnel is enabled.
- **Full Interactive Terminal Emulation (xterm.js / WebSocket PTY):** The console is an approval, fleet-monitoring, doc-browsing, and CoS/PM chat surface—not a browser SSH/tmux replacement. Raw terminal tailing is bounded to the last 25 ANSI-stripped, secret-redacted lines on `blocked` prompts.
- **Replacing `rex` or Modifying Upstream Binaries:** All session discovery, terminal capture, and PTY injection go through stock `rex` CLI (`ls --json`, `capture`, `send`, `send-key`, `cp`, `run --wait`) and existing `internal/flightdeck` primitives.
- **Direct Builder Manipulation from the Web UI:** Operators approve/reject escalations, respond to blocked prompts, and chat with `CoS`/`PM` sessions. Direct code editing, `git push`, or `gh pr merge` from browser endpoints is excluded.
- **Multi-Tenant Untrusted Identity Federation:** Authentication relies on Tailscale's WireGuard identity boundary (`Tailscale-User-Login` header injected by `tailscale serve`) plus optional local WebAuthn step-up (`PR-W3A`), not OAuth2/OIDC external IdPs.

---

## 2. Network & Zero-Auth Loopback Hardening

### 2.1 Loopback Bind + `tailscale serve` Topology

`flightdeck web serve` binds **exclusively** to loopback (`127.0.0.1:19501` by default, configurable via `FLIGHTDECK_WEB_LISTEN_ADDR` / `--listen`). It refuses wildcard binds (`0.0.0.0`, `[::]`) at startup unless explicitly overridden for isolated loopback testing, and never terminates TLS itself.

Remote HTTPS access across desktop and mobile devices is provided by Tailscale's local reverse proxy:

```text
Tailnet Device (iOS Safari PWA / Desktop)
   │  HTTPS (Tailscale-managed Let's Encrypt cert, WireGuard-encrypted)
   ▼
https://<host>.<tailnet>.ts.net
   │  tailscale serve --bg http://127.0.0.1:19501
   │  Injects: Tailscale-User-Login, Tailscale-User-Name, X-Forwarded-For
   ▼
flightdeck web serve (127.0.0.1:19501, Go net/http stdlib)
```

### 2.2 Defence-in-Depth HTTP Middleware

Even though the socket listens only on `127.0.0.1`, local browser tabs and untrusted processes on the same host could attempt DNS rebinding or Cross-Site Request Forgery (CSRF). Every HTTP handler passes through four mandatory middleware layers:

1. **`Host` / `Origin` Allowlist:**
   - Rejects (`403 Forbidden`) any request whose `Host` header (stripping optional `:port`) does not match `127.0.0.1`, `localhost`, `[::1]`, or `*.ts.net`.
   - For all mutating requests (`POST`, `PUT`, `PATCH`, `DELETE`), if `Origin` is present, parses the URL host and enforces the exact same allowlist (`127.0.0.1`, `localhost`, `*.ts.net`). Requests with a mismatched or unparseable `Origin` receive `403 Forbidden`.
2. **JSON-Only CSRF Barrier on Mutating Routes:**
   - Every mutating API route (`/api/v1/...`) MUST require `Content-Type: application/json` (allowing `; charset=utf-8`). Form-encoded (`application/x-www-form-urlencoded`, `multipart/form-data`) and `text/plain` payloads are rejected with `415 Unsupported Media Type`, preventing simple HTML `<form>` CSRF attacks.
3. **Strict Content Security Policy & Security Headers:**
   - All responses set:
     - `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'`
     - `X-Content-Type-Options: nosniff`
     - `X-Frame-Options: DENY`
     - `Referrer-Policy: no-referrer`
4. **Pluggable Identity Seam (`Tailscale-User-Login`):**
   - Extracts `Tailscale-User-Login` (and `Tailscale-User-Name`) when present behind `tailscale serve`.
   - When accessed directly on `127.0.0.1` without `tailscale serve`, resolves identity to `"local-loopback"` so local debugging remains seamless while audit logs record the distinction (`tailscale:<login>` vs `local-loopback`).
   - Defines an `IdentityResolver` interface in `internal/web/` so optional policy checks (e.g., `PR-W3A` WebAuthn step-up) compose cleanly without coupling to Tailscale internals.

### 2.3 Tailscale Funnel Guard (`flightdeck doctor`)

Public internet exposure via Tailscale Funnel (`tailscale funnel`) would bypass tailnet ACLs and expose `flightdeck web serve` to the open internet. `flightdeck doctor` MUST query `tailscale serve status --json` (or `tailscale status --json`) when Tailscale is present and **FAIL** with a remediation message (`tailscale funnel off`) if any Funnel ingress is active on the host or targeting port `19501`.

---

## 3. Dual-Channel Unified Approval Engine

Operators face two distinct blocking surfaces in FlightDeck today: terminal-level prompts emitted via Rex OSC 7501 and swarm-level 4-line Escalation Cards. The Approval Engine unifies both into a single normalised `ApprovalItem` stream and REST/SSE contract.

### 3.1 Channel 1 — Rex OSC 7501 `state=blocked`

- **Source:** `DiscoverFleet` / `rex ls --json` + `session.view` program status records where `State == "blocked"` (`Kind` ∈ `{"permission", "question", "auth"}`, validated in `internal/rexosc/status.go`).
- **Context Capture:** Fetches the last **25 lines** of the blocked block's terminal output via `rex capture -s <session> -b <block> --trim` (using `-S <host>` for remote hosts).
- **Sanitisation & Redaction:** Strips all ANSI/VT escape sequences and passes the captured text through FlightDeck's P0.2 secret redactor (API keys, bearer tokens, `ghp_`/`sk-` prefixes, private key headers, `.env` secrets) before persisting, serving over HTTP/SSE, or embedding in push payloads.
- **Auto-Dismissal:** If the operator resolves the prompt directly in Rex or `agy`/`claude` terminal before acting in the PWA, the next poll observes `State != "blocked"` (or block absence) and automatically transitions the item to resolved with `ResolvedVia = "rex_terminal"`, broadcasting `approval.resolved` over SSE.

### 3.2 Channel 2 — CTO / Critic / Watchdog 4-Line Escalation Cards

- **Source:** Active swarm board escalations detected by `internal/dash.DetectActiveEscalation` (`[escalate]` / `[approval]` cleared by `[resolved]` / `[approved]` / `[done]`) **corroborated** with `.flightdeck/ledger.jsonl` `ESCALATION_OPENED` events (including `critic_3_strike`, `mq_conflict_gated_pr`, and watchdog circuit-breaker trips).
- **Context:** Includes the 4-line Escalation Card body (trigger, blast radius, verification status, CTO recommendation), associated PR number, and pinned `head_sha` when present.
- **Resolution:** Resolving an escalation from the web console posts a `[approved]` or `[resolved]` board message (attributed to the authenticated Tailscale operator) and records `ESCALATION_RESOLVED` in the ledger.

### 3.3 Anti-Flap Grace Window, Deterministic IDs & Optimistic Locking

- **Anti-Flap Grace Window (`FLIGHTDECK_WEB_APPROVAL_GRACE`, default `1500ms`):** Transient `state=blocked` transitions (e.g., rapid hook/tool state flips that self-clear within 1.5s) MUST NOT trigger Web Push notifications. An `ApprovalItem` enters `pending_grace` on first observation and only emits `approval.opened` + Web Push if it remains active after the grace timer elapses.
- **Deterministic `ApprovalID`:**
  ```text
  ApprovalID = hex(sha256(host + "\x00" + session + "\x00" + block_id + "\x00" + kind + "\x00" + state_seq))[:16]
  ```
  *(16 hex characters = 64 bits; deterministic across daemon restarts and used as the Web Push `Topic` key so duplicate notifications collapse cleanly on the client OS.)*
- **Optimistic Locking & TOCTOU Guard (`409 Conflict`):**
  - `POST /api/v1/approvals/{id}/resolve` requires `{ "action": "...", "text": "...", "expected_state_seq": ..., "expected_head_sha": "..." }`.
  - Before injecting any keystrokes or posting any approval, the server re-verifies that:
    1. The `ApprovalItem` is still active and `state_seq` matches `expected_state_seq`.
    2. For PR/escalation approvals with a pinned `head_sha`, the current PR/branch `head_sha` still matches `expected_head_sha` (preventing Time-of-Check to Time-of-Use races if a builder pushed new commits after the escalation was raised).
    3. The target Rex block still exists and is still in `state=blocked` (for Channel 1).
  - Any mismatch returns `409 Conflict` with the current state so the UI refreshes rather than injecting stale input into a running session.

### 3.4 Empirical PTY Response Mapping Table (`agy` vs `claude`)

Based on direct inspection of `internal/rexosc/status.go`, `internal/flightdeck/backend.go`, `internal/flightdeck/fleet.go`, `internal/flightdeck/hook.go`, and `rex --help` (`rex send` + `rex send-key`):

- **Verified in `internal/flightdeck/fleet.go` (`SendToBlock`, lines 532–557):** FlightDeck injects terminal input via two sequential Rex commands:
  1. `rex [-S <host>] send -s <session> -b <block> -- <text>` (`rex send` sends exact bytes with no trailing newline, per `rex send --help`).
  2. `rex [-S <host>] send-key -s <session> -b <block> enter` (sends Enter key press+release).
- **Verified in `internal/rexosc/status.go` (`isValidKind`, lines 44–51) & `internal/flightdeck/hook.go` (lines 681–696):** OSC 7501 `state=blocked` supports `kind` ∈ `{"permission", "question", "auth"}`. `emitOSC7501Status` tags `app=agy` by default or `app=claude` when `FLIGHTDECK_BACKEND=claude` (and `FLIGHTDECK_NATIVE_OSC7501=1` allows native agent emission).
- **Verified in `internal/flightdeck/backend.go` (`MergeClaudeSettingsWithWorktreeHooks`, lines 276–287):** Claude Code hook integration registers `SessionStart`, `PreToolUse`, `StopFailure`, `SubagentStart`, `UserPromptSubmit`, `Stop`, `TeammateIdle`, `CwdChanged` (and optionally `WorktreeCreate`/`WorktreeRemove`).

The table below defines the PTY injection mapping for Channel 1 (`state=blocked`) responses:

| `kind` | UI Action | `agy` PTY Sequence | `claude` PTY Sequence | Verification Basis & Fallback Behaviour |
| :--- | :--- | :--- | :--- | :--- |
| `permission` (Yes/No prompt) | **Approve** / **Deny** | `rex send "y"` + `rex send-key enter` (Deny: `"n"` + `enter`) | `rex send "y"` + `rex send-key enter` (Deny: `"n"` + `enter`) | **Verified CLI:** `rex send --help` confirms no newline is appended; `SendToBlock` (`fleet.go:550-556`) pairs `rex send` + `rex send-key enter`. **Fallback:** If captured tail shows numbered options (`1.`/`2.`), map Approve → `"1"` + `enter`. |
| `permission` (Numbered menu) | **Select Option `N`** | `rex send "<N>"` + `rex send-key enter` (or `enter` for default `1`) | `rex send "<N>"` + `rex send-key enter` (or `enter` for default `1`) | **Inferred from CLI TUI conventions** (unverified against live `claude` binary on `hobby-pi`, where `claude` is absent). **Parser rule:** Regex-match `^\s*([1-9])[.)]\s+` in last 25 captured lines to render tap buttons; send `<N>` + `enter`. |
| `question` | **Free-Text Reply** | `rex send "<reply>"` + `rex send-key enter` | `rex send "<reply>"` + `rex send-key enter` | **Verified CLI:** `SendToBlock` (`fleet.go:550-556`) uses this exact two-step pattern for prompt injection. **Guard:** Reject empty/multiline control characters (`\x00`–`\x1f` except space) before `rex send`. |
| `auth` | **Terminal Required (Handoff-Only)** | **None** — no PTY injection | **None** — no PTY injection | **Deliberate Safety Exclusion:** OAuth/SSO/MFA/device-code flows cannot be safely completed over blind PTY injection. UI displays the redacted tail + copyable `rex attach -s <session>` command and marks the item `handoff_only: true`. |

---

## 4. Browse, Chat, Fleet & Real-Time SSE APIs

All API routes live under `/api/v1` and return `application/json` (except `/api/v1/events` which returns `text/event-stream`).

### 4.1 Fleet Overview (`GET /api/v1/fleet`)

Returns the current `DiscoverFleet` snapshot enriched with active `ApprovalItem` counts, host reachability (`UnreachableHosts`), and merge-queue status (`.flightdeck/mq/queue.json` summary when present).

### 4.2 Read-Only Spec, Contract & Verdict Browser

- `GET /api/v1/sessions/{host}/{session}/docs`: Lists readable documentation and governance artefacts in the session's workspace.
- `GET /api/v1/sessions/{host}/{session}/docs/{path...}`: Returns the raw or JSON-wrapped file content.

**Security & Path-Traversal Invariants:**
1. **Strict Extension & Path Whitelist:** Only `*.md` at repo root, `docs/**/*.md`, `.flightdeck/contracts/*.json`, and `.flightdeck/verdicts/*.json` are exposed. All other paths (including `.git/`, `.env*`, `grant.key`, source code) return `403 Forbidden`.
2. **Symlink Escape Prevention:** On local FS, resolve the workspace root and target path via `filepath.EvalSymlinks` and verify `filepath.Rel(rootReal, targetReal)` does not begin with `..`. On remote hosts (`rex_remote`), resolve via `rex -S <host> run --wait -- readlink -f` before `rex cp` (with `O_NOFOLLOW` / symlink rejection if escaping workspace).
3. **Size Cap (`<= 512 KB`):** Files exceeding `524,288` bytes are truncated or rejected with `413 Payload Too Large` to protect mobile memory and daemon heap.
4. **P0.2 Secret Redaction:** Even whitelisted `.md`/`.json` files pass through the secret redactor before transmission.

### 4.3 CoS / PM Chat Bridge

- `GET /api/v1/sessions/{host}/{session}/chat`: Merges recent `FleetBoard` messages (`internal/flightdeck/fleet_board.go`) with the latest assistant turn from `internal/dash.ExtractLastAssistantResponse` into a chronological timeline.
- `POST /api/v1/sessions/{host}/{session}/chat`: Accepts `{ "message": "...", "msg_id": "<uuid>" }`. Dispatches via `FleetSend` / `SendToBlock` with `MsgID` idempotency so mobile retries on flaky cellular networks never double-post to a `CoS` or `FD-PM` session.

### 4.4 Real-Time SSE Hub (`GET /api/v1/events`)

Streams server-sent events with a configurable keepalive comment (`: keepalive\n\n` every `FLIGHTDECK_WEB_SSE_KEEPALIVE`, default `15s`) so Tailscale proxies and iOS Safari keep the connection alive:

| Event Name | Payload Summary | Trigger |
| :--- | :--- | :--- |
| `fleet.tick` | Host/session states, active/waiting worker counts | Poll cycle delta (`web_poll_interval`, default `2s`) |
| `approval.opened` | Full sanitised `ApprovalItem` | Grace window (`1500ms`) elapsed without self-resolution |
| `approval.resolved` | `approval_id`, `resolved_via`, `actor`, `timestamp` | Web resolution, `rex_terminal` auto-dismiss, or board `[resolved]` |
| `chat.message` | `session`, `msg_id`, `sender`, `body`, `timestamp` | New `FleetBoard` or assistant response entry |
| `mq.updated` | `session`, queue depth, active batch, gated PRs | Change in `.flightdeck/mq/queue.json` |

### 4.5 `PushSender` Decoupling Interface

`internal/web` MUST NOT import `internal/webpush` concrete storage or cryptographic types directly. Instead, `internal/web` depends on a minimal interface:

```go
type PushSender interface {
	SendApproval(ctx context.Context, item ApprovalItem) error
	PublicKeyBase64URL() string
}
```

This keeps `internal/web` testable with a lightweight mock `PushSender` and isolates all VAPID/ECDH/AES-GCM cryptography inside `internal/webpush`.

---

## 5. Pure-Stdlib Web Push Engine (`internal/webpush/`)

Implemented with **zero external Go dependencies** using Go `1.24` stdlib (`crypto/ecdsa`, `crypto/ecdh`, `crypto/elliptic`, `crypto/hkdf`, `crypto/aes`, `crypto/cipher`, `crypto/rand`, `crypto/sha256`).

### 5.1 VAPID Key Management & JWT Signing (RFC 8292)

- **Storage:** `$XDG_STATE_HOME/flightdeck/webpush-vapid.json` (`0600` permissions, created atomically on first `flightdeck web serve` or `install`).
- **Key Format:** P-256 ECDSA keypair. The application server public key is exported as the standard **65-byte uncompressed X9.62 point** (`0x04 || X (32B) || Y (32B)`), base64url-encoded (unpadded) for `applicationServerKey` in `PushManager.subscribe()`.
- **JWT (`Authorization: vapid t=<jwt>, k=<pub>`):**
  - Header: `{"typ":"JWT","alg":"ES256"}`
  - Claims: `{"aud":"<push-endpoint-origin>","exp":<now+12h>,"sub":"mailto:flightdeck@local.ts.net"}`
  - Signature: **Raw 64-byte `r || s`** (32-byte big-endian `r` zero-padded + 32-byte big-endian `s` zero-padded) — **not** ASN.1 DER — base64url-encoded without padding, per RFC 7515 / RFC 8292.

### 5.2 Payload Encryption (RFC 8291 + RFC 8188 `aes128gcm`)

1. Generate ephemeral P-256 keypair via `crypto/ecdh.P256().GenerateKey(rand.Reader)` (`as_public` = 65B uncompressed).
2. Compute ECDH shared secret `ecdh_secret` against the subscriber's `p256dh` public key (`65B`).
3. **2-Stage HKDF-SHA256 (`crypto/hkdf`):**
   - **Stage 1 (IKM / PRK):**
     - `key_info = "WebPush: info\x00" || ua_public (65B) || as_public (65B)`
     - `ikm = HKDF(sha256, secret=ecdh_secret, salt=auth_secret (16B), info=key_info, len=32)`
   - **Stage 2 (CEK & Nonce):**
     - Generate random 16-byte `salt`.
     - `cek = HKDF(sha256, secret=ikm, salt=salt, info="Content-Encoding: aes128gcm\x00", len=16)`
     - `nonce = HKDF(sha256, secret=ikm, salt=salt, info="Content-Encoding: nonce\x00", len=12)`
4. **Plaintext Framing & Encryption:**
   - Append single `0x02` final-record delimiter byte to plaintext (`<= 3993` plaintext bytes so total padded record + 16B GCM tag + 86B header fits within the 4096-byte push payload limit).
   - Encrypt with `aes.NewCipher(cek)` → `cipher.NewGCM(block)` using `nonce`.
5. **86-Byte `aes128gcm` Binary Header (RFC 8188):**
   `salt (16B) || rs (uint32 big-endian = 4096, 4B) || idlen (uint8 = 65, 1B) || keyid (as_public, 65B) || ciphertext`
6. **Mandatory Vector Verification:** Unit tests in `internal/webpush/` MUST include and pass the exact **RFC 8291 Appendix A** test vector (known `ua_public`, `as_private`, `auth_secret`, `salt`, plaintext → byte-for-byte identical `aes128gcm` ciphertext).

### 5.3 Declarative Web Push (`"web_push": 8030`) & Delivery Headers

- **Payload Format:**
  ```json
  {
    "web_push": 8030,
    "notification": {
      "title": "FlightDeck: Approval Needed",
      "body": "<redacted summary>",
      "navigate": "/?approval=<approval_id>",
      "data": {
        "approval_id": "<16-hex>",
        "host": "<host>",
        "session": "<session>",
        "kind": "<permission|question|auth|escalation>"
      }
    }
  }
  ```
  Declarative Web Push (`"web_push": 8030`) allows Safari 18.4+ / iOS 18.4+ to render notifications natively even when the Service Worker is suspended, while remaining backwards-compatible with Service Worker `push` event listeners on desktop/older browsers.
- **HTTP Headers:**
  - `Content-Encoding: aes128gcm`
  - `Content-Type: application/octet-stream`
  - `TTL: <FLIGHTDECK_WEB_PUSH_TTL>` (default `3600`)
  - `Urgency: high`
  - `Topic: <base64url(sha256(approval_id))[:32]>` (replaces older unread pushes for the same `ApprovalID`)

### 5.4 Subscription Store, SSRF Allowlist & iOS PWA Rules

- **Persistence:** `$XDG_STATE_HOME/flightdeck/webpush-subs.json` (`0600`), guarded by `syscall.Flock` on a sibling `.lock` file (matching `RFC-001` `port-leases.json` pattern).
- **Strict SSRF Allowlist:** Push endpoints MUST use `https://` and match a verified vendor push host:
  - `*.push.apple.com`
  - `fcm.googleapis.com`
  - `*.push.services.mozilla.com`
  - `*.notify.windows.com`
  Any other scheme, private/loopback IP, or unrecognised host is rejected with `400 Bad Request` on `POST /api/v1/push/subscribe` and refused prior to outbound `http.Client` dispatch.
- **Auto-Pruning:** Push endpoints returning `404 Not Found` or `410 Gone` are automatically removed from `webpush-subs.json` under `Flock`.
- **iOS Safari Standalone PWA & Gesture Rule:** iOS requires the web app to be installed to the Home Screen (`display: standalone` in `manifest.webmanifest`) and `Notification.requestPermission()` + `pushManager.subscribe()` to be invoked synchronously inside a **frame-1 user-gesture** (`click`/`tap` handler) with no preceding `await` before `requestPermission()`. The frontend UI enforces this strictly on the "Enable Notifications" button.

---

## 6. Configuration Keys (`internal/flightdeck/config.go`)

All six web console tuneables MUST be registered in `internal/flightdeck/config.go` using the existing `Resolve*Config` helpers (`CLI flag → FLIGHTDECK_* env → per-repo .flightdeck.env → documented default`):

| Config Key | `FLIGHTDECK_*` Env Var | CLI Flag | Type | Default | Purpose |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `web_listen_addr` | `FLIGHTDECK_WEB_LISTEN_ADDR` | `--listen` | `string` | `127.0.0.1:19501` | Loopback bind address for `flightdeck web serve`. |
| `web_poll_interval` | `FLIGHTDECK_WEB_POLL_INTERVAL` | `--poll-interval` | `time.Duration` | `2s` | Fleet & approval polling cadence. |
| `web_approval_grace` | `FLIGHTDECK_WEB_APPROVAL_GRACE` | `--approval-grace` | `time.Duration` | `1500ms` | Anti-flap grace window before emitting `approval.opened` and Web Push. |
| `web_push_ttl` | `FLIGHTDECK_WEB_PUSH_TTL` | `--push-ttl` | `time.Duration` | `3600s` | HTTP `TTL` header (seconds) for Web Push messages. |
| `web_sse_keepalive` | `FLIGHTDECK_WEB_SSE_KEEPALIVE` | `--sse-keepalive` | `time.Duration` | `15s` | Interval between SSE `: keepalive` comments on `/api/v1/events`. |
| `web_auth_require_webauthn` | `FLIGHTDECK_WEB_AUTH_REQUIRE_WEBAUTHN` | `--require-webauthn` | `bool` | `false` | Opt-in Face ID / Touch ID WebAuthn gating (`PR-W3A`). |

---

## 7. Independent Daemon Deployment (`launchd` & `systemd --user`)

### 7.1 CLI Subcommands (`flightdeck web`)

- `flightdeck web serve`: Runs the HTTP/SSE server, dual-channel approval engine, and Web Push dispatcher in the foreground (suitable for service managers).
- `flightdeck web install`: Writes the OS service unit, loads/enables it, verifies `tailscale serve --bg http://127.0.0.1:19501` (or prints exact command if Tailscale is not yet configured), and initialises VAPID keys.
- `flightdeck web uninstall`: Stops and removes the OS service unit without deleting VAPID/subscription state unless `--purge` is passed.
- `flightdeck web status`: Prints service health, listen address, Tailscale Serve URL, Funnel status (`OFF` required), active SSE clients, and registered push subscriptions.

### 7.2 Service Unit Specifications

- **macOS (`launchd`):**
  - Path: `~/Library/LaunchAgents/dev.flightdeck.web.plist`
  - `Label`: `dev.flightdeck.web`
  - `ProgramArguments`: `["<resolved-abs-flightdeck-bin>", "web", "serve"]`
  - `RunAtLoad`: `true`, `KeepAlive`: `true`
  - `StandardOutPath` / `StandardErrorPath`: `$XDG_STATE_HOME/flightdeck/web.log`
- **Linux / `hobby-pi` (`systemd --user`):**
  - Path: `~/.config/systemd/user/flightdeck-web.service`
  - `ExecStart=<resolved-abs-flightdeck-bin> web serve`
  - `Restart=always`, `RestartSec=3`
  - `WantedBy=default.target`
  - `flightdeck web install` checks `loginctl show-user $USER -p Linger` and advises `sudo loginctl enable-linger $USER` so the service survives SSH logout.
- **`flightdeck doctor` Integration:** Verifies `flightdeck web` service status (if installed), loopback-only binding, and **asserts Tailscale Funnel is OFF**.

---

## 8. Addendum — Stretch Goal `PR-W3A`: Opt-In Face ID / Touch ID Zero-CBOR WebAuthn

When `FLIGHTDECK_WEB_AUTH_REQUIRE_WEBAUTHN=true` (`--require-webauthn`), mutating approval/chat actions (or session establishment) require a hardware-backed WebAuthn assertion (Face ID, Touch ID, or platform passkey) without introducing any CBOR parser into `go.mod`.

### 8.1 Zero-CBOR Registration Trick (`getPublicKey()`)

Standard WebAuthn registration returns `attestationObject` encoded in CBOR, which normally requires a CBOR library to extract the COSE public key. Modern browsers (`AuthenticatorAttestationResponse.getPublicKey()`, baseline across Safari 15+, Chrome 93+, Firefox 119+) expose the **ES256 (P-256) public key directly as SubjectPublicKeyInfo (SPKI) ASN.1 DER bytes**:

1. Client calls `navigator.credentials.create({ publicKey: { pubKeyCredParams: [{ type: "public-key", alg: -7 }], ... } })`.
2. Client reads `cred.response.getPublicKey()` (SPKI DER) and `cred.response.getPublicKeyAlgorithm()` (must be `-7` ES256) and sends them with `credentialID` and `clientDataJSON` to `POST /api/v1/webauthn/register/finish`.
3. Go server parses the SPKI DER natively with `crypto/x509.ParsePKIXPublicKey(spkiBytes)` and asserts `*ecdsa.PublicKey` on `elliptic.P256()`. **Zero CBOR parsing required.**
4. Credential record (`CredentialID`, `SPKI`, `SignCount`, `CreatedAt`, `Label`) is stored in `$XDG_STATE_HOME/flightdeck/webauthn-creds.json` (`0600`) under `Flock`.

### 8.2 Assertion Verification (Pure Go `1.24` Stdlib)

On `POST /api/v1/webauthn/login/finish` (or step-up header):
1. **Challenge & Origin (`clientDataJSON`):** Unmarshal JSON; verify `type == "webauthn.get"`, `challenge` matches single-use 32-byte `crypto/rand` server challenge (expiring after 2 minutes), and `origin` matches the allowlisted `https://<host>.<tailnet>.ts.net` (or `http://127.0.0.1:19501`).
2. **`authenticatorData` Binary Layout (>= 37 bytes):**
   - Bytes `[0:32]`: `rpIdHash` == `sha256(rpID)`.
   - Byte `32`: `flags` — verify User Present (`0x01`) **and** User Verified (`0x04`) bits are set (ensuring Face ID / Touch ID biometric or device PIN verification occurred).
   - Bytes `[33:37]`: `signCount` (`uint32` big-endian) — if non-zero, must strictly exceed stored `SignCount` (detecting cloned authenticators).
3. **Signature Verification:**
   - Compute `clientDataHash = sha256(rawClientDataJSON)`.
   - Compute `signedData = rawAuthenticatorData || clientDataHash`.
   - Compute `digest = sha256(signedData)`.
   - Verify `ecdsa.VerifyASN1(pubKey, digest[:], signature)` (WebAuthn ES256 assertions are already ASN.1 DER encoded).
4. **Session / Step-Up:** Issue an `HttpOnly; Secure; SameSite=Strict` HMAC-signed cookie (keyed from `$XDG_STATE_HOME/flightdeck/grant.key` or dedicated web session secret) or short-lived step-up token gating mutating `/api/v1/` routes when `web_auth_require_webauthn` is `true`.

---

## 9. Phased Delivery Plan

All implementation PRs follow FlightDeck's strict non-overlapping file ownership per wave, `workspace: "share"` isolation, and `go vet ./... && go test -race -count=1 ./...` verification:

| Phase / Wave | PR | Owned Files (Scope) | Deliverables | Depends On |
| :--- | :--- | :--- | :--- | :--- |
| **Phase 0** | **RFC-002** | `docs/rfcs/RFC-002-tailscale-web-console.md` | Architecture specification, PTY mapping table, API/crypto/config contracts, phased plan. | — |
| **Wave 1** | **`PR-W1A`** | `internal/flightdeck/config.go`, `config_test.go`, `internal/webpush/*` | 6 `web_*` config keys; pure-stdlib VAPID ES256 (`webpush-vapid.json`), RFC 8291 + RFC 8188 `aes128gcm` (verified against RFC 8291 Appendix A), `Flock` `webpush-subs.json`, SSRF host allowlist, Declarative Web Push `"web_push": 8030`. | Phase 0 |
| **Wave 1** | **`PR-W1B`** | `internal/web/server.go`, `middleware.go`, `approvals.go`, `pty_map.go`, `sse.go`, `*_test.go` | Loopback HTTP server, `Host`/`Origin`/CSP/CSRF middleware, `Tailscale-User-Login` seam, `PushSender` interface, dual-channel approval engine (anti-flap `1500ms`, deterministic `ApprovalID`, `409` optimistic lock + `head_sha`), SSE hub (`15s` keepalive). | Phase 0 |
| **Wave 2** | **`PR-W2A`** | `internal/web/docs.go`, `chat.go`, `internal/web/static/*`, `embed.go`, `*_test.go` | Read-only docs/contracts/verdicts browser (`EvalSymlinks`, `<= 512 KB`, P0.2 redaction, `rex cp`), `MsgID`-idempotent CoS/PM chat bridge, vanilla HTML/CSS/ES-module PWA + Service Worker + `manifest.webmanifest` (frame-1 iOS push gesture). | `PR-W1A`, `PR-W1B` |
| **Wave 2** | **`PR-W2B`** | `cmd/flightdeck/web_cmd.go`, `cmd/flightdeck/main.go`, `internal/flightdeck/web_service.go`, `doctor.go`, `*_test.go` | `flightdeck web serve\|install\|uninstall\|status`, `launchd` plist & `systemd --user` unit generation, `flightdeck doctor` Tailscale Funnel=OFF verification. | `PR-W1A`, `PR-W1B` |
| **Wave 3** *(Stretch)* | **`PR-W3A`** | `internal/web/webauthn.go`, `webauthn_test.go`, `internal/web/static/webauthn.js` | Opt-in Face ID / Touch ID zero-CBOR WebAuthn (`getPublicKey()` SPKI DER, `ecdsa.VerifyASN1`, `webauthn-creds.json` `0600`, step-up/session cookie gating when `web_auth_require_webauthn=true`). | `PR-W2A`, `PR-W2B` |
