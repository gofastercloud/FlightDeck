# Operations and Non-Functional Requirements Viewpoint (TOGAF Technology)

This viewpoint defines the **Technology / Deployment** topology, measurable NFR targets, resource bounds, and failure recovery behaviour for `gofastercloud/bordersquirrel` (`bsq`).

## 1. Deployment Topology

- **Single-Binary Footprint:** `bsq` compiles statically (`CGO_ENABLED=0`, `go.mod:1-3`) for macOS (`darwin/arm64`) workstations and headless Raspberry Pi nodes (`linux/arm64` `hobby-pi`).
- **Rex Terminal Runtime (`internal/session/up.go`, `internal/fleet/rex_remote.go`):** Coordinates local and remote SSH/Rex terminal panes (`orchestrator`, `agents`, `prs`, `tests`).
- **Network Surface:** `bsq web` binds `127.0.0.1:19501` by default (`internal/web/server.go:18`), optionally fronted by Tailscale Serve for zero-port-forwarding mobile HTTPS access.

## 2. Measurable NFR and Failure-Boundary Table

| Workflow / Surface | Concrete NFR Target | Timeout / Bound | Failure Boundary & Graceful Degradation |
| :--- | :--- | :--- | :--- |
| **`PreToolUse` Policy Gate** (`internal/policy/policy.go:34-60`) | Sub-millisecond local evaluation; zero network calls | In-process synchronous | Missing/expired/invalid `WorktreeGrant` fails closed (`Allowed: false`) with explicit `Reason`. |
| **Run Ledger Durability** (`internal/ledger/store.go:18-50`) | Zero lost committed approvals (`FsyncAlways` default) | `flock(2)` + `sync.Mutex` | Torn final JSONL line on crash is automatically repaired on `Open` (`RepairReport`). |
| **Web Console & SSE** (`internal/web/server.go:17-49`) | `2s` poll interval; `15s` SSE keepalive; `1500ms` approval grace | `ReadHeaderTimeout = 10s`; `MaxDocBytes = 512 KiB`; `ChatIdempotencyMax = 1024` | Concurrent approval resolution returns HTTP `409 Conflict` (`internal/web/approvals.go:36-38`); doc oversizes return `ErrDocTooLarge`. |
| **WebAuthn Step-Up** (`internal/web/webauthn.go:27-44`) | Replay-proof single-use challenges | `60s` step-up TTL; `2m` register TTL; `1024` max pending | Expired or replayed assertions fail closed (`ErrWebAuthnInvalid`); challenges auto-evict. |
| **Web Push Delivery** (`internal/webpush/sender.go:19-28`) | `high` urgency notification delivery | `15s` HTTP timeout (`defaultHTTPTimeout`); `3600s` push TTL | Push relay failure logs non-blocking error; approval remains actionable via SSE and terminal OSC 7501. |
| **Multi-Signal Watchdog** (`internal/dash/watchdog.go:11-50`) | Stall detection without premature kills | `15s` watchdog tick; `MaxResets = 3` | Trips circuit breaker to `WatchdogBlockedEscalated` after bounded retries. |
| **GitHub REST ETag Cache & Backoff** (`internal/gh/gh_cache.go:20-78`, `internal/gh/gh_client.go:18-50`) | Zero-quota `304` revalidation across panes | `60s` cache TTL; `<= 50` low-quota floor; `60s` fallback backoff; `15s` timeout; `4 MiB` max response | Returns typed `*GHRateLimitError` (`rate-limited — resets HH:MM`) and halts polling until reset. |
| **Event-Driven Fleet Auto-Wake & Sweep** (`internal/fleet/fleet_wake.go:14-62`, `internal/fleet/rex_events.go:19-45`) | Instant wake on high-signal markers; zero idle spam | `30s` wake debounce; `5m` mechanical rewake cooldown; `250ms`–`15s` event stream backoff; `45s` reconcile tick | Routine `[status]` posts never wake; dropped wakes self-heal on the `5m` safety-net sweep. |
| **Clean Teardown & Post-Merge Cleanup** (`internal/session/down.go:14-80`, `internal/session/post_merge_cleanup.go:25-41`, `internal/session/reaper_unix.go:17-45`) | Zero orphaned listeners or stale merged worktrees | `50ms` reap poll; `500ms` port grace; `2s` port lookup; `2h` worktree lease TTL; `20` cleanup sweep threshold | `bsq down` blocks on active workers without `--force`; post-merge cleanup defers dirty/active/leased worktrees (`CLEANUP_DEFERRED`). |
| **Local Permission Error Surfacing** (`internal/bsq/config.go:835-845`) | Fail-loud `EPERM`/`EACCES` diagnostics | Synchronous error classification | Surfaces local filesystem/socket permission errors explicitly instead of reporting sessions as offline or empty. |
| **Standards & Acorn Loading** (`internal/standards/loader.go:13-14`, `internal/acorn/loader.go:19`) | Deterministic local load | `64 KiB` max standards layer; `512 KiB` max embedded skill | Oversized layers or symlink escapes abort loading fail-closed with diagnostic path. |
| **ARM64 `hobby-pi` Resource & CI Bounds** | Static `CGO_ENABLED=0` binary; lean GitHub Actions | Local `pre-push` hooks run full `-race` suites; CI runs fast smoke/build gates | On ARM64 hosts, run a fast single-package `-race` probe before full `-race ./...` to avoid long stdlib compiles. |

## 3. Rollback and Recovery

- **Process Crash & Post-Rollout Recovery:** Restarting `bsq` or running `bsq reset` reconciles `.bsq/ledger.jsonl` against its latest snapshot (`internal/ledger/store.go:32-35`) and injects a compact `<4k`-token recovery briefing; `bsq fleet rollout` captures a `RolloutResumeCapsule` (`internal/fleet/rollout_resume.go:19-53`) for prompt-ready auto-resume and PM-mode relaunch.
- **Merge Queue Recovery:** Interrupted `bsq review land` or `bsq review mq` (compat aliases `verify-and-land` / `mq`) batches resume from persisted `MQStore` (`internal/gate/mq.go:58-60`), using `--match-head-commit` to prevent landing stale PR heads.
- **Local Pre-Push Verification:** Full test and Acorn verification gates (`go run ./cmd/bsq acorn check architect .`, `go test -race -count=1 ./internal/acorn/...`) execute locally before push, keeping `.github/workflows/ci.yml` lightweight and fast.
