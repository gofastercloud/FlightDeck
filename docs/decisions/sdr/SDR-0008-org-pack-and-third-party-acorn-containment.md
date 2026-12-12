---
id: SDR-0008
title: Org Policy Pack and Third-Party Acorn Symlink Containment and Monotonic Policy Union
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - supply-chain
  - org-pack
  - acorns
links:
  - NFR-108
  - security/threats/04-github-orgpack-remote.yaml
risk_level: high
threats:
  - "STRIDE: Tampering, Elevation of Privilege, Information Disclosure"
  - "OWASP Agentic: ASI04"
  - "MITRE ATT&CK: T1195.002"
  - "MITRE ATLAS: AML.T0010"
controls:
  - "Canonical root resolution with resolveSafePackSubpath and symlink escape blocking"
  - "Recursive validateSkillTree verification and bounded rubric file reads"
  - "Monotonic MergeForbiddenGlobs, MergeRequiredChecks, and MergeOrgAndRepoLinters preventing repo-level policy weakening"
  - "Declarative linter registry (LoadMergedLinters / RunLinters) and declarative Acorn verifier (RunVerifier) with canonical symlink containment"
review_by: 2027-06-11
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/policy/org_pack.go:57-100"
  - "internal/policy/org_pack.go:147-166"
  - "internal/policy/org_pack.go:263-297"
  - "internal/policy/org_pack.go:299-324"
  - "internal/gate/linters.go:90-198"
  - "internal/acorn/verifier.go:45-144"
  - "PR #173, PR #183, PR #318, PR #325, PR #327"
---

# SDR-0008: Org Policy Pack and Third-Party Acorn Symlink Containment and Monotonic Policy Union

## Context

Org Policy Packs (`--org-pack`) and Acorn cartridges inject forbidden path globs, required checks, Critic rubrics, linters, and skill directories into agent sessions. A compromised or misconfigured pack containing symlinks pointing outside the pack root, oversized rubric files, or malformed skill names could traverse host files or poison agent instructions. Equally, repository-level configuration must not be able to weaken organisation-wide forbidden globs or required checks.

## Decision

Contain all external pack and skill files within their canonical root and enforce monotonic union semantics on security policy:

1. **Canonical symlink containment:** `LoadOrgPack` (`internal/policy/org_pack.go:57-100`) resolves the canonical pack root and checks every subpath with `resolveSafePackSubpath`, rejecting any symlink or relative path that escapes the pack root.
2. **Recursive skill tree and rubric bounds:** `validateSkillTree` (`internal/policy/org_pack.go:263-297`) recursively verifies every file, directory, and symlink inside discovered skills stays within `packRoot`, `isValidSkillName` sanitises skill names, and `ReadBoundedRubricFile` / `loadOrgPackRubric` (`internal/policy/org_pack.go:147-166`) bound rubric file size to prevent memory or context exhaustion.
3. **Non-weakening policy union & declarative verifiers:** `MergeForbiddenGlobs`, `MergeRequiredChecks`, and `MergeOrgAndRepoLinters` (`internal/policy/org_pack.go:299-324`) union organisation and repository rules monotonically so individual repositories can only tighten, never weaken, organisation-level guardrails. `LoadMergedLinters` / `RunLinters` (`internal/gate/linters.go:90-198`) execute declarative custom linters with bounded output buffers, and `RunVerifier` (`internal/acorn/verifier.go:45-144`) enforces canonical symlink containment and bounded UTF-8 reads across Acorn checks.

## Consequences

- **Positive:** Blocks supply-chain symlink traversal and ensures repository configs cannot strip organisation-mandated forbidden globs or verification checks (`TM-EXT-001`).
- **Trade-offs:** Symlinks inside Org Policy Packs that target shared directories outside the pack root are intentionally rejected.
- **Verification:** Covered by `org_pack_test.go` and `internal/acorn` install/verify tests, and tracked under `NFR-108`.
