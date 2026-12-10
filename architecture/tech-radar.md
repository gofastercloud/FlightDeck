# Technology Radar

This technology radar records the approved, trialled, and prohibited technologies for `gofastercloud/bordersquirrel` (`bsq`). Under `internal/acorn/cartridges/software-architect/acorn.json:11-14`, this file is a locked architectural baseline.

## Adopt (Production Core)

| Technology | Surface | Rationale & Code Anchor |
| :--- | :--- | :--- |
| **Go 1.24 Stdlib (`CGO_ENABLED=0`)** | Entire `bsq` binary | Zero external dependencies, static cross-compilation for `darwin/arm64` and `linux/arm64` (`go.mod:1-3`). |
| **Embedded `embed.FS` Assets** | Acorn cartridges & PWA static UI | Single-binary distribution with zero runtime asset drift (`internal/acorn/embed.go:8-18`, `internal/web/static/`). |
| **Append-Only JSONL + `flock(2)`** | Run Ledger & Fleet Board | Crash-durable persistence with torn-line repair and snapshot compaction (`internal/ledger/store.go:18-35`, `internal/bsq/fleet_board.go:27-37`). |
| **HMAC-SHA256 `WorktreeGrant`** | `PreToolUse` mechanical enforcement | In-process cryptographic role and glob verification across `agy` and `claude` (`internal/bsq/grant.go:41-55`). |
| **WebAuthn (ES256 P-256) + HMAC Session** | PWA step-up approvals | Pure-stdlib P-256 signature verification for Touch ID / Face ID approvals (`internal/web/webauthn.go:4-44`). |
| **RFC 8030 / 8291 Declarative Web Push** | Mobile approval alerts | Zero-dep VAPID + AES-128-GCM push delivery for Safari 18.4+ and Chromium (`internal/webpush/sender.go:20-50`). |
| **ACP v1 (JSON-RPC 2.0 over stdio)** | Headless agent backend | Typed permission bridge wired to `EvaluatePolicy` (`internal/acp/client.go:1-50`). |
| **Tailscale Serve Identity Headers** | Remote mobile access | Zero-port-forwarding private tailnet auth via `Tailscale-User-Login` (`internal/web/middleware.go:26-47`). |
| **Rex Terminal Multiplexer + Linux PTY** | Session runtime | Dual runtime driver supporting local/remote Rex and headless Linux PTY (`internal/runtime/driver.go:11-50`). |

## Trial (Selective / Evolving)

| Technology | Surface | Scope & Guardrails |
| :--- | :--- | :--- |
| **Zero-Node Mermaid Client Viewer** | PWA architecture & doc browser | Client-side Mermaid rendering for `architecture/diagrams/*.mmd` and `security/dfd/*.mmd` without Node build steps. |
| **Optional `mmdc` CLI** | Local Acorn verification | Marked `required: false` in `internal/acorn/cartridges/software-architect/acorn.json:41-47`; Layer-1 Go verifier remains self-sufficient. |
| **Blinkt! GPIO LED Telemetry** | `hobby-pi` headless status | Hardware status strip driven by `internal/dash/blinkt.go` on Raspberry Pi nodes. |

## Hold (Explicitly Rejected)

| Technology | Reason for Rejection |
| :--- | :--- |
| **Third-party Go modules (`go.mod` deps)** | Violates zero-dependency supply-chain and static-build guarantees (`go.mod:1-3`). |
| **Node.js / npm / Vite / React bundlers** | Violates zero-Node vanilla PWA and `embed.FS` single-binary distribution. |
| **SQLite / CGO drivers** | Breaks `CGO_ENABLED=0` cross-compilation and introduces C library coupling. |
| **External message brokers (Redis / NATS)** | Unnecessary operational weight for local workstation and `hobby-pi` fleet footprints. |
| **Prompt-only agent guardrails** | Insufficient without mechanical `PreToolUse` grant enforcement (`internal/bsq/policy.go:34-60`). |
