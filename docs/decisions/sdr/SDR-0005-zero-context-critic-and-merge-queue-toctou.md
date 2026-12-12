---
id: SDR-0005
title: Zero-Context Read-Only Critic Anti-Falsification and Merge Queue TOCTOU Guards
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - critic
  - merge-queue
  - integrity
links:
  - NFR-105
  - security/threats/02-grants-hooks-governance.yaml
risk_level: high
threats:
  - "STRIDE: Repudiation, Tampering, Elevation of Privilege"
  - "OWASP Agentic: ASI02, ASI10"
  - "MITRE ATT&CK: T1562.001, T1565.002"
  - "MITRE ATLAS: AML.T0048, AML.T0051.000"
controls:
  - "Read-only Critic role isolation disallowing repository writes and self-approval"
  - "VerifyVerdictFreshness binding every CriticVerdict to exact base/head DiffSHA"
  - "BuildGHMergeArgs enforcing --match-head-commit TOCTOU guard and omitting --delete-branch"
review_by: 2027-06-11
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/gate/critic.go:429-480"
  - "internal/gate/critic.go:486-518"
  - "internal/policy/policy.go:126-199"
  - "internal/gate/mq.go:654-670"
  - "internal/gate/mq.go:860-896"
  - "internal/gate/verify_land.go:132-220"
---

# SDR-0005: Zero-Context Read-Only Critic Anti-Falsification and Merge Queue TOCTOU Guards

## Context

When autonomous builders author both implementation code and tests, a builder could weaken assertions, omit edge-case tests, self-approve its own pull request, or push an unreviewed commit between verification and merge execution (a TOCTOU race). Keeping the CTO out of raw diff reading also requires an independent, non-author reviewer with cryptographic-grade freshness guarantees.

## Decision

Separate authorship from review and bind merge execution to exact verified commit SHAs:

1. **Zero-context read-only Critic isolation:** `BuildAgyCriticCommand` and `BuildClaudeCriticCommand` (`internal/gate/critic.go:429-480`) invoke ephemeral Critics in read-only mode with bounded turns (`--max-turns 12`), while `EvaluatePolicy` (`internal/policy/policy.go:126-199`) denies repository write tools for Critic, CTO, CoS, and PM roles.
2. **Verdict freshness anti-falsification:** `VerifyVerdictFreshness` (`internal/gate/critic.go:486-518`) binds every recorded `CriticVerdict` to the exact `DiffSHA` of the reviewed base/head range, invalidating stale verdicts automatically if new commits are pushed.
3. **TOCTOU-safe PR landing:** `BuildGHMergeArgs` (`internal/gate/mq.go:654-670`) enforces `--match-head-commit <HeadSHA>` on every merge and omits `--delete-branch` so shared builder worktrees remain intact, orchestrated end-to-end by `RunVerifyAndLand` (`internal/gate/verify_land.go:132-220`).

## Consequences

- **Positive:** Prevents builder self-approval, stale verdict replay, and race conditions between verification and landing (`TM-GOV-003`, `TM-GOV-004`).
- **Trade-offs:** Any commit pushed after a Critic PASS verdict requires a fresh Critic pass before landing.
- **Verification:** Covered by `critic_test.go`, `mq_test.go`, and `verify_land_test.go`, and tracked under `NFR-105`.
