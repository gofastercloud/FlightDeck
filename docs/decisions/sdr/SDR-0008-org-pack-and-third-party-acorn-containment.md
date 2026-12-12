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
  - "Canonical root resolution with resolveSafePackSubpath and pathWithinRoot symlink escape blocking"
  - "Recursive validateSkillTree verification and bounded rubric file reads"
  - "Monotonic MergeForbiddenGlobs and MergeRequiredChecks preventing repo-level policy weakening"
review_by: 2027-06-11
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/policy/org_pack.go:53-100"
  - "internal/policy/org_pack.go:146-166"
  - "internal/policy/org_pack.go:278-314"
  - "internal/policy/org_pack.go:316-324"
  - "PR #173, PR #183"
---

# SDR-0008: Org Policy Pack and Third-Party Acorn Symlink Containment and Monotonic Policy Union

## Context

Org Policy Packs (`--org-pack`) and Acorn cartridges inject forbidden path globs, required checks, Critic rubrics, linters, and skill directories into agent sessions. A compromised or misconfigured pack containing symlinks pointing outside the pack root, oversized rubric files, or malformed skill names could traverse host files or poison agent instructions. Equally, repository-level configuration must not be able to weaken organisation-wide forbidden globs or required checks.

## Decision

Contain all external pack and skill files within their canonical root and enforce monotonic union semantics on security policy:

1. **Canonical symlink containment:** `LoadOrgPack` (`internal/policy/org_pack.go:53-100`) resolves the canonical pack root and checks every subpath with `resolveSafePackSubpath` (delegating to `standards.ResolveSafeSubpath`), rejecting any symlink or relative path that escapes the pack root.
2. **Recursive skill tree and rubric bounds:** `validateSkillTree` (`internal/policy/org_pack.go:278-314`) recursively verifies every file, directory, and symlink inside discovered skills stays within `packRoot`, `isValidSkillName` sanitises skill names, and `readBoundedRubricFile` / `loadOrgPackRubric` (`internal/policy/org_pack.go:146-166`) bound rubric file size to prevent memory or context exhaustion.
3. **Non-weakening policy union:** `MergeForbiddenGlobs` and `MergeRequiredChecks` (`internal/policy/org_pack.go:316-324`) union organisation and repository rules monotonically so individual repositories can only tighten, never weaken, organisation-level guardrails.

## Consequences

- **Positive:** Blocks supply-chain symlink traversal and ensures repository configs cannot strip organisation-mandated forbidden globs or verification checks (`TM-EXT-001`).
- **Trade-offs:** Symlinks inside Org Policy Packs that target shared directories outside the pack root are intentionally rejected.
- **Verification:** Covered by `org_pack_test.go` and `internal/acorn` install/verify tests, and tracked under `NFR-108`.
