---
id: NFR-108
title: Org Policy Pack and Acorn Supply-Chain Containment and Monotonic Policy Union
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - nfr
  - supply-chain
  - org-pack
links:
  - SDR-0008
  - security/threats/04-github-orgpack-remote.yaml
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/policy/org_pack.go:53-100"
  - "internal/policy/org_pack.go:146-166"
  - "internal/policy/org_pack.go:278-314"
  - "internal/policy/org_pack.go:316-324"
---

# NFR-108: Org Policy Pack and Acorn Supply-Chain Containment and Monotonic Policy Union

## Requirement

External Org Policy Packs and Acorn cartridges MUST be contained within their canonical directory roots and MUST enforce non-weakening policy composition:

1. **Canonical symlink containment:** Every file, skill tree, and symlink loaded from an Org Policy Pack MUST stay within the canonical pack root (`internal/policy/org_pack.go:53-100`, `internal/policy/org_pack.go:278-314`).
2. **Bounded inputs:** Rubric files MUST be read with strict byte limits (`internal/policy/org_pack.go:146-166`), and skill directory names MUST pass strict validation.
3. **Monotonic policy union:** Organisation-level forbidden globs and required checks MUST be unioned monotonically with repository settings (`internal/policy/org_pack.go:316-324`) so repositories cannot weaken organisation controls.

## Verification Criteria

- Unit tests in `org_pack_test.go` verify symlink-escape rejection, bounded rubric reads, and non-weakening policy merge behaviour.
