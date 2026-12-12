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
  - "internal/policy/org_pack.go:57-100"
  - "internal/policy/org_pack.go:147-166"
  - "internal/policy/org_pack.go:263-297"
  - "internal/policy/org_pack.go:299-324"
  - "internal/gate/linters.go:90-198"
  - "internal/acorn/verifier.go:45-144"
---

# NFR-108: Org Policy Pack and Acorn Supply-Chain Containment and Monotonic Policy Union

## Requirement

External Org Policy Packs and Acorn cartridges MUST be contained within their canonical directory roots and MUST enforce non-weakening policy composition:

1. **Canonical symlink containment:** Every file, skill tree, and symlink loaded from an Org Policy Pack or Acorn cartridge MUST stay within its canonical root (`internal/policy/org_pack.go:57-100`, `internal/policy/org_pack.go:263-297`, `internal/acorn/verifier.go:45-144`).
2. **Bounded inputs:** Rubric files and verifier targets MUST be read with strict byte limits (`internal/policy/org_pack.go:147-166`, `internal/acorn/verifier.go:45-144`), and skill directory names MUST pass strict validation.
3. **Monotonic policy and linter union:** Organisation-level forbidden globs, required checks, and declarative linters MUST be unioned monotonically with repository settings (`internal/policy/org_pack.go:299-324`, `internal/gate/linters.go:90-198`) so repositories cannot weaken organisation controls.

## Verification Criteria

- Unit tests in `org_pack_test.go` verify symlink-escape rejection, bounded rubric reads, and non-weakening policy merge behaviour.
