---
id: SDR-0004
title: Loopback-First Web Console, WebAuthn Step-Up, and Trusted-Proxy Boundaries
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - web-console
  - webauthn
  - tailscale
links:
  - NFR-104
  - security/threats/03-pwa-webauthn-push.yaml
  - security/threats/05-reverse-proxy-secret-boundary.yaml
risk_level: critical
threats:
  - "STRIDE: Spoofing, Tampering, Elevation of Privilege, Information Disclosure"
  - "OWASP Agentic: ASI03, ASI09, ASI10"
  - "MITRE ATT&CK: T1190, T1557, T1556, T1078, T1133"
  - "MITRE ATLAS: AML.T0051.000"
controls:
  - "HardeningMiddleware Host/Origin allowlists, JSON-only mutations, and strict CSP/X-Frame-Options headers"
  - "WebAuthn P-256 step-up with single-use nonce, action/headSHA challenge binding, and sign_count monotonicity"
  - "SanitiseExcerpt ANSI/secret stripping and live StateSeq/HeadSHA conflict checks on approval resolution"
  - "Loopback-only binding for X-BSQ-Principal / TailscaleWhoIsAuth and CheckTailscaleFunnel hard doctor fail"
review_by: 2027-06-11
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/web/middleware.go:80-148"
  - "internal/web/middleware.go:163-221"
  - "internal/web/webauthn.go:352-502"
  - "internal/web/approvals.go:438-473"
  - "internal/web/approvals.go:807-817"
  - "internal/web/auth.go:16-132"
  - "internal/session/doctor.go:767-809"
---

# SDR-0004: Loopback-First Web Console, WebAuthn Step-Up, and Trusted-Proxy Boundaries

## Context

The BorderSquirrel Web Console and PWA allow operators to inspect agent sessions, review governance documents, and resolve high-risk approval prompts from local loopback or a private Tailscale tailnet. Exposing an unauthenticated local listener via public Tailscale Funnel, permitting cross-origin browser requests (DNS rebinding or CSRF), or allowing replayed step-up assertions would let an attacker approve destructive commands or spoof operator identity.

## Decision

Enforce layered transport, browser, and cryptographic authentication boundaries on the Web Console:

1. **HTTP hardening:** `HardeningMiddleware` (`internal/web/middleware.go:80-148`, `internal/web/middleware.go:163-198`) enforces strict `Host` and `Origin` allowlists, requires `application/json` on mutating HTTP methods, and sets `Content-Security-Policy: default-src 'self'`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, and `Referrer-Policy: no-referrer`.
2. **Cryptographic WebAuthn step-up:** `WebAuthnGate.VerifyAssertion` (`internal/web/webauthn.go:352-502`) atomically consumes a single-use nonce before cryptographic validation, binds the challenge to `(nonce, approvalID, action, headSHA)`, verifies origin, RP ID hash, and P-256 ECDSA signature, and rejects `sign_count` regressions under an exclusive file lock.
3. **Approval integrity:** `SanitiseExcerpt` (`internal/web/approvals.go:807-817`) strips ANSI escape sequences and redacts secrets before rendering, while `ApprovalEngine.Resolve` (`internal/web/approvals.go:438-473`) re-verifies live Rex `StateSeq` and `HeadSHA` to prevent terminal TOCTOU.
4. **Trusted-proxy identity and Funnel guard:** `AuthMiddleware` and `TailscaleWhoIsAuth` (`internal/web/auth.go:16-132`, `internal/web/middleware.go:204-221`) assume loopback-only binding behind a trusted local Tailscale Serve or reverse-proxy ingress, and `CheckTailscaleFunnel` (`internal/session/doctor.go:767-809`) emits a hard `CheckFail` whenever a public Funnel targets the web port with authentication disabled.

## Consequences

- **Positive:** Preserves zero-friction local loopback OSS ergonomics while blocking DNS rebinding, CSRF, step-up replay, header spoofing, and accidental public internet exposure (`TM-WEB-001`..`TM-WEB-003`, `TM-HCP-001`, `TM-HCP-003`).
- **Trade-offs:** External reverse-proxy deployments must bind `bsq web` strictly to `127.0.0.1` and terminate OIDC/JWT authentication at the ingress proxy.
- **Verification:** Covered by `internal/web` and `internal/bsq/doctor_test.go` test suites, and tracked under `NFR-104`.
