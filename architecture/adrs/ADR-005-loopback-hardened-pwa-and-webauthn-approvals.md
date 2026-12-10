# ADR-005: Loopback-Hardened PWA and WebAuthn Step-Up Approvals

- **Status:** Accepted
- **Date:** 2026-12-11

## Context
Operators frequently step away from their desk while long-running agent swarms execute and need to inspect terminal state or approve high-risk escalations from a mobile phone. Exposing an unauthenticated web control plane on wildcard interfaces (`0.0.0.0`) creates severe remote code execution risk, while requiring a separate cloud relay compromises OSS local-first privacy.

## Decision
`bsq web` (`internal/web/server.go:17-49`) provides an embedded, zero-Node vanilla PWA hardened for loopback and private Tailscale Serve access:
- **Loopback-First Binding:** Defaults to `127.0.0.1:19501` (`DefaultListenAddr`) and refuses non-loopback binds with `ErrNonLoopbackBind` (`internal/web/server.go:32`) unless `AllowNonLoopback` is explicitly enabled.
- **Hardening & Identity:** `TailscaleHeaderIdentity` (`internal/web/middleware.go:29-47`) resolves `Tailscale-User-Login` over Tailscale Serve, falling back to `local` on loopback. Host/Origin checks block DNS rebinding and CSRF (`security/README.md:37`).
- **WebAuthn ES256 Step-Up (`internal/web/webauthn.go:27-44`):** Approval and destructive actions require P-256 (`WebAuthnAlgES256`) assertions verifying User Presence (`WebAuthnFlagUP`) and User Verification (`WebAuthnFlagUV`) with single-use bounded challenge TTLs (`DefaultStepUpChallengeTTL = 60s`).
- **Durable Push + SSE Sync (`internal/web/approvals.go:42-50`, `internal/webpush/sender.go:20-50`):** Pending approvals are persisted in the Run Ledger, streamed over SSE (`DefaultSSEKeepalive = 15s`), and dispatched via RFC 8030 Declarative Web Push with silent dismissal upon resolution.

## Consequences
- **Positive:** Zero-install mobile approval experience over private Tailscale HTTPS with hardware-backed Touch ID / Face ID verification and cryptographic audit trailers (`Principal.ApprovedByTrailer`, `internal/web/auth.go:40-50`).
- **Negative:** Requires HTTPS (provided automatically by Tailscale Serve) for WebAuthn and Push APIs on mobile browsers; local HTTP loopback works without TLS.
- **Failure Modes:** Misconfigured public exposure (e.g. Tailscale Funnel with local noop auth) is flagged as critical by `bsq doctor` (`security/README.md:47`).

## Alternatives Considered
- **Bearer-token-only REST API:** Rejected because static bearer tokens in browser storage are vulnerable to replay and lack biometric user-presence guarantees for destructive approvals.
- **Third-party hosted push/relay proxy:** Rejected to preserve strict OSS local-first operation and keep terminal/approval metadata off external relays.
