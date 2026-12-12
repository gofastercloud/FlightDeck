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
  - "WebAuthn P-256 step-up with residentKey preferred, single-use nonce, action/headSHA challenge binding, sign_count monotonicity, and persisted --biometric daemon mode"
  - "SanitiseExcerpt ANSI/secret stripping, isExcludedRexOSCItem filtering, intent-first approval summaries, and live StateSeq/HeadSHA conflict checks"
  - "Loopback-only binding for X-BSQ-Principal / TailscaleWhoIsAuth and CheckTailscaleFunnel hard doctor fail"
review_by: 2027-06-11
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/web/middleware.go:80-148"
  - "internal/web/middleware.go:163-221"
  - "internal/web/webauthn.go:286-300"
  - "internal/web/webauthn.go:352-502"
  - "internal/web/approvals.go:345-380"
  - "internal/web/approvals.go:447-515"
  - "internal/web/approvals.go:807-825"
  - "internal/web/approval_summary.go:60-126"
  - "internal/rexosc/status.go:116-145"
  - "internal/cli/web_daemon.go:38-76"
  - "internal/web/auth.go:16-132"
  - "internal/session/doctor.go:730-775"
---

# SDR-0004: Loopback-First Web Console, WebAuthn Step-Up, and Trusted-Proxy Boundaries

## Context

The BorderSquirrel Web Console and PWA allow operators to inspect agent sessions, review governance documents, and resolve high-risk approval prompts from local loopback or a private Tailscale tailnet. Exposing an unauthenticated local listener via public Tailscale Funnel, permitting cross-origin browser requests (DNS rebinding or CSRF), or allowing replayed step-up assertions would let an attacker approve destructive commands or spoof operator identity.

## Decision

Enforce layered transport, browser, and cryptographic authentication boundaries on the Web Console:

1. **HTTP hardening:** `HardeningMiddleware` (`internal/web/middleware.go:80-148`, `internal/web/middleware.go:163-198`) enforces strict `Host` and `Origin` allowlists, requires `application/json` on mutating HTTP methods, and sets `Content-Security-Policy: default-src 'self'`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, and `Referrer-Policy: no-referrer`.
2. **Cryptographic WebAuthn step-up:** `WebAuthnGate.BeginRegistration` (`internal/web/webauthn.go:286-300`) sets `ResidentKey: "preferred"` for platform passkey discoverability, `VerifyAssertion` (`internal/web/webauthn.go:352-502`) atomically consumes a single-use nonce before cryptographic validation, binds the challenge to `(nonce, approvalID, action, headSHA)`, verifies origin, RP ID hash, and P-256 ECDSA signature, and rejects `sign_count` regressions under an exclusive file lock, while `WebDaemonSpec` (`internal/cli/web_daemon.go:38-76`) persists `--biometric` mode across daemon restarts.
3. **Approval integrity:** `SanitiseExcerpt` (`internal/web/approvals.go:807-825`) and `rexosc.SanitiseSingleLine` (`internal/rexosc/status.go:116-145`) strip ANSI/OSC sequences and redact secrets before rendering, `isExcludedRexOSCItem` (`internal/web/approvals.go:345-380`) filters non-actionable `rex_osc` false positives, `SummariseApproval` / `FormatPushNotification` (`internal/web/approval_summary.go:60-126`) render intent-first summaries without raw LLM dumps, and `ApprovalEngine.Resolve` (`internal/web/approvals.go:447-515`) re-verifies live Rex `StateSeq` and `HeadSHA` to prevent terminal TOCTOU.
4. **Trusted-proxy identity and Funnel guard:** `AuthMiddleware` and `TailscaleWhoIsAuth` (`internal/web/auth.go:16-132`, `internal/web/middleware.go:204-221`) assume loopback-only binding behind a trusted local Tailscale Serve or reverse-proxy ingress, and `CheckTailscaleFunnel` (`internal/session/doctor.go:730-775`) emits a hard `CheckFail` whenever a public Funnel targets the web port with authentication disabled.

## Consequences

- **Positive:** Preserves zero-friction local loopback OSS ergonomics while blocking DNS rebinding, CSRF, step-up replay, header spoofing, and accidental public internet exposure (`TM-WEB-001`..`TM-WEB-003`, `TM-HCP-001`, `TM-HCP-003`).
- **Trade-offs:** External reverse-proxy deployments must bind `bsq web` strictly to `127.0.0.1` and terminate OIDC/JWT authentication at the ingress proxy.
- **Verification:** Covered by `internal/web` and `internal/session/doctor_test.go` test suites, and tracked under `NFR-104`.
