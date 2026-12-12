# ADR-002: Two-Tier Swarm Hierarchy and Zero-Context Blind Critics

- **Status:** Accepted
- **Date:** 2026-12-11

## Context
Long-running autonomous coding sessions suffer from context window saturation, self-grading bias (an agent approving its own broken diff), and merge conflicts when multiple builders edit overlapping files. Conversely, adding deep multi-layer management hierarchies introduces coordination latency and token overhead without improving code correctness.

## Decision
BorderSquirrel enforces a strict **two-tier management hierarchy** (`internal/policy/grant.go:27-37`) paired with ephemeral **zero-context Blind Critics** (`internal/gate/critic.go:23-60`) and a **serialised bisecting Merge Queue** (`internal/gate/mq.go:24-60`):
- **CoS (`RoleCoS`):** Interactive orchestrator that clarifies user intent, constraints, and acceptance criteria, never editing repo files directly.
- **CTO (`RoleCTO`):** Persistent tech lead that decomposes epics into non-overlapping `workspace: "share"` worktrees for ephemeral Builders (`RoleBuilder`) and owns final merge authority.
- **Blind Critic (`RoleCritic`):** Zero-context reviewer invoked via `bsq review --mode critic` or `bsq review land` (compat alias `verify-and-land`, `internal/gate/verify_land.go:35-57`), classifying findings as `BLOCKING` or `ADVISORY` (`internal/gate/critic.go:38-44`) without inheriting builder conversation history.
- **Merge Queue:** Runs `git merge-tree` conflict pre-checks, batches or bisects failing PRs (`MQStateBisecting`, `internal/gate/mq.go:31`), and lands with `--match-head-commit` TOCTOU protection.

## Consequences
- **Positive:** Eliminates self-grading bias, keeps CTO peak context lean, isolates builder edits to dedicated worktrees, and catches integration regressions before landing on `main`.
- **Negative:** Adds orchestration round-trips for small single-file fixes and requires explicit file-ownership partitioning in builder briefs.
- **Failure Modes:** If a Critic bounce loop exceeds `MaxBounces` (`internal/gate/verify_land.go:40`), `bsq review land` halts and surfaces the exact `BlockingFinding` receipt rather than retrying indefinitely.

## Alternatives Considered
- **Single-agent monolithic loop:** Rejected because context rot degrades review quality over multi-PR epics and prevents parallel feature delivery.
- **Same-context self-review:** Rejected because an author agent anchored on its own reasoning systematically overlooks missing edge cases and anti-falsification defects.
