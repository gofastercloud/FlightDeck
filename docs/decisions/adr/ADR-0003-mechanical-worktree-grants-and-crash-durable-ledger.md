---
id: ADR-0003
title: Mechanical HMAC Worktree Grants and Crash-Durable JSONL Run Ledger
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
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
  - "internal/bsq/grant.go:41-60"
  - "internal/bsq/policy.go:34-60"
  - "internal/ledger/store.go:16-50"
  - "internal/acp/client.go:1-50"
  - "PR #189"
---

# ADR-0003: Mechanical HMAC Worktree Grants and Crash-Durable JSONL Run Ledger

## Context

Prompt-only instructions ("only edit files in `foo/`" or "never push to `main`") are soft guardrails that can be bypassed by prompt injection or model drift. Meanwhile, long-running multi-agent sessions need a crash-durable audit trail for approvals, cleanup actions, and reset recovery without requiring an external database daemon.

## Decision

1. **Host-Signed Mechanical Grants (`internal/bsq/grant.go:41-60`, `internal/bsq/policy.go:34-60`):** Bind every worktree to an HMAC-SHA256-signed `.bsq/worktree-grant.json` manifest verified in-process during `PreToolUse` hooks and ACP permission callbacks (`internal/acp/client.go:1-50`), failing closed whenever a grant is missing, expired, tampered, or out of glob scope.
2. **Crash-Durable JSONL Run Ledger (`internal/ledger/store.go:16-50`):** Persist operational events and human approvals in an append-only `.bsq/ledger.jsonl` store serialised with kernel `flock(2)` and `sync.Mutex`, using `FsyncAlways` by default, automatic torn-line repair on `Open`, and periodic snapshot compaction.

## Consequences

- **Positive:** Hard mechanical containment with sub-millisecond local evaluation and zero network calls; crash-safe operational history inspectable with standard Unix tools and zero database administration.
- **Negative:** Requires host-scoped signing key management (`bsq grant init-key`) outside worktrees and strict care to keep `GrantKeyPath` excluded from builder read globs.

## Alternatives Considered

- **SQLite or embedded key-value store (e.g., BoltDB):** Rejected because SQLite requires CGO or a large pure-Go third-party dependency, violating `ADR-0001`.
- **Prompt-only role rules without `PreToolUse` enforcement:** Rejected because prompt guardrails cannot enforce hard trust boundaries against untrusted repo inputs.
