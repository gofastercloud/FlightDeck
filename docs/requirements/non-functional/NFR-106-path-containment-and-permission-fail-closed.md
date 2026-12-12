---
id: NFR-106
title: Input Path Containment and Fail-Closed Local Permission Error Reporting
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - nfr
  - path-traversal
  - sandbox
links:
  - SDR-0006
  - security/threats/01-agent-orchestration-acp.yaml
  - security/threats/03-pwa-webauthn-push.yaml
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/session/down.go:135-155"
  - "internal/session/down.go:310-335"
  - "internal/fleet/fleet_wake.go:64-85"
  - "internal/bsq/config.go:1277-1290"
  - "internal/fleet/fleet.go:630-645"
  - "internal/web/browse.go:63-147"
---

# NFR-106: Input Path Containment and Fail-Closed Local Permission Error Reporting

## Requirement

All filesystem operations derived from session, project, or document identifiers MUST block path traversal, and local sandbox permission errors MUST fail closed rather than silently degrading:

1. **Session and project path guards:** `bsq down` (`internal/session/down.go:310-335`) and fleet auto-wake debounce persistence (`internal/fleet/fleet_wake.go:64-85`) MUST reject empty identifiers, path separators (`/`, `\`), and dot-segments (`.`, `..`) before resolving state file paths.
2. **PWA file browse containment:** Document browse endpoints MUST enforce strict path whitelists, credential denylists, and canonical symlink containment (`internal/web/browse.go:63-147`).
3. **Fail-closed `EPERM`/`EACCES` surfacing:** Local filesystem or socket permission failures MUST be detected via `IsPermissionError` (`internal/bsq/config.go:1277-1290`) and surfaced explicitly by `FleetReport.LocalError` (`internal/fleet/fleet.go:630-645`) and `RunDown` (`internal/session/down.go:135-155`) instead of reporting offline or empty state.

## Verification Criteria

- Unit tests in `down_test.go`, `fleet_wake_test.go`, `perm_error_test.go`, `fleet_test.go`, and `browse_test.go` verify traversal rejection and explicit `EPERM`/`EACCES` error propagation.
