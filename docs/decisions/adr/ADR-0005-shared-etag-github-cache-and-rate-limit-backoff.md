---
id: ADR-0005
title: Shared On-Disk GitHub REST ETag Cache and Proactive Rate-Limit Backoff
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
tags:
  - github
  - caching
  - rate-limit
  - performance
links:
  - FR-006
  - NFR-003
  - architecture/views/operations-nfrs-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/bsq/gh_cache.go:20-78"
  - "internal/bsq/gh_client.go:18-50"
  - "internal/bsq/gh_app.go:26-55"
  - "PR #246"
---

# ADR-0005: Shared On-Disk GitHub REST ETag Cache and Proactive Rate-Limit Backoff

## Context

In a multi-repo BorderSquirrel fleet, `bsq prs`, `bsq watch`, `bsq stats`, and `bsq web` independently poll GitHub REST endpoints for open pull requests, check suites, review comments, and issues. Uncached polling across several live panes rapidly exhausts GitHub's hourly REST API quota, triggering `403`/`429` failures that stall PR boards and proactive watches.

## Decision

Introduce a shared on-disk ETag cache (`GHCache`, `internal/bsq/gh_cache.go:20-78`) wired directly into the pure-stdlib `GHClient` (`internal/bsq/gh_client.go:18-50`), combined with longer jittered polling intervals and proactive rate-limit backoff:

- Serve fresh GET responses from disk within `DefaultGHCacheTTL` (`60s`) across all `bsq` processes.
- Send `If-None-Match` ETags on stale or forced (`WithGHForceRefresh`) reads so unchanged resources return `304 Not Modified` at zero GitHub quota cost.
- Engage shared backoff whenever remaining quota falls below `DefaultGHLowQuotaThreshold` (`50`) or on `403`/`429` responses, surfacing a typed `*GHRateLimitError` (`rate-limited — resets HH:MM`) until reset.

## Consequences

- **Positive:** Dramatically reduces GitHub REST quota consumption across multi-pane fleets; prevents thundering-herd retries during rate-limit windows; requires no background cache daemon.
- **Negative:** Cached views may lag remote GitHub state by up to `60s` unless an operator triggers an explicit force-refresh (`r` in `bsq prs`).

## Alternatives Considered

- **In-memory per-process cache only:** Rejected because each Rex pane (`prs`, `watch`, `web`) runs in a separate `bsq` process and would duplicate identical GitHub GET requests.
- **Switch exclusively to GitHub GraphQL API:** Rejected because GraphQL lacks free HTTP `304 Not Modified` ETag revalidation and complicates incremental REST pagination and timeline provenance checks.
