# Architectural Principles

This document defines the immutable engineering principles governing `gofastercloud/bordersquirrel` (`bsq`). Under the `software-architect` Acorn cartridge (`internal/acorn/cartridges/architect/acorn.json:11-14`), this file is a locked architectural baseline.

## 1. Pure Go 1.24 Stdlib and Zero External Dependencies
- **Principle:** The `bsq` binary compiles with `CGO_ENABLED=0` using only the Go 1.24 standard library (`go.mod:1-3`). Zero third-party Go modules, zero Node.js toolchains, and zero runtime C libraries are permitted.
- **Rationale:** Eliminates supply-chain dependency bloat, guarantees deterministic cross-compilation to `linux/arm64` (`hobby-pi`) and `darwin/arm64`, and keeps binary builds fast and auditable.

## 2. OSS Local and Fleet Parity
- **Principle:** All local workstation, `hobby-pi`, and Tailscale-connected Rex fleet workflows remain first-class, complete, and unrestricted.
- **Rationale:** Every coordination, verification, and mobile-approval capability must operate cleanly over loopback, local Unix sockets, SSH/Rex RPC, or a private tailnet without requiring external control planes.

## 3. Two-Tier Swarm and Blind Critics
- **Principle:** Orchestration follows a strict two-tier management hierarchy (Chief of Staff → CTO → ephemeral Builders), paired with zero-context Blind Critics (`internal/gate/critic.go:30-45`) and a serialised bisecting Merge Queue (`internal/gate/mq.go:24-35`).
- **Rationale:** Separating synthesis (Builder) from verification (Blind Critic) prevents context rot and self-grading bias, while bounded worktree PRs keep reviews deterministic.

## 4. Mechanical Borders and Fail-Closed Grants
- **Principle:** Role boundaries and file ownership are enforced mechanically in-process via HMAC-SHA256 signed `WorktreeGrant` manifests (`internal/policy/grant.go:41-55`) and `EvaluatePolicy` (`internal/policy/policy.go:34-60`), rather than relying on prompt compliance alone.
- **Rationale:** When a grant is missing, expired, tampered with, or outside owned globs, `PreToolUse` evaluation fails closed.

## 5. Crash-Durable Append-Only State and Deterministic Teardown
- **Principle:** Run state is persisted to an append-only, `flock`-serialised JSONL Run Ledger (`internal/ledger/store.go:18-35`) with torn-line repair and materialised snapshots. Ephemeral worktree processes receive contiguous TCP port leases (`internal/session/ports.go:27-37`) and are reaped deterministically by process group (`PGID`) on teardown (`internal/session/reaper_unix.go:28-45`).
- **Rationale:** Agent crashes or host restarts must never leave orphaned listeners, corrupt state, or lost approval decisions.

## 6. Zero-Node Vanilla PWA and Loopback-Hardened Control Plane
- **Principle:** The mobile and desktop web console (`internal/web/static/`) uses embedded vanilla HTML, CSS, and ES modules with zero build steps, served by a loopback-first HTTP server (`internal/web/server.go:18-32`) hardened against DNS rebinding, CSRF, and path traversal, with WebAuthn ES256 step-up (`internal/web/webauthn.go:27-44`) and RFC 8030 Declarative Web Push (`internal/webpush/sender.go:22-50`).
- **Rationale:** Operators can approve escalations and inspect sessions securely from a phone over Tailscale without installing client-side bundlers or exposing unauthenticated wildcard listeners.

## 7. Zero-Pollution Acorn Cartridges and Monotonic Standards
- **Principle:** Domain-specific personas, skills, critic rubrics, and Layer-1 verifiers are embedded inside the `bsq` binary via `embed.FS` (`internal/acorn/embed.go:8-18`) and resolved monotonically (`org -> user -> builtin` for Acorns in `internal/acorn/loader.go:31-34`; `org -> repo -> user -> builtin` for coding/publishing standards in `internal/standards/loader.go:25-33`).
- **Rationale:** Repositories stay free of copied boilerplate until explicitly opted in, while organisation-wide guardrails cannot be weakened by downstream overrides.
