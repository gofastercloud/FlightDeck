# Application and Data Viewpoint (TOGAF)

This document details the **Business/Domain**, **Application**, and **Data** viewpoints for `gofastercloud/bordersquirrel` (`bsq`), grounded in exact package interfaces and failure boundaries.

## 1. Business / Domain Viewpoint

BorderSquirrel is an OSS local-first control plane for multi-agent software engineering across macOS workstations and `linux/arm64` (`hobby-pi`) hosts.

- **Bounded Contexts:**
  - **Workspace, Session & Fleet Runtime (`internal/session`, `internal/fleet`, `internal/bsq`, `internal/rexosc`):** Launches isolated worktrees, allocates deterministic TCP port blocks, supervises Rex panes (`orchestrator`, `agents`, `prs`, `tests`), drives coding backends (`agy`, `claude`), streams `RexEventHub`, and orchestrates post-rollout recovery capsules and PM-mode relaunch.
  - **Governance, Policy, SemVer & Merge Factory (`internal/policy`, `internal/gate`, `internal/semver`, `internal/hook`):** Enforces signed `WorktreeGrant` ownership and SemVer monotonicity in `PreToolUse`, runs zero-context Blind Critics and the declarative linter registry, and lands PRs through a bisecting Merge Queue (`bsq review land`).
  - **Domain Cartridges & Standards (`internal/acorn`, `internal/standards`, `internal/spec`):** Delivers embedded Acorn workflows, the declarative 6-primitive verifier engine, and 4-tier monotonic standards without polluting target repositories.
  - **Mobile Console, Kanban & Approvals (`internal/web`, `internal/webpush`, `internal/boards`, `internal/report`):** Serves the centralised 6-column Kanban project board, intent-first approval summaries, WebAuthn (`residentKey: preferred`) step-up approvals, and read-only governance viewer over Tailscale or loopback.
- **Explicit Scope Exclusions:** `bsq` does not host remote multi-tenant cloud VMs, manage external CI runners, or replace Git/GitHub as the source-of-truth code host.

## 2. Application Viewpoint (25-Package Layered DAG)

Following the Wave 5–7 core diet, `bsq` is organised into a strict acyclic 25-package DAG (`cmd/bsq` + 24 `internal/*` packages):

| Layer | Package | Responsibility | Primary Anchor |
| :--- | :--- | :--- | :--- |
| **L4 (Entry)** | `cmd/bsq` | Single-binary CLI entrypoint delegating to `internal/cli.Main` | `cmd/bsq/main.go:14-16` |
| **L4 (Entry)** | `internal/cli` | 14-command visible CLI surface, `bsq internal` plumbing, and 39-command compat matrix | `internal/cli/cli.go:46-98`, `internal/cli/cli_compat_matrix_test.go:17-84` |
| **L4 (Web)** | `internal/web` | Loopback-hardened HTTP/SSE server, 6-column Kanban board, intent-first approvals, WebAuthn (`residentKey: preferred`), doc & governance viewer | `internal/web/server.go:17-49`, `internal/web/kanban.go:18-58`, `internal/web/approval_summary.go:18-80`, `internal/web/webauthn.go:295`, `internal/web/browse.go:20-54` |
| **L3 (Orch)** | `internal/hook` | `PreToolUse` / `Stop` / `SessionStart` hook handlers, SemVer guard wiring, repo map injection | `internal/hook/hook.go:755-775`, `internal/hook/hook_repomap.go` |
| **L3 (Orch)** | `internal/gate` | Zero-context Critic (`PASS`/`FAIL`), declarative linter registry, bisecting Merge Queue, `bsq review land` | `internal/gate/critic.go:30-60`, `internal/gate/linters.go:61-80`, `internal/gate/mq.go:24-60`, `internal/gate/verify_land.go:35-57` |
| **L3 (Orch)** | `internal/session` | Codified team rosters, `bsq up`/`down`/`reset`, port leases, PGID reaper, backfill, post-merge cleanup | `internal/session/team.go:20-60`, `internal/session/down.go:14-80`, `internal/session/ports.go:27-45`, `internal/session/reaper_unix.go:28-45`, `internal/session/backfill.go:16-77`, `internal/session/post_merge_cleanup.go:25-76` |
| **L3 (Orch)** | `internal/fleet` | Cross-session Fleet Board, streaming `RexEventHub`, high-signal auto-wake & sweep, post-rollout recovery capsule & PM-mode relaunch | `internal/fleet/fleet_board.go:27-44`, `internal/fleet/rex_events.go:19-78`, `internal/fleet/fleet_wake.go:14-62`, `internal/fleet/rollout_resume.go:19-53` |
| **L3 (Orch)** | `internal/boards` | Live `bsq prs`, `bsq issues`, and `bsq tests` pane dashboards | `internal/boards/prs.go`, `internal/boards/issues.go`, `internal/boards/tests.go` |
| **L3 (Orch)** | `internal/report` | Executive summary, delivery/quality stats, and telemetry retrospectives | `internal/cli/summary_cmd.go`, `internal/cli/stats_cmd.go` |
| **L2 (Domain)** | `internal/policy` | HMAC-SHA256 `WorktreeGrant`, in-process `EvaluatePolicy`, `EvaluateSemVerGuard`, monotonic `OrgPackPolicy` | `internal/policy/grant.go:41-60`, `internal/policy/policy.go:34-60`, `internal/policy/semver_guard.go:245-305`, `internal/policy/org_pack.go:23-45` |
| **L2 (Domain)** | `internal/gh` | Guided `bsq gh setup`, GitHub App JWT/installation tokens, pure-stdlib REST v3 client, shared ETag cache & backoff | `internal/gh/setup.go:37-79`, `internal/gh/gh_app.go:26-55`, `internal/gh/gh_exec.go:16-60`, `internal/gh/gh_client.go:18-50`, `internal/gh/gh_cache.go:20-78` |
| **L2 (Domain)** | `internal/dash` | Live agent/`/swarm` dashboard, Blinkt! GPIO driver, multi-signal stall watchdog | `internal/dash/watchdog.go:31-50`, `internal/dash/scanner.go` |
| **L2 (Domain)** | `internal/eval` | Deterministic 5-task golden benchmark harness | `internal/eval/eval.go`, `internal/eval/report.go` |
| **L2 (Domain)** | `internal/webpush` | RFC 8030 Declarative Web Push sender with VAPID + AES-128-GCM ECE | `internal/webpush/sender.go:19-50` |
| **L1 (Core)** | `internal/bsq` | Leaf helpers, `IsPermissionError`, unified `launchd`/`systemd` daemon manager, ephemeral secret bundles, Rex client | `internal/bsq/config.go:835-845`, `internal/bsq/daemon.go:35-60`, `internal/bsq/secrets.go:17-45` |
| **L1 (Core)** | `internal/acorn` | `embed.FS` cartridge loader (`org -> user -> builtin`), governance validator, and declarative 6-primitive verifier | `internal/acorn/embed.go:8-18`, `internal/acorn/loader.go:31-70`, `internal/acorn/governance_check.go:15-58`, `internal/acorn/verifier.go:42-117` |
| **L1 (Core)** | `internal/telemetry` | Tool activity, token/cache, and quota telemetry aggregation | `internal/telemetry/` |
| **L0 (Leaf)** | `internal/ledger`, `internal/lsp`, `internal/repomap`, `internal/rexosc`, `internal/roles`, `internal/semver`, `internal/spec`, `internal/standards` | Zero-internal-dependency foundations: `flock` Run Ledger, LSP client, AST repomap, OSC 7501 status, role constants, SemVer parser/bump engine, spec contracts, 4-tier monotonic standards | `internal/ledger/store.go:16-50`, `internal/rexosc/status.go:24-33`, `internal/semver/semver.go:1-60`, `internal/standards/loader.go:13-70` |

## 3. Data Viewpoint

| Store | Format & Location | Concurrency & Integrity | Compaction / Lifecycle |
| :--- | :--- | :--- | :--- |
| **Run Ledger** | Append-only JSONL + snapshot (`.bsq/ledger.jsonl`) | Kernel `flock(2)` + `sync.Mutex` (`internal/ledger/store.go:24-35`), `crc32` checks, torn-line repair on `Open` | Auto-compact every `CompactEvery` events into materialised snapshot |
| **Merge Queue Store** | Versioned JSON (`MQSchemaVersion = "1.0"`) | `HEAD` SHA + `DiffSHA` + `--match-head-commit` TOCTOU guard (`internal/gate/mq.go:38-55`) | Ejected or merged items retained in history until pruned |
| **Worktree Grant & Lease** | Signed JSON (`.bsq/worktree-grant.json`, `.bsq/worktree-lease.json`) | HMAC-SHA256 over canonical payload + `ExpiresAt` (`internal/policy/grant.go:41-55`, `internal/session/post_merge_cleanup.go:31-35`) | Scoped per worktree task; invalidated on expiry, `swarm kill`, or post-merge cleanup |
| **Fleet Board & Wake State** | Append-only JSONL + per-session wake debounce JSON | `flock` + 16-byte `crypto/rand` `MsgID` deduplication (`internal/fleet/fleet_board.go:27-44`, `internal/fleet/fleet_wake.go:33-36`) | Read cursors (`--unread --mark-read`) per session; `30s` debounce & `5m` rewake cooldown |
| **GitHub REST ETag Cache** | Shared on-disk JSON cache + rate-limit state | `60s` freshness TTL + `If-None-Match` conditional `304` revalidation (`internal/gh/gh_cache.go:20-58`) | Shared across panes (`prs`, `watch`, `stats`, `web`); proactively backs off when remaining quota `< 50` |
| **Port Leases** | JSON + sibling lock (`port-leases.json`) | `port-leases.lock` + PID/PGID heartbeat (`internal/session/ports.go:20-37`) | Released and reaped on worktree teardown or `bsq down` |
| **WebAuthn Credentials** | JSON (`0600` file mode) | `WebAuthnCredsFileMode = 0o600` (`internal/web/webauthn.go:39`), single-use challenge map (`<= 1024`) | Challenges expire after `60s` (`step-up`) or `2m` (`register`) |

## 4. Synchronous vs Asynchronous Boundaries & Failure Modes

- **Synchronous `PreToolUse` Hooks (`internal/policy/policy.go:34-60`, `internal/policy/semver_guard.go:289-305`):** Execute strictly in-process with zero network calls. Missing grants, unparseable arguments, or under-bumped SemVer release commands fail closed (`Allowed: false`).
- **Asynchronous Approvals (`internal/web/approvals.go:22-56`, `internal/web/approval_summary.go:34-56`):** `ChannelRexOSC`, `ChannelIPC`, and `ChannelEscalation` items are enriched with intent-first summaries (`PopulateApprovalIntent`), persisted in the Run Ledger, fanned out to SSE clients and `webpush.Sender`, and resolved idempotently (`ErrConflict` -> HTTP `409` on concurrent resolution).
