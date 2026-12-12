---
id: FR-005
title: Event-Driven Fleet Board, Streaming Rex Event Hub, and High-Signal Auto-Wake
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - fleet
  - events
  - auto-wake
  - rex
links:
  - ADR-0006
  - architecture/views/application-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/fleet/fleet_board.go:27-44"
  - "internal/fleet/fleet_wake.go:14-62"
  - "internal/fleet/rex_events.go:19-78"
  - "internal/fleet/rollout_resume.go:19-53"
  - "PR #210"
  - "PR #218"
  - "PR #223"
  - "PR #248"
  - "PR #361"
---

# FR-005: Event-Driven Fleet Board, Streaming Rex Event Hub, and High-Signal Auto-Wake

## Requirement Statement

BorderSquirrel MUST coordinate cross-repository sessions via an append-only Fleet Board (`bsq fleet`), ingest real-time session and OSC 7501 status transitions from a streaming `rex events --json` hub, and automatically wake idle orchestrator panes on high-signal Fleet Board messages with a mechanical safety-net sweep.

## Functional Capabilities

1. **Zero-Clobber Fleet Board (`internal/fleet/fleet_board.go:27-44`):**
   - `bsq fleet send` appends `flock`-serialised JSONL messages with 16-byte `crypto/rand` `MsgID` deduplication to the project's shared Fleet Board without interrupting active terminal prompts.
   - Sessions consume messages using persistent read cursors (`bsq fleet read --unread --mark-read`) and operators inspect the full feed via `bsq fleet board`.
2. **Streaming Rex Event Hub (`internal/fleet/rex_events.go:19-78`):**
   - `RexEventClient` and `RexEventHub` stream newline-delimited JSON events from local and remote `rex events --json` daemons, normalising session/window/block lifecycle events and OSC 7501 (`working`, `waiting`, `idle`) transitions.
   - Exponential backoff (`250ms` initial to `15s` max) and a `45s` safety-net reconcile tick keep `bsq dash`, `bsq fleet dash`, `bsq web` SSE, and the specialist lifecycle controller responsive even across transient disconnects.
3. **High-Signal Event-Driven Auto-Wake, Safety-Net Sweep & Rollout Resume (`internal/fleet/fleet_wake.go:14-62`, `internal/fleet/rollout_resume.go:19-53`):**
   - Messages carrying high-signal markers (`[done]`, `[escalate]`, `[approval]`, `[blocked]`, `[dispatch]`, case-insensitive) trigger an immediate wake prompt (`FormatFleetWakePrompt`) to idle or waiting orchestrator panes, subject to a `30s` per-session debounce (`DefaultFleetWakeDebounce`).
   - Routine `[status]` updates do not trigger wakes.
   - A mechanical safety-net sweep re-wakes sessions sitting on unread high-signal messages after a `5m` cooldown (`DefaultFleetRewakeCooldown`), self-healing dropped wakes without polling spam.
   - `bsq fleet rollout` captures a `<4k`-token `RolloutResumeCapsule` before teardown, waits for prompt-ready readiness (`DefaultPromptReadyTimeout = 45s`), and auto-resumes active PM or CoS sessions cleanly.

## Acceptance Criteria

- Posting a `[done]`, `[escalate]`, `[approval]`, `[blocked]`, or `[dispatch]` Fleet Board message wakes an idle target orchestrator pane within the debounce window, while routine `[status]` posts do not.
- Rapid bursts of high-signal messages to the same session collapse to a single wake within `30s`.
- A dropped wake for an unread high-signal sequence is retried mechanically once `5m` have elapsed.
