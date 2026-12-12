---
id: NFR-102
title: GitHub App Token Scoping, Credential Helper Safety, and Private ETag Cache
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - nfr
  - github-app
  - credentials
links:
  - SDR-0002
  - security/threats/04-github-orgpack-remote.yaml
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/gh/gh_app.go:235-320"
  - "internal/gh/gh_app.go:406-445"
  - "internal/gh/gh_exec.go:82-131"
  - "internal/gh/gh_exec.go:177-285"
  - "internal/gh/gh_cache.go:185-214"
  - "internal/gh/gh_cache.go:216-305"
  - "internal/gh/setup.go:99-118"
---

# NFR-102: GitHub App Token Scoping, Credential Helper Safety, and Private ETag Cache

## Requirement

GitHub API authentication and local REST caching MUST uphold least-privilege credential scoping and prevent secret leakage on disk:

1. **Private key hygiene:** `github-app.env` and the GitHub App RSA `.pem` key (provisioned via `bsq gh setup` or manually) MUST enforce strict `0o600` file permissions and remain outside agent worktrees (`internal/gh/gh_app.go:406-445`, `internal/gh/setup.go:99-118`), with zero secret material echoed to stdout/stderr.
2. **Scoped short-lived tokens:** `bsq gh` and `bsq git-credential` MUST mint installation tokens scoped to the active role and target repository (`internal/gh/gh_app.go:235-320`, `internal/gh/gh_exec.go:82-131`), serving `git-credential` strictly for `https://github.com`, rejecting CR/LF injection, and never persisting tokens on `store`/`erase` (`internal/gh/gh_exec.go:177-285`).
3. **Private REST cache with zero token storage:** The shared local ETag and rate-limit cache MUST enforce `0o700` directory and `0o600` file permissions (`internal/gh/gh_cache.go:185-214`, `internal/gh/gh_cache.go:216-305`) and MUST never persist `Authorization` headers or bearer tokens.

## Verification Criteria

- Automated tests verify permissive key modes are rejected, `git-credential` refuses non-`github.com` hosts and CR/LF payloads, and cached JSON files use `0o700`/`0o600` modes with zero token material.
