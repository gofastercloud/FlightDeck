---
id: ADR-0006
title: Event-Driven Fleet Board Auto-Wake, Mechanical Safety-Net Sweep, and Clean Teardown
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - fleet
  - events
  - auto-wake
  - lifecycle
links:
  - FR-005
  - FR-007
  - NFR-004
  - NFR-005
  - architecture/views/application-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/fleet/fleet_wake.go:14-62"
  - "internal/fleet/rex_events.go:19-78"
  - "internal/session/down.go:14-80"
  - "internal/bsq/config.go:835-845"
  - "PR #241"
  - "PR #242"
  - "PR #248"
---

# ADR-0006: Event-Driven Fleet Board Auto-Wake, Mechanical Safety-Net Sweep, and Clean Teardown

## Context

Previously, Pure PM sessions relied on periodic `10-15m` polling timers to detect completed or blocked dispatches from member CoS sessions, adding avoidable latency and wasted turns. Conversely, waking panes on every routine `[status]` message creates noise and interrupts active sessions. Similarly, tearing down multi-repo projects manually left orphaned ephemeral port leases and transient state files, and local `EPERM`/`EACCES` socket errors were previously masked as offline/empty fleet states.

## Decision

1. **Event-Driven High-Signal Auto-Wake & Mechanical Sweep (`internal/fleet/fleet_wake.go:14-62`, `internal/fleet/rex_events.go:19-78`):** Classify Fleet Board posts into high-signal markers (`[done]`, `[escalate]`, `[approval]`, `[blocked]`, `[dispatch]`) versus routine `[status]` updates. High-signal posts wake idle/waiting target panes immediately with a `30s` per-session debounce (`DefaultFleetWakeDebounce`), backed by a mechanical safety-net sweep (`DefaultFleetRewakeCooldown = 5m`) that self-heals dropped wakes.
2. **Post-Rollout Recovery Capsule & PM-Mode Relaunch (`internal/fleet/rollout_resume.go:19-53`):** Capture a `<4k`-token `RolloutResumeCapsule` before `bsq fleet rollout` restarts, wait for prompt-ready readiness (`DefaultPromptReadyTimeout = 45s`), and auto-resume active PM or CoS sessions cleanly.
3. **Explicit `EPERM`/`EACCES` Surfacing (`internal/bsq/config.go:835-845`):** Classify local filesystem and socket permission failures explicitly via `IsPermissionError` so fleet commands fail loud instead of reporting sessions as offline or empty.
4. **Guarded Clean Teardown (`internal/session/down.go:14-80`):** Provide `bsq down` with `--dry-run`, an active-worker safety guard (overridable only via `--force`), ephemeral port-lease reaping, PGID cleanup, and transient state removal.

## Consequences

- **Positive:** Near-instant PM/CoS handoffs on completions and escalations with zero idle polling noise; reliable self-healing if a terminal wake is missed; deterministic, leak-free project shutdown; clear diagnostics under sandboxed or restricted permissions.
- **Negative:** Requires callers and agents to follow the high-signal marker convention (`[done]`, `[escalate]`, `[approval]`, `[blocked]`, `[dispatch]`) to trigger immediate auto-wake.

## Alternatives Considered

- **Wake target sessions on every Fleet Board post regardless of marker:** Rejected because routine `[status]` heartbeats would constantly interrupt idle sessions and waste model quota.
- **Rely solely on periodic PM cron/schedule polling:** Rejected due to `10-15m` dispatch/completion lag and unnecessary idle wake turns.
