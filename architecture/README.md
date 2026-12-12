# BorderSquirrel (`bsq`) Software Architecture

This directory contains the code-grounded, OSS-only software architecture for `gofastercloud/bordersquirrel`, authored using the built-in `--acorn software-architect` cartridge (`internal/acorn/cartridges/architect/acorn.json:1-49`) across **C4 Model**, **TOGAF Viewpoints & NFRs**, **SABSA Trust Boundaries**, and **MADR Decision Records**.

> **OSS Local & Fleet Principle:** All local workstation, `hobby-pi` ARM64, and Tailscale OSS workflows are first-class, complete, and unrestricted.

## Architecture Index

### Core Baselines (Locked)
- [principles.md](principles.md) — Seven immutable OSS engineering principles (pure Go 1.24 stdlib `CGO_ENABLED=0`, mechanical fail-closed grants, zero-context Critics, crash-durable ledger, zero-Node PWA, embedded Acorns).
- [tech-radar.md](tech-radar.md) — Adopt / Trial / Hold technology radar grounded in `go.mod:1-3` and core runtime packages.

### C4 & Runtime Mermaid Diagrams (`architecture/diagrams/`)
1. [c4-system-context.mmd](diagrams/c4-system-context.mmd) — **C4 Level 1 (System Context):** Operator CLI, Tailscale Serve + Mobile PWA, Rex Fleet (`darwin/arm64` & `hobby-pi`), coding backends (`agy`/`claude`), GitHub API, and RFC 8030 Web Push relay.
2. [c4-containers.mmd](diagrams/c4-containers.mmd) — **C4 Level 2 (Containers):** `bsq` 14-command CLI (`internal/cli`), `bsq web` server & unified `launchd`/`systemd` daemon (`internal/web`, `internal/bsq`), Session & Lifecycle driver (`internal/session`), Dash/Watchdog (`internal/dash`), Acorn 6-primitive verifier (`internal/acorn`), 4-tier Standards (`internal/standards`), Policy & SemVer Gate (`internal/policy`, `internal/semver`), Run Ledger (`internal/ledger`), and Fleet Board (`internal/fleet`).
3. [c4-components-factory.mmd](diagrams/c4-components-factory.mmd) — **C4 Level 3 (Factory Components):** CoS → CTO → `workspace: share` Builder → `PreToolUse` Grant & SemVer Gate → Zero-Context Blind Critic → Bisecting Merge Queue → GitHub PR landing (`bsq review land`).
4. [runtime-approval-sequence.mmd](diagrams/runtime-approval-sequence.mmd) — **Runtime Sequence:** Agent escalation / OSC 7501 block → Run Ledger → Intent-first summary + SSE + Web Push → PWA Face ID WebAuthn ES256 (`residentKey: preferred`) step-up → idempotent resolution.

### TOGAF & SABSA Viewpoints (`architecture/views/`)
- [application-view.md](views/application-view.md) — TOGAF Business/Domain, Application, and Data viewpoints with package map, exact `file:line` anchors, concurrency/compaction rules, and failure boundaries.
- [security-trust-view.md](views/security-trust-view.md) — SABSA trust attributes, explicit trust boundaries (`TB-1`..`TB-4`), credential isolation, and cross-references to [security/README.md](../security/README.md).
- [operations-nfrs-view.md](views/operations-nfrs-view.md) — TOGAF Technology/Deployment topology, measurable NFRs, watchdog circuit-breaking, `PGID` reaping, ARM64 `hobby-pi` bounds, and recovery procedures.

### Architecture Decision Records (`architecture/adrs/`)
- [ADR-001: Pure Go 1.24 Stdlib and Zero External Dependencies](adrs/ADR-001-pure-go-stdlib-zero-deps.md)
- [ADR-002: Two-Tier Swarm Hierarchy and Zero-Context Blind Critics](adrs/ADR-002-two-tier-swarm-and-blind-critics.md)
- [ADR-003: Mechanical Worktree Grants and Crash-Durable Run Ledger](adrs/ADR-003-mechanical-worktree-grants-and-ledger.md)
- [ADR-004: Embedded Acorn Cartridges and 4-Tier Monotonic Standards](adrs/ADR-004-embedded-acorn-cartridges-and-tiered-standards.md)
- [ADR-005: Loopback-Hardened PWA and WebAuthn Step-Up Approvals](adrs/ADR-005-loopback-hardened-pwa-and-webauthn-approvals.md)

### Canonical Per-Repo Governance Records (`docs/`)
Backfilled under `bsq backfill --acorn software-architect` (`status: proposed` until human/CTO sign-off):
- **Functional Requirements (`docs/requirements/functional/`):** `FR-001` through `FR-008` (two-tier swarm & codified team rosters, mechanical grants & SemVer guard, Blind Critic & bisecting MQ + post-merge cleanup, Acorn 6-primitive verifier & backfill, event-driven Fleet Board & post-rollout resume, guided `bsq gh setup` & ETag-cached REST client, `bsq down` teardown, loopback PWA with 6-column Kanban board, intent-first approvals & governance viewer).
- **Architectural Non-Functional Requirements (`docs/requirements/non-functional/`):** `NFR-001` through `NFR-006` (pure Go stdlib static binary, crash-durable ledger & `<4k`-token recovery briefing, GitHub API quota/ETag caching, stall detection & orphan reaping, explicit `EPERM`/`EACCES` error surfacing, bounded I/O & canonical path containment).
- **Canonical MADR Decision Records (`docs/decisions/adr/`):** `ADR-0001` through `ADR-0006`.

## Verification

Run the Layer-1 deterministic verifier against this repository:

```sh
go run ./cmd/bsq acorn check software-architect .
```
