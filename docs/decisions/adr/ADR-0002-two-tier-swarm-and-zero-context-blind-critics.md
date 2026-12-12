---
id: ADR-0002
title: Two-Tier Swarm Hierarchy, Zero-Context Blind Critics, and Bisecting Merge Queue
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - architecture
  - swarm
  - critic
  - merge-queue
links:
  - FR-001
  - FR-003
  - architecture/adrs/ADR-002-two-tier-swarm-and-blind-critics.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/gate/critic.go:30-60"
  - "internal/gate/mq.go:24-60"
  - "internal/gate/verify_land.go:35-57"
  - "internal/session/post_merge_cleanup.go:25-76"
  - "PR #216"
  - "PR #226"
---

# ADR-0002: Two-Tier Swarm Hierarchy, Zero-Context Blind Critics, and Bisecting Merge Queue

## Context

When a single interactive agent simultaneously converses with the operator, designs architecture, edits code, runs test loops, and reviews its own pull requests, its context window saturates quickly, operator responsiveness degrades, and author confirmation bias lets subtle defects slip through. Parallel builders also create merge skew and branch/worktree clutter when landing concurrently onto `main`.

## Decision

Enforce a strict two-tier orchestration hierarchy (**Chief of Staff → CTO → isolated `workspace: "share"` Builders**) paired with ephemeral zero-context Blind Critics (`internal/gate/critic.go:30-60`), the declarative linter registry (`internal/gate/linters.go:61-80`), a serialised bisecting Merge Queue (`internal/gate/mq.go:24-60`), one-command `bsq review land` (compat alias `verify-and-land`, `internal/gate/verify_land.go:35-57`), and mechanical post-merge cleanup guarded by signed worktree leases (`internal/session/post_merge_cleanup.go:25-76`).

- The Chief of Staff stays light and never edits code or runs builds.
- The CTO owns architecture, builder briefing, and merge governance, never reading full PR diffs or running test suites in its own context.
- Blind Critics evaluate diffs in a fresh zero-context window against the 6-axis Critic Review Rubric (`BLOCKING` vs `ADVISORY`), and the Merge Queue verifies batches with `git merge-tree`, flaky-guarded binary bisect, and `--match-head-commit` TOCTOU guards.

## Consequences

- **Positive:** Cuts CTO peak context roughly 3x; eliminates self-review confirmation bias; isolates failing PRs in multi-PR batches; keeps `main` green and worktrees tidy via lease-guarded cleanup.
- **Negative:** Introduces explicit handoff latency for Critic review and Merge Queue serialisation compared to direct builder pushes.

## Alternatives Considered

- **Flat multi-agent swarm where builders self-review and merge:** Rejected due to merge races, stale-head TOCTOU landings, and confirmation bias.
- **Deep 4-tier hierarchy (PM → Architect → Tech Lead → QA → Builder):** Rejected as excessive coordination overhead and token cost for small-PR factory loops.
