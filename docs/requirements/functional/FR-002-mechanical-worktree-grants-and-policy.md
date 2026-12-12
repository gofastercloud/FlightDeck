---
id: FR-002
title: Mechanical Worktree Grants and Fail-Closed PreToolUse Policy Enforcement
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - governance
  - grants
  - policy
  - containment
links:
  - ADR-0003
  - architecture/views/security-trust-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/policy/grant.go:41-60"
  - "internal/policy/policy.go:34-60"
  - "internal/policy/org_pack.go:23-45"
  - "internal/policy/semver_guard.go:245-305"
  - "internal/semver/semver.go:1-60"
---

# FR-002: Mechanical Worktree Grants and Fail-Closed PreToolUse Policy Enforcement

## Requirement Statement

BorderSquirrel MUST enforce role-based file-ownership, command-execution, and SemVer release monotonicity boundaries mechanically using host-signed HMAC-SHA256 `WorktreeGrant` manifests (`.bsq/worktree-grant.json`) evaluated in-process on every `PreToolUse` hook.

## Functional Capabilities

1. **Cryptographically Signed Worktree Grants (`internal/policy/grant.go:41-60`):**
   - `bsq internal grant` (compat alias `bsq grant`) supports host key initialisation (`init-key`), signed manifest issuance (`issue`), verification (`verify`), and inspection (`show`).
   - Each grant binds an explicit role (`cos`, `cto`, `builder`, `critic`, `pm`), task identifier, canonicalised worktree root, `AllowedGlobs`, `LockedGlobs`, and `ExpiresAt` timestamp under an HMAC-SHA256 signature.
2. **In-Process Fail-Closed Policy & SemVer Evaluation (`internal/policy/policy.go:34-60`, `internal/policy/semver_guard.go:245-305`, `internal/semver/semver.go:1-60`):**
   - `EvaluatePolicy` executes synchronously in-process with zero network calls across both `agy` and `claude` backends.
   - `EvaluateSemVerGuard` blocks invalid, non-monotonic, dirty-worktree, or under-bumped `git tag` / `gh release create` invocations in `PreToolUse`, complementing `bsq release next|check|cut` (`internal/cli/release_cmd.go:55-95`).
   - Missing, expired, tampered, or out-of-scope grants fail closed (`Allowed: false`) with a structured diagnostic `Reason`.
   - `cos`, `cto`, `critic`, and `pm` roles are prevented from mutating application source files; builders are confined to their granted globs within canonicalised `filepath.EvalSymlinks` worktree roots.
3. **Monotonic Org-Pack Overrides (`internal/policy/org_pack.go:23-45`):**
   - Organisation packs (`--org-pack`) may monotonically tighten `ForbiddenGlobs` and `RequiredChecks` without allowing lower tiers to relax them.

## Acceptance Criteria

- Any write or shell mutation attempted without a valid, unexpired, HMAC-verified `WorktreeGrant` is denied fail-closed.
- Symlink traversal escaping the canonicalised worktree root or accessing `GrantKeyPath` is rejected.
- Policy evaluation completes locally without network I/O.
