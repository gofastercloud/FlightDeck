---
id: NFR-105
title: Zero-Context Critic Anti-Falsification and Merge Queue TOCTOU Protection
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - nfr
  - critic
  - merge-queue
links:
  - SDR-0005
  - security/threats/02-grants-hooks-governance.yaml
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/gate/critic.go:429-480"
  - "internal/gate/critic.go:486-518"
  - "internal/policy/policy.go:126-199"
  - "internal/gate/mq.go:654-670"
  - "internal/gate/mq.go:860-896"
---

# NFR-105: Zero-Context Critic Anti-Falsification and Merge Queue TOCTOU Protection

## Requirement

Automated PR verification and landing MUST prevent self-approval, stale verdict replay, and unreviewed commit races:

1. **Read-only Critic isolation:** Ephemeral Critics MUST execute in read-only mode with bounded turns (`internal/gate/critic.go:429-480`), and `EvaluatePolicy` MUST deny repository write tools to `critic`, `cto`, `cos`, and `pm` roles (`internal/policy/policy.go:126-199`).
2. **Cryptographic diff freshness:** Every `CriticVerdict` MUST be bound to the exact reviewed `DiffSHA` via `VerifyVerdictFreshness` (`internal/gate/critic.go:486-518`) so subsequent commits automatically invalidate prior approvals.
3. **TOCTOU-safe merge execution:** Merge Queue PR landing MUST pass `--match-head-commit <HeadSHA>` and omit `--delete-branch` (`internal/gate/mq.go:654-670, 860-896`).

## Verification Criteria

- Unit tests in `critic_test.go` and `mq_test.go` verify read-only Critic invocations, `DiffSHA` mismatch rejection, and `--match-head-commit` enforcement.
