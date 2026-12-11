---
id: NFR-004
title: Multi-Signal Stall Detection, Bounded Auto-Recovery, and Orphan Process Reaping
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
tags:
  - resilience
  - watchdog
  - stall
  - process-cleanup
links:
  - FR-007
  - architecture/views/operations-nfrs-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/bsq/stall.go:18-54"
  - "internal/dash/watchdog.go:11-50"
  - "internal/bsq/reaper_unix.go:17-45"
  - "PR #232"
  - "PR #233"
  - "PR #236"
---

# NFR-004: Multi-Signal Stall Detection, Bounded Auto-Recovery, and Orphan Process Reaping

## Requirement Statement

BorderSquirrel MUST detect stalled agent workers and wedged sessions via multi-signal thresholds, attempt strictly bounded automated nudges and resets with backoff, trip a circuit breaker to human/CoS escalation on repeated failure, and reap orphaned process groups and port leases cleanly on teardown.

## Measurable Targets

| Metric | Target | Enforcement / Verification |
| :--- | :--- | :--- |
| Worker stall threshold | `5m` default (`DefaultStallTimeout`, `BSQ_STALL_TIMEOUT`); `8m` for background commands (`DefaultStallBgTimeout`) | `internal/bsq/stall.go:19-39` |
| Auto-nudge bounds | Max `2` automatic nudges (`DefaultStallMaxNudges`) with `2m` cooldown (`DefaultStallNudgeCooldown`) before one-shot escalation | `internal/bsq/stall.go:35-38` |
| Watchdog state machine | `15s` tick (`DefaultWatchdogInterval`), `30s` base backoff (up to `4x`), `MaxResets = 3` before `WatchdogBlockedEscalated` | `internal/dash/watchdog.go:11-50` |
| Orphan process & port reaping | `50ms` reap poll, `500ms` port grace, `2s` port lookup timeout; `SIGTERM` then `SIGKILL` to non-protected `PGID` | `internal/bsq/reaper_unix.go:17-45` |

## Failure Boundary & Trade-Offs

- Bounded retries prevent infinite restart loops and token burn when an upstream model, network, or build failure is persistent.
- Protected process groups (`ProtectedPGIDs`) are never signalled during reaping so the operator's host shell and active Rex daemon remain intact.
