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
  - "internal/bsq/secrets.go:123-134"
  - "internal/bsq/secrets.go:163-210"
---

# NFR-107: Headless PTY Environment Allowlist and Symlink-Safe 0o600 Secret Loading

## Requirement

Ephemeral tmpfs secret mounts MUST resist symlink races and accidental serialisation (the headless Linux PTY runtime and its environment allowlist were retired in Wave 1 `#289`):

1. **Symlink-safe `0o600` secret loading:** `LoadSecretEnv` (`internal/bsq/secrets.go:163-210`) MUST verify `os.Lstat`, open with `syscall.O_NOFOLLOW`, confirm `os.SameFile` on the opened descriptor, and reject any file with group or other permission bits (`perm&0o077 != 0`).
2. **Secret redaction on serialisation:** `SecretBundle` JSON marshalling MUST redact all secret values (`internal/bsq/secrets.go:123-134`).

## Verification Criteria

- Unit tests in `secrets_test.go` confirm symlinks and permissive modes are rejected, and JSON output contains no secret values.
