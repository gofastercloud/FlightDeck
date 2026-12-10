# Operations and Non-Functional Requirements Viewpoint (TOGAF Technology)

This viewpoint defines the **Technology / Deployment** topology, measurable NFR targets, resource bounds, and failure recovery behaviour for `gofastercloud/bordersquirrel` (`bsq`).

## 1. Deployment Topology

- **Single-Binary Footprint:** `bsq` compiles statically (`CGO_ENABLED=0`, `go.mod:1-3`) for macOS (`darwin/arm64`) workstations and headless Raspberry Pi nodes (`linux/arm64` `hobby-pi`).
- **Dual Runtime Support (`internal/runtime/driver.go:11-50`):**
  - `RuntimeRex`: Coordinates local and remote SSH/Rex terminal panes (`orchestrator`, `agents`, `prs`, `tests`).
  - `RuntimeHeadless`: Runs Linux PTY blocks directly without Rex, suited for headless `hobby-pi` or CI execution.
- **Network Surface:** `bsq web` binds `127.0.0.1:19501` by default (`internal/web/server.go:18`), optionally fronted by Tailscale Serve for zero-port-forwarding mobile HTTPS access.

## 2. Measurable NFR and Failure-Boundary Table

| Workflow / Surface | Concrete NFR Target | Timeout / Bound | Failure Boundary & Graceful Degradation |
| :--- | :--- | :--- | :--- |
| **`PreToolUse` Policy Gate** (`internal/bsq/policy.go:34-60`) | Sub-millisecond local evaluation; zero network calls | In-process synchronous | Missing/expired/invalid `WorktreeGrant` fails closed (`Allowed: false`) with explicit `Reason`. |
| **Run Ledger Durability** (`internal/ledger/store.go:18-50`) | Zero lost committed approvals (`FsyncAlways` default) | `flock(2)` + `sync.Mutex` | Torn final JSONL line on crash is automatically repaired on `Open` (`RepairReport`). |
| **Web Console & SSE** (`internal/web/server.go:17-49`) | `2s` poll interval; `15s` SSE keepalive; `1500ms` approval grace | `ReadHeaderTimeout = 10s`; `MaxDocBytes = 512 KiB`; `ChatIdempotencyMax = 1024` | Concurrent approval resolution returns HTTP `409 Conflict` (`internal/web/approvals.go:36-38`); doc oversizes return `ErrDocTooLarge`. |
| **WebAuthn Step-Up** (`internal/web/webauthn.go:27-44`) | Replay-proof single-use challenges | `60s` step-up TTL; `2m` register TTL; `1024` max pending | Expired or replayed assertions fail closed (`ErrWebAuthnInvalid`); challenges auto-evict. |
| **Web Push Delivery** (`internal/webpush/sender.go:19-28`) | `high` urgency notification delivery | `15s` HTTP timeout (`defaultHTTPTimeout`); `3600s` push TTL | Push relay failure logs non-blocking error; approval remains actionable via SSE and terminal OSC 7501. |
| **Multi-Signal Watchdog** (`internal/dash/watchdog.go:11-50`) | Stall detection without premature kills | `15s` tick (`DefaultWatchdogInterval`); `30s` base backoff (`4x` max); `MaxResets = 3` | Trips circuit breaker to `WatchdogBlockedEscalated` after 3 failed auto-resets, alerting CoS/operator. |
| **Worktree Port & Process Teardown** (`internal/bsq/reaper_unix.go:17-45`) | Zero orphaned listeners after `swarm kill` | `50ms` reap poll; `500ms` port grace; `2s` port lookup timeout | Sends `SIGTERM` then `SIGKILL` to non-protected `PGID`, sweeps loopback listeners, cleans scratch dir. |
| **Standards & Acorn Loading** (`internal/standards/loader.go:13-14`, `internal/acorn/loader.go:19`) | Deterministic local load | `64 KiB` max standards layer; `512 KiB` max embedded skill | Oversized layers or symlink escapes abort loading fail-closed with diagnostic path. |
| **ARM64 `hobby-pi` Resource & CI Bounds** | Static `CGO_ENABLED=0` binary; lean GitHub Actions | Local `pre-push` hooks run full `-race` suites; CI runs fast smoke/build gates | On ARM64 hosts, run a fast single-package `-race` probe before full `-race ./...` to avoid long stdlib compiles. |

## 3. Rollback and Recovery

- **Process Crash Recovery:** Restarting `bsq` or running `bsq reset` reconciles `.bsq/ledger.jsonl` against its latest snapshot (`internal/ledger/store.go:32-35`) and injects a compact recovery briefing.
- **Merge Queue Recovery:** Interrupted `verify-and-land` or `mq` batches resume from persisted `MQStore` (`internal/bsq/mq.go:58-60`), using `--match-head-commit` to prevent landing stale PR heads.
- **Local Pre-Push Verification:** Full test and Acorn verification gates (`go run ./cmd/bsq acorn check software-architect .`, `go test -race -count=1 ./internal/acorn/...`) execute locally before push, keeping `.github/workflows/ci.yml` lightweight and fast.
