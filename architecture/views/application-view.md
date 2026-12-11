# Application and Data Viewpoint (TOGAF)

This document details the **Business/Domain**, **Application**, and **Data** viewpoints for `gofastercloud/bordersquirrel` (`bsq`), grounded in exact package interfaces and failure boundaries.

## 1. Business / Domain Viewpoint

BorderSquirrel is an OSS local-first control plane for multi-agent software engineering across macOS workstations and `linux/arm64` (`hobby-pi`) hosts.

- **Bounded Contexts:**
  - **Workspace & Session Runtime (`internal/runtime`, `internal/bsq`):** Launches isolated worktrees, allocates deterministic TCP port blocks, supervises panes (`orchestrator`, `agents`, `prs`, `tests`), and drives coding backends (`agy`, `claude`, ACP).
  - **Governance & Merge Factory (`internal/bsq`):** Enforces signed `WorktreeGrant` ownership, runs zero-context Blind Critics, and lands PRs through a bisecting Merge Queue.
  - **Domain Cartridges & Standards (`internal/acorn`, `internal/standards`):** Delivers embedded Acorn workflows and 4-tier monotonic standards without polluting target repositories.
  - **Mobile Console & Approvals (`internal/web`, `internal/webpush`):** Streams live state over SSE and collects WebAuthn-verified human approvals over Tailscale or loopback.
- **Explicit Scope Exclusions:** `bsq` does not host remote multi-tenant cloud VMs, manage external CI runners, or replace Git/GitHub as the source-of-truth code host.

## 2. Application Viewpoint (Package Map)

| Package | Responsibility | Primary Anchor |
| :--- | :--- | :--- |
| `cmd/bsq` | Single-binary CLI entrypoint delegating to `internal/cli.Main` | `cmd/bsq/main.go:14-16` |
| `internal/bsq` (Grants & Policy) | HMAC-SHA256 `WorktreeGrant` schema, role resolution, in-process `EvaluatePolicy` | `internal/bsq/grant.go:41-60`, `internal/bsq/policy.go:34-60` |
| `internal/bsq` (Critic, MQ & Cleanup) | Zero-context Critic verdicts (`PASS`/`FAIL`), bisecting Merge Queue, `verify-and-land`, lease-guarded post-merge cleanup | `internal/bsq/critic.go:30-60`, `internal/bsq/mq.go:24-60`, `internal/bsq/verify_land.go:35-57`, `internal/bsq/post_merge_cleanup.go:25-76` |
| `internal/bsq` (Fleet, Events & Lifecycle) | Cross-session Fleet Board, streaming `RexEventHub`, high-signal auto-wake & sweep, codified team rosters, specialist lifecycle, `bsq down` teardown, `EPERM`/`EACCES` surfacing, port leases & PGID reaper | `internal/bsq/fleet_board.go:27-44`, `internal/bsq/rex_events.go:19-78`, `internal/bsq/fleet_wake.go:14-62`, `internal/bsq/team.go:20-60`, `internal/bsq/specialist_lifecycle.go:15-79`, `internal/bsq/down.go:14-80`, `internal/bsq/perm_error.go:11-27`, `internal/bsq/ports.go:27-45`, `internal/bsq/reaper_unix.go:28-45` |
| `internal/bsq` (GitHub Auth, Cache & Backfill) | Scoped GitHub App JWT/installation tokens (`bsq gh`, `git-credential`), pure-stdlib REST v3 client, shared on-disk ETag cache & rate-limit backoff, declarative `bsq backfill`, stall detector | `internal/bsq/gh_app.go:26-55`, `internal/bsq/gh_exec.go:16-60`, `internal/bsq/gh_client.go:18-50`, `internal/bsq/gh_cache.go:20-78`, `internal/bsq/backfill.go:16-77`, `internal/bsq/stall.go:18-54` |
| `internal/runtime` | `Driver` seam across `rex` and Linux `headless` PTY + env allowlist | `internal/runtime/driver.go:11-50`, `internal/runtime/env_filter.go:8-50` |
| `internal/acp` | Pure-stdlib ACP v1 JSON-RPC 2.0 client over stdio bridged to `WorktreeGrant` | `internal/acp/client.go:1-50` |
| `internal/dash` | Multi-signal stall watchdog (`HEALTHY` → `SUSPECT` → `PROBE` → `AUTO_RESET` → `BACKOFF` → `BLOCKED_ESCALATED`) | `internal/dash/watchdog.go:31-50` |
| `internal/acorn` | `embed.FS` cartridge loader (`org -> user -> builtin`), governance FR/NFR/ADR/SDR validator, and Layer-1 verifiers | `internal/acorn/embed.go:8-18`, `internal/acorn/loader.go:31-70`, `internal/acorn/governance_check.go:15-95`, `internal/acorn/check_software_architect.go:41-164` |
| `internal/standards` | 4-tier monotonic standards loader (`org -> repo -> user -> builtin`, 64 KiB cap) | `internal/standards/loader.go:13-70` |
| `internal/ledger` | Append-only `flock`-serialised JSONL Run Ledger with snapshot reconciliation | `internal/ledger/store.go:16-50` |
| `internal/web` | Loopback-hardened HTTP/SSE server, WebAuthn ES256 step-up, approval engine, doc & read-only governance viewer | `internal/web/server.go:17-49`, `internal/web/approvals.go:21-50`, `internal/web/browse.go:20-50`, `internal/web/governance.go:21-60` |
| `internal/webpush` | RFC 8030 Declarative Web Push sender with VAPID + AES-128-GCM ECE | `internal/webpush/sender.go:19-50` |

## 3. Data Viewpoint

| Store | Format & Location | Concurrency & Integrity | Compaction / Lifecycle |
| :--- | :--- | :--- | :--- |
| **Run Ledger** | Append-only JSONL + snapshot (`.bsq/ledger.jsonl`) | Kernel `flock(2)` + `sync.Mutex` (`internal/ledger/store.go:24-35`), `crc32` checks, torn-line repair on `Open` | Auto-compact every `CompactEvery` events into materialised snapshot |
| **Merge Queue Store** | Versioned JSON (`MQSchemaVersion = "1.0"`) | `HEAD` SHA + `DiffSHA` + `--match-head-commit` TOCTOU guard (`internal/bsq/mq.go:38-55`) | Ejected or merged items retained in history until pruned |
| **Worktree Grant & Lease** | Signed JSON (`.bsq/worktree-grant.json`, `.bsq/worktree-lease.json`) | HMAC-SHA256 over canonical payload + `ExpiresAt` (`internal/bsq/grant.go:41-55`, `internal/bsq/post_merge_cleanup.go:31-35`) | Scoped per worktree task; invalidated on expiry, `swarm kill`, or post-merge cleanup |
| **Fleet Board & Wake State** | Append-only JSONL + per-session wake debounce JSON | `flock` + 16-byte `crypto/rand` `MsgID` deduplication (`internal/bsq/fleet_board.go:27-44`, `internal/bsq/fleet_wake.go:33-36`) | Read cursors (`--unread --mark-read`) per session; `30s` debounce & `5m` rewake cooldown |
| **GitHub REST ETag Cache** | Shared on-disk JSON cache + rate-limit state | `60s` freshness TTL + `If-None-Match` conditional `304` revalidation (`internal/bsq/gh_cache.go:20-58`) | Shared across panes (`prs`, `watch`, `stats`, `web`); proactively backs off when remaining quota `< 50` |
| **Port Leases** | JSON + sibling lock (`port-leases.json`) | `port-leases.lock` + PID/PGID heartbeat (`internal/bsq/ports.go:20-37`) | Released and reaped on worktree teardown or `bsq down` |
| **WebAuthn Credentials** | JSON (`0600` file mode) | `WebAuthnCredsFileMode = 0o600` (`internal/web/webauthn.go:39`), single-use challenge map (`<= 1024`) | Challenges expire after `60s` (`step-up`) or `2m` (`register`) |

## 4. Synchronous vs Asynchronous Boundaries & Failure Modes

- **Synchronous `PreToolUse` Hooks (`internal/bsq/policy.go:34-60`):** Execute strictly in-process with zero network calls. Missing grants or unparseable arguments fail closed (`Allowed: false`).
- **Asynchronous Approvals (`internal/web/approvals.go:22-50`):** `ChannelRexOSC`, `ChannelIPC`, and `ChannelEscalation` items persist in the Run Ledger, fan out to SSE clients and `webpush.Sender`, and resolve idempotently (`ErrConflict` -> HTTP `409` on concurrent resolution).
- **ACP Subprocess Stdio (`internal/acp/client.go:30-34`):** Bounded `stderr` capture (`defaultStderrMaxBytes = 32 KiB`), `64 KiB` read buffer, and `2s` graceful close timeout (`defaultCloseGrace`) before `SIGKILL`.
