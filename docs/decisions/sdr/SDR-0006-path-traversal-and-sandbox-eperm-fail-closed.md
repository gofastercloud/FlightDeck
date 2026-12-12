---
id: SDR-0006
title: Path-Traversal Containment and Fail-Closed Local Permission Error Surfacing
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - path-traversal
  - sandbox
  - fail-closed
links:
  - NFR-106
  - security/threats/01-agent-orchestration-acp.yaml
  - security/threats/03-pwa-webauthn-push.yaml
risk_level: high
threats:
  - "STRIDE: Tampering, Information Disclosure, Denial of Service"
  - "OWASP Agentic: ASI02, ASI05"
  - "MITRE ATT&CK: T1083, T1552.001, T1562.001"
  - "MITRE ATLAS: AML.T0051.000"
controls:
  - "validateDownSessionName rejecting path separators and dot-segments in bsq down"
  - "fleetWakeDebouncePath validating project/session names against traversal before state writes"
  - "ValidateDocPath whitelist, credential denylist, and isWithinResolvedRoot symlink containment"
  - "IsPermissionError and FleetReport.LocalError surfacing EPERM/EACCES instead of silent offline/empty fallback"
review_by: 2027-06-11
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/session/down.go:112-155"
  - "internal/session/down.go:410-442"
  - "internal/fleet/fleet_wake.go:64-85"
  - "internal/bsq/config.go:1277-1290"
  - "internal/fleet/fleet.go:630-645"
  - "internal/web/browse.go:63-147"
  - "internal/web/browse.go:335-348"
  - "PR #241, PR #242, PR #248"
---

# SDR-0006: Path-Traversal Containment and Fail-Closed Local Permission Error Surfacing

## Context

BorderSquirrel manages transient state files, wake-debounce markers, session metadata, and read-only PWA document previews derived from session, project, or query names. Crafted traversal segments (`..`, `/`, `\`) in session or document identifiers could delete or overwrite arbitrary host files during `bsq down` or fleet wake persistence, or disclose credentials via PWA file browse. Additionally, when commands execute inside a restricted local sandbox (`EPERM`/`EACCES`), swallowing permission errors as "offline" or "no sessions found" masks active workers and can mislead operators or shutdown guards.

## Decision

Apply strict input path containment across state-file handlers and fail closed on local permission denials:

1. **Shutdown and wake-debounce path guards:** `validateDownSessionName` (`internal/session/down.go:410-442`) rejects empty names, path separators (`/`, `\`), `.`, and `..` before computing transient state paths to delete, and `fleetWakeDebouncePath` (`internal/fleet/fleet_wake.go:64-85`) enforces `ValidateProjectName` and rejects `..` or path separators in session names prior to writing debounce JSON.
2. **PWA document browse containment:** `ValidateDocPath` (`internal/web/browse.go:63-147`) blocks traversal, null bytes, and credential paths (`.env*`, `.pem`, `.key`, `.ssh`, `.aws`, `.gnupg`, `.netrc`), while `isWithinResolvedRoot` (`internal/web/browse.go:335-348`) enforces canonical symlink containment.
3. **Fail-closed `EPERM`/`EACCES` semantics:** `IsPermissionError` (`internal/bsq/config.go:1277-1290`) detects OS/syscall and wrapped subprocess permission failures; `FleetReport.LocalError` (`internal/fleet/fleet.go:630-645`) and `RunDown` (`internal/session/down.go:135-155`) surface these explicitly rather than reporting an empty or offline fleet.

## Consequences

- **Positive:** Prevents arbitrary file deletion/overwrite or credential disclosure via crafted names (`TM-WEB-004`, `TM-ACP-006`) and eliminates silent sandbox failure blind spots.
- **Trade-offs:** Operators running `bsq fleet` or `bsq down` inside a sandbox without socket/state access receive an explicit permission error rather than a partial view.
- **Verification:** Covered by `down_test.go`, `fleet_wake_test.go`, `perm_error_test.go`, `fleet_test.go`, and `browse_test.go`, and tracked under `NFR-106`.
