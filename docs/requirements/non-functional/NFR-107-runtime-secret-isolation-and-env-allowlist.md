---
id: NFR-107
title: Headless PTY Environment Allowlist and Symlink-Safe 0o600 Secret Loading
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - nfr
  - secrets
  - runtime
links:
  - SDR-0007
  - security/threats/01-agent-orchestration-acp.yaml
  - security/threats/05-reverse-proxy-secret-boundary.yaml
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/runtime/env_filter.go:8-88"
  - "internal/bsq/secrets.go:140-153"
  - "internal/bsq/secrets.go:201-240"
---

# NFR-107: Headless PTY Environment Allowlist and Symlink-Safe 0o600 Secret Loading

## Requirement

Headless agent processes MUST NOT inherit ambient host secrets, and ephemeral tmpfs secret mounts MUST resist symlink races and accidental serialisation:

1. **Strict PTY environment allowlist:** Child PTY environments MUST be filtered through `filterBlockBaseEnv` (`internal/runtime/env_filter.go:8-88`) so only safe locale, terminal, path, and `BSQ_` keys are inherited from the host.
2. **Symlink-safe `0o600` secret loading:** `LoadSecretEnv` (`internal/bsq/secrets.go:201-240`) MUST verify `os.Lstat`, open with `syscall.O_NOFOLLOW`, confirm `os.SameFile` on the opened descriptor, and reject any file with group or other permission bits (`perm&0o077 != 0`).
3. **Secret redaction on serialisation:** `SecretBundle` JSON marshalling MUST redact all secret values (`internal/bsq/secrets.go:140-153`).

## Verification Criteria

- Unit tests in `env_filter_test.go` and `secrets_test.go` confirm non-allowlisted host credentials are stripped, symlinks and permissive modes are rejected, and JSON output contains no secret values.
