---
id: SDR-0007
title: Ephemeral 0o600 Tmpfs Secret Mounts and Headless PTY Environment Allowlist
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - secrets
  - runtime
  - pty
links:
  - NFR-107
  - security/threats/01-agent-orchestration-acp.yaml
  - security/threats/05-reverse-proxy-secret-boundary.yaml
risk_level: high
threats:
  - "STRIDE: Information Disclosure, Elevation of Privilege, Tampering"
  - "OWASP Agentic: ASI03, ASI05"
  - "MITRE ATT&CK: T1552.001, T1059.004, T1055"
  - "MITRE ATLAS: AML.T0051.000"
controls:
  - "filterBlockBaseEnv stripping host environment variables down to an explicit safe allowlist"
  - "LoadSecretEnv verifying os.Lstat, syscall.O_NOFOLLOW, os.SameFile, and strict 0o600 file mode"
  - "SecretBundle JSON marshalling redacting all secret values"
review_by: 2027-06-11
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/runtime/env_filter.go:8-88"
  - "internal/runtime/pty_linux.go:109-145"
  - "internal/bsq/secrets.go:140-153"
  - "internal/bsq/secrets.go:201-240"
  - "PR #183"
---

# SDR-0007: Ephemeral 0o600 Tmpfs Secret Mounts and Headless PTY Environment Allowlist

## Context

Headless Linux PTY blocks spawn child agent processes from the control-plane host. Inheriting `os.Environ()` wholesale leaks unrelated host API keys, cloud credentials, or session tokens into every child process. Similarly, mounting ephemeral session secrets from `$XDG_RUNTIME_DIR/bsq/secrets/<session>.env` without symlink-race and permission checks would expose secrets to local race attacks or accidental JSON log serialisation.

## Decision

Restrict child PTY environments to a minimal allowlist and harden ephemeral tmpfs secret loading against symlink races and accidental serialisation:

1. **PTY environment allowlist:** `filterBlockBaseEnv` and `buildBlockEnvFrom` (`internal/runtime/env_filter.go:8-88`) strip host environment variables to an explicit safe allowlist (`PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, `TERM`, `LANG`, `TMPDIR`, `TZ`, `SSH_AUTH_SOCK`, and `LC_`, `XDG_`, `BSQ_` prefixes) before spawning headless PTY blocks (`internal/runtime/pty_linux.go:109-145`).
2. **Symlink-safe `0o600` secret loading:** `LoadSecretEnv` (`internal/bsq/secrets.go:201-240`) verifies the target with `os.Lstat` (rejecting symlinks and non-regular files), opens with `syscall.O_NOFOLLOW`, re-checks `os.SameFile` against `fstat`, and rejects any file granting group or other permissions (`perm&0o077 != 0`).
3. **Redacted secret serialisation:** `SecretBundle` (`internal/bsq/secrets.go:140-153`) redacts all secret values on JSON marshalling so diagnostic snapshots cannot leak raw tokens.

## Consequences

- **Positive:** Eliminates ambient credential inheritance into headless agent processes and prevents symlink-swap or log-serialisation exfiltration (`TM-ACP-003`, `TM-HCP-002`).
- **Trade-offs:** Any intentional custom environment variable required by a headless child process must be passed explicitly via `extra` block configuration or prefixed with `BSQ_`.
- **Verification:** Covered by `env_filter_test.go` and `secrets_test.go`, and tracked under `NFR-107`.
