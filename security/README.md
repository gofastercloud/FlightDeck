# BorderSquirrel Threat Model

This directory contains the code-grounded threat model for `gofastercloud/bordersquirrel`, produced using the `--acorn threat-model` cartridge across **STRIDE**, **OWASP Agentic Top 10 2026 (`ASI01`–`ASI10`)**, **CSA MAESTRO**, **MITRE ATT&CK**, and **MITRE ATLAS**.

> **OSS Local & Fleet Principle:** All local, `hobby-pi`, and Tailscale OSS workflows remain first-class, complete, and unrestricted. Hosted control-plane boundaries (`X-BSQ-Principal`, `0600` tmpfs secret mounts, `--runtime headless`, `--backend acp`, `--org-pack`) are modelled architecturally against public `gofastercloud/bordersquirrel` anchors without exposing proprietary control-plane source or secrets.

## Artefacts

### Data Flow Diagrams (`security/dfd/`)
1. [01-system-context.mmd](dfd/01-system-context.mmd) — Full BorderSquirrel system context: Operator CLI, Tailscale PWA, local/hosted control plane, isolated agent worktrees, GitHub API, AI providers, and Web Push.
2. [02-pwa-auth-push.mmd](dfd/02-pwa-auth-push.mmd) — Local/Tailscale PWA, `HardeningMiddleware`, `AuthMiddleware`, `WebAuthnGate` step-up, `ApprovalEngine`, `DocBackend` file browse, and `webpush.Sender`.
3. [03-agent-headless-governance.mmd](dfd/03-agent-headless-governance.mmd) — Headless ACP + Linux PTY runtime, `WorktreeGrant` (`PreToolUse` hooks), `RunCritic` + Merge Queue, `OrgPack`, and hosted `0600` tmpfs secret mounts.

### Sharded Threat Specifications (`security/threats/`)
- [01-agent-orchestration-acp.yaml](threats/01-agent-orchestration-acp.yaml) — ACP JSON-RPC, PTY runtime, Run Ledger, and Fleet Board (`TM-ACP-001` to `TM-ACP-005`).
- [02-grants-hooks-governance.yaml](threats/02-grants-hooks-governance.yaml) — `WorktreeGrant` HMAC signing, `EvaluatePolicy`, `PreToolUse` hooks, Critic, and Merge Queue (`TM-GOV-001` to `TM-GOV-004`).
- [03-pwa-webauthn-push.yaml](threats/03-pwa-webauthn-push.yaml) — Web Console hardening, WebAuthn step-up, Approvals, File Browse, and Web Push (`TM-WEB-001` to `TM-WEB-005`).
- [04-github-orgpack-remote.yaml](threats/04-github-orgpack-remote.yaml) — GitHub App auth, Org Policy Packs, and Remote Rex RPC (`TM-EXT-001` to `TM-EXT-003`).
- [05-hosted-control-plane-boundary.yaml](threats/05-hosted-control-plane-boundary.yaml) — Hosted `X-BSQ-Principal`, `0600` tmpfs secret mounts, and Tailscale Funnel exposure (`TM-HCP-001` to `TM-HCP-003`).

### Machine-Readable Output (`security/sarif/`)
- [threat-model.sarif.json](sarif/threat-model.sarif.json) — SARIF 2.1.0 report (`tool.driver.name: "bordersquirrel-threat-model"`) mapping all 20 findings to verified repository locations.

## Summary Risk Table

| ID | Title | Severity | OWASP Agentic | Primary Anchor | Residual Risk |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `TM-ACP-001` | Indirect Prompt Injection via Untrusted Repo Content | High | `ASI01` | `internal/acp/client.go:638-670` | Medium |
| `TM-ACP-002` | Multi-Location ACP Permission Bypass | High | `ASI02` | `internal/acp/client.go:700-718` | Low |
| `TM-ACP-003` | Headless PTY Env Inheritance & Escape Injection | High | `ASI05` | `internal/runtime/pty_linux.go:109-145` | Medium |
| `TM-ACP-004` | Runaway Agent Loops & Run Ledger Integrity | Medium | `ASI08` | `internal/ledger/store.go:113-189` | Low |
| `TM-ACP-005` | Fleet Board Context Poisoning & Spoofing | High | `ASI06`, `ASI07` | `internal/flightdeck/fleet_board.go:101-160` | Medium |
| `TM-GOV-001` | WorktreeGrant HMAC Key Exposure & Role Escalation | Critical | `ASI03` | `internal/flightdeck/grant.go:218-257` | Low |
| `TM-GOV-002` | Shell Lexer Bypass & Opaque Command Execution | High | `ASI05` | `internal/flightdeck/policy.go:244-260` | Medium |
| `TM-GOV-003` | Rogue Builder Autonomy & Critic Evasion | High | `ASI10` | `internal/flightdeck/critic.go:705-715` | Low |
| `TM-GOV-004` | Merge Queue TOCTOU Race on PR Head | High | `ASI02` | `internal/flightdeck/mq.go:866-896` | Low |
| `TM-WEB-001` | DNS Rebinding, Host Spoofing & CSRF | High | `ASI09` | `internal/web/middleware.go:187-223` | Low |
| `TM-WEB-002` | WebAuthn Step-Up Replay & Cloned Authenticator | High | `ASI09` | `internal/web/webauthn.go:424-538` | Low |
| `TM-WEB-003` | Deceptive Approval Excerpts & Terminal TOCTOU | High | `ASI09` | `internal/web/approvals.go:421-498` | Low |
| `TM-WEB-004` | File Browse Path Traversal & Credential Disclosure | High | `ASI02` | `internal/web/browse.go:63-147` | Low |
| `TM-WEB-005` | Web Push SSRF & Payload Secret Leakage | Medium | `ASI02` | `internal/webpush/sender.go:177-228` | Low |
| `TM-EXT-001` | Poisoned Org Policy Pack Skills & Symlinks | High | `ASI04` | `internal/flightdeck/org_pack.go:53-112` | Medium |
| `TM-EXT-002` | GitHub App Key Exposure & Over-Scoped Tokens | High | `ASI03` | `internal/flightdeck/gh_app.go:536-560` | Low |
| `TM-EXT-003` | Remote Rex RPC Command Injection | High | `ASI05` | `internal/flightdeck/rex_remote.go:564-578` | Medium |
| `TM-HCP-001` | Principal Header Spoofing (`X-BSQ-Principal`) | Critical | `ASI03` | `internal/web/auth.go:89-132` | Low |
| `TM-HCP-002` | Hosted `0600` Tmpfs Secret Symlink Race | High | `ASI03` | `internal/flightdeck/secrets.go:201-240` | Low |
| `TM-HCP-003` | Public Tailscale Funnel with Local Noop Auth | Critical | `ASI10` | `internal/flightdeck/doctor.go:1069-1142` | Low |

## Framework Coverage

- **STRIDE:** All 6 categories (Spoofing, Tampering, Repudiation, Information Disclosure, Denial of Service, Elevation of Privilege) are analysed across the 5 threat shards.
- **OWASP Agentic Top 10 2026 (`ASI01`–`ASI10`):** All 10 categories (`ASI01` through `ASI10`) are explicitly mapped to code-grounded findings and mitigations.
- **CSA MAESTRO:** All 7 layers (Foundation Models, Data Operations, Agent Frameworks, Deployment & Infrastructure, Evaluation & Observability, Security & Compliance, Agent Ecosystem) are covered.
- **Verification:** Run `bsq acorn check threat-model .` to validate SARIF 2.1.0 structure, MITRE ATT&CK / ATLAS technique IDs, and every `file:line` anchor.
