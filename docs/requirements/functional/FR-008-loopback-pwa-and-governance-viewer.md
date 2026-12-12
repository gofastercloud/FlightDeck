---
id: FR-008
title: Loopback-Hardened Mobile PWA, WebAuthn Step-Up Approvals, and Governance Viewer
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - web
  - pwa
  - webauthn
  - governance-viewer
links:
  - architecture/adrs/ADR-005-loopback-hardened-pwa-and-webauthn-approvals.md
  - architecture/views/security-trust-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/web/server.go:17-49"
  - "internal/web/approvals.go:21-56"
  - "internal/web/approval_summary.go:18-80"
  - "internal/web/kanban.go:18-58"
  - "internal/web/webauthn.go:27-44"
  - "internal/web/browse.go:507-530"
  - "internal/webpush/sender.go:19-50"
  - "internal/bsq/daemon.go:35-60"
  - "PR #189"
  - "PR #192"
  - "PR #221"
  - "PR #357"
  - "PR #363"
  - "PR #364"
---

# FR-008: Loopback-Hardened Mobile PWA, WebAuthn Step-Up Approvals, and Governance Viewer

## Requirement Statement

BorderSquirrel MUST provide a zero-Node embedded mobile Progressive Web App (`bsq web`, managed via unified `launchd`/`systemd` units) bound to loopback by default, supporting live SSE fleet streaming, a centralised 6-column Kanban project board, intent-first WebAuthn ES256 (`residentKey: preferred`) step-up human approvals, RFC 8030 Declarative Web Push notifications, and a bounded read-only viewer for per-repo governance and architecture documents.

## Functional Capabilities

1. **Loopback-Hardened HTTP/SSE Console & Unified Daemon (`internal/web/server.go:17-49`, `internal/bsq/daemon.go:35-60`):**
   - `bsq web` binds `127.0.0.1:19501` by default (failing closed with `ErrNonLoopbackBind` on accidental wildcard binds), streams real-time fleet/approval/event updates over Server-Sent Events (`15s` keepalive), and installs cleanly as a `launchd` or `systemd --user` service.
2. **Centralised 6-Column Kanban Project Board (`internal/web/kanban.go:18-58`):**
   - Aggregates active sessions, version parity, queued issues, in-flight PRs, QA/Critic state, merged PRs, and released tags into six responsive columns (`current_version`, `queued`, `in_flight`, `in_qa`, `merged`, `released`).
3. **Intent-First Durable Approvals & WebAuthn ES256 Step-Up (`internal/web/approvals.go:21-56`, `internal/web/approval_summary.go:18-80`, `internal/web/webauthn.go:27-44`, `internal/web/webauthn.go:295`, `internal/webpush/sender.go:19-50`):**
   - Approvals from OSC 7501 blocks (`ChannelRexOSC`), durable IPC (`ChannelIPC`), and swarm escalations (`ChannelEscalation`) are enriched with intent-first plain-English summaries (`PopulateApprovalIntent`), persist in the Run Ledger, notify operators via RFC 8030 Web Push (VAPID + AES-128-GCM ECE with metadata-only payloads), and resolve idempotently (`409 Conflict` on concurrent resolution).
   - Sensitive approval mutations require single-use ES256 WebAuthn step-up assertions (`UP | UV`, `ResidentKey: "preferred"`, `60s` challenge TTL).
4. **Read-Only Governance & Mermaid Document Viewer (`internal/web/browse.go:20-54`, `internal/web/browse.go:507-530`):**
   - `GovernanceProvider` discovers per-repo FR, NFR, ADR, and SDR documents across active fleet sessions or static repo roots and renders them read-only alongside Mermaid architecture diagrams, enforcing `MaxDocBytes = 512 KiB` and canonical symlink containment (`ErrDocForbidden`).

## Acceptance Criteria

- `bsq web` rejects non-loopback bind addresses unless explicitly configured and enforces Host/Origin checks against DNS rebinding and CSRF.
- Concurrent approval resolutions return HTTP `409 Conflict` without double-applying mutations.
- The governance viewer exposes only canonicalised in-repo governance/architecture documents and never allows writes or path traversal outside repo roots.
