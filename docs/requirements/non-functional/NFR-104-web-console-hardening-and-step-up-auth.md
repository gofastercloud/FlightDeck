---
id: NFR-104
title: Web Console HTTP Hardening, WebAuthn Step-Up, and Funnel Exposure Guard
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - nfr
  - web-console
  - webauthn
links:
  - SDR-0004
  - security/threats/03-pwa-webauthn-push.yaml
  - security/threats/05-reverse-proxy-secret-boundary.yaml
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/web/middleware.go:187-246"
  - "internal/web/webauthn.go:424-538"
  - "internal/web/approvals.go:421-498"
  - "internal/web/auth.go:89-132"
  - "internal/session/doctor.go:767-809"
---

# NFR-104: Web Console HTTP Hardening, WebAuthn Step-Up, and Funnel Exposure Guard

## Requirement

The BorderSquirrel Web Console and PWA MUST enforce defence-in-depth across network ingress, browser origins, and high-risk action approvals:

1. **Browser and host hardening:** All requests MUST pass `HardeningMiddleware` (`internal/web/middleware.go:187-223`) enforcing `Host`/`Origin` allowlists, `application/json` on mutating endpoints, `Content-Security-Policy: default-src 'self'`, and `X-Frame-Options: DENY`.
2. **Replay-resistant step-up:** High-risk approvals requiring WebAuthn MUST consume a single-use nonce before cryptographic validation, bind the challenge to `(nonce, approvalID, action, headSHA)`, verify P-256 signatures, and reject `sign_count` regressions (`internal/web/webauthn.go:424-538`).
3. **Approval freshness and ingress safety:** Approval resolution MUST re-verify live Rex `StateSeq` and `HeadSHA` (`internal/web/approvals.go:421-498`), identity headers (`X-BSQ-Principal`, `Tailscale-User-Login`) MUST only be trusted behind loopback-bound ingress (`internal/web/auth.go:89-132`), and `bsq doctor` MUST emit a hard failure if a public Tailscale Funnel exposes an unauthenticated web port (`internal/session/doctor.go:767-809`).

## Verification Criteria

- `internal/web` tests verify Host/Origin/CSRF rejections, WebAuthn replay/clone detection, and TOCTOU `ErrConflict` handling; `doctor_test.go` verifies `CheckTailscaleFunnel` hard failure.
