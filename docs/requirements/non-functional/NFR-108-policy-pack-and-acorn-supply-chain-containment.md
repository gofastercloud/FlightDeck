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
  - "internal/bsq/org_pack.go:53-112"
  - "internal/bsq/org_pack.go:156-176"
  - "internal/bsq/org_pack.go:324-374"
  - "internal/bsq/org_pack.go:459-515"
---

# NFR-108: Org Policy Pack and Acorn Supply-Chain Containment and Monotonic Policy Union

## Requirement

External Org Policy Packs and Acorn cartridges MUST be contained within their canonical directory roots and MUST enforce non-weakening policy composition:

1. **Canonical symlink containment:** Every file, skill tree, and symlink loaded from an Org Policy Pack MUST stay within the canonical pack root (`internal/bsq/org_pack.go:53-112`, `internal/bsq/org_pack.go:324-374`).
2. **Bounded inputs:** Rubric files MUST be read with strict byte limits (`internal/bsq/org_pack.go:156-176`), and skill directory names MUST pass strict validation.
3. **Monotonic policy union:** Organisation-level forbidden globs and required checks MUST be unioned monotonically with repository settings (`internal/bsq/org_pack.go:459-515`) so repositories cannot weaken organisation controls.

## Verification Criteria

- Unit tests in `org_pack_test.go` verify symlink-escape rejection, bounded rubric reads, and non-weakening policy merge behaviour.
