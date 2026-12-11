---
id: NFR-005
title: Explicit Surfacing of Local Filesystem and Socket Permission Errors
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
tags:
  - observability
  - diagnostics
  - fail-loud
  - permissions
links:
  - FR-005
  - architecture/views/operations-nfrs-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/bsq/perm_error.go:11-27"
  - "PR #241"
---

# NFR-005: Explicit Surfacing of Local Filesystem and Socket Permission Errors

## Requirement Statement

BorderSquirrel MUST detect local `EPERM` and `EACCES` filesystem or socket failures (whether returned as typed Go/syscall errors or wrapped in subprocess/Rex diagnostics) and surface them explicitly as permission errors instead of silently misreporting live sessions as offline or fleet listings as empty.

## Measurable Targets

| Metric | Target | Enforcement / Verification |
| :--- | :--- | :--- |
| Typed error classification | Matches `os.ErrPermission`, `fs.ErrPermission`, `syscall.EPERM`, and `syscall.EACCES` | `internal/bsq/perm_error.go:18-22` |
| Subprocess error classification | Matches wrapped `"operation not permitted"` and `"permission denied"` strings case-insensitively | `internal/bsq/perm_error.go:24-26` |
| Operator visibility | Fleet and status commands return an actionable permission error rather than an empty/offline snapshot | `internal/bsq/perm_error.go:11-27` |

## Failure Boundary & Trade-Offs

- Sandboxed agent invocations or restricted daemon environments cannot access host Rex sockets; failing loud distinguishes sandbox/ACL restrictions from genuinely stopped sessions and prevents spurious wake or recovery attempts.
