---
id: ADR-0003
title: Mechanical HMAC Worktree Grants and Crash-Durable JSONL Run Ledger
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - security
  - grants
  - ledger
  - durability
links:
  - FR-002
  - NFR-002
  - architecture/adrs/ADR-003-mechanical-worktree-grants-and-ledger.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/policy/grant.go:41-60"
  - "internal/policy/policy.go:34-60"
  - "internal/ledger/store.go:16-50"
  - "PR #189"
---

# ADR-0003: Mechanical HMAC Worktree Grants and Crash-Durable JSONL Run Ledger

## Context

Prompt-only instructions ("only edit files in `foo/`" or "never push to `main`") are soft guardrails that can be bypassed by prompt injection or model drift. Meanwhile, long-running multi-agent sessions need a crash-durable audit trail for approvals, cleanup actions, and reset recovery without requiring an external database daemon.

## Decision

1. **Host-Signed Mechanical Grants & SemVer Guard (`internal/policy/grant.go:41-60`, `internal/policy/policy.go:34-60`, `internal/policy/semver_guard.go:245-305`):** Bind every worktree to an HMAC-SHA256-signed `.bsq/worktree-grant.json` manifest verified in-process during `PreToolUse` hooks, failing closed whenever a grant is missing, expired, tampered, out of glob scope, or attempts a non-monotonic/under-bumped SemVer release tag (`internal/semver/semver.go:1-60`).
2. **Crash-Durable JSONL Run Ledger (`internal/ledger/store.go:16-50`):** Persist operational events and human approvals in an append-only `.bsq/ledger.jsonl` store serialised with kernel `flock(2)` and `sync.Mutex`, using `FsyncAlways` by default, automatic torn-line repair on `Open`, and periodic snapshot compaction.

## Consequences

- **Positive:** Hard mechanical containment with sub-millisecond local evaluation and zero network calls; crash-safe operational history inspectable with standard Unix tools and zero database administration.
- **Negative:** Requires host-scoped signing key management (`bsq grant init-key`) outside worktrees and strict care to keep `GrantKeyPath` excluded from builder read globs.

## Alternatives Considered

- **SQLite or embedded key-value store (e.g., BoltDB):** Rejected because SQLite requires CGO or a large pure-Go third-party dependency, violating `ADR-0001`.
- **Prompt-only role rules without `PreToolUse` enforcement:** Rejected because prompt guardrails cannot enforce hard trust boundaries against untrusted repo inputs.
