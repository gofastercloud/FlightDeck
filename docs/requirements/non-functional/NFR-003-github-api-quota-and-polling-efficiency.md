---
id: NFR-003
title: GitHub API Quota Conservation, Shared ETag Caching, and Rate-Limit Backoff
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
tags:
  - performance
  - rate-limit
  - github
  - caching
links:
  - FR-006
  - ADR-0005
  - architecture/views/operations-nfrs-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/bsq/gh_cache.go:20-78"
  - "internal/bsq/gh_client.go:18-50"
  - "PR #246"
---

# NFR-003: GitHub API Quota Conservation, Shared ETag Caching, and Rate-Limit Backoff

## Requirement Statement

BorderSquirrel MUST conserve GitHub REST API quota across concurrent panes and processes (`bsq prs`, `bsq watch`, `bsq stats`, `bsq web`) using a shared on-disk ETag cache, conditional `If-None-Match` requests, proactive low-quota backoff, and jittered polling intervals.

## Measurable Targets

| Metric | Target | Enforcement / Verification |
| :--- | :--- | :--- |
| Cache freshness window | `60s` default TTL (`DefaultGHCacheTTL`) before revalidation | `internal/bsq/gh_cache.go:22` |
| Conditional revalidation | `If-None-Match` ETag header sent on stale reads (`304 Not Modified` consumes 0 quota) | `internal/bsq/gh_cache.go:33-35` |
| Proactive low-quota floor | Engage backoff when remaining quota drops below `50` (`DefaultGHLowQuotaThreshold`) | `internal/bsq/gh_cache.go:25` |
| Fallback rate-limit backoff | `60s` minimum backoff when `403`/`429` omits reset headers | `internal/bsq/gh_cache.go:28` |
| HTTP client bounds | `15s` request timeout; `4 MiB` max response body (`ghClientMaxRespBytes`) | `internal/bsq/gh_client.go:22-43` |

## Failure Boundary & Trade-Offs

- When rate-limited, `GHClient` returns a typed `*GHRateLimitError` formatted as `rate-limited — resets HH:MM` (`internal/bsq/gh_cache.go:52-78`) so TUI and web surfaces display a clear status banner without hammering GitHub.
- Explicit operator refreshes (`WithGHForceRefresh`) bypass the `60s` TTL while still sending `If-None-Match` ETags and respecting active rate-limit backoff.
