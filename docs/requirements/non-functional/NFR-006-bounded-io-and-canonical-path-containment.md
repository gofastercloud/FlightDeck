---
id: NFR-006
title: Bounded I/O Reads and Canonical Path Containment Across All File Surfaces
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
tags:
  - reliability
  - containment
  - bounded-io
  - canonicalisation
links:
  - FR-002
  - FR-004
  - FR-008
  - architecture/views/security-trust-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/standards/loader.go:13-70"
  - "internal/acorn/loader.go:19-70"
  - "internal/acorn/check_software_architect.go:42-125"
  - "internal/acorn/governance_check.go:360-455"
  - "internal/web/browse.go:20-50"
  - "internal/bsq/secrets.go:17-45"
  - "internal/bsq/gh_client.go:22-25"
---

# NFR-006: Bounded I/O Reads and Canonical Path Containment Across All File Surfaces

## Requirement Statement

BorderSquirrel MUST bound every file, subprocess, and HTTP read with explicit size caps and canonicalise all repository, standards, Acorn, and governance paths via `filepath.EvalSymlinks` to guarantee root containment and prevent memory exhaustion or symlink-escape traversal.

## Measurable Targets

| Surface | Hard Bound | Path Containment | Anchor |
| :--- | :--- | :--- | :--- |
| Standards layer files | `64 KiB` max per layer | Symlink-escape rejection | `internal/standards/loader.go:13-14` |
| Acorn embedded skills & check files | `512 KiB` max | `filepath.EvalSymlinks` + `pathWithinRoot` | `internal/acorn/loader.go:19`, `internal/acorn/check_software_architect.go:51-125` |
| Web doc & governance browser | `MaxDocBytes = 512 KiB` | Canonical root check (`ErrDocForbidden`) | `internal/web/browse.go:20-50` |
| Ephemeral secret bundles | `maxSecretEnvBytes = 1 MiB` | `0600` file check + `Scrub` zeroing | `internal/bsq/secrets.go:17-45` |
| GitHub REST responses | `ghClientMaxRespBytes = 4 MiB` | Bounded `io.LimitReader` | `internal/bsq/gh_client.go:22` |
| ACP subprocess stderr | `defaultStderrMaxBytes = 32 KiB` | `64 KiB` read buffer, `2s` close grace | `internal/acp/client.go:30-34` |

## Failure Boundary & Trade-Offs

- Any oversized document, oversized standards file, or symlink resolving outside its canonical root aborts fail-closed with a structured diagnostic path rather than silently truncating or following untrusted links.
