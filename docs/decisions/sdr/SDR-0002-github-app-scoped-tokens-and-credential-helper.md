---
id: SDR-0002
title: Scoped GitHub App Installation Tokens, Credential Helper, and Private ETag Cache
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - github-app
  - credentials
  - caching
links:
  - NFR-102
  - security/threats/04-github-orgpack-remote.yaml
risk_level: high
threats:
  - "STRIDE: Information Disclosure, Elevation of Privilege, Denial of Service"
  - "OWASP Agentic: ASI03, ASI08"
  - "MITRE ATT&CK: T1552.004, T1078.004, T1499"
  - "MITRE ATLAS: AML.T0051.000"
controls:
  - "Strict 0o600 permission verification on github-app.env and RSA .pem private key"
  - "Short-lived role- and repository-scoped installation tokens via bsq gh and bsq git-credential"
  - "HTTPS github.com host/protocol restriction and CR/LF injection rejection in git-credential"
  - "0o700/0o600 atomic shared ETag REST cache with zero token persistence and rate-limit backoff"
review_by: 2027-06-11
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
  - "PR #208, PR #217, PR #224, PR #246, PR #294"
---

# SDR-0002: Scoped GitHub App Installation Tokens, Credential Helper, and Private ETag Cache

## Context

Long-lived personal access tokens (PATs) exported into agent environments grant broad account-wide permissions and risk accidental push/merge escalation or exfiltration. Simultaneously, multi-pane fleet polling (`bsq prs`, `bsq issues`, `bsq fleet`) can exhaust GitHub REST API rate limits unless responses and rate-limit state are shared locally across processes without leaking credentials on disk.

## Decision

Standardise GitHub authentication and REST caching on short-lived, least-privilege App tokens and private local cache storage:

1. **Strict host key hygiene:** `bsq gh setup` (`internal/gh/setup.go:99-118`) provisions `github-app.env` and `github-app.pem` atomically with `0o600` permissions via GitHub's App Manifest flow with minimal permissions and CSRF state verification without echoing secrets, and `verifyStrict0600File` / `loadSecureGHAppEnvFile` (`internal/gh/gh_app.go:406-445`) enforce `0o600` file permissions on both files, keeping keys strictly outside agent worktrees.
2. **Role- and repo-scoped tokens:** `GHAppTokenSource` (`internal/gh/gh_app.go:235-320`) mints short-lived installation tokens scoped to the caller's role and target repository. `mintScopedGHToken` (`internal/gh/gh_exec.go:82-131`) injects `GH_TOKEN` (stripping conflicting `GITHUB_TOKEN`) for `bsq gh`, while `RunGitCredential` (`internal/gh/gh_exec.go:177-285`) serves only `https` requests for `github.com`, rejects CR/LF injection in inputs and tokens, and treats `store`/`erase` as no-ops so tokens are never persisted to disk.
3. **Private ETag cache with zero token leakage:** `GHCache.PutEntry` (`internal/gh/gh_cache.go:185-214`) and `UpdateRateLimitFromResponse` (`internal/gh/gh_cache.go:216-305`) create cache directories with `0o700` and write JSON entries atomically with `0o600` permissions, storing only response bodies, ETags, and rate-limit metadata — never authorisation headers or tokens.

## Consequences

- **Positive:** Confines GitHub API blast radius per role and repository (`TM-EXT-002`), prevents credential persistence via Git credential helpers, and mitigates API exhaustion across concurrent panes (`TM-EXT-004`).
- **Trade-offs:** Hosts without a configured GitHub App fall back cleanly to local `gh` authentication so zero-friction OSS local workflows remain unaffected.
- **Verification:** Covered by `gh_app_test.go`, `gh_exec_test.go`, and `gh_cache_test.go`, and tracked under `NFR-102`.
