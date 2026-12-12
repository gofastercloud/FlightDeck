---
id: FR-006
title: Scoped GitHub App Authentication and Shared ETag-Cached REST Client
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - github
  - auth
  - cache
  - rate-limit
links:
  - ADR-0005
  - NFR-003
  - architecture/views/application-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/gh/gh_app.go:26-55"
  - "internal/gh/gh_exec.go:16-60"
  - "internal/gh/gh_client.go:18-50"
  - "internal/gh/gh_cache.go:20-78"
  - "internal/fleet/watch.go:47-60"
  - "PR #208"
  - "PR #217"
  - "PR #224"
  - "PR #246"
---

# FR-006: Scoped GitHub App Authentication and Shared ETag-Cached REST Client

## Requirement Statement

BorderSquirrel MUST mint short-lived, role-scoped GitHub App installation tokens when host-configured (falling back cleanly to local `gh` authentication when unconfigured) and route read-heavy GitHub REST queries through a pure-stdlib client backed by a shared ETag cache and rate-limit backoff controller.

## Functional Capabilities

1. **Role-Scoped GitHub App Auth & Credential Helper (`internal/gh/gh_app.go:26-55`, `internal/gh/gh_exec.go:16-60`, `internal/gh/setup.go:37-79`):**
   - `bsq gh setup` provides a guided loopback GitHub App Manifest flow (CSRF-checked, `0600` key/env persistence in `ResolveGHAppConfigDir`, zero secret echoing) as the primary auth setup path, with `--verify` to auto-discover installation IDs.
   - `GHAppTokenSource` signs RS256 JWTs using a host-scoped `0600` RSA private key (never stored inside a repo or passed via `rex --env`) and mints 1-hour installation tokens scoped to the active role and target repositories.
   - `bsq gh` and `bsq git-credential` inject the minted token transparently and fall back to local `gh` credentials when no GitHub App is configured.
2. **Pure-Stdlib GitHub REST v3 Client (`internal/gh/gh_client.go:18-50`):**
   - `GHClient` executes bounded (`4 MiB` max response, `15s` timeout) REST v3 calls for pull requests, check suites, review comments, issues, and timeline provenance (`internal/fleet/watch.go:47-60`).
3. **Shared ETag Cache & Rate-Limit Backoff (`internal/gh/gh_cache.go:20-78`):**
   - `GHCache` caches GET responses across `bsq` panes and processes with a `60s` default TTL (`DefaultGHCacheTTL`), sends `If-None-Match` conditional headers to leverage free `304 Not Modified` responses, and supports `WithGHForceRefresh` for explicit operator refresh while still preserving ETags and backoff.
   - When remaining quota drops below `DefaultGHLowQuotaThreshold` (`50`) or GitHub returns `403`/`429`, `GHRateLimitError` engages backoff until `ResetAt` (or a `60s` fallback window) and surfaces a concise `rate-limited — resets HH:MM` status banner.

## Acceptance Criteria

- When GitHub App configuration is absent, `bsq gh` falls back transparently to local `gh` auth; when partially configured or when key permissions exceed `0600`, it fails closed with an actionable diagnostic.
- Repeated `bsq prs`, `bsq fleet watch`, and `bsq report stats` reads reuse fresh cached entries within `60s` and issue conditional `If-None-Match` requests thereafter.
- Rate-limit exhaustion halts further outbound polling until reset rather than hammering the GitHub API.
