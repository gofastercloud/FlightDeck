---
id: NFR-002
title: Crash-Durable Run Ledger and Bounded Recovery Briefing
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - durability
  - reliability
  - ledger
  - recovery
links:
  - ADR-0003
  - architecture/views/application-view.md
  - architecture/views/operations-nfrs-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/ledger/store.go:16-50"
  - "internal/session/briefing.go:1-50"
  - "internal/session/reset.go:1-50"
  - "internal/fleet/rollout_resume.go:19-53"
  - "PR #189"
  - "PR #232"
  - "PR #361"
---

# NFR-002: Crash-Durable Run Ledger and Bounded Recovery Briefing

## Requirement Statement

BorderSquirrel MUST persist all operational state transitions, approvals, and cleanup outcomes in an append-only, `flock(2)`-serialised JSONL Run Ledger (`.bsq/ledger.jsonl`) with `FsyncAlways` durability by default, automatic torn-line repair on crash recovery, and compact (`<4k`-token) post-reset Recovery Briefings.

## Measurable Targets

| Metric | Target | Enforcement / Verification |
| :--- | :--- | :--- |
| Committed event durability | Zero lost committed approvals or state transitions (`FsyncAlways` default) | `internal/ledger/store.go:16-50` |
| Cross-process concurrency | Serialised via kernel `flock(2)` + in-process `sync.Mutex` | `internal/ledger/store.go:24-35` |
| Crash recovery | Torn final JSONL line automatically truncated and reported via `RepairReport` on `Open` | `internal/ledger/store.go:16-50` |
| Compaction | Automatic snapshot compaction every `CompactEvery` events | `internal/ledger/store.go:16-50` |
| Recovery briefing size | `<4k` tokens injected on `bsq reset` or `bsq fleet rollout` for clean auto-resume | `internal/session/briefing.go:1-50`, `internal/session/reset.go:1-50`, `internal/fleet/rollout_resume.go:19-53` |

## Failure Boundary & Trade-Offs

- If a host crash or hard kill interrupts an append mid-line, the next `Open` repairs the torn tail deterministically without corrupting prior committed events.
- `bsq reset` reconstructs a concise Recovery Briefing from the latest compacted snapshot rather than replaying raw historical transcripts into fresh context windows.
