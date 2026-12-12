---
id: FR-003
title: Zero-Context Blind Critic, Bisecting Merge Queue, and Post-Merge Cleanup
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - critic
  - merge-queue
  - verify-and-land
  - cleanup
links:
  - ADR-0002
  - architecture/diagrams/c4-components-factory.mmd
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

# FR-003: Zero-Context Blind Critic, Bisecting Merge Queue, and Post-Merge Cleanup

## Requirement Statement

BorderSquirrel MUST decouple code authoring from code verification through an ephemeral zero-context Blind Critic, land pull requests through a serialised bisecting Merge Queue with TOCTOU head-commit guards, and perform safe mechanical post-merge cleanup of branches, worktrees, and port leases.

## Functional Capabilities

1. **Zero-Context Blind Critic & Declarative Linter Registry (`internal/gate/critic.go:30-60`, `internal/gate/linters.go:61-80`):**
   - `bsq review --mode critic` evaluates pull request diffs against the 6-axis Critic Review Rubric (plus any active Acorn or repo-specific rubric) in a fresh context window isolated from the author's reasoning, backed by `bsq review lint` (`LinterAdapter` registry).
   - Findings distinguish `BLOCKING` defects (which fail the PR and bounce back to the builder) from `ADVISORY` notes (recorded in the receipt without blocking merge).
2. **Bisecting Merge Queue and One-Command Landing (`internal/gate/mq.go:24-60`, `internal/gate/verify_land.go:35-57`):**
   - `bsq review mq` (compat alias `bsq mq`) serialises candidate PRs, pre-checks mergeability with `git merge-tree`, runs flaky-guarded binary bisect to isolate failing PRs in a batch, and guards every squash merge with `--match-head-commit` (omitting `--delete-branch` so active `workspace: "share"` worktrees are not corrupted).
   - `bsq review land <PR#>` (compat alias `bsq verify-and-land <PR#>`) orchestrates the bounded Critic bounce loop, Merge Queue verification, CI-green check, `Approved by CTO` marker comment, and squash landing in a single command.
3. **Mechanical Post-Merge Cleanup & Signed Worktree Leases (`internal/session/post_merge_cleanup.go:25-76`):**
   - After landing, `bsq` deletes merged remote/local branches and cleans eligible worktrees while deferring (`CLEANUP_DEFERRED` ledger event) any dirty worktree, active working directory, primary worktree, or worktree holding a valid HMAC-signed `.bsq/worktree-lease.json`.
   - When worktree/branch counts exceed `BSQ_CLEANUP_THRESHOLD` (default `20`), an automatic threshold sweep reclaims stale merged artefacts.

## Acceptance Criteria

- A PR cannot land via `bsq review land` if the Critic emits any `BLOCKING` finding or if the remote `HEAD` SHA drifts after verification (`--match-head-commit` fails closed).
- Dirty worktrees, primary worktrees, and worktrees with active signed leases are never deleted during post-merge cleanup.
- Cleanup outcomes (`BRANCH_DELETED`, `WORKTREE_CLEANED`, `CLEANUP_DEFERRED`) are recorded in the Run Ledger.
