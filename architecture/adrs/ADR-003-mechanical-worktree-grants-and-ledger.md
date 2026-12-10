# ADR-003: Mechanical Worktree Grants and Crash-Durable Run Ledger

- **Status:** Accepted
- **Date:** 2026-12-11

## Context
Prompt-level instructions telling agents not to edit unowned files, merge PRs, or run destructive commands fail under context pressure or indirect prompt injection (`security/README.md:28-36`). Additionally, agent crashes or host reboots must not lose pending human approvals, sequence ordering, or leave orphaned background listeners holding TCP ports.

## Decision
BorderSquirrel replaces trust-based prompt guardrails with mechanical in-process enforcement and crash-durable state:
- **Signed `WorktreeGrant` (`internal/bsq/grant.go:41-55`):** Host-issued JSON manifest binding `Role`, `TaskID`, `AgentID`, canonical `WorktreeRoot` (`filepath.EvalSymlinks`), `AllowedGlobs`, `DeniedGlobs`, and `ExpiresAt` with an HMAC-SHA256 `Signature`.
- **In-Process `PreToolUse` Gate (`internal/bsq/policy.go:34-60`):** Normalises tool invocations across `agy`, `claude`, and ACP (`internal/acp/client.go:1-24`) into `ToolAction` (`ActionFileRead`, `ActionFileWrite`, `ActionShellExec`, `ActionSwarmSpawn`) and evaluates `PolicyRequest` fail-closed.
- **Append-Only Run Ledger (`internal/ledger/store.go:18-35`):** Persists events to `.bsq/ledger.jsonl` under kernel `flock(2)` serialisation, `crc32` integrity, torn-final-line repair on `Open`, and periodic snapshot compaction.
- **Port Leases & PGID Reaping (`internal/bsq/ports.go:27-37`, `internal/bsq/reaper_unix.go:28-45`):** Allocates contiguous loopback port blocks per worktree and reaps entire process groups (`PGID`) on teardown.

## Consequences
- **Positive:** Compromised or confused builders cannot write outside owned globs, forge roles, or leak orphaned servers across worktree teardown.
- **Negative:** Requires issuing and refreshing grants per worktree task and maintaining deterministic shell-lexer coverage (`internal/bsq/shell_lex.go`) for compound commands.
- **Operational:** When a grant expires or fails HMAC verification, `EvaluatePolicy` denies tool execution immediately until the host re-issues a valid grant.

## Alternatives Considered
- **Container-per-builder isolation (Docker/microVMs):** Rejected as the sole local default because it adds heavy runtime overhead on macOS and `hobby-pi` ARM64 hosts, though headless Linux PTY (`internal/runtime/pty_linux.go`) complements grants with allowlisted environment filtering (`internal/runtime/env_filter.go:40-50`).
- **Mutable JSON state files without `flock`:** Rejected due to torn writes and lost updates under concurrent CLI, web server, and hook invocations.
