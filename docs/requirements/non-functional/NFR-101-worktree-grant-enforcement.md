---
id: NFR-101
title: Cryptographic Worktree Grant Enforcement and Shell Policy Isolation
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - nfr
  - grants
  - hooks
links:
  - SDR-0001
  - security/threats/02-grants-hooks-governance.yaml
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/policy/grant.go:65-80"
  - "internal/policy/grant.go:229-310"
  - "internal/policy/policy.go:222-265"
  - "internal/policy/policy.go:730-770"
  - "internal/policy/semver_guard.go:138-305"
  - "internal/hook/hook.go:712-775"
---

# NFR-101: Cryptographic Worktree Grant Enforcement and Shell Policy Isolation

## Requirement

Every autonomous agent tool call mediated by `bsq hook` MUST be authorised in-process against a valid, unexpired, HMAC-SHA256-signed `.bsq/worktree-grant.json` manifest before execution:

1. **Signing key protection:** The host HMAC signing key (`grant.key`) MUST be stored outside all git worktrees with `0o600` file permissions inside a `0o700` state directory (`internal/policy/grant.go:65-80`).
2. **Fail-closed role resolution:** Missing, expired, root-escaped, or invalidly signed grants MUST fail closed (`internal/policy/grant.go:229-310`), rejecting ungranted `BSQ_ROLE` claims.
3. **Opaque shell, credential, and release denial:** Shell tool calls containing opaque constructs (subshells, backticks, unparsed expansions) MUST be rejected by `LexShell` (`internal/policy/policy.go:222-265`), reads or writes targeting `grant.key`, `.ssh`, `.aws`, `.netrc`, or `.env*` MUST be denied (`internal/policy/policy.go:730-770`), and `git tag` / `gh release create` commands MUST pass `EvaluateSemVerGuard` (`internal/policy/semver_guard.go:290-305`, `internal/hook/hook.go:712-775`).

## Verification Criteria

- Unit tests confirm forged/expired grants, out-of-scope file globs, opaque shell constructs, and credential-path accesses are denied deterministically.
- `bsq acorn check security .` validates all linked threat anchors (`TM-GOV-001`, `TM-GOV-002`).
