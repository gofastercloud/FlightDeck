---
id: SDR-0001
title: HMAC-SHA256 Signed Worktree Grants and PreToolUse Policy Enforcement
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - grants
  - hooks
  - authorisation
links:
  - NFR-101
  - security/threats/02-grants-hooks-governance.yaml
risk_level: critical
threats:
  - "STRIDE: Elevation of Privilege, Spoofing, Tampering"
  - "OWASP Agentic: ASI03, ASI05"
  - "MITRE ATT&CK: T1552.001, T1078, T1059.004"
  - "MITRE ATLAS: AML.T0051.000"
controls:
  - "Host-scoped 0o600 HMAC-SHA256 signing key (grant.key) inside 0o700 state directory"
  - "Fail-closed ResolveEffectiveRole rejecting missing, expired, root-escaped, or unsigned grants"
  - "In-process PreToolUse EvaluatePolicy with LexShell opaque-construct denial"
  - "Hard credential-path denylist blocking grant.key, .ssh, .aws, .netrc, and .env*"
review_by: 2027-06-11
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/policy/grant.go:73-74"
  - "internal/policy/grant.go:189-257"
  - "internal/policy/grant.go:227-273"
  - "internal/policy/policy.go:244-260"
  - "internal/policy/policy.go:724-764"
  - "internal/hook/hook.go:966-1056"
---

# SDR-0001: HMAC-SHA256 Signed Worktree Grants and PreToolUse Policy Enforcement

## Context

Autonomous coding builders execute inside shared-repository git worktrees and can invoke file-editing and shell tools across both `agy` and `claude` backends. Relying solely on prompt instructions or unverified environment variables (`BSQ_ROLE`) would allow a prompt-injected builder to widen its own file-ownership scope, escalate its role to `cto` or `cos`, or read host credentials.

## Decision

Enforce mechanical, cryptographic `PreToolUse` authorisation via host-signed `.bsq/worktree-grant.json` manifests verified in-process before tool execution:

1. **Host-only HMAC signing key:** `LoadOrCreateGrantKey` (`internal/policy/grant.go:73-74`) persists `grant.key` with strict `0o600` permissions inside a `0o700` host state directory, outside every repository worktree.
2. **Fail-closed role and scope resolution:** `ResolveEffectiveRole` (`internal/policy/grant.go:218-257`, `internal/policy/grant.go:256-272`) validates HMAC-SHA256 signature integrity, expiry, and `worktree_root` containment, failing closed on missing, expired, or forged manifests and rejecting ungranted `BSQ_ROLE` claims.
3. **Deterministic shell and credential guards:** `evalShellExec` (`internal/policy/policy.go:244-260`) parses commands with `LexShell` and immediately denies opaque shell constructs (subshells, backticks, unparsed expansions), while `isDeniedCredentialPath` (`internal/policy/policy.go:724-764`) blocks all agent access to `grant.key`, `.ssh`, `.aws`, `.netrc`, and `.env*` files.

## Consequences

- **Positive:** Eliminates reliance on prompt compliance for file-ownership boundaries and credential protection; prevents cross-worktree tampering and role spoofing (`TM-GOV-001`, `TM-GOV-002`).
- **Trade-offs:** Complex shell pipelines using subshells or command substitution are intentionally rejected for builders and must be decomposed into simple, prefix-matchable commands.
- **Verification:** Covered by unit tests in `internal/bsq` and verified via `NFR-101`.
