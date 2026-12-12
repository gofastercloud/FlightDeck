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
  - "internal/web/middleware.go:163-221"
  - "internal/web/webauthn.go:286-300"
  - "internal/web/webauthn.go:396-502"
  - "internal/web/approvals.go:345-380"
  - "internal/web/approvals.go:447-515"
  - "internal/web/approval_summary.go:60-126"
  - "internal/rexosc/status.go:116-145"
  - "internal/cli/web_daemon.go:38-76"
  - "internal/web/auth.go:89-132"
  - "internal/session/doctor.go:730-775"
---

# NFR-104: Web Console HTTP Hardening, WebAuthn Step-Up, and Funnel Exposure Guard

## Requirement

The BorderSquirrel Web Console and PWA MUST enforce defence-in-depth across network ingress, browser origins, and high-risk action approvals:

1. **Browser and host hardening:** All requests MUST pass `HardeningMiddleware` (`internal/web/middleware.go:163-198`) enforcing `Host`/`Origin` allowlists, `application/json` on mutating endpoints, `Content-Security-Policy: default-src 'self'`, and `X-Frame-Options: DENY`.
2. **Replay-resistant step-up and mode persistence:** High-risk approvals requiring WebAuthn MUST request `ResidentKey: "preferred"` on registration (`internal/web/webauthn.go:286-300`), consume a single-use nonce before cryptographic validation, bind the challenge to `(nonce, approvalID, action, headSHA)`, verify P-256 signatures, and reject `sign_count` regressions (`internal/web/webauthn.go:396-502`), while `WebDaemonSpec` persists `--biometric` mode across daemon restarts (`internal/cli/web_daemon.go:38-76`).
3. **Approval freshness, intent summaries, and ingress safety:** Approval resolution MUST filter non-actionable `rex_osc` false positives (`internal/web/approvals.go:345-380`), render intent-first summaries without raw LLM dumps (`internal/web/approval_summary.go:60-126`, `internal/rexosc/status.go:116-145`), and re-verify live Rex `StateSeq` and `HeadSHA` (`internal/web/approvals.go:447-515`); identity headers (`X-BSQ-Principal`, `Tailscale-User-Login`) MUST only be trusted behind loopback-bound ingress (`internal/web/auth.go:89-132`), and `bsq doctor` MUST emit a hard failure if a public Tailscale Funnel exposes an unauthenticated web port (`internal/session/doctor.go:730-775`).

## Verification Criteria

- `internal/web` tests verify Host/Origin/CSRF rejections, WebAuthn replay/clone detection, and TOCTOU `ErrConflict` handling; `doctor_test.go` verifies `CheckTailscaleFunnel` hard failure.
