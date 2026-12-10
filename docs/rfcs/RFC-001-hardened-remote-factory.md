# RFC-001: Hardened Remote Agentic Software Factory

- **RFC:** RFC-001
- **Title:** Hardened Remote Agentic Software Factory
- **Status:** `Approved for Wave 0 Execution`
- **Baseline:** `origin/main` @ `475ce81039794d67b04cfeb70ab6ba3927804a8f` (`475ce81`)
- **Module:** `github.com/gofastercloud/FlightDeck` (Go `1.24`, stdlib-only, `CGO_ENABLED=0` across `darwin/arm64`, `linux/amd64`, `linux/arm64`)
- **Primary Validation Testbed:** macOS `FD-PM` controller ↔ `hobby-pi` (`hobby-pi.tapir-draco.ts.net`) ARM64 Linux worker over Tailscale (`rex 1.0.1`, API rev `31`)
- **Workstreams Unified:** `P0.1` (Remote Rex Fleet Transport & Lean CI), `P0.2` (Mechanical Role, File-Ownership & Identity Enforcement), `P1.1` (Zero-Context Adversarial Critic), `P1.2` (Serialised & Bisecting CTO Merge Queue), `P3.2` (Crash-Durable Run Ledger & Watchdog), `P3.3` (Per-Worktree Ephemeral Port & Runtime Isolation)

---

## Executive Summary

FlightDeck currently coordinates multi-agent software engineering across `PM → CoS → CTO → Builders` using prompt-based rules (`AGENTS.md`, `flightdeck-cos.md`, `flightdeck-pm.md`), local filesystem state (`~/.local/state/flightdeck/`), and in-memory dashboard scans. While effective on a single trusted workstation, running an autonomous multi-repo factory across remote Tailscale hosts such as `hobby-pi` exposes six structural gaps:

1. **Cross-host transport split-brain (`P0.1`):** `FleetSend`, `clip`, `fleet retro`, `up`, and `doctor` assume a single local POSIX filesystem, silently drop remote metadata errors, leak `/tmp/flightdeck-retro-*.json` files, and lack a GitHub Actions `-race` CI gate (critical because 39-bit VMA ARM64 Linux hosts like `hobby-pi` cannot run Go's ThreadSanitizer).
2. **Adversarial & accidental role drift (`P0.2`):** `runGuardHook` (`hook.go:638-643`) is a no-op `{}` pass-through, `/swarm` workers inherit the coordinator's `FLIGHTDECK_ROLE=orchestrator`, and Claude `--disallowedTools` omits `Bash` mutations and delegated teammates. Without mechanical `PreToolUse` enforcement bound to signed worktree grants, roles and file ownership rely on prompt compliance alone.
3. **Context-bloating CTO reviews & test gaming (`P1.1`):** Having the CTO read raw PR diffs and run full test suites burns ~`25k` context tokens per PR, forcing premature `200k` context rotations. Meanwhile, builders can weaken assertions or skip tests without an independent, zero-context adversarial Critic.
4. **Serialised landing & conflict isolation (`P1.2`):** Concurrent builder PRs lack speculative batch verification, `git merge-tree` conflict pre-checking, binary-bisect fault isolation, and `human-approval` partitioning.
5. **Ephemeral state & silent stalls (`P3.2`):** Transcript scanners re-read files from byte `0` every tick, `deriveClaudeState` relies on hardcoded age thresholds without process-tree inspection, and `RunUp` / `RunReset` perform no crash-durable ledger replay or `<4k`-token Recovery Briefing injection.
6. **Port collisions & orphan daemons (`P3.3`):** Parallel worktree servers share host ports without reservation or loopback enforcement, and pane resets/teardowns do not reap orphaned process groups (`PGID`).

This RFC specifies a cohesive, zero-external-dependency Go architecture that resolves all six gaps while preserving FlightDeck's core constraints:

- **Zero external Go dependencies:** Pure Go `1.24` standard library (`CGO_ENABLED=0` across `darwin/arm64`, `linux/amd64`, `linux/arm64`).
- **Unmodified binaries & strict ToS compliance:** Uses stock `rex 1.0.1+`, `agy`, `claude`, `git >= 2.38`, and `gh` only — with zero OAuth/keyring scraping, zero model-API MITM proxies, and zero undocumented private quota endpoints.
- **Zero buried magic numbers:** Every timeout, threshold, retry count, port range, and concurrency cap resolves through `internal/flightdeck/config.go` (`CLI flag → FLIGHTDECK_* env → .flightdeck.env → documented default`).
- **Lean CI + local `pre-push` parity:** Heavy checks remain in `.githooks/pre-push`; GitHub Actions `.github/workflows/ci.yml` runs only `go vet ./...`, `go test -race -count=1 ./...` (covering ARM64 `VMA=39` hosts), and `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./...`.

### Explicit Non-Goals

- Cloud VM provisioning (`flightdeck cloud`).
- Unattended webhook/issue daemons (`flightdeck watch`).
- Scheduled cron sweeps (`flightdeck orders`).
- Mobile/chat push relays.
- Replacing `rex` as the terminal multiplexer or introducing a custom daemon/gRPC control plane.
- Adding third-party Go modules (`go.mod` remains stdlib-only).
- Running full end-to-end multi-agent LLM integration suites inside GitHub Actions CI.
- Modifying upstream `agy` or `claude` binaries, or bypassing upstream authentication/ToS boundaries.
- Managing multi-tenant untrusted internet hosts (transport assumes authenticated Tailscale + Rex peer credentials).

---

## 1. Codebase Gap Audit (`origin/main` @ `475ce81`)

Every finding below was verified directly against `origin/main` commit `475ce81039794d67b04cfeb70ab6ba3927804a8f`.

### 1.1 Fleet, Transport & Lifecycle (`internal/flightdeck/`)

| File | Symbol / Line Range | Audited Gap | Workstream |
| :--- | :--- | :--- | :--- |
| `config.go` | `L11-181` | Defines only 6 keys (`EnvFleetAutoWake`, `EnvPMReportReminder`, `EnvPMReportCooldown`, `EnvTestsStaleAfter`, `EnvCTOWarnCtx`, `EnvCTORotateCtx`). All timeouts, concurrency caps, stall windows, port ranges, and MQ/Critic parameters are missing or hardcoded elsewhere. | All |
| `fleet.go` | `SessionMetaDir` (`L81-89`), `ReadSessionMetaDir` (`L126-155`), `FetchRemoteMeta` (`L297-310`), `discoverHostSessions` (`L495-612`) | Hardcodes `rex -S <host> --timeout 3s cp :~/.local/state/flightdeck/sessions/*.json`, ignoring remote `$XDG_STATE_HOME`. Errors are silently discarded (`metaMap = map[string]SessionMeta{}` at `L515-519`). `UnreadMessages` and `enrichLocalSession()` run only for `host == "local"` (`L567-573`). | `P0.1` |
| `fleet.go` | `rexFleetRunner.baseArgs` (`L176-183`), `ListHosts` (`L186`), `SendToBlock` (`L312-333`), `DiscoverFleet` (`L439`) | Hardcodes `--timeout 3s`, `--autostart=false`, omits `--timeout` in `SendToBlock`, and hardcodes `make(chan struct{}, 6)` concurrency. | `P0.1` |
| `fleet.go` | `parseTestsProgramStatusInfo` (`L848-914`), `formatTestsContext` (`L986-991`) | Zero clock-skew tolerance when comparing remote `TestsLastRun` against local `now`. | `P0.1` |
| `fleet.go` | `FleetSend` (`L1507-1624`) | Appends to local `FleetBoardDir` (`L1586-1592`) even when `target.Host != "local"`; resolves `.flightdeck.env` against remote `target.Workspace` on the local FS (`L1599-1612`); no `msg_id` deduplication or ACK before `SendToBlock` (`L1619`). | `P0.1` |
| `pm.go` | `CheckSinglePMGuardrail` (`L34-62`) | Calls `DiscoverFleet(opts)`, which falls back to `applyResumeRecords()` on `agents` when `FetchRemoteMeta` fails (`fleet.go:528,558-562`). A 3-pane PM session has no `agents` block and `applyResumeRecords` does not parse `--role`, masking active remote PMs as `"orchestrator"`. | `P0.1` |
| `fleet_board.go` | `FleetBoardMessage` (`L24-31`), `FleetBoardDir` (`L57-73`), `appendFleetMessageInDir` (`L97-179`), `RunFleetBoard` (`L458-502`), `RunFleetBoardDrawer` (`L506-637`), `RunFleetBoardView` (`L695-767`) | Assumes single local POSIX FS with `syscall.Flock` (`L131`). `FleetBoardMessage` lacks `msg_id`, `origin_host`, and `acked_at`. Drawer uses local `defaultRexAPIRunner`, `os.Executable()`, and `os.Getwd()`. | `P0.1` |
| `fleet_retro.go` | `defaultFleetRetroLast` (`L18`), `CollectRemoteRetro` (`L25-74`), `CollectFleetRetro` (`L223-236`), `collectFleetBoardTelemetry` (`L342-368`) | Writes `/tmp/flightdeck-retro-<nano>.json` (`L40-41`), hardcodes `--timeout 10s` (`L43`) and `--timeout 5s` (`L60`), **never removes the remote temp file**, buffers whole JSON instead of streaming JSONL, and runs PM role-adherence checks only when `fs.Host == "local"`. | `P0.1` |
| `clip.go` | `ClipStateDir` (`L96-112`), `SaveSnippet` (`L133-153`), `LoadSnippet` (`L157-178`), `runClipLastResponse` (`L313-364`), `RunClipDrawer` (`L368-494`) | Reads/writes only local `~/.local/state/flightdeck/snippets` and local `BrainDir`/`ClaudeDir` via `dash.ExtractLastAssistantResponse` (`L331`); no `--host` flag or remote `rex cp`. | `P0.1` |
| `up.go` | `BuildSessionCreateRequest` (`L193-348`), `RunUp` (`L353-527`), `RunListWithOptions` (`L541-591`), `RunInstallBackend` (`L601-696`) | Local-only `exec.LookPath`, `os.Stat`, `rexSessionExists` (`L412,698`), `rex api call session.create` (`L484`), and `WriteSessionMeta` (`L506`). `RunInstallBackend` omits `PreToolUse`, sets `"timeout": 5` (`L645-655`), and falls back to `~/.local/bin/flightdeck` (`L611`). `RunUp` performs zero port-lease provisioning or ledger startup reconciliation. | `P0.1`, `P0.2`, `P3.2`, `P3.3` |
| `doctor.go` | `RunDoctor` (`L42-101`), `checkHooksJSON` (`L129-155`), `checkClaudeSettingsJSON` (`L227-257`) | 100% local diagnostics; no `--remote <host>` mode. `checkHooksJSON` and `checkClaudeSettingsJSON` do not require `PreToolUse`, do not verify executable absolute binary paths, do not run a dry-run deny smoke test, and do not check grant keys, git hooks, or port-lease health. | `P0.1`, `P0.2`, `P3.3` |
| `hook.go` | `hookPayload` (`L17-37`), `HookStateDir` (`L61-77`), `RunHook` (`L104-106`), `runHookWithDeps` (`L108-194`), `pmReportReminder` (`L196-286`), `runGuardHook` (`L638-643`), `runSessionStartHookWithDeps` (`L654-764`) | `runGuardHook` is a no-op `{}` pass-through (`L638-643`). `hookPayload` omits Claude `PreToolUse` / `CwdChanged` / `SubagentStart` / `WorktreeCreate` fields. `runSessionStartHookWithDeps` ignores Claude `$CLAUDE_ENV_FILE`. `hook.go` writes zero ledger events, stores ad-hoc `pmReportHookState` (`L50-53`) / `ctoCtxHookState` (`L55-59`) without `Flock`, and reads only local boards. | `P0.1`, `P0.2`, `P3.2`, `P3.3` |
| `backend.go` | `BuildClaudeLaunchArgsWithYOLO` (`L86-98`), `BuildClaudePMLaunchArgs` (`L102-113`), `MergeClaudeSettings` (`L238-273`), `upsertClaudeHook` (`L287-323`), `InstallClaude` (`L347-396`), `BuildUpOrchestratorArgsWithYOLO` (`L407-441`) | `--disallowedTools Edit,Write,NotebookEdit` does not block `Bash` mutations or delegated teammates. `MergeClaudeSettings` registers only `UserPromptSubmit` and `Stop` (missing `PreToolUse`, `SessionStart`, `CwdChanged`, `SubagentStart`, `WorktreeCreate`, `StopFailure`, `TeammateIdle`). `InstallClaude` defaults to `~/.local/bin/flightdeck` (`L352`) without symlink resolution. `BuildUpOrchestratorArgsWithYOLO` omits port-block, scratch, and `FLIGHTDECK_RUN_ID` env vars. | `P0.2`, `P3.2`, `P3.3` |
| `reset.go` | `RunReset` (`L82-248`), `loadSessionMetaForReset` (`L250-270`), `buildResetSpawnArgs` (`L290-318`) | Closes `oldBlockID` (`L244`) without reaping orphaned process groups (`PGID`) or releasing port leases, and spawns a blank replacement `orchestrator` without a Recovery Briefing capsule or ledger record. | `P3.2`, `P3.3` |
| `prs.go` | `PRItem` (`L26-39`), `DefaultPRFetcher` (`L52-81`), `fetchPRList` (`L83-101`), `MergeApprovalLabel` (`L105-124`), `RenderPRBoardWithWidth` (`L190-293`), `fitPRTitleAndBranch` (`L295-306`) | Open PR fetch omits `headRefOid`, `baseRefName`, `mergeStateStatus`, `statusCheckRollup`, `files`. No Critic verdict or MQ badge columns in `RenderPRBoardWithWidth` (`L278-282`). | `P1.1`, `P1.2` |
| `review.go` | `ReviewMode` (`L26-34`), `RunReview` (`L131-289`), `findReviewTarget` (`L299-323`), `buildReviewCommand` (`L351-408`) | Lacks `ReviewModeCritic` (`review:critic`) and `ReviewModeMQ` (`review:mq`); `ReviewModeBuilder` (`L392-398`) ignores Critic verdicts. | `P1.1`, `P1.2` |
| `retro.go` | `RetroAgent` (`L27-47`), `RetroSwarm` (`L50-56`), `RetroReport` (`L59-64`), `RenderRetroWithOptions` (`L575-628`), `renderPerCTOBreakdown` (`L630-671`) | Tracks zero Critic metrics (attempts, pass rate, anti-falsification catches) and zero MQ metrics (batch size, bisect count, ejections, flaky retries). | `P1.1`, `P1.2` |
| `tests.go` | `DetectTestCommand` (`L25-71`), `DefaultTestTimeout` (`L126-149`), `RunTestBoard` (`L206-319`), `FormatTestStatusOSC` (`L323-366`), `summariseFailingPackages` (`L384-430`), `summariseTestFailure` (`L444-468`) | `defaultTestTimeoutFor` (`L126-149`) bypasses `config.go`'s `ResolveDurationConfig`. Execution is coupled to `RunTestBoard`; no reusable `RunChecks` helper returns structured exit codes, durations, and truncated output for Critic/MQ. | `P1.1`, `P1.2` |

### 1.2 Dashboard, OSC, Lua, CLI & CI (`internal/dash/`, `internal/rexosc/`, `config/`, `.githooks/`, `.github/`, `cmd/`)

| File | Symbol / Line Range | Audited Gap | Workstream |
| :--- | :--- | :--- | :--- |
| `internal/dash/scanner.go` | `Snapshot` (`L60-81`), `ScanBrain` (`L150-275`), `parseTranscript` (`L887-1127`) | Full-file `bufio.NewScanner` re-scan from byte `0` (`L920-926`) on every tick; purely age-based `AgentState` (`L1094-1124`) decays to `StateIdle` after 90s/2m with no `SUSPECT`/`STALLED` state or process-tree inspection; `Snapshot` is ephemeral in memory. | `P1.1`, `P1.2`, `P3.2` |
| `internal/dash/claude_scanner.go` | `ScanClaude` (`L120-185`), `parseClaudeTranscript` (`L351-552`), `deriveClaudeState` (`L554-574`) | Same full-file re-scan (`L388-399`); `deriveClaudeState` hardcodes `2*time.Minute` (`L565`), `90*time.Second` (`L567`), and `15*time.Minute` (`L569`) instead of using `config.go`; unaware of `StopFailure`/`TeammateIdle` or child processes. | `P3.2` |
| `internal/dash/swarm.go` | `loadSwarmMeta` (`L121-175`), `loadSwarmBoard` (`L189-254`), `DetectActiveEscalation` (`L312-345`), `parseEscalationTag` (`L347-377`) | Re-reads `board.jsonl` from line 1 every tick (`L203-225`); lacks structured Critic/MQ event tags (`[critic:pass]`, `[critic:fail]`, `[mq:batch]`, `[mq:ejected]`). | `P1.1`, `P1.2`, `P3.2` |
| `internal/dash/claude_teams.go` | `loadPrimaryClaudeTeam` (`L131-219`), `loadClaudeTeamInboxes` (`L333-432`), `parseClaudeInboxMessage` (`L434-465`) | Headless `claude -p --no-session-persistence` Critic runs do not write to `teams/<teamID>/inboxes/`, requiring repo-local `.flightdeck/verdicts/` and `.flightdeck/mq/` telemetry. | `P1.1`, `P1.2` |
| `internal/dash/status_emitter.go` | `StatusEmitter.Emit` (`L29-91`), `buildStatusRecords` (`L102-198`), `mapAgentOSCState` (`L200-209`) | Diffs strings in memory with no transition timestamps; `mapAgentOSCState` maps `StateError` → `"error"` and non-working states → `"idle"`, omitting `state=blocked` for watchdog circuit-breaker trips. | `P3.2` |
| `internal/dash/render.go` | `highContextWarnTokens` (`L24`), `highContextCritTokens` (`L25`), `Render` (`L40-56`), `contextWarningColor` (`L172-183`), `renderWide` (`L269-446`), `renderEscalationBanner` (`L649-667`), `renderStateBadge` (`L669-684`) | Hardcodes `highContextCritTokens = 250_000` (`L25`) vs `config.go:55` `DefaultCTORotateCtx = 200_000`. Lacks Critic verdict indicators, `MERGE QUEUE` strip, and `SUSPECT`/`STALLED`/`BACKOFF` badges. | `P1.1`, `P1.2`, `P3.2` |
| `internal/dash/json.go` | `JSONSnapshot` (`L19-32`), `JSONAgent` (`L35-50`), `FormatJSON` (`L62-124`) | Omits `MergeQueue` and `CriticStats` structured fields. | `P1.1`, `P1.2` |
| `internal/rexosc/status.go` & `resume.go` | `isValidState` (`L35-42`), `isValidKind` (`L44-51`), `FormatStatus` (`L158-202`), `EmitResume` (`L158-173`) | OSC 7501 already supports `blocked` (`permission`/`question`/`auth`), ready for watchdog use; OSC 7577 covers utility panes (`dash`, `prs`, `tests`) only, leaving `orchestrator` without crash recovery context. | `P3.2` |
| `internal/flightdeck/lua/flightdeck.lua` | `discover_repos` (`L270-328`), `launch_workspace` (`L338-398`), `flightdeck_escalations` (`L409-499`), `flightdeck_workspaces` (`L501-549`), `flightdeck_clip_drawer` (`L690-739`), `flightdeck_fleet_board` (`L741-783`), `flightdeck_clip_last_response` (`L785-807`), `flightdeck_reset_orchestrator` (`L809-824`) | Executes `find ~/Code`, `flightdeck up`, `flightdeck clip --last-response --workdir <remote_pwd>`, and `flightdeck reset` via local `rex.exec` on the client Mac even when attached to a remote Rex server; `session.list` sees only the single attached server; clip/board drawers read local host state only. | `P0.1` |
| `config/hooks.rex-osc7501.json` | `L1-18` | Static template includes only `PreInvocation` and `Stop`, omits `SessionStart` and `PreToolUse`, and uses fragile `"~/.local/bin/flightdeck ..."` tilde paths. | `P0.2` |
| `.githooks/pre-push` & `.github/workflows/pages.yml` | `pre-push` (`L1-26`), `pages.yml` (`L1-37`) | `pages.yml` deploys `site/**` only. No `.github/workflows/ci.yml` exists; pushing from a `VMA=39` ARM64 host or with `--no-verify` bypasses `-race` testing entirely. | `P0.1` |
| `cmd/flightdeck/main.go` | `usage` (`L49-67`), `main` (`L84+`) | Lacks `mq`, `ledger`, `grant`, and `doctor --remote` subcommand/flag dispatch. | `P0.1`, `P0.2`, `P1.2`, `P3.2` |

---

## 2. `hobby-pi` Empirical Probe Findings

All remote probes were executed non-destructively on **2026-12-10** against `hobby-pi.tapir-draco.ts.net` via `rex 1.0.1` (`api: revision 31`), with all temporary `/tmp/fd-probe-*` and `/tmp/fd-clk-*` artefacts cleaned up afterwards.

### 2.1 Rex 1.0.1 Control-Plane Verification

- **Local `rex version`:** `rex 1.0.1`, commit `fd6318a2a8b1aeb29f554dc25d55aaaa8febbdb0`, built `2026-12-03T16:21:45Z`, `api: revision 31 (supports 0 to 31)`.
- **`rex hosts`:**
  ```text
  LABEL     ENDPOINTS                    SOURCE
  hobby-pi  hobby-pi.tapir-draco.ts.net  stored
  ```
  *(Verified CLI constraint: `rex server ls` does **not** exist in `rex 1.0.1` — exits `2` with `unknown command "ls" for "rex server"`. Valid commands are `rex hosts`, `rex server status`, `rex -S <host> ls --json`, `rex -S <host> run --wait -- ...`, `rex -S <host> cp`, and `rex -S <host> forward <new|open|share|ls|close>`.)*
- **Local `rex server status`:** `tailscale: running · rex-mbp.tapir-draco.ts.net`, `version: 1.0.1`, `api: revision 31`, `sessions: 8`.
- **Remote `rex -S hobby-pi server status`:**
  ```text
  you: gofastercloud@github over tailscale via tailscale from daves-macbook-pro
  endpoint: https://hobby-pi.tapir-draco.ts.net
  listener: unix:///run/user/1000/rex/server.sock (unix, peer_credentials, primary)
  listener: login-server:///run/user/1000/rex/login-server.sock (unix, login_server)
  version: 1.0.1
  api: revision 31 (supports 0 to 31)
  sessions: 1
  tailscale: running · hobby-pi.tapir-draco.ts.net
  ```

### 2.2 Tailscale Latency & Throughput Benchmarks (`rex -S hobby-pi`)

| Probe | Command | Runs (ms) | Min | Median | Max | Notes |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `ls --json` | `rex -S hobby-pi ls --json` | `[85.3, 66.87, 62.86]` | `62.86 ms` | `66.87 ms` | `85.30 ms` | `rc=0`, 1 session (`devops`) |
| `run --wait` | `rex -S hobby-pi run -s devops --focus=false --wait -- uname -m` | `[117.75, 104.68, 121.24]` | `104.68 ms` | `117.75 ms` | `121.24 ms` | `rc=0`, outputs block ID only |
| `cp` 1 KB up | `rex -S hobby-pi cp <1KB> :/tmp/fd-probe-...` | `[81.71]` | — | `81.71 ms` | — | `12.2 KB/s`, `rc=0` |
| `cp` 1 KB down | `rex -S hobby-pi cp :/tmp/fd-probe-... <local>` | `[90.19]` | — | `90.19 ms` | — | `11.1 KB/s`, `sha_match=True` |
| `cp` 1 MB up | `rex -S hobby-pi cp <1MB> :/tmp/fd-probe-...` | `[116.57]` | — | `116.57 ms` | — | `8784.1 KB/s` (~8.6 MB/s), `rc=0` |
| `cp` 1 MB down | `rex -S hobby-pi cp :/tmp/fd-probe-... <local>` | `[133.28]` | — | `133.28 ms` | — | `7683.3 KB/s` (~7.5 MB/s), `sha_match=True` |

**Design takeaway:** Each `rex` RPC incurs ~`65–120 ms` RTT over Tailscale, while `rex cp` achieves ~`7.5–8.6 MB/s` atomic transfer once an `fs` block is active. Transport protocols must batch metadata reads/streams rather than issuing per-file RPCs.

### 2.3 Host Capabilities, Clock Offset, ARM64 `-race` Failure & Headless Flags

- **OS / Kernel:** `Linux hobby-pi 6.18.65+rpt-rpi-v8 #1 SMP PREEMPT Debian 1:6.18.65-1+rpt1 (2026-11-27) aarch64 GNU/Linux`
- **Hardware / Limits:** `nproc = 4`, RAM `7818 MiB` (`7367 MiB` available, `2047 MiB` swap), `ulimit -n = 524287`, `getconf PAGESIZE = 4096`
- **Toolchain:** `git version 2.47.3` (`>= 2.38`, supports `git merge-tree --write-tree`), `go version go1.24.4 linux/arm64`, `gh version 2.46.0 (2025-01-13 Debian 2.46.0-3)`
- **Agent Backends & FlightDeck Drift:**
  - `agy`: `/home/pi/.local/bin/agy` (`1.5.27`)
  - `claude`: `not found` (`sh: 11: claude: not found`)
  - `flightdeck`: `/home/pi/.local/bin/flightdeck` (`flightdeck v0.2.1` — version drift relative to `origin/main` `475ce81`)
- **Clock Offset (`date -u +%s.%N`):** `rtt = 107.92 ms`, `local_mid = 1796869790.720913`, `remote_ts = 1796869790.767034` → **`offset (local - remote) = -0.046121 s` (`-46.1 ms`)**.
- **ARM64 `-race` Probe Output (`go test -race -count=1 .`):**
  ```text
  FATAL: ThreadSanitizer: unsupported VMA range
  FATAL: Found 39 - Supported 48
  FAIL	raceprobe	0.021s
  FAIL
  RACE_EXIT=1
  ```
  Raspberry Pi OS 6.18 `aarch64` runs a 39-bit virtual address space (`VMA=39`), whereas Go ThreadSanitizer (`-race`) requires 48-bit VMA on arm64. This proves empirically that `.githooks/pre-push` must retain its `-race` fallback and GitHub Actions `ubuntu-latest` CI is mandatory for race detection.
- **Verified Local `agy --help` Headless Flags:** `-p`, `--output-format json`, `--json-schema`, `--mode plan`, `--disable-slash-commands`, `--new-project`, `--sandbox`, `--print-timeout`, `--settings`. *(Because `claude` is not installed on `hobby-pi`, Claude Code `-p` flags in Section 3.3 reflect documented Claude Code CLI interfaces.)*

---

## 3. Subsystem Detailed Designs

### 3.0 Cross-Cutting Architecture: Two-Tier Storage Layout & Unified Configuration Registry

#### Two-Tier Storage Layout

FlightDeck strictly separates **host-scoped secrets/leases/fleet state** (stored outside every Git repository under `$XDG_STATE_HOME/flightdeck/`, defaulting to `~/.local/state/flightdeck/`) from **worktree-local runtime artefacts** (stored under `<workdir>/.flightdeck/`, auto-registered via `git rev-parse --git-path info/exclude` rather than `filepath.Join(workdir, ".git", "info", "exclude")`—because `<worktree>/.git` is a gitfile pointing to `--git-common-dir`—so `git status` remains clean).

| Tier | Path | Perms | Owner / Workstream | Purpose |
| :--- | :--- | :--- | :--- | :--- |
| **Host-Scoped** | `$XDG_STATE_HOME/flightdeck/grant.key` | `0600` | `P0.2` | 32-byte `crypto/rand` HMAC-SHA256 signing key; never inside any repo |
| **Host-Scoped** | `$XDG_STATE_HOME/flightdeck/port-leases.json` + `.lock` | `0600` | `P3.3` | Host-wide contiguous port-block lease table protected by `syscall.Flock` |
| **Host-Scoped** | `$XDG_STATE_HOME/flightdeck/scratch/<session>/<slot>/` | `0700` | `P3.3` | Per-worktree isolated scratch directory |
| **Host-Scoped** | `$XDG_STATE_HOME/flightdeck/boards/<project>.jsonl` + cursors | `0640` | `P0.1` | Authoritative / replicated Fleet Board & read cursors |
| **Host-Scoped** | `$XDG_STATE_HOME/flightdeck/sessions/<session>.json` | `0640` | `P0.1` | `SessionMeta` registry |
| **Host-Scoped** | `$XDG_STATE_HOME/flightdeck/snippets/<session>.txt` | `0640` | `P0.1` | `flightdeck clip` snippet buffer |
| **Host-Scoped** | `$XDG_STATE_HOME/flightdeck/pm-sync/<project>/<session>.json` | `0640` | `P3.2` | `FD-PM` incremental ledger sync cursors & cached `SnapshotState` |
| **Worktree-Local** | `<workdir>/.flightdeck/worktree-grant.json` | `0444` | `P0.2` | HMAC-signed role, task, and file-ownership manifest |
| **Worktree-Local** | `<workdir>/.flightdeck/contracts/<task-id>.json` | `0644` | `P1.1` | CTO-authored `AcceptanceContract` |
| **Worktree-Local** | `<workdir>/.flightdeck/verdicts/<task-id>-attempt-<N>.json` | `0644` | `P1.1` | Zero-context `CriticVerdict` receipt |
| **Worktree-Local** | `<workdir>/.flightdeck/mq/queue.json` | `0644` | `P1.2` | Serialised Merge Queue (`MQStore`) state |
| **Worktree-Local** | `<workdir>/.flightdeck/ledger.jsonl` + `.lock` + `ledger.snapshot.json` | `0640` | `P3.2` | Crash-durable append-only run ledger & compacted snapshot |
| **Worktree-Local** | `<workdir>/.flightdeck/reset-briefing-<pane>.md` | `0640` | `P3.2` | Deterministic `<4k`-token Recovery Briefing capsule |
| **Worktree-Local** | `<workdir>/.env.flightdeck` | `0640` | `P3.3` | Worktree port-block & scratch env file for `agy` parity |

#### Unified Configuration Registry (`internal/flightdeck/config.go`)

All new and audited thresholds resolve via `config.go`'s 4-tier precedence (`CLI flag → FLIGHTDECK_* env → .flightdeck.env → documented default`):

| Constant (`config.go`) | Env / `.flightdeck.env` Key | CLI Flag | Resolver | Default | Workstream |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `EnvRexTimeout` | `FLIGHTDECK_REX_TIMEOUT` | `--rex-timeout` | `ResolveDurationConfig` | `5s` | `P0.1` |
| `EnvRexCPTimeout` | `FLIGHTDECK_REX_CP_TIMEOUT` | `--rex-cp-timeout` | `ResolveDurationConfig` | `15s` | `P0.1` |
| `EnvRexRunTimeout` | `FLIGHTDECK_REX_RUN_TIMEOUT` | `--rex-run-timeout` | `ResolveDurationConfig` | `30s` | `P0.1` |
| `EnvRexReconnectInterval` | `FLIGHTDECK_REX_RECONNECT_INTERVAL` | — | `ResolveDurationConfig` | `5s` | `P0.1` |
| `EnvRexReconnectTimeout` | `FLIGHTDECK_REX_RECONNECT_TIMEOUT` | — | `ResolveDurationConfig` | `30s` | `P0.1` |
| `EnvFleetDiscoverConcurrency` | `FLIGHTDECK_FLEET_DISCOVER_CONCURRENCY` | — | `ResolveInt64Config` | `6` | `P0.1` |
| `EnvClockSkewTolerance` | `FLIGHTDECK_CLOCK_SKEW_TOLERANCE` | — | `ResolveDurationConfig` | `5s` | `P0.1` |
| `EnvMaxParallelBuilders` | `FLIGHTDECK_MAX_PARALLEL_BUILDERS` | `--max-builders` | `ResolveInt64Config` | `2` | `P0.1` |
| `EnvRetroLast` | `FLIGHTDECK_RETRO_LAST` | `--last` | `ResolveInt64Config` | `3` | `P0.1` |
| `EnvBoardMaxRetries` | `FLIGHTDECK_BOARD_MAX_RETRIES` | — | `ResolveInt64Config` | `3` | `P0.1` |
| `EnvHookBudget` | `FLIGHTDECK_HOOK_BUDGET` | — | `ResolveDurationConfig` | `15ms` | `P0.2` |
| `EnvGrantKeyPath` | `FLIGHTDECK_GRANT_KEY_PATH` | `--grant-key` | `ResolveStringConfig` | `$XDG_STATE_HOME/flightdeck/grant.key` | `P0.2` |
| `EnvStrictPolicy` | `FLIGHTDECK_STRICT_POLICY` | `--strict` | `ResolveBoolConfig` | `true` | `P0.2` |
| `EnvCriticEnabled` | `FLIGHTDECK_CRITIC_ENABLED` | `--critic` | `ResolveBoolConfig` | `true` | `P1.1` |
| `EnvCriticMaxAttempts` | `FLIGHTDECK_CRITIC_MAX_ATTEMPTS` | `--max-attempts` | `ResolveInt64Config` | `3` | `P1.1` |
| `EnvCriticBackend` | `FLIGHTDECK_CRITIC_BACKEND` | `--critic-backend` | `ResolveStringConfig` | `agy` | `P1.1` |
| `EnvCriticModel` | `FLIGHTDECK_CRITIC_MODEL` | `--critic-model` | `ResolveStringConfig` | `""` | `P1.1` |
| `EnvCriticEffort` | `FLIGHTDECK_CRITIC_EFFORT` | `--critic-effort` | `ResolveStringConfig` | `high` | `P1.1` |
| `EnvCriticTimeout` | `FLIGHTDECK_CRITIC_TIMEOUT` | `--critic-timeout` | `ResolveDurationConfig` | `4m` | `P1.1` |
| `EnvCriticRevertCheck` | `FLIGHTDECK_CRITIC_REVERT_CHECK` | `--revert-check` | `ResolveBoolConfig` | `true` | `P1.1` |
| `EnvMQBatchSize` | `FLIGHTDECK_MQ_BATCH_SIZE` | `--batch-size` | `ResolveInt64Config` | `4` | `P1.2` |
| `EnvMQVerifyTimeout` | `FLIGHTDECK_MQ_VERIFY_TIMEOUT` | `--verify-timeout` | `ResolveDurationConfig` | `5m` | `P1.2` |
| `EnvMQFlakyRetries` | `FLIGHTDECK_MQ_FLAKY_RETRIES` | `--flaky-retries` | `ResolveInt64Config` | `1` | `P1.2` |
| `EnvMQMergeMethod` | `FLIGHTDECK_MQ_MERGE_METHOD` | `--merge-method` | `ResolveStringConfig` | `squash` | `P1.2` |
| `EnvMQCheckInterval` | `FLIGHTDECK_MQ_CHECK_INTERVAL` | `--ci-poll` | `ResolveDurationConfig` | `15s` | `P1.2` |
| `EnvWatchdogInterval` | `FLIGHTDECK_WATCHDOG_INTERVAL` | `--watchdog-interval` | `ResolveDurationConfig` | `15s` | `P3.2` |
| `EnvWatchdogStallAfter` | `FLIGHTDECK_WATCHDOG_STALL_AFTER` | `--stall-after` | `ResolveDurationConfig` | `5m` | `P3.2` |
| `EnvWatchdogMaxResets` | `FLIGHTDECK_WATCHDOG_MAX_RESETS` | `--max-resets` | `ResolveInt64Config` | `3` | `P3.2` |
| `EnvWatchdogBackoffBase` | `FLIGHTDECK_WATCHDOG_BACKOFF_BASE` | — | `ResolveDurationConfig` | `30s` | `P3.2` |
| `EnvWatchdogActiveProcs` | `FLIGHTDECK_WATCHDOG_ACTIVE_PROCS` | — | `ResolveStringConfig` | `go,compile,link,gcc,clang,rustc,cargo,pytest,node,tsc,make,ninja` | `P3.2` |
| `EnvLedgerCompactEvery` | `FLIGHTDECK_LEDGER_COMPACT_EVERY` | — | `ResolveInt64Config` | `500` | `P3.2` |
| `EnvLedgerFsync` | `FLIGHTDECK_LEDGER_FSYNC` | — | `ResolveStringConfig` | `always` | `P3.2` |
| `EnvResetBriefingMaxBytes` | `FLIGHTDECK_RESET_BRIEFING_MAX_BYTES` | — | `ResolveInt64Config` | `14000` | `P3.2` |
| `EnvReconcileGHTimeout` | `FLIGHTDECK_RECONCILE_GH_TIMEOUT` | — | `ResolveDurationConfig` | `10s` | `P3.2` |
| `EnvPortRangeStart` | `FLIGHTDECK_PORT_RANGE_START` | — | `ResolveInt64Config` | `20000` | `P3.3` |
| `EnvPortStride` | `FLIGHTDECK_PORT_STRIDE` | — | `ResolveInt64Config` | `10` | `P3.3` |
| `EnvPortMaxSlots` | `FLIGHTDECK_PORT_MAX_SLOTS` | — | `ResolveInt64Config` | `100` | `P3.3` |
| `EnvScratchRoot` | `FLIGHTDECK_SCRATCH_ROOT` | — | `ResolveStringConfig` | `$XDG_STATE_HOME/flightdeck/scratch` | `P3.3` |
| `EnvReapGrace` | `FLIGHTDECK_REAP_GRACE` | — | `ResolveDurationConfig` | `2s` | `P3.3` |
| `EnvAllowWildcardBind` | `FLIGHTDECK_ALLOW_WILDCARD_BIND` | — | `ResolveBoolConfig` | `false` | `P3.3` |

**Migration of audited buried magic numbers:** `render.go:25` (`highContextCritTokens = 250_000` → unify with `DefaultCTORotateCtx = 200_000`), `claude_scanner.go:565-569` (`2m`/`90s`/`15m` → `config.go` stall/idle thresholds), `fleet.go:176-186,439` (`3s` timeout, `6` concurrency), `fleet_retro.go:18,43,60` (`defaultFleetRetroLast = 3`, `10s`/`5s` timeouts), and `tests.go:126-149` (`defaultTestTimeoutFor` → `ResolveDurationConfig`).

---

### 3.1 P0.1 — Remote Rex Fleet Transport Hardening & Lean GitHub CI Gate

#### Unified `rex 1.0.1` Remote RPC Pattern (`internal/flightdeck/rex_remote.go`)

Because `rex -S <host> run --wait` prints only the created block ID to `stdout` (verified on `hobby-pi`), and `rex --host <h> exec` / `rex server ls` do not exist in `rex 1.0.1` (`api: revision 31`), all remote command+payload transfers share one RPC envelope:

1. **Execute:** Run `rex -S <host> --timeout <RunTimeout> run -s <anchor-or-scratch> --focus=false --wait -- sh -c 'trap "rm -f /tmp/fd-rpc-<id>.out /tmp/fd-rpc-<id>.err" EXIT; <cmd> > /tmp/fd-rpc-<id>.out.tmp 2> /tmp/fd-rpc-<id>.err && mv /tmp/fd-rpc-<id>.out.tmp /tmp/fd-rpc-<id>.out'`. Omit `--keep-open` so `rex 1.0.1` auto-closes the scratch block on exit `0`.
2. **Transfer:** Fetch `:/tmp/fd-rpc-<id>.out` via atomic `rex -S <host> --timeout <CPTimeout> cp` into a local temp file (`rex cp` guarantees nothing appears at the destination until the full transfer arrives, and requires an active `fs` block).
3. **Cleanup & Block-Churn Guard:** Run a best-effort remote `rm -f /tmp/fd-rpc-<id>.*` sweep on completion/timeout. Verify via `session.view` in `doctor --remote` and `rex_remote` tests whether exited RPC blocks linger; if any exited RPC block lingers, issue an immediate `block.close` (or isolate all remote RPC blocks in a dedicated hidden `_fd_rpc` Rex session).

#### Cross-Host Discovery, PM Guardrail Fix & Clock Skew

- **Single-RPC host discovery (`fleet.go`):** Replace `FetchRemoteMeta`'s hardcoded `cp :~/.local/state/flightdeck/sessions/*.json` with a single remote `rex_remote` probe returning each host's `$XDG_STATE_HOME/flightdeck/sessions/*.json` bundle and unread Fleet Board counts, falling back to `rex api call session.view`.
- **Single-PM guardrail fix (`pm.go` + `up.go` + `fleet.go`):** Include `FLIGHTDECK_ROLE=pm` and `FLIGHTDECK_PROJECT=<X>` in `program_resume_records` / `program_status` on the `fleet` block and parse `--role` in `applyResumeRecords`, preventing `CheckSinglePMGuardrail` from misclassifying a remote PM as `"orchestrator"`.
- **Clock skew (`fleet.go`):** `formatTestsContext` applies `FLIGHTDECK_CLOCK_SKEW_TOLERANCE` (`5s`): if `s.TestsLastRun` is ahead of `now` by `<= ClockSkewTolerance`, clamp age to `<1m ago` instead of discarding it.
- **Tailscale reconnect backoff:** Transient transport errors retry within `FLIGHTDECK_REX_RECONNECT_TIMEOUT` (`30s`) starting at `FLIGHTDECK_REX_RECONNECT_INTERVAL` (`5s`) with exponential backoff.

#### Idempotent, ACKed Fleet Board (`fleet_board.go` + `fleet.go`)

Extend `FleetBoardMessage` with:

```go
type FleetBoardMessage struct {
	Seq        int64  `json:"seq"`
	MsgID      string `json:"msg_id,omitempty"`      // 16-byte crypto/rand hex ID for deduplication
	OriginHost string `json:"origin_host,omitempty"` // "local" or Rex host label
	AckedAt    string `json:"acked_at,omitempty"`    // RFC3339 timestamp when remote target persisted
	// existing fields preserved...
}
```

- **Authoritative + Replicated Inbox:** The PM's host holds the authoritative `<project>.jsonl` board. When `FleetSend` targets a remote session (`target.Host != "local"`), it assigns `MsgID`, appends locally (idempotent by `MsgID`), pushes the record via `flightdeck fleet board --ingest-json -` over `rex_remote`, waits for `{"acked_seq": N, "msg_id": "..."}` (retrying up to `FLIGHTDECK_BOARD_MAX_RETRIES`), and only then wakes the target pane via `SendToBlock`. Remote CoS → `FD-PM` reports follow the identical `MsgID`-deduplicated ingest path in reverse.

#### Remote `clip`, Streaming `fleet retro`, Lua Routing & `max_parallel_builders`

- **Remote `clip` (`clip.go` + `flightdeck.lua`):** Add `--host <host>` to `ClipOptions` (auto-resolved from `DiscoverFleet`). `ClipCopy`/`ClipView` fetches `:~/.local/state/flightdeck/snippets/<session>.txt` via `rex cp`; `ClipLastResponse` executes `flightdeck clip --last-response --stdout` on the remote host via `rex_remote` rather than inspecting remote `workdir` paths locally.
- **Streaming `fleet retro` (`fleet_retro.go`):** Add `flightdeck retro --jsonl`, clean up remote temp files via `trap 'rm -f ...' EXIT`, and execute Pure PM role-adherence checks remotely when `fs.Host != "local"`.
- **Per-host builder cap:** Propagate `FLIGHTDECK_MAX_PARALLEL_BUILDERS` (default `2`) in `SessionMeta`, `BuildSessionCreateRequest`, and CTO briefs/`hook.go` warnings so 4-core hosts such as `hobby-pi` are never overloaded.

#### `flightdeck doctor --remote <host>` Pre-Flight Harness

```go
type RemoteDoctorOptions struct {
	Host               string
	Backend            Backend
	RexTimeout         time.Duration
	ClockSkewTolerance time.Duration
	Runner             RemoteDoctorRunner
}

type RemoteDoctorRunner interface {
	ProbeHost(host string, timeout time.Duration) (RemoteHostProbe, error)
}

type RemoteHostProbe struct {
	RexVersion     string
	RexAPIRecv     int
	OS             string
	Arch           string
	NProc          int
	MemAvailMiB    int
	GitVersion     string
	GoVersion      string
	GHVersion      string
	GHAuthed       bool
	AgentBin       string
	FlightDeckBin  string
	RemoteUnixNano int64
	LocalUnixNano  int64
	RaceSupported  bool
	MaxOpenFiles   int
	FSAvailable    bool // verifies --no-fs is not active on remote Rex server
}
```

| Check | Pass | Warn | Fail |
| :--- | :--- | :--- | :--- |
| `rex-reachability` | `rex -S <host> ls --json` exits `0` | — | Unreachable or auth error |
| `rex-api-version` | `api >= 31` | Minor version mismatch | Incompatible API revision |
| `rex-fs-block` | `fs` block active (`rex cp` works) | — | `--no-fs` active on remote server |
| `flightdeck-remote` | Present & major/minor matches local | Version skew (`v0.2.1` vs local) | Binary missing |
| `agent-backend` | Target `agy`/`claude` binary found | — | Target binary missing |
| `git-merge-tree` | `git >= 2.38` | — | `git < 2.38` or missing |
| `gh-auth` | `gh auth status` succeeds | `gh` missing or unauthenticated | — |
| `go-race` | `go test -race` succeeds | `VMA=39` ARM64 (`hobby-pi`) — CI covers `-race` | `go` missing on Go repos |
| `clock-skew` | `\|offset\| <= FLIGHTDECK_CLOCK_SKEW_TOLERANCE` | `\|offset\| > tolerance` | — |
| `host-headroom` | `MemAvailable >= 1024 MiB` & `ulimit -n >= 4096` | Tight resources (recommend lowering `max_parallel_builders`) | — |

#### Lean `.github/workflows/ci.yml`

```yaml
name: CI

on:
  pull_request:
    branches: ["main"]
  push:
    branches: ["main"]

permissions:
  contents: read

concurrency:
  group: ci-${{ github.ref }}
  cancel-in-progress: true

jobs:
  verify:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
          cache: true
      - name: Vet
        run: go vet ./...
      - name: Test with race detector
        run: go test -race -count=1 ./...
      - name: Cross-compile ARM64 Linux (CGO_ENABLED=0)
        run: GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./...
```

---

### 3.2 P0.2 — Mechanical Role, File-Ownership & Identity Enforcement

#### Why `PreToolUse` + Signed Worktree Grants

1. **Claude Code:** `PermissionRequest` does not fire for delegated teammates (`anthropics/claude-code#23983`), whereas `PreToolUse` fires unconditionally for leads, subagents, and teammates.
2. **Antigravity (`agy`):** `/swarm` workers inherit the coordinator's `FLIGHTDECK_ROLE=orchestrator`. `PreToolUse` receives camelCase JSON, runs from `~/.gemini/config`, blocks via `{"decision":"deny","reason":"..."}`, and fails open on missing binary, timeout, or malformed JSON.
3. **Binding to canonical worktree:** Identity and file-ownership therefore bind to the canonical `WorktreeRoot` via a host-signed `0444` manifest (`.flightdeck/worktree-grant.json`) verified against `$XDG_STATE_HOME/flightdeck/grant.key` (`0600`, 32 bytes from `crypto/rand`, stored outside all Git repos).

#### Signed Worktree Grant Manifest (`internal/flightdeck/grant.go`)

```go
type WorktreeGrant struct {
	Version      int      `json:"version"`       // 1
	RunID        string   `json:"run_id"`
	Session      string   `json:"session"`
	Role         string   `json:"role"`          // "builder" | "critic" | "cto"
	TaskID       string   `json:"task_id"`
	AgentID      string   `json:"agent_id"`
	CriticID     string   `json:"critic_id,omitempty"`
	WorktreeRoot string   `json:"worktree_root"` // canonical filepath.EvalSymlinks path
	AllowedGlobs []string `json:"allowed_globs"`
	DeniedGlobs  []string `json:"denied_globs"`
	IssuedAt     string   `json:"issued_at"`     // RFC3339UTC
	ExpiresAt    string   `json:"expires_at"`    // RFC3339UTC
	Signature    string   `json:"signature"`     // hex(HMAC-SHA256(key, canonicalPayload))
}
```

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "required": ["version", "run_id", "session", "role", "task_id", "agent_id", "worktree_root", "allowed_globs", "issued_at", "expires_at", "signature"],
  "properties": {
    "version": { "type": "integer", "const": 1 },
    "run_id": { "type": "string", "minLength": 1 },
    "session": { "type": "string", "minLength": 1 },
    "role": { "type": "string", "enum": ["builder", "critic", "cto"] },
    "task_id": { "type": "string", "minLength": 1 },
    "agent_id": { "type": "string", "minLength": 1 },
    "critic_id": { "type": "string" },
    "worktree_root": { "type": "string", "minLength": 1 },
    "allowed_globs": { "type": "array", "items": { "type": "string" } },
    "denied_globs": { "type": "array", "items": { "type": "string" } },
    "issued_at": { "type": "string", "format": "date-time" },
    "expires_at": { "type": "string", "format": "date-time" },
    "signature": { "type": "string", "pattern": "^[0-9a-f]{64}$" }
  }
}
```

**Verification & role-resolution precedence:**
1. Canonicalise `cwd` (`cwd` → `workspacePaths[0]` → `os.Getwd()`) via `filepath.EvalSymlinks` + `filepath.Clean`.
2. Walk upward (bounded by `.git` or `/`) for `.flightdeck/worktree-grant.json`.
3. Verify `hmac.Equal` against `HMAC-SHA256(key, canonicalPayload)` (struct with `Signature: ""`), `Now < ExpiresAt`, and `pathWithinRoot(canonicalCwd, grant.WorktreeRoot)`.
4. **Precedence:** Valid grant → `grant.Role`; invalid/tampered/expired grant → **fail closed** (deny all mutating/shell tools); no grant + `FLIGHTDECK_ROLE` in `{"pm","orchestrator","cos"}` → `pm` or `cos`; no grant + `FLIGHTDECK_ROLE == ""` → non-FlightDeck session (`{}`).

#### Unified Dual-Adapter `flightdeck hook pre-tool-use`

| Aspect | Antigravity (`agy`) | Claude Code (`claude`) |
| :--- | :--- | :--- |
| **Stdin JSON** | `conversationId`, `cwd`, `workspacePaths[]`, `toolCall.{name,args}` | `session_id`, `cwd`, `hook_event_name`, `tool_name`, `tool_input`, `tool_use_id`, `agent_id`, `agent_type` |
| **Adapter Detection** | `toolCall.name != ""` or `FLIGHTDECK_BACKEND=agy` | `tool_name != ""` or `hook_event_name == "PreToolUse"` or `FLIGHTDECK_BACKEND=claude` |
| **Allow Output** | `{}\n` on `stdout`, exit `0` | Empty `stdout` (`""`), exit `0` (canonical zero-opinion allow signal) |
| **Deny Output** | `{"decision":"deny","reason":"[FlightDeck] ..."}` on `stdout`, exit `0` | `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"[FlightDeck] ..."}}` on `stdout`, exit `0` |
| **Reliability** | `<15ms` p99 (`FLIGHTDECK_HOOK_BUDGET`), zero child processes, static fallback `{"decision":"deny","reason":"[FlightDeck] internal serialisation error"}` | Same in-process pure-stdlib engine; guaranteed valid JSON on `stdout` |

#### Exact Hook Configuration Templates

**Antigravity (`~/.gemini/config/hooks.json`):** `PreToolUse` uses `"timeout": 5`; lifecycle hooks (`SessionStart`, `PreInvocation`, `Stop`) use `"timeout": 10` (strictly local fast-path; Blinkt! HTTP probes bounded to `150ms`). All paths resolved via `os.Executable()` + `filepath.EvalSymlinks()`.

```json
{
  "rex-osc7501": {
    "SessionStart": [
      { "type": "command", "command": "/ABS/PATH/TO/flightdeck hook session-start", "timeout": 10 }
    ],
    "PreInvocation": [
      { "type": "command", "command": "/ABS/PATH/TO/flightdeck hook working", "timeout": 10 }
    ],
    "PreToolUse": [
      { "type": "command", "command": "/ABS/PATH/TO/flightdeck hook pre-tool-use", "timeout": 5 }
    ],
    "Stop": [
      { "type": "command", "command": "/ABS/PATH/TO/flightdeck hook stop", "timeout": 10 }
    ]
  }
}
```

**Claude Code (`~/.claude/settings.json`):**

```json
{
  "env": {
    "CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS": "1"
  },
  "hooks": {
    "SessionStart": [
      { "matcher": "", "hooks": [{ "type": "command", "command": "/ABS/PATH/TO/flightdeck hook session-start" }] }
    ],
    "PreToolUse": [
      { "matcher": "", "hooks": [{ "type": "command", "command": "/ABS/PATH/TO/flightdeck hook pre-tool-use" }] }
    ],
    "UserPromptSubmit": [
      { "hooks": [{ "type": "command", "command": "/ABS/PATH/TO/flightdeck hook working" }] }
    ],
    "Stop": [
      { "hooks": [{ "type": "command", "command": "/ABS/PATH/TO/flightdeck hook stop" }] }
    ],
    "StopFailure": [
      { "matcher": "", "hooks": [{ "type": "command", "command": "/ABS/PATH/TO/flightdeck hook stop-failure" }] }
    ],
    "TeammateIdle": [
      { "hooks": [{ "type": "command", "command": "/ABS/PATH/TO/flightdeck hook teammate-idle" }] }
    ],
    "CwdChanged": [
      { "hooks": [{ "type": "command", "command": "/ABS/PATH/TO/flightdeck hook env-sync" }] }
    ],
    "SubagentStart": [
      { "matcher": "", "hooks": [{ "type": "command", "command": "/ABS/PATH/TO/flightdeck hook subagent-start" }] }
    ]
  }
}
```

- **Matcher support:** Only matcher-supporting Claude events (`SessionStart`, `PreToolUse`, `StopFailure`, `SubagentStart`) carry `"matcher": ""`; events without matcher support (`CwdChanged`, `UserPromptSubmit`, `Stop`, `TeammateIdle`, and opt-in `WorktreeCreate`) omit `"matcher"`.
- **Opt-in `WorktreeCreate` / `WorktreeRemove`:** `WorktreeCreate` is omitted from the default global `~/.claude/settings.json` template because registering it replaces Claude Code's built-in worktree creation. Enable `WorktreeCreate` (paired with `WorktreeRemove` for `PGID` reaping) only when FlightDeck manages the worktree lifecycle: `flightdeck hook worktree-create` must explicitly execute `git -C <cwd> worktree add ...`, write `.flightdeck/worktree-grant.json` and `.env.flightdeck`, and print **only** the raw absolute worktree path to `stdout`.
- **`$CLAUDE_ENV_FILE` & subagent propagation:** `$CLAUDE_ENV_FILE` is populated only on `SessionStart`, `Setup`, `CwdChanged`, and `FileChanged` (and Claude `Agent` subagents do not fire `SessionStart`), so `SubagentStart` and `WorktreeCreate` must **not** rely on writing `$CLAUDE_ENV_FILE`. Every `$CLAUDE_ENV_FILE` line must use plain `export KEY='val'` syntax. For Claude subagents, `SubagentStart` injects `additionalContext` (port block, scratch dir, and worktree grant context) AND `PreToolUse` on `Bash` prepends `. "<worktree>/.env.flightdeck" && ` via `hookSpecificOutput.updatedInput` whenever `FLIGHTDECK_PORT_BASE` is absent.

`flightdeck doctor` verifies `PreToolUse` registration, absolute executable binary path, and executes a live dry-run `PreToolUse` deny smoke test with a simulated `FLIGHTDECK_ROLE=orchestrator` `edit_file` payload.

#### Normalised Tool & Pure-Stdlib Shell Lexer Policy Matrix

Canonical actions (`ActionFileRead`, `ActionFileWrite`, `ActionShellExec`, `ActionSwarmSpawn`) normalise both `agy` (`read_file`, `edit_file`/`write_file`, `run_command`, `swarm`) and `claude` (`Read`/`Grep`/`Glob`, `Edit`/`Write`/`MultiEdit`/`NotebookEdit`, `Bash`, `Agent`/`TeamCreate`). `internal/flightdeck/shell_lex.go` implements a deterministic pure-stdlib state-machine lexer tracking `'...'`, `"..."`, `$'...'`, `\`, `;`/`&&`/`||`/`|`/`&`/`\n`, redirections (`>`, `>>`, `>|`, `<>`, `&>`, `2>`), subshells (`$(...)`, `` `...` ``, `<(...)`, `>(...)`), heredocs (`<<`), and nested interpreters (`sh -c`, `bash -c`, `python -c`, `node -e`, `eval`, `exec`, `xargs` — recursively tokenised or denied if opaque).

| Role | `ActionFileRead` | `ActionFileWrite` | `ActionShellExec` | `ActionSwarmSpawn` |
| :--- | :--- | :--- | :--- | :--- |
| **`pm`** | Read-only repo/docs; deny credentials | Deny all repo writes (`$FLIGHTDECK_SCRATCH_DIR` / artifacts only) | Allow `flightdeck *`, `rex *`, `gh issue/pr list\|view\|status`, `git status\|log\|diff`; deny builds/tests/mutators | Deny all |
| **`cos`** | Read-only repo/docs; deny credentials | Deny all repo writes (artifacts/scratch only) | Allow `flightdeck *`, `rex *`, `gh pr list\|view\|status`, `git status\|log\|diff`; deny builds/tests/mutators | Allow `cto` / `cto-*` only |
| **`builder`** | Repo + worktree; deny credentials | Allow only if `EvalSymlinks(target)` is within `grant.WorktreeRoot`, matches `AllowedGlobs`, excludes `DeniedGlobs` & protected paths | Allow build/test/feature-git; deny mutators (`>`, `>>`, `tee`, `sed -i`, `mv`, `cp`, `rm`, `chmod`, `ln`, `dd`, `truncate`) outside `AllowedGlobs` or targeting protected paths; deny `gh pr merge`, `git push * main\|master`, `git push --force/-f/--force-with-lease`, `git reset --hard`, `0.0.0.0` binds | Deny (or read-only if granted) |
| **`critic`** | Repo + worktree; deny credentials | Deny all repo writes (`$FLIGHTDECK_SCRATCH_DIR` only) | Allow read-only git + test/vet/lint; deny mutators, `git push`, `gh pr merge` | Deny |
| **`cto`** | Repo + worktree; deny credentials | Deny direct app-code edits; deny protected paths without escalation | Allow `gh pr *` (enforcing `FLIGHTDECK_MERGE_POLICY`: deny `gh pr merge` under `human-approval`), `git`, `flightdeck *`, `rex *`; deny `git push --force`, `git reset --hard` | Allow `builder-*`, `critic-*`, `qa-builder` |

- **Protected control-plane paths (denied for `builder` mutations):** `.github/workflows/**`, `.githooks/**`, `.agents/**`, `.claude/**`, `.flightdeck/**`.
- **Credential denylist (denied for ALL roles on read, write, and shell):** `~/.ssh/**`, `~/.aws/**`, `**/.env*`, `**/*.pem`, `**/*.key`, `~/.config/gh/hosts.yml`, `~/.netrc`, `$XDG_STATE_HOME/flightdeck/grant.key`.
- **`rex run --env` non-secret constraint:** Because `rex run --env` documents *"saved with the terminal, not for secrets"*, GitHub App `.pem` keys, FG-PATs, and `grant.key` are **never** passed via `rex run --env`.

#### Scoped GitHub Identities & `prepare-commit-msg` Trailers

| Dimension | Option A: GitHub App Installation Tokens (Pure Stdlib) | Option B: Fine-Grained PATs + Branch Rulesets (`hobby-pi`) |
| :--- | :--- | :--- |
| **Mechanism** | `internal/flightdeck/gh_app.go` (~120 LoC) signs an RS256 JWT (`crypto/rsa` + `crypto/sha256`) and mints 1-hour installation tokens via `POST /app/installations/{id}/access_tokens` scoped per role | Repo-scoped FG-PATs (`contents:write`, `pull_requests:write`, no `administration`) + GitHub Rulesets on `main` blocking direct/force pushes |
| **Blast Radius & Ops** | Minimal (1h TTL, single repo + role); requires App registration & `.pem` in `$XDG_STATE_HOME/flightdeck/` | Moderate (30–90d rotation); zero external infra, uses standard `gh` + GitHub UI Rulesets |
| **Adoption Path** | **Target architecture** layered cleanly on top | **Immediate P0 baseline** deployed today |

**Deterministic `prepare-commit-msg` (`0755`):** `flightdeck up` / worktree setup installs a chaining wrapper hook (or `flightdeck doctor` verifies `core.hooksPath` and chains to any pre-existing `<repo>/.githooks/prepare-commit-msg`) rather than clobbering target-repo hooks, and guards `prepare-commit-msg` to skip when `$2` (`COMMIT_SOURCE`) is `merge` or `squash`. The hook invokes `flightdeck hook prepare-commit-msg "$1" "$2" "$3"`, reads the active `WorktreeGrant`, strips `\r`, `\n`, and all ASCII control characters (`< 0x20` and `0x7f`) from every value, and injects trailers via:

```text
git interpret-trailers --in-place \
  --trailer "FlightDeck-Run: <sanitised-run-id>" \
  --trailer "FlightDeck-Role: <sanitised-role>" \
  --trailer "FlightDeck-Task: <sanitised-task-id>" \
  [--trailer "FlightDeck-Critic: <sanitised-critic-id>"] \
  <commit-msg-file>
```

---

### 3.3 P1.1 — Zero-Context Adversarial Critic / Validator Pass

#### Acceptance Contract (`.flightdeck/contracts/<task-id>.json`) & Verdict Receipt (`.flightdeck/verdicts/<task-id>-attempt-<N>.json`)

Contracts are authored by the CTO before a Builder starts and excluded from Builder `owned_paths` so a Builder cannot weaken its own acceptance bar. *(Exact JSON key `behavioral_assertions` and Go identifier `BehavioralAssertions` are preserved for schema compatibility.)*

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "FlightDeckAcceptanceContract",
  "type": "object",
  "additionalProperties": false,
  "required": [
    "schema_version",
    "task_id",
    "goal",
    "owned_paths",
    "forbidden_paths",
    "required_checks",
    "behavioral_assertions"
  ],
  "properties": {
    "schema_version": { "type": "string", "const": "1.0" },
    "task_id": { "type": "string", "pattern": "^[a-zA-Z0-9._-]+$" },
    "run_id": { "type": "string" },
    "base_ref": { "type": "string", "default": "origin/main" },
    "goal": { "type": "string", "minLength": 1 },
    "owned_paths": { "type": "array", "minItems": 1, "items": { "type": "string" } },
    "forbidden_paths": { "type": "array", "items": { "type": "string" } },
    "required_checks": { "type": "array", "minItems": 1, "items": { "type": "string" } },
    "behavioral_assertions": {
      "type": "array",
      "minItems": 1,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "description", "verification_hint"],
        "properties": {
          "id": { "type": "string" },
          "description": { "type": "string" },
          "verification_hint": { "type": "string" }
        }
      }
    },
    "created_at": { "type": "string", "format": "date-time" },
    "created_by": { "type": "string" }
  }
}
```

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "FlightDeckCriticVerdict",
  "type": "object",
  "additionalProperties": false,
  "required": [
    "schema_version",
    "task_id",
    "verdict",
    "attempt",
    "evidence_commands",
    "blocking_findings",
    "diff_sha",
    "critic_model",
    "duration_ms"
  ],
  "properties": {
    "schema_version": { "type": "string", "const": "1.0" },
    "task_id": { "type": "string" },
    "verdict": { "type": "string", "enum": ["PASS", "FAIL"] },
    "attempt": { "type": "integer", "minimum": 1 },
    "diff_sha": { "type": "string", "pattern": "^[a-f0-9]{40,64}$" },
    "base_sha": { "type": "string" },
    "head_sha": { "type": "string" },
    "critic_model": { "type": "string" },
    "duration_ms": { "type": "integer", "minimum": 0 },
    "evidence_commands": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["command", "exit_code", "summary"],
        "properties": {
          "command": { "type": "string" },
          "exit_code": { "type": "integer" },
          "duration_ms": { "type": "integer" },
          "summary": { "type": "string" }
        }
      }
    },
    "blocking_findings": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["code", "file", "line", "message", "remediation"],
        "properties": {
          "code": { "type": "string" },
          "file": { "type": "string" },
          "line": { "type": "integer", "minimum": 0 },
          "message": { "type": "string" },
          "remediation": { "type": "string" }
        }
      }
    },
    "anti_falsification": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "static_violations": { "type": "integer", "minimum": 0 },
        "ownership_violations": { "type": "integer", "minimum": 0 },
        "revert_check_ran": { "type": "boolean" },
        "revert_check_passed": { "type": "boolean" },
        "revert_check_outcome": { "type": "string", "enum": ["pass", "fail", "inconclusive_api_addition", "skipped"] }
      }
    },
    "created_at": { "type": "string", "format": "date-time" }
  }
}
```

```go
const (
	ContractSchemaVersion = "1.0"
	VerdictSchemaVersion  = "1.0"
)

type BehavioralAssertion struct {
	ID               string `json:"id"`
	Description      string `json:"description"`
	VerificationHint string `json:"verification_hint"`
}

type AcceptanceContract struct {
	SchemaVersion        string                `json:"schema_version"`
	TaskID               string                `json:"task_id"`
	RunID                string                `json:"run_id,omitempty"`
	BaseRef              string                `json:"base_ref,omitempty"`
	Goal                 string                `json:"goal"`
	OwnedPaths           []string              `json:"owned_paths"`
	ForbiddenPaths       []string              `json:"forbidden_paths"`
	RequiredChecks       []string              `json:"required_checks"`
	BehavioralAssertions []BehavioralAssertion `json:"behavioral_assertions"`
	CreatedAt            time.Time             `json:"created_at,omitempty"`
	CreatedBy            string                `json:"created_by,omitempty"`
}

type CriticVerdictStatus string

const (
	VerdictPass CriticVerdictStatus = "PASS"
	VerdictFail CriticVerdictStatus = "FAIL"
)

type EvidenceCommand struct {
	Command    string `json:"command"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Summary    string `json:"summary"`
}

type BlockingFinding struct {
	Code        string `json:"code"` // OWNERSHIP_VIOLATION, CHECK_FAILED, TAUTOLOGY_TEST, REVERT_CHECK_FAILED, ASSERTION_UNMET
	File        string `json:"file"`
	Line        int    `json:"line"`
	Message     string `json:"message"`
	Remediation string `json:"remediation"`
}

type AntiFalsificationSummary struct {
	StaticViolations    int    `json:"static_violations"`
	OwnershipViolations int    `json:"ownership_violations"`
	RevertCheckRan      bool   `json:"revert_check_ran"`
	RevertCheckPassed   bool   `json:"revert_check_passed"`
	RevertCheckOutcome  string `json:"revert_check_outcome"` // "pass" | "fail" | "inconclusive_api_addition" | "skipped"
}

type CriticVerdict struct {
	SchemaVersion     string                    `json:"schema_version"`
	TaskID            string                    `json:"task_id"`
	Verdict           CriticVerdictStatus       `json:"verdict"`
	Attempt           int                       `json:"attempt"`
	DiffSHA           string                    `json:"diff_sha"`
	BaseSHA           string                    `json:"base_sha,omitempty"`
	HeadSHA           string                    `json:"head_sha,omitempty"`
	CriticModel       string                    `json:"critic_model"`
	DurationMs        int64                     `json:"duration_ms"`
	EvidenceCommands  []EvidenceCommand         `json:"evidence_commands"`
	BlockingFindings  []BlockingFinding         `json:"blocking_findings"`
	AntiFalsification *AntiFalsificationSummary `json:"anti_falsification,omitempty"`
	CreatedAt         time.Time                 `json:"created_at,omitempty"`
}
```

#### Zero-Context Headless Invocation & Isolation

1. Materialise a detached worktree at the Builder's `HEAD` SHA (`git worktree add --detach /tmp/flightdeck-critic-<task-id>-<attempt> <head-sha>`, removed via `defer`).
2. Compute `diff_sha = sha256(git diff <base>..<head>)` and pass **only** the `AcceptanceContract`, `git diff`, and Layer 1 deterministic pre-check results. The Critic cannot read Builder/CTO transcripts or `board.jsonl`.
3. **Verified `agy` invocation:**
   ```bash
   agy -p \
     --output-format json \
     --json-schema /tmp/flightdeck-critic-<task>.schema.json \
     --model "$FLIGHTDECK_CRITIC_MODEL" \
     --effort "$FLIGHTDECK_CRITIC_EFFORT" \
     --mode plan \
     --disable-slash-commands \
     --new-project \
     --sandbox \
     --print-timeout "$FLIGHTDECK_CRITIC_TIMEOUT" \
     "<critic_prompt>"
   ```
4. **`claude` invocation** *(documented Claude Code print-mode interface; `claude` is not installed on `hobby-pi`; enforce `FLIGHTDECK_CRITIC_TIMEOUT` in Go via `exec.CommandContext` because `claude -p` has no `--print-timeout` flag, and set `FLIGHTDECK_ROLE=critic` in `cmd.Env` as a second defence-in-depth layer)*:
   ```bash
   FLIGHTDECK_ROLE=critic claude -p \
     --output-format json \
     --no-session-persistence \
     --permission-mode dontAsk \
     --json-schema "$(cat /tmp/flightdeck-critic-<task>.schema.json)" \
     --model "$FLIGHTDECK_CRITIC_MODEL" \
     --tools "Read,Grep,Glob,Bash" \
     --disallowedTools "Edit,Write,MultiEdit,NotebookEdit,Agent" \
     --max-turns 12 \
     "<critic_prompt>"
   ```

#### Two-Layer Anti-Falsification & Revert-Check

- **Layer 1 (Deterministic Go pre-checks, zero LLM cost):**
  1. *Ownership & forbidden paths:* Every file in `git diff --name-only <base>..<head>` must match `owned_paths` and exclude `forbidden_paths` (plus `.flightdeck/contracts/*` and `.flightdeck/verdicts/*`).
  2. *Static diff-line scanner (`git diff -U0`):* Flags skipped tests (`t.Skip(`, `t.SkipNow(`, `t.Skipf(`, `xit(`, `it.skip(`, `@pytest.mark.skip`), tautologies (`assert.True(t, true)`, `assert.Equal(t, x, x)`, `if false { t.Fatal`), net-negative assertion counts in modified tests, and stubbed exported handlers (`return nil`, `// TODO`).
  3. *Deterministic Revert-Check (`FLIGHTDECK_CRITIC_REVERT_CHECK=true`, `critic_antifalsify.go`):* When both `prodFiles` and `testFiles` changed, restore `prodFiles` to `<base>` (`git checkout <base> -- <prodFiles...>`) in the detached worktree while keeping the Builder's tests intact, then run `required_checks`. Distinguish compilation/build failure from test assertion failure: if the reverted tree fails to compile (`[build failed]` / compiler exit before test binary execution), classify `revert_check_outcome` as `inconclusive_api_addition` (`skip`, NOT automatic `PASS`, `revert_check_passed = false`) and instruct the Layer 2 LLM Critic to explicitly audit assertion quality on newly added symbols. Only treat a clean test compile plus non-zero test assertion exit as deterministic `pass` (`revert_check_outcome = "pass"`, `revert_check_passed = true`). If all checks still **PASS** against the reverted production code, classify `revert_check_outcome = "fail"` (`revert_check_passed = false`) and emit `REVERT_CHECK_FAILED`.
- **Layer 2 (Adversarial LLM Critic):** Executes `required_checks`, verifies positive and negative/error-path coverage for each `behavioral_assertions` item, and flags mocked core invariants or swallowed errors (`_ = ...`).

#### Quantitative Token Economics Projection (15-PR Wave)

Assuming one `cto` (`gemini-4-neon-high`) with `EnvCTOWarnCtx = 150,000` and `EnvCTORotateCtx = 200,000`:

| Metric | Baseline (No Critic) | Critic-Offloaded (`P1.1`) | Delta |
| :--- | :--- | :--- | :--- |
| **Per-PR CTO context growth** | `25k` tokens (`12k` diff + `8k` test output + `5k` review) | `1.5k` tokens (`600` verdict JSON + `900` merge decision) | **`-94%` / PR** |
| **Peak CTO context (15 PRs)** | Hits `200k` at PR 8 & PR 15 (`20k` base) | `42.5k` (`21%` of rotation cap) | **No rotation** |
| **Mandatory CTO rotations** | **2 rotations** (`cto -> cto-2 -> cto-3`) | **0 rotations** (cache hit rate stays `~90%+`) | **`-2` stalls** |
| **CTO cumulative tokens** | `~4.53M` (`2.26M + 2.15M + 0.12M`) | `~0.93M` (`30` turns × `~31k` avg ctx) | **`-79.5%`** |
| **Isolated Critic spend** | `0` | `~0.50M` (`18` runs @ `1.2` attempts × `~28k`) | `+0.50M` |
| **Total Wave Tokens** | **`~4.53M`** | **`~1.43M`** | **`-68.4%` net** |

#### Builder ↔ Critic Retry State Machine (`K=3`) & Tool Integration

```mermaid
stateDiagram-v2
    [*] --> CONTRACT_READY: "CTO writes .flightdeck/contracts/<task>.json"
    CONTRACT_READY --> BUILDER_WORKING: "Builder implements in workspace:share"
    BUILDER_WORKING --> PRECHECK: "Builder pushes branch & requests Critic"
    PRECHECK --> CRITIC_RUNNING: "Layer 1 checks (ownership, static, revert) complete"
    CRITIC_RUNNING --> VERDICT_PASS: "verdict == PASS && diff_sha matches HEAD"
    CRITIC_RUNNING --> VERDICT_FAIL: "verdict == FAIL && attempt < K"
    CRITIC_RUNNING --> ESCALATED: "verdict == FAIL && attempt >= K"
    VERDICT_FAIL --> BUILDER_WORKING: "Route blocking_findings to Builder (attempt+1)"
    VERDICT_PASS --> READY_FOR_MQ: "Enqueue in flightdeck mq (diff_sha pinned)"
    ESCALATED --> [*]: "Post 4-line Escalation Card to @cto / @coordinator"
    READY_FOR_MQ --> [*]
```

- **Diff-SHA staleness check & TOCTOU guard:** Recomputed before `READY_FOR_MQ` and `gh pr merge`; any mismatch invalidates the verdict (`STALE_VERDICT`). Every `gh pr merge` invocation in `internal/flightdeck/mq.go` must also pass `--match-head-commit <verified-head-sha>` (Section 3.4) so GitHub atomically rejects the merge server-side if the PR tip moved past the Critic/MQ-verified SHA.
- **Exhaustion Escalation Card:** At `attempt >= K` (`FLIGHTDECK_CRITIC_MAX_ATTEMPTS = 3`), FlightDeck posts the 4-line Escalation Card (`[escalate] critic-exhausted`) to `@cto` / `@coordinator`.
- **`review` & `retro` integration:** `flightdeck review --mode critic` renders the latest verdict receipt in a floating Rex layer; `flightdeck retro` populates `RetroSwarm.CriticSummary` (runs, first-pass rate, anti-falsification catches, token/duration totals).

---

### 3.4 P1.2 — Serialised & Bisecting CTO Merge Queue ("Refinery" Mode)

#### CLI Subcommands, Go Structs & State Machine

New `flightdeck mq` subcommands in `cmd/flightdeck/main.go`: `enqueue --pr <N> [--contract <path>] [--priority <0|1|2>]`, `status [--json]`, `run [--once]`, `eject --pr <N> --reason "<msg>"`, `pause`, and `resume`.

```go
type MQState string

const (
	MQStateQueued      MQState = "QUEUED"
	MQStatePrecheck    MQState = "PRECHECK"
	MQStateBatchVerify MQState = "BATCH_VERIFY"
	MQStateBisecting   MQState = "BISECTING"
	MQStateLanding     MQState = "LANDING"
	MQStateMerged      MQState = "MERGED"
	MQStateEjected     MQState = "EJECTED"
)

type MQItem struct {
	PRNumber       int       `json:"pr_number"`
	TaskID         string    `json:"task_id"`
	Branch         string    `json:"branch"`
	BuilderName    string    `json:"builder_name,omitempty"`
	HeadSHA        string    `json:"head_sha"`
	DiffSHA        string    `json:"diff_sha"`
	OwnedPaths     []string  `json:"owned_paths,omitempty"`
	ChangedFiles   []string  `json:"changed_files,omitempty"`
	NeedsHumanAppr bool      `json:"needs_human_approval,omitempty"`
	Priority       int       `json:"priority"`
	State          MQState   `json:"state"`
	BatchID        string    `json:"batch_id,omitempty"`
	EjectReason    string    `json:"eject_reason,omitempty"`
	ConflictFiles  []string  `json:"conflict_files,omitempty"`
	EnqueuedAt     time.Time `json:"enqueued_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type MQStore struct {
	SchemaVersion string    `json:"schema_version"`
	BaseBranch    string    `json:"base_branch"`
	Paused        bool      `json:"paused"`
	ActiveBatchID string    `json:"active_batch_id,omitempty"`
	Items         []MQItem  `json:"items"`
	UpdatedAt     time.Time `json:"updated_at"`
}
```

```mermaid
stateDiagram-v2
    [*] --> QUEUED: "mq enqueue (Critic PASS verified)"
    QUEUED --> PRECHECK: "git merge-tree --write-tree --no-messages --name-only -z"
    PRECHECK --> EJECTED: "exit 1 (text conflict) -> notify Builder"
    PRECHECK --> BATCH_VERIFY: "exit 0 -> assemble clean non-overlapping batch"
    BATCH_VERIFY --> LANDING: "all checks PASS -> merge batch"
    BATCH_VERIFY --> BISECTING: "checks FAIL (after flaky retries)"
    BISECTING --> LANDING: "clean subset isolated"
    BISECTING --> EJECTED: "bad single PR or pairwise conflict isolated"
    LANDING --> MERGED: "gh pr merge + trailers + CI gate ok"
    LANDING --> EJECTED: "gh pr checks failed or race lost"
    MERGED --> [*]
    EJECTED --> [*]
```

#### Zero-Worktree Pre-Check, Speculative Integration Ref & Binary Bisect

1. **Pre-check (`git >= 2.38`):** Run `git merge-tree --write-tree --no-messages --name-only -z <base-oid> <branch-oid>`. Parse NUL-delimited (`\0`) stdout strictly: token 1 = `<tree-oid>`, and subsequent NUL-delimited tokens = exact unquoted conflicting file paths with zero `core.quotePath` escaping bugs. Exit `0` yields the clean `<tree-oid>`; exit `1` extracts conflicted files, transitions to `EJECTED`, and notifies the Builder without touching any working tree.
2. **Speculative batch (`FLIGHTDECK_MQ_BATCH_SIZE = 4`):** Fold clean PRs sequentially via `git merge-tree --write-tree --no-messages --name-only -z <base> <branch>` + `git commit-tree` (holding any PR that conflicts with an earlier queued PR for the next batch), update `refs/flightdeck/mq/batch-<id>`, check out a single detached `/tmp/flightdeck-mq-<id>` worktree, and run `RunChecks` (`DetectTestCommand` + `go vet ./... && go test -race -count=1 ./...` where `go.mod` exists, bounded by `FLIGHTDECK_MQ_VERIFY_TIMEOUT`). Always clean up the worktree and ref.
3. **Flaky guard & binary-bisect (`bisectBatch(baseOID, B)`):**
   - Re-run failing check up to `FLIGHTDECK_MQ_FLAKY_RETRIES` (`1`) times; if it passes on retry, record `FLAKY_PASS` and proceed.
   - Base case `len(B) == 1`: failure proves `B[0]` is a **single bad PR** → `eject(B[0])`.
   - Recursive split (`left = B[:mid]`, `right = B[mid:]` verified independently against `baseOID`):
     - `left` passes, `right` fails → land `left` (advance `baseOID`), recurse on `right`.
     - `left` fails, `right` passes → recurse on `left` to eject culprit(s), re-queue `right`.
     - Both fail → recurse on both halves.
     - **Both pass independently, yet `left + right` failed (pairwise semantic conflict):** Land `left` first (advancing `baseOID`), then re-verify `right` against `newBaseOID` — deterministically isolating and ejecting the conflicting PR in `right`.

#### Landing, Trailers, `human-approval` Partitioning & TUI Surfaces

- **Merge, TOCTOU guard & trailer preservation:** Post `gh pr comment <N> --body "Approved by CTO"` (`prs.go:105`). Every `gh pr merge` invocation in `internal/flightdeck/mq.go` must pass `--match-head-commit <verified-head-sha>` so GitHub atomically rejects the merge server-side if the PR tip moved past the Critic/MQ-verified SHA (complementing Section 3.3's `Diff-SHA` staleness check). Because `--squash` and `--rebase` (`FLIGHTDECK_MQ_MERGE_METHOD`, default `squash`) rewrite the SHA on `origin/main`, refresh `baseOID` via `git fetch origin <base>` after each land. **Omit `--delete-branch`** on `gh pr merge` for `workspace: "share"` worktrees. Pass `--body` on `--squash` to preserve `FlightDeck-Run`, `FlightDeck-Role`, `FlightDeck-Task`, and `FlightDeck-Critic` trailers. Under `FLIGHTDECK_MERGE_POLICY=ci-green`, poll `gh pr checks <N>` every `FLIGHTDECK_MQ_CHECK_INTERVAL` (`15s`) before merging.
- **`human-approval` partitioning:** Compute `blockedPaths` = union of `OwnedPaths` and `ChangedFiles` for pending `NeedsHumanAppr` PRs ahead in the queue. Downstream `PR_k` bypasses into the active batch iff `PR_k.ChangedFiles ∩ blockedPaths == ∅` and `git merge-tree --write-tree --no-messages --name-only -z <base> <branch>` exits `0`.
- **Ejected feedback & TUI:** Post `@<BuilderName> [mq:ejected]` with `ConflictFiles` and `summariseTestFailure` output (escalating to `@cto [escalate]` if the Builder was already killed). Add `CriticBadge`/`MQBadge` to `prs.go`, a 2-line `MERGE QUEUE` strip to `dash/render.go`, `MergeQueue`/`CriticStats` to `dash/json.go`, and `review --mode mq`.

---

### 3.5 P3.2 — Crash-Durable Run Ledger & Watchdog Supervision

#### Append-Only Run Ledger (`internal/ledger/`)

Stored under `<workdir>/.flightdeck/`:
- `ledger.jsonl` — newline-delimited JSONL (`O_APPEND|O_CREATE|O_WRONLY`, `0640`), written in a single `f.Write` call per event.
- `ledger.jsonl.lock` — sibling lock file for `syscall.Flock` (`LOCK_EX` for writers/compactors, `LOCK_SH` for readers), preserving lock continuity across `os.Rename` compactions.
- `ledger.snapshot.json` — atomic materialised state (`tmp` → `f.Sync()` → `os.Rename` → `dir.Sync()`).
- **`fsync` & integrity:** IEEE `CRC32` over canonical envelope + payload; `FLIGHTDECK_LEDGER_FSYNC` (`always` | `critical` | `never`; default `always`).
- **Torn-tail repair:** On open, if the final line fails `json.Unmarshal` or `CRC32` (mid-write crash), back up the torn bytes to `ledger.torn.<ts>.bak` and `os.Truncate(ledgerPath, validEnd)` under `LOCK_EX`. Mid-file corrupt lines emit a diagnostic and skip safely.
- **Compaction:** Every `FLIGHTDECK_LEDGER_COMPACT_EVERY` (`500`) events, fold `ledger.jsonl` into `ledger.snapshot.json`, rotate `ledger.jsonl` → `ledger.jsonl.1`, and write a `SNAPSHOT_COMPACTED` marker — bounding startup replay to `O(1)`.

```go
type EventType string

const (
	EventSessionStarted    EventType = "SESSION_STARTED"
	EventWaveDispatched    EventType = "WAVE_DISPATCHED"
	EventWorktreeCreated   EventType = "WORKTREE_CREATED"
	EventBuilderHeartbeat  EventType = "BUILDER_HEARTBEAT"
	EventCriticVerdict     EventType = "CRITIC_VERDICT"
	EventMQEnqueued        EventType = "MQ_ENQUEUED"
	EventPRMerged          EventType = "PR_MERGED"
	EventPaneReset         EventType = "PANE_RESET"
	EventEscalationOpened  EventType = "ESCALATION_OPENED"
	EventSnapshotCompacted EventType = "SNAPSHOT_COMPACTED"
)

type Envelope struct {
	Seq     uint64          `json:"seq"`
	TS      time.Time       `json:"ts"`
	Type    EventType       `json:"type"`
	Session string          `json:"session"`
	Pane    string          `json:"pane,omitempty"`
	TaskID  string          `json:"task_id,omitempty"`
	CRC32   string          `json:"crc32"`
	Payload json.RawMessage `json:"payload"`
}
```

#### Startup Reconciliation (`RunUp`) & Incremental `FD-PM` Sync

- **`RunUp` reconciliation:** (1) Replay `ledger.snapshot.json` + `ledger.jsonl`; (2) cross-check live Rex panes via `rex ls --json` / `session.view`, recreating missing panes and injecting the Recovery Briefing into `orchestrator` if an active wave exists; (3) cross-check `git worktree list --porcelain` for missing or orphaned worktrees; (4) cross-check `gh pr list --state open` (bounded by `FLIGHTDECK_RECONCILE_GH_TIMEOUT = 10s`, skipped if offline) to catch out-of-band merges; (5) verify recorded port leases and reap dead/orphaned daemon `PGID`s.
- **Cursor-based `FD-PM` sync:** `FD-PM` invokes `flightdeck ledger tail --workdir <dir> --since-seq <cursor> --limit <K> --json` over the Unified `rex_remote` RPC (`Section 3.1`) and persists per-session state in `$XDG_STATE_HOME/flightdeck/pm-sync/<project>/<session>.json`. Events with `Seq <= LastSeq` are ignored idempotently; compaction gaps (`Seq > LastSeq + 1`) trigger a single `flightdeck ledger snapshot --json` pull.

#### Multi-Signal Watchdog & State Machine

Evaluated every `FLIGHTDECK_WATCHDOG_INTERVAL` (`15s`) using 4 combined signals:
1. **Rex OSC 7501 state & transition timestamp** (`StatusEmitter.TransitionTime`).
2. **Incremental `TailCursor`** (`Inode`, `ByteOffset`, `LastGrowthAt`, `Mtime`) in `scanner.go` / `claude_scanner.go` (replacing full-file re-reads).
3. **Pure-stdlib child process tree (`proc_linux.go` `/proc/<pid>/stat` + `/proc/<pid>/cmdline`; `proc_darwin.go` `ps -eo pid,ppid,stat,comm` with `2s` timeout):** Any non-`Z`/non-`T` descendant matching `FLIGHTDECK_WATCHDOG_ACTIVE_PROCS` (`go,compile,link,gcc,clang,rustc,cargo,pytest,node,tsc,make,ninja`) **exempts** the pane from stall escalation.
4. **Claude `StopFailure` / `TeammateIdle` hooks:** `StopFailure` logs `state=error` and transitions straight to `SUSPECT`; `TeammateIdle` records `state=idle` so intentionally parked teammates are not misclassified.

```mermaid
stateDiagram-v2
    [*] --> HEALTHY
    HEALTHY --> SUSPECT: "Transcript flat > StallAfter AND no exempt child proc OR StopFailure"
    SUSPECT --> HEALTHY: "ByteOffset advances OR exempt build proc appears"
    SUSPECT --> PROBE: "Remains flat for ProbeGrace (1/3 StallAfter)"
    PROBE --> HEALTHY: "Pane responds to probe / ByteOffset advances"
    PROBE --> AUTO_RESET: "No response after ProbeTimeout AND resets < MaxResets"
    PROBE --> BLOCKED_ESCALATED: "resets >= MaxResets (circuit breaker tripped)"
    AUTO_RESET --> BACKOFF: "RunReset + Recovery Briefing injected; PANE_RESET logged"
    BACKOFF --> HEALTHY: "BackoffElapsed AND ByteOffset advances"
    BACKOFF --> SUSPECT: "BackoffElapsed AND still flat"
```

- **Backoff & Circuit Breaker:** Exponential delay `BackoffBase * 2^(attempt-1)` (capped at `4 * BackoffBase`). When `resets >= FLIGHTDECK_WATCHDOG_MAX_RESETS` (`3`), emit OSC 7501 `state=blocked:kind=permission:id=<pane>`, log `ESCALATION_OPENED`, and post a `[escalate]` 4-line Escalation Card.

#### Deterministic `flightdeck reset` Recovery Briefing (`<= 14,000` bytes / `<4k` tokens)

Assembled in priority order (`FLIGHTDECK_RESET_BRIEFING_MAX_BYTES = 14000`), truncating lower-priority sections if budget is tight:
1. **P0 — Header & Active Contract/Goal** (`<= 1,500` B): session, role, pane, reset attempt `#N`, `MergePolicy`, `YOLO`, active `WaveID` & `Goal`.
2. **P1 — Git Status & Diff Stat** (`<= 2,500` B): `git status --short` + `git diff --stat`.
3. **P2 — Last Critic Verdict / Failure Tail** (`<= 3,500` B): latest `CRITIC_VERDICT` or `ESCALATION_OPENED`.
4. **P3 — Last 15 Ledger Events** (`<= 4,500` B): chronological `[#seq TS TYPE] summary`.
5. **P4 — Open Worktrees / PRs / Port Leases** (`<= 2,000` B): active branches and pending MQ PRs.

Written atomically to `.flightdeck/reset-briefing-<pane>.md`, logged as `PANE_RESET` with `BriefingHash`, passed via `FLIGHTDECK_RESET_BRIEFING=<path>` in `buildResetSpawnArgs`, injected once on `SessionStart` (or `UserPromptSubmit` / `--append-system-prompt-file` fallback for `claude`), and atomically renamed to `*.injected`.

---

### 3.6 P3.3 — Per-Worktree Ephemeral Port & Runtime Isolation

#### Contiguous Port-Block Lease Scheme

For slot `S ∈ [0, MaxSlots)` (`Start = 20000`, `Stride = 10`, `MaxSlots = 100`, covering `20000–20999`), `Base = Start + S*Stride`:
- `FLIGHTDECK_WORKTREE_SLOT=<S>`
- `FLIGHTDECK_PORT_BASE=<Base>`
- `FLIGHTDECK_PORT_HTTP=<Base + 0>`
- `FLIGHTDECK_PORT_MCP=<Base + 1>`
- `FLIGHTDECK_PORT_METRICS=<Base + 2>`
- `FLIGHTDECK_SCRATCH_DIR=<ScratchRoot>/<session>/<S>` (`0700`)

#### Lease Persistence, `Flock` & Live Port Probing (`internal/flightdeck/ports.go`)

```go
type PortLease struct {
	Slot         int       `json:"slot"`
	BasePort     int       `json:"base_port"`
	Stride       int       `json:"stride"`
	Session      string    `json:"session"`
	WorktreePath string    `json:"worktree_path"`
	PID          int       `json:"pid"`
	PGID         int       `json:"pgid"`
	AcquiredAt   time.Time `json:"acquired_at"`
	HeartbeatAt  time.Time `json:"heartbeat_at"`
}
```

`AcquirePortLease`: (1) Acquire `syscall.Flock(LOCK_EX)` on `$XDG_STATE_HOME/flightdeck/port-leases.lock`; (2) prune stale leases where `syscall.Kill(-pgid, 0) == syscall.ESRCH` or `WorktreePath` is missing; (3) find lowest free slot `S` and **live-probe every port** `p ∈ [Base, Base+Stride)` via `net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))` (skipping the entire block if any port returns `EADDRINUSE`); (4) atomically write `port-leases.json` (`0600`), create `FLIGHTDECK_SCRATCH_DIR`, and release `Flock`.

#### Dual-Backend Parity & Loopback-Only Enforcement

- **Rex Process Env:** `BuildSessionCreateRequest` and worker launch helpers inject `FLIGHTDECK_PORT_*`, `FLIGHTDECK_WORKTREE_SLOT`, and `FLIGHTDECK_SCRATCH_DIR`.
- **Claude Code (`$CLAUDE_ENV_FILE` & subagent propagation):** `$CLAUDE_ENV_FILE` is populated only on `SessionStart`, `Setup`, `CwdChanged`, and `FileChanged` (and Claude `Agent` subagents do not fire `SessionStart`), so `SubagentStart` and `WorktreeCreate` must **not** rely on writing `$CLAUDE_ENV_FILE`. Every `$CLAUDE_ENV_FILE` line must use plain `export KEY='val'` syntax (`export FLIGHTDECK_PORT_BASE='...'`). For Claude subagents, `SubagentStart` injects `additionalContext` AND `PreToolUse` on `Bash` prepends `. "<worktree>/.env.flightdeck" && ` via `hookSpecificOutput.updatedInput` whenever `FLIGHTDECK_PORT_BASE` is absent. Opt-in `WorktreeCreate` (omitted from default `~/.claude/settings.json`; paired with `WorktreeRemove` for `PGID` reaping) runs `git -C <cwd> worktree add ...`, writes `.flightdeck/worktree-grant.json` + `.env.flightdeck`, and prints **only** the raw absolute worktree path to `stdout`.
- **Antigravity (`agy`):** Writes `.env.flightdeck` (excluded via `git rev-parse --git-path info/exclude`, never `filepath.Join(workdir, ".git", "info", "exclude")`, because `<worktree>/.git` is a gitfile pointing to `--git-common-dir`) in `WorktreeRoot` and advertises assigned ports in the `SessionStart` `systemMessage`.
- **Loopback + `rex forward`:** Servers bind exclusively to `127.0.0.1` / `[::1]` and expose remote access via `rex forward <new|open|share>`. When `FLIGHTDECK_ALLOW_WILDCARD_BIND=false`, `PreToolUse` denies `--host 0.0.0.0`, `--bind 0.0.0.0`, `-H 0.0.0.0`, `0.0.0.0:<port>`, and `[::]:<port>`.

#### Deterministic Portable `PGID` Orphan Reaper (`internal/flightdeck/reaper_unix.go`, `reaper_linux.go`, `reaper_darwin.go`)

Triggered on worktree teardown (`WorktreeRemove`), `RunReset`, and `RunUp` reconciliation using pure-stdlib `syscall.Kill` / `syscall.Getpgid` / `Setpgid: true`:
1. Guard `pgid > 1 && pgid != os.Getpgrp()` **and** explicitly forbid `PortLease.PGID` from ever matching the `orchestrator`, `dash`, `prs`, or `tests` Rex block `PGID`s (`pgid != orchestratorPGID` and `pgid != dashPGID/prsPGID/testsPGID`).
2. Send `syscall.Kill(-pgid, syscall.SIGTERM)`.
3. Poll every `50ms` up to `FLIGHTDECK_REAP_GRACE` (`2s`) until `syscall.Kill(-pgid, 0) == syscall.ESRCH`.
4. Send `syscall.Kill(-pgid, syscall.SIGKILL)` if still alive.
5. **Mandatory secondary port-owner sweep:** After `ReapProcessGroup`, live-probe `127.0.0.1` across `[BasePort, BasePort+Stride)`. If any port remains bound, resolve the owning socket inode/PID via `/proc/net/tcp` + `/proc/<pid>/fd` (Linux / `hobby-pi` in `reaper_linux.go`) or `lsof -ti tcp:<port>` (macOS in `reaper_darwin.go`) and terminate only that listener PID before releasing the lease.
6. Remove `FLIGHTDECK_SCRATCH_DIR` and release the `PortLease` under `Flock`.

---

## 4. Cross-Cutting Failure Matrix

| # | Failure Scenario | Detection Signal | Step-by-Step Recovery Invariants | Ledger / OSC / Escalation |
| :--- | :--- | :--- | :--- | :--- |
| 1 | **Tailscale disconnect mid-wave** | `rex -S <host>` returns transport error/timeout; `UnreachableHosts` populated in `DiscoverFleet`. | 1. Remote CoS wave continues autonomously against local `.flightdeck/ledger.jsonl` and local board.<br>2. `FD-PM` marks host `OFFLINE` without cancelling tasks or triggering `PANE_RESET`.<br>3. On reconnect, `FD-PM` pulls `flightdeck ledger tail --since-seq <cursor>` via `rex_remote` and replays `MsgID`-deduplicated board messages. | Zero false `PANE_RESET`; `O(delta)` catch-up on reconnect. |
| 2 | **`agy` hook timeout / fail-open** | `PreToolUse` (`5s`) or lifecycle hook (`10s`) stalls on network/subprocess I/O. | 1. `PreToolUse` executes strictly in-process (`<15ms` p99, zero subprocesses, zero network) and fails closed on internal error.<br>2. `SessionStart`/`PreInvocation`/`Stop` read local state only (Blinkt! HTTP capped at `150ms`).<br>3. `doctor` runs a live dry-run `PreToolUse` deny smoke test. | Local `O_APPEND` ledger writes succeed even when remote `rex` or Blinkt! is down. |
| 3 | **Critic 3-strike loop exhaustion** | 3 consecutive `CRITIC_VERDICT` events with `verdict="FAIL"` for the same `TaskID`. | 1. Halt Builder retries immediately (`attempt >= K`).<br>2. Preserve branch and `.flightdeck/verdicts/` receipts.<br>3. Emit OSC 7501 `state=blocked:kind=permission` and post 4-line Escalation Card to `@cto` / `@coordinator`. | `CRITIC_VERDICT` ×3 → `ESCALATION_OPENED` (`trigger="critic_3_strike"`). |
| 4 | **Bisect conflict with gated `human-approval` PR** | `mq` pre-check or bisect hits conflict against a pending `NeedsHumanAppr` PR. | 1. Leave the `human-approval` PR untouched.<br>2. Park only overlapping downstream PRs (`ChangedFiles ∩ blockedPaths != ∅`); allow disjoint downstream PRs to bypass and land.<br>3. Notify `@coordinator` / `FD-PM` with `ConflictFiles` and PR dependency. | `ESCALATION_OPENED` (`trigger="mq_conflict_gated_pr"`); parked PR resumes automatically once gated PR lands. |
| 5 | **`hobby-pi` reboot recovery** | Host reboot kills `rex` server/panes; `flightdeck up` / `systemd` restarts FlightDeck. | 1. `RunUp` replays `ledger.snapshot.json` + `ledger.jsonl` (repairing any torn tail).<br>2. Reconciles `git worktree list`, `gh pr list`, and `port-leases.json` (reaping dead/orphaned `PGID`s).<br>3. Recreates missing Rex panes and injects `<4k`-token Recovery Briefing into `orchestrator`. | `SESSION_STARTED` + `PANE_RESET` (`reason="host_reboot"`). |
| 6 | **Runaway background daemon port leaks** | Builder/test crash leaves background server bound to worktree port. | 1. On `RunReset`, `WorktreeRemove`, or `RunUp`, look up `PortLease.PGID` (verifying it does not match `orchestrator`/`dash`/`prs`/`tests` Rex block `PGID`s).<br>2. Run `ReapProcessGroup` (`SIGTERM` → `2s` grace → `SIGKILL`), then run the mandatory secondary port-owner sweep across `[BasePort, BasePort+Stride)` on `127.0.0.1` (`/proc/net/tcp` + `/proc/<pid>/fd` on Linux, `lsof -ti tcp:<port>` on macOS) to terminate only any remaining listener PID.<br>3. Remove scratch dir and release `PortLease` under `Flock`; `AcquirePortLease` live-probes `127.0.0.1` across the full stride before re-issuing. | Prevents `EADDRINUSE` across waves; `PORT_RELEASED` recorded. |

---

## 5. Phased Implementation & PR Breakdown

All implementation PRs are structured into six dependency-ordered waves with **strictly non-overlapping file ownership within each parallel wave**. Every PR respects FlightDeck's `<~500`-line small-PR discipline where feasible, runs on `workspace: "share"` branches, and verifies with `go vet ./... && go test -race -count=1 ./...` (plus `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./...`).

### Wave 0 — Foundation & CI Gate (4 Parallel PRs)

| PR | Owned Files | Scope & Deliverables | Depends On | Verification Command |
| :--- | :--- | :--- | :--- | :--- |
| **`PR-0A`** | `.github/workflows/ci.yml` | Lean GitHub Actions CI gate (`go vet`, `go test -race -count=1 ./...` on `ubuntu-latest`, ARM64 `CGO_ENABLED=0` cross-build). | — | `go vet ./... && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./...` |
| **`PR-0B`** | `internal/flightdeck/config.go`, `internal/flightdeck/config_test.go` | Unified config registry for all 40 `FLIGHTDECK_*` keys across `P0.1`–`P3.3` with 4-tier precedence tests. | — | `go test -race -count=1 ./internal/flightdeck -run TestConfig` |
| **`PR-0C`** | `internal/ledger/types.go`, `internal/ledger/store.go`, `internal/ledger/compact.go`, `internal/ledger/reconcile.go`, `internal/ledger/ledger_test.go` | Pure-stdlib append-only ledger (`O_APPEND`, sibling `.lock` `Flock`, `fsync` policy, `CRC32`, torn-tail repair, atomic snapshot compaction). | — | `go test -race -count=1 ./internal/ledger` |
| **`PR-0D`** | `internal/flightdeck/rex_remote.go`, `internal/flightdeck/rex_remote_test.go` | `P0.1` unified `rex_remote` RPC envelope (`rex -S <host> run --wait` + `rex cp`, block-churn cleanup/guard). Extracted to Wave 0 to eliminate the hidden compile-time dependency between Wave 1 `PR-1A` and `PR-1B` and keep `PR-1A` lean. | — | `go test -race -count=1 ./internal/flightdeck -run TestRexRemote` |

### Wave 1 — Remote Transport & Mechanical Policy Core (4 Parallel PRs)

| PR | Owned Files | Scope & Deliverables | Depends On | Verification Command |
| :--- | :--- | :--- | :--- | :--- |
| **`PR-1A`** | `internal/flightdeck/fleet_board.go`, `fleet_board_test.go`, `fleet.go`, `fleet_test.go`, `pm.go`, `pm_test.go` | `P0.1` cross-host discovery, PM guardrail fix, `MsgID`-ACKed Fleet Board, clock-skew tolerance, reconnect backoff. | `PR-0B`, `PR-0D` | `go test -race -count=1 ./internal/flightdeck -run 'Test(Fleet\|PM)'` |
| **`PR-1B`** | `internal/flightdeck/fleet_retro.go`, `fleet_retro_test.go`, `clip.go`, `clip_test.go`, `lua/flightdeck.lua`, `lua_test.go` | `P0.1` remote `clip --host`, streaming `fleet retro --jsonl` with remote temp cleanup, Lua remote server routing. | `PR-0B`, `PR-0D` | `go test -race -count=1 ./internal/flightdeck -run 'Test(FleetRetro\|Clip\|Lua)'` |
| **`PR-1C`** | `internal/flightdeck/grant.go`, `grant_test.go`, `shell_lex.go`, `shell_lex_test.go`, `policy.go`, `policy_test.go` | `P0.2` HMAC-signed `WorktreeGrant`, pure-stdlib shell lexer, role/path/credential/wildcard-bind policy engine. | `PR-0B` | `go test -race -count=1 ./internal/flightdeck -run 'Test(Grant\|ShellLex\|Policy)'` |
| **`PR-1D`** | `internal/flightdeck/ports.go`, `ports_test.go`, `reaper_unix.go`, `reaper_linux.go`, `reaper_darwin.go`, `reaper_test.go` | `P3.3` contiguous port-block lease allocator (`Flock` + full-stride `127.0.0.1` probe), portable `PGID` orphan reaper with Rex-block `PGID` guard, and OS-specific secondary port-owner sweep. | `PR-0B` | `go test -race -count=1 ./internal/flightdeck -run 'Test(Port\|Reaper)'` |

### Wave 2 — Hook Wiring, Doctor Remote, Trailers & Incremental Scanners (4 Parallel PRs)

| PR | Owned Files | Scope & Deliverables | Depends On | Verification Command |
| :--- | :--- | :--- | :--- | :--- |
| **`PR-2A`** | `internal/flightdeck/hook.go`, `hook_pretool_test.go`, `backend.go`, `backend_test.go`, `config/hooks.rex-osc7501.json`, `.githooks/prepare-commit-msg` | `P0.2` dual-adapter `PreToolUse`, `prepare-commit-msg` `git interpret-trailers`, `P3.2` `StopFailure`/`TeammateIdle`, `P3.3` `$CLAUDE_ENV_FILE`/`.env.flightdeck` injection. | `PR-0C`, `PR-1C`, `PR-1D` | `go test -race -count=1 ./internal/flightdeck -run 'Test(Hook\|Backend)'` |
| **`PR-2B`** | `internal/flightdeck/doctor.go`, `doctor_test.go`, `up.go`, `up_layout_test.go` | `P0.1` `doctor --remote`, `P0.2` abs-path + dry-run `PreToolUse` check, `P3.2` `RunUp` reconciliation, `P3.3` port-lease init & `max_parallel_builders`. | `PR-0C`, `PR-0D`, `PR-1A`, `PR-1C`, `PR-1D` | `go test -race -count=1 ./internal/flightdeck -run 'Test(Doctor\|Up)'` |
| **`PR-2C`** | `internal/dash/scanner.go`, `claude_scanner.go`, `proc_linux.go`, `proc_darwin.go`, `proc_test.go` | `P3.2` incremental `TailCursor` byte-offset tracking, `config.go` thresholds, and build-exempt child process tree inspector. | `PR-0B` | `go test -race -count=1 ./internal/dash -run 'Test(Scan\|Proc)'` |
| **`PR-2D`** | `internal/flightdeck/tests.go`, `tests_status_test.go`, `gh_app.go`, `gh_app_test.go` | Reusable `RunChecks` structured runner for Critic/MQ (`P1.1`/`P1.2`) + optional pure-stdlib GitHub App 1h token minter (`P0.2`). | `PR-0B` | `go test -race -count=1 ./internal/flightdeck -run 'Test(Tests\|GHApp)'` |

### Wave 3 — Adversarial Critic & Recovery Briefing (2 Parallel PRs)

| PR | Owned Files | Scope & Deliverables | Depends On | Verification Command |
| :--- | :--- | :--- | :--- | :--- |
| **`PR-3A`** | `internal/flightdeck/critic.go`, `critic_antifalsify.go`, `critic_test.go` | `P1.1` contract/verdict schemas, zero-context `agy`/`claude` headless runner, Layer 1+2 anti-falsification + revert-check, `K=3` Escalation Card. | `PR-0C`, `PR-2D` | `go test -race -count=1 ./internal/flightdeck -run TestCritic` |
| **`PR-3C`** | `internal/flightdeck/briefing.go`, `briefing_test.go`, `reset.go`, `reset_test.go` | `P3.2` deterministic `<4k`-token (`<= 14,000` B) Recovery Briefing capsule + `P3.3` `PGID` reap on `RunReset`. | `PR-0C`, `PR-1D`, `PR-2A` | `go test -race -count=1 ./internal/flightdeck -run 'Test(Briefing\|Reset)'` |

### Wave 4 — Serialised & Bisecting Merge Queue (1 PR)

| PR | Owned Files | Scope & Deliverables | Depends On | Verification Command |
| :--- | :--- | :--- | :--- | :--- |
| **`PR-3B`** | `internal/flightdeck/mq.go`, `mq_bisect.go`, `mq_test.go` | `P1.2` `git merge-tree --write-tree` pre-check, speculative ref, binary-bisect isolation, `human-approval` partitioning, squash trailer preservation. | `PR-0C`, `PR-2D`, `PR-3A` | `go test -race -count=1 ./internal/flightdeck -run TestMQ` |

### Wave 5 — TUI Surfaces, Watchdog, Retro & CLI Wiring (3 Parallel PRs)

| PR | Owned Files | Scope & Deliverables | Depends On | Verification Command |
| :--- | :--- | :--- | :--- | :--- |
| **`PR-4A`** | `internal/dash/watchdog.go`, `watchdog_test.go`, `status_emitter.go`, `status_emitter_test.go`, `render.go`, `json.go`, `swarm.go` | `P3.2` Watchdog state machine + OSC 7501 `blocked` circuit breaker; `P1.1`/`P1.2`/`P3.2` TUI badges & JSON snapshot fields. | `PR-2C`, `PR-3A`, `PR-3B`, `PR-3C` | `go test -race -count=1 ./internal/dash` |
| **`PR-4B`** | `internal/flightdeck/prs.go`, `prs_test.go`, `review.go`, `review_test.go`, `retro.go`, `retro_test.go` | `P1.1`/`P1.2` `prs` badges, `review --mode critic\|mq`, `retro` Critic/MQ summary metrics. | `PR-3A`, `PR-3B` | `go test -race -count=1 ./internal/flightdeck -run 'Test(PR\|Review\|Retro)'` |
| **`PR-4C`** | `cmd/flightdeck/main.go`, `cmd/flightdeck/mq_cmd.go`, `cmd/flightdeck/ledger_cmd.go`, `cmd/flightdeck/grant_cmd.go`, `README.md`, `AGENTS.md` | CLI subcommands (`mq`, `ledger`, `grant`, `doctor --remote`) and documentation updates. | `PR-1A`, `PR-1C`, `PR-2B`, `PR-3B`, `PR-3C` | `go vet ./... && go test -race -count=1 ./...` |
