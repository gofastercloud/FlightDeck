---
id: FR-007
title: Clean Project and Session Teardown with Active-Worker Guard and Lease Reaping
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - lifecycle
  - teardown
  - ports
  - reaper
links:
  - ADR-0006
  - NFR-004
  - architecture/views/operations-nfrs-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/session/down.go:14-80"
  - "internal/session/ports.go:20-45"
  - "internal/session/reaper_unix.go:17-45"
  - "PR #242"
---

# FR-007: Clean Project and Session Teardown with Active-Worker Guard and Lease Reaping

## Requirement Statement

BorderSquirrel MUST provide a single `bsq down` command to cleanly shut down an individual session, member tab, or entire project fleet, guarding against accidental interruption of active workers, reaping matching ephemeral port leases and process groups, and removing transient per-session state files.

## Functional Capabilities

1. **Targeted Session, Tab, and Project Teardown (`internal/session/down.go:14-80`):**
   - `RunDown` resolves either an entire project (`mode: "project"`, targeting the host `BS-PM-<project>` session and all member sessions/tabs) or an individual session (`mode: "session"`), classifying each target as `kill_session` or `close_window`.
   - Supports `--dry-run` to preview planned targets, leases, and state removals without mutating live processes.
2. **Active-Worker Safety Guard (`internal/session/down.go:35-72`):**
   - Before terminating any target with running workers (`ActiveWorkers > 0`), `bsq down` records `ActiveWarnings` and refuses destructive teardown unless `--force` is explicitly supplied.
3. **Port Lease Reaping, PGID Cleanup, and State Hygiene (`internal/session/ports.go:20-45`, `internal/session/reaper_unix.go:17-45`):**
   - Matching ephemeral port leases (`port-leases.json`) are released and non-protected process groups (`PGID`) are terminated (`SIGTERM` followed by `SIGKILL` after grace) to guarantee zero orphaned loopback listeners.
   - Transient per-session state files are removed cleanly without touching git repositories, committed work, or durable Run Ledger history.

## Acceptance Criteria

- Running `bsq down --dry-run` reports all sessions, tabs, port leases, and state files that would be affected without terminating any process.
- Running `bsq down` against a session with active workers aborts safely with a warning unless `--force` is specified.
- After `bsq down` completes, no orphaned port leases or non-protected child listeners remain for the stopped targets.
