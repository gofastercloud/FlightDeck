# FlightDeck

A single, zero-dependency Go binary powering a persistent 4-pane **Chief of Staff** workspace for [Rex](https://www.superlogical.com/rex/docs) with first-class multi-backend support for Google Antigravity CLI (`agy`, default) and Claude Code Agent Teams (`--backend claude` / `FLIGHTDECK_BACKEND=claude`).

**Site & Demo:** [gofastercloud.github.io/FlightDeck](https://gofastercloud.github.io/FlightDeck/)

## Workspace Layout

Sessions are named `FD-<repo>` by default (for example `FD-FlightDeck`), so multiple workspaces sit cleanly alongside other Rex sessions.

| Pane | Label | Geometry | Purpose |
| :--- | :--- | :--- | :--- |
| **Pane 1** | `orchestrator` | Left (45% width, full height) | Interactive **Chief of Staff** (`agy --model "Gemini 4 Neon (Medium)"`) guided by global `~/.gemini/config/rules/flightdeck-cos.md` and [AGENTS.md](AGENTS.md). Stays light and always available, delegating engineering execution to a persistent `cto` `/swarm` worker. |
| **Pane 2** | `agents` | Top-Right (55% width, 50% height) | Live 3-tier responsive Go dashboard (`flightdeck dash`) showing the `CoS → CTO → Builders` hierarchy, working vs waiting counts, 10m activity sparkline, cache hit bar, Gemini/Claude quota burn rate, swarm board feed, recent events, and Blinkt! LED control. |
| **Pane 3** | `prs` | Middle-Right (55% width, 25% height) | Clickable OSC 8 GitHub Pull Request board (`flightdeck prs`) with open PR count, `r`-to-refresh, and automatic repo detection once a GitHub remote is added. |
| **Pane 4** | `tests` | Bottom-Right (55% width, 25% height) | Greenfield-aware project test runner (`flightdeck tests`) with `.flightdeck.env` / script precedence, `PASS`/`FAIL`/amber `TIMEOUT` status, configurable timeout (`5m` default on `arm64`, `3m` elsewhere), and `r`-to-re-run. |

## Two-Tier Native `/swarm` Pattern (`CoS → CTO → Builders`)

FlightDeck keeps the hierarchy strictly to **two management tiers** so you never stall waiting on a single overloaded agent:

1. **Chief of Staff (`orchestrator` pane):** Always available on a fast model (`--cos-model`, default `Gemini 4 Neon (Medium)`). Translates rough ideas and pivots into crisp requirements, constraints, and acceptance criteria; never writes repo code or runs long builds.
2. **CTO / Tech Lead (`cto` persistent `/swarm` worker):** Spawned by CoS on higher reasoning (`--cto-model`, default `gemini-4-neon-high`). Owns architecture, decomposes work into parallel builders with structured briefs (specifying exact owned files, interface signatures, exact verification command, and explicit exclusions), delegates multi-step smoke-test suites and deep repo audits to short-lived `qa-builder` workers (rather than burning 80+ tool calls itself), resolves conflicts, runs a CI-parity gate mirroring `.github/workflows` alongside `go vet ./... && go test -race -count=1 ./...` before `gh pr merge` (or escalates risky/ambiguous PRs to CoS/human), enforces lean CI with local `pre-push` hooks (heavy checks local, GitHub Actions lightweight), sends periodic (`>=15m`) structured YAML `[status]` updates to CoS while active, and reaps finished workers. CoS reuses `cto` within the same epic and rotates cleanly (`swarm kill cto` then a fresh roster name such as `cto-2`, since killed names remain reserved in `/swarm` and `flightdeck dash` recognises `cto` and `cto-*` consistently) between unrelated feature epics or when `flightdeck dash` flags high per-turn context.
3. **Builders (ephemeral `/swarm` workers):** Spawned by `cto` (`--worker-model`, default `gemini-4-hydrogen-medium`) following small-PR discipline: one builder = one `workspace: "share"` worktree = one focused PR (`<~500` lines when feasible) on a feature branch. Builders never merge directly; they open PRs (`gh pr create`) and request review from `@cto`.

## Pure PM Mode & Hidden Fleet Board (`v0.4.0`)

For multi-repository projects, FlightDeck provides a **Pure PM** coordinator (`FD-PM-<project>`) backed by an append-only **Hidden Fleet Board** for non-intrusive, cross-session coordination.

### Pure PM Mode (`FD-PM-<project>`)

- **Launch:** `flightdeck up --pm --project <X>` (supports both `--backend agy` and `--backend claude`), setting `FLIGHTDECK_ROLE=pm` and `FLIGHTDECK_PROJECT=<X>`.
- **4-Pane Workspace:** Launches `orchestrator` (Pure PM), `fleet` (`flightdeck fleet dash --project <X>`), and a 50/50 bottom-right split of `prs` (`flightdeck prs --project <X>`) | `issues` (`flightdeck issues --project <X>`).
- **Zero-Code / Zero-`/swarm` Coordination Boundary:** A Pure PM is strictly forbidden from editing repository files, running builds or tests, or spawning `cto`, builders, `qa-builder`, or any `/swarm` workers. It coordinates exclusively across project sessions via `flightdeck fleet` and tracks dependencies in the Master repo's GitHub Issues.
- **Single-PM Guardrail:** Enforces at most one active `FD-PM-<project>` session per `--project <X>` across local and remote Rex hosts. Fails safe if remote hosts are unreachable unless `--force` is passed (and never overrides a live PM session).
- **Multi-Tab Project Sessions:** When `flightdeck up --project <X>` runs on the same Rex host where `FD-PM-<X>` is already live, it adds the repository's 4-pane workspace (`orchestrator | agents / prs / tests`) as a named `<repo>` tab inside `FD-PM-<X>` (idempotently focusing the existing tab if already present). Pass `--standalone` (or set `FLIGHTDECK_STANDALONE=1`) to force a separate `FD-<repo>` session, or run on a remote host without a local `FD-PM-<X>` to fall back to standalone mode.
- **Convert Session to Project (`flightdeck promote`):** Run `flightdeck promote --project <X> [--session <FD-repo>] [--yolo]` (or use the Rex Command Palette action `"FlightDeck: Convert Session to Project…"`) to persist `FLIGHTDECK_PROJECT=<X>` in `<repo>/.flightdeck.env`, launch `FD-PM-<X>` if not already running (automatically inheriting `--yolo` from the source session), and move the live `FD-<repo>` window into `FD-PM-<X>` as a `<repo>` tab via `session.transfer_window` with zero restart of running agents.

### Hidden Fleet Board Architecture

Instead of injecting raw keystrokes into an active `orchestrator` prompt, PM ↔ CoS messages flow through a persistent, append-only project board:

- **Append-Only JSONL Board:** `$XDG_STATE_HOME/flightdeck/boards/<project>.jsonl` (defaulting to `~/.local/state/flightdeck/boards/<project>.jsonl` when `XDG_STATE_HOME` is unset).
- **Per-Session Read Cursors:** `$XDG_STATE_HOME/flightdeck/boards/<project>.cursors/<session>.seq` tracks the highest sequence number read by each session.
- **Zero-Clobber `flightdeck fleet send`:** `flightdeck fleet send` is board-backed by default so it never interrupts or clobbers typed input in a target pane. When sending a `[dispatch]` message to an `idle` or `waiting` session, it automatically sends a lightweight wake-up prompt (overridable via `--wake`, `--no-wake`, or `FLIGHTDECK_FLEET_AUTO_WAKE`). Pass `--direct` as an escape hatch when you explicitly need raw `rex send` delivery to the target `orchestrator` pane.
- **Hook-Based Non-Intrusive Delivery:** `SessionStart` and `PreInvocation` hooks inspect unread Fleet Board messages addressed to the active session (or `@all`) and inject them cleanly via `systemMessage`, advancing the session's cursor without disturbing terminal input.

| Command | Purpose |
| :--- | :--- |
| `flightdeck fleet post [--project <X>] [--to <session\|@all>] <message...>` | Append a message to the project's Fleet Board. |
| `flightdeck fleet read [--project <X>] [--since <N>] [--unread] [--mark-read] [--json]` | Read board messages (full history, since sequence `N`, or unread only) with optional cursor advancement and JSON output. |
| `flightdeck fleet board [--project <X>] [--drawer] [--close] [--limit N]` | Render the Fleet Board in the terminal or toggle/close its full-width floating Rex drawer. |
| `flightdeck fleet send [--project <X>] [--host <H>] [--direct] [--wake\|--no-wake] <session> <message...>` | Post to the Fleet Board by default, auto-waking `idle`/`waiting` targets on `[dispatch]` (`--wake`/`--no-wake` to override, `--direct` for raw `rex send` delivery). |
| `flightdeck fleet status [--project <X>] [--json] [--local-only] [--verbose]` | Discover and inspect active FlightDeck sessions across local and remote Rex hosts (`--verbose` expands `TESTS` with failing package, age, and staleness). |
| `flightdeck fleet dash [--project <X>] [--backend <agy\|claude>] [--interval 5s] [--quota-interval 60s] [--once] [--local-only]` | Live 1-row-per-session fleet dashboard with consolidated worker totals, `agy` quota/burn-rate summary, and `inbox: <N> unread` Fleet Board badge. |
| `flightdeck fleet retro [--project <X>] [--last N] [--json] [--local-only]` | Generate a unified cross-project retrospective across local and remote sessions. |

### Master-Repo GitHub Issues Roadmap & CoS → PM Reporting

- **Standard Minimal Labels & Milestones:** Track the cross-repo backlog in Master-repo GitHub Issues (`gh issue`) using `roadmap` (grouped by GitHub Milestones for releases), priority (`P0` / `P1` / `P2`), target module (`mod:<repo>`), and lifecycle state (`ready` → `dispatched` → `blocked`). Pure PM (`FD-PM-<project>`) has full autonomy to create, update, label (`gh label`), milestone (`gh api` on `repos/<owner>/<repo>/milestones`), comment on, and close GitHub issues without asking the human.
- **Wave Sequencing & Proactive Stewardship (Default):** Once an issue's dependencies are satisfied, the PM flips its label to `dispatched`, sends the issue URL and acceptance criteria to the target repository's CoS via `flightdeck fleet send`, and links the resulting PR or tag before closing the Master issue. While any issue is `dispatched`, Pure PM keeps a default 10–15 minute `schedule` check-in active (`flightdeck fleet status` + `flightdeck fleet read --unread --mark-read`), wakes idle CoS sessions sitting on unread dispatches (`flightdeck fleet send --direct`), and cancels the timer as soon as dispatched work finishes (zero idle spam). In normal mode it asks before dispatching the next Milestone or wave (distinct from GitHub issue tracking, which is always autonomous); with `--yolo` (`FLIGHTDECK_YOLO=1`) it automatically chains unblocked dependency waves within the approved roadmap (respecting explicitly parked issues or milestones).
- **Mandatory CoS → PM Reporting Loop:** Whenever `FLIGHTDECK_PROJECT` is set on a member CoS (`FLIGHTDECK_ROLE=orchestrator`), standing rules require it to report back to `FD-PM-$FLIGHTDECK_PROJECT` with `[done]` (session, Master issue `#`, PR `#`/tag, verification summary), `[blocked]`/`[escalate]` on cross-repo blockers, and periodic YAML `[status]` updates while work is in flight.

### PM-Led Cross-Project Retro (`v0.5.0`)

At milestone or wave close, a Pure PM (`FD-PM-<project>`) can run a single command to audit velocity, context pressure, cache efficiency, role adherence, and Fleet Board flow across every repository in the project:

- **Structured Single-Session JSON (`flightdeck retro --json`):** Emits a machine-readable `RetroReport` payload summarising scoped swarms (`--cwd`, `--all`, `--last N`, `--backend agy|claude`), per-agent token/cache metrics, tool calls, errors, compactions, peak CTO context, and role-adherence flags.
- **Cross-Project Fleet Aggregation (`flightdeck fleet retro [--project <X>] [--last N] [--json] [--local-only]`):** Discovers all sessions tagged with `--project <X>` (or inferred from `FLIGHTDECK_PROJECT` / `.flightdeck.env`) and aggregates their retrospectives into an executive Markdown/terminal table (or JSON with `--json`).
- **Local In-Process vs Remote Rex Host Collection:** Local sessions are collected in-process via the local transcript scanner (`RetroReport`), while sessions running on remote Rex hosts are queried over Rex host execution (`flightdeck retro --json --cwd <workdir> --last <N>`) unless `--local-only` is passed.
- **Cross-Project Rollups & Fleet Board Telemetry:** Computes project-wide totals and averages for tool calls, errors, compactions, cache hit %, peak CTO context, and role-adherence flags (`[!edit]`, `[inherit]`), alongside Fleet Board communication telemetry (total posts, `[done]`, `[blocked]`/`[escalate]`, `[status]` updates, and unread counts).
- **Pure PM Milestone-Close Usage:** Pure PM standing rules instruct `FD-PM-<project>` to run `flightdeck fleet retro --project $FLIGHTDECK_PROJECT` when closing a release milestone or delivery wave to surface bottlenecks, context-rotation hotspots, and communication gaps without touching any repository code.

## Key Features

- **Zero-Dependency Go Binary (`flightdeck`):** Single static executable (`up`, `dash`, `prs`, `tests`, `review`, `reset`, `clip`, `mq`, `ledger`, `grant`, `hook`, `ls`, `fleet`, `install`, `doctor`, `retro`, `version`/`--version`/`-v`) with no `jq`, `curl`, or `python3` required at runtime.
- **3-Tier Responsive Dashboard (`flightdeck dash`):** Adapts automatically to `wide`, `medium`, and `compact` terminal widths on live `SIGWINCH` resizes, uses the alternate screen buffer for zero scrollback leaks, scopes cleanly to the active session and working directory (`--session`, `--workdir`), tracks `bg-cmd` (background command) state, supports `--once --json` structured output, indents builders beneath `cto`, caps killed worker rows (`+N more killed`), surfaces meaningful finished-worker board summaries, tracks true per-turn context-window telemetry (`input + cache_read` tokens, flagging amber `>=150k` and red `>=250k` with `[ctx ...]` badges) so it is obvious when to rotate `cto`, and shows inline role-adherence badges (`[!edit]` when Chief of Staff edits a repo file; `[inherit]` when a live builder is not isolated in a worktree/share workspace).
- **Structured Escalation Cards & Live Approval Banner:** When `cto` escalates a PR or decision to `@coordinator`, it uses a mandatory **4-line Escalation Card** (`1. Why this needs your approval`, `2. Blast radius`, `3. Verification status`, `4. Decision needed & CTO recommendation`) prefixed with `[escalate]` or `[approval]` (cleared by `[resolved]`, `[approved]`, or `[done]`). `flightdeck dash` renders a live amber/red `▲ APPROVAL NEEDED:` banner directly above `SWARM BOARD` across `wide`, `medium`, and `compact` layouts for both `agy` `/swarm` and `claude` Agent Teams.
- **Swarm Board, Telemetry & Diagnostics (`doctor` / `retro`):** Reads local Antigravity brain transcripts or Claude Code Agent Teams transcripts/inboxes directly from disk. `flightdeck doctor` verifies binaries, GitHub auth, hooks/settings, CoS rules, Rex skill, and Blinkt! (use `doctor --remote <host>` to pre-flight remote Rex hosts), while `flightdeck retro` scopes to the current workspace by default (`--cwd`, `--all`, `--last N`, `--json`, `--jsonl`) and summarises recent runs, per-CTO breakdowns, token/cache efficiency, errors, compactions, and role adherence. Across multi-repo projects, `flightdeck fleet retro` aggregates local and remote `RetroReport` data alongside Fleet Board telemetry. For `agy`, `dash` also reports 5-hour / weekly quota burn rate; for `claude`, telemetry is strictly local with no private quota scraping.
- **Hardened Remote Factory Capabilities:**
  - **Mechanical `PreToolUse` Grants (`flightdeck grant`):** Host-signed `.flightdeck/worktree-grant.json` manifests enforce role, task, and file-ownership globs in-process across `agy` and `claude`.
  - **Zero-Context Adversarial Critic (`review --mode critic`):** Runs isolated headless checks with deterministic anti-falsification and revert-check verification before PRs enter the merge queue.
  - **Serialised & Bisecting Merge Queue (`flightdeck mq`, `review --mode mq`):** Zero-worktree `git merge-tree` conflict pre-checks, speculative batching, flaky-guarded binary bisect, `human-approval` partitioning, and `--match-head-commit` TOCTOU landing.
  - **Crash-Durable Run Ledger & Watchdog (`flightdeck ledger`):** Append-only CRC32-verified `.flightdeck/ledger.jsonl` with torn-tail repair, atomic snapshot compaction, incremental `FD-PM` `tail` sync, and `<4k`-token Recovery Briefings on `flightdeck reset`.
  - **Per-Worktree Ephemeral Port Isolation:** Contiguous `FLIGHTDECK_PORT_*` slot leases under `Flock` with loopback-only enforcement and portable `PGID` orphan reaping on teardown or reset.
- **Greenfield-Ready `tests` & `prs` Panes:**
  - `flightdeck tests` fingerprints unborn repos (no initial commit required), respects `--cmd` / `FLIGHTDECK_TEST_CMD` → `.flightdeck.env` → `./scripts/flightdeck_test.sh` → `./scripts/test.sh` → `Makefile` → `go.mod` (`go test -timeout 2m ./...`) → `pytest` → `package.json`, renders an amber `TIMEOUT` badge when runs exceed `--timeout`, and defaults to `5m` on `arm64` (`3m` elsewhere).
  - `flightdeck prs` dynamically re-probes `gh repo view` on refresh and poll ticks when started before a GitHub remote exists, supports `--project <X>` to aggregate PRs across all repositories in a project, and retains recently merged PRs for 5 minutes with a `MERGED` status plus `Approved by CTO` / `Approved by Owner` attribution (driven by CTO's `Approved by CTO` PR comment).
- **Project Tagging, Cross-Host Fleet & Pure PM Mode (`v0.2.0`–`v0.4.0`):** Tag workspaces with `--project <X>`, `FLIGHTDECK_PROJECT`, or `.flightdeck.env` across `up`, `dash` (`--json`), `ls`, `prs`, and `fleet`; coordinate across local and remote Rex hosts with `flightdeck fleet`; and run a 3-pane `FD-PM-<project>` coordinator backed by the [Hidden Fleet Board](#pure-pm-mode--hidden-fleet-board-v040).
- **Optional Blinkt! LED Lease Integration:** When `blinkt-status` is running on localhost (`127.0.0.1:8789`), FlightDeck leases the LED strip during active sessions and returns it cleanly on exit (cyan bar for actively working agents, pulsing blue while CoS is working, flashing red on stop/error, green/red wipes on worker start/finish).
- **Supported Surfaces Only:** Uses only the unmodified `agy` binary and official customisation surfaces (`~/.gemini/config/hooks.json`, `~/.gemini/config/rules/flightdeck-cos.md`, `~/.gemini/config/skills/`, `AGENTS.md`).

## Native Rex Upgrades

- **Hierarchical OSC 7501 Status:** `flightdeck dash` and `flightdeck tests` emit structured `program_status` records so Rex surfaces active working/waiting counts and `approval` / `blocked` escalations directly in session metadata.
- **OSC 7577 Program Resume:** `dash`, `prs`, and `tests` emit signed Program Resume records so Rex can restore utility panes cleanly across restarts.
- **Atomic `session.create`, In-Place Pane Reset, Floating Review & Clip Drawers (`flightdeck review`, `flightdeck reset`, `flightdeck clip`):** `flightdeck up` provisions the 4-pane workspace atomically, `flightdeck reset [orchestrator|agents|fleet|prs|tests]` cleanly replaces a single crashed or stale pane in-place without disturbing sibling panes, `flightdeck review` opens, toggles, or closes a floating review layer (`pr`, `git`, `retro`, `builder`, `critic`, `mq`, or a custom command), and `flightdeck clip` opens a full-width floating command snippet / copy drawer (`[c]` to copy via `pbcopy`/`wl-copy`/`xclip`/OSC 52, `[q]` to close, `--host <H>` for remote Rex hosts) or copies the last orchestrator response directly from the session transcript (`--last-response`) so long or multi-line Markdown never wraps inside narrow panes.
- **Optional Rex Lua Module (`flightdeck.lua`):** `flightdeck install` writes `flightdeck.lua` to `$XDG_CONFIG_HOME/rex/flightdeck.lua` (default `~/.config/rex/flightdeck.lua`) without modifying `~/.config/rex/init.lua`. Opt in by adding `require("flightdeck")` (optionally calling `fd.set_resume_dir("~/Code")` or `fd.set_leader("ctrl+alt+d")`) and running `rex config reload` to enable `resume.trust.flightdeck`, 16 Command Palette actions (including `flightdeck_clip_drawer`, `flightdeck_clip_last_response`, `flightdeck_fleet_board`, `flightdeck_reset_orchestrator`, `flightdeck_promote_project` `"FlightDeck: Convert Session to Project…"`, and `flightdeck_shortcuts`), and the exclusive `flightdeck` leader key mode (`ctrl+alt+d`):

  | Leader Sequence | Command Palette Action | Description |
  | :--- | :--- | :--- |
  | `ctrl+alt+d` then `a` | `flightdeck_escalations` | Jump to active escalations |
  | `ctrl+alt+d` then `w` | `flightdeck_workspaces` | Open workspace switcher / searchable repository picker |
  | `ctrl+alt+d` then `y` | `flightdeck_launch_yolo` | Launch new FlightDeck workspace (YOLO) via searchable repository picker |
  | `ctrl+alt+d` then `t` | `flightdeck_refresh_tests` | Refresh `tests` pane |
  | `ctrl+alt+d` then `p` | `flightdeck_refresh_prs` | Refresh `prs` pane |
  | `ctrl+alt+d` then `r` | `flightdeck_refresh_all` | Refresh `tests` and `prs` panes |
  | `ctrl+alt+d` then `d` | `flightdeck_review_toggle` | Toggle floating review layer |
  | `ctrl+alt+d` then `x` | `flightdeck_review_close` | Close floating review layer |
  | `ctrl+alt+d` then `c` | `flightdeck_rotate_cto` | Rotate `cto` worker |
  | `ctrl+alt+d` then `s` | `flightdeck_clip_drawer` | Open Command Snippet / Copy Drawer (`flightdeck clip --drawer`) |
  | `ctrl+alt+d` then `l` | `flightdeck_clip_last_response` | Copy Last Orchestrator Response (`flightdeck clip --last-response`) |
  | `ctrl+alt+d` then `b` | `flightdeck_fleet_board` | Open Hidden Fleet Board Drawer (`flightdeck fleet board --drawer`) |
  | `ctrl+alt+d` then `o` | `flightdeck_reset_orchestrator` | Reset Orchestrator Pane in-place (`flightdeck reset orchestrator`) |
  | `ctrl+alt+d` then `h` | `flightdeck_shortcuts` | Open interactive keyboard shortcuts cheat sheet |

### YOLO Mode (`--yolo` / `FLIGHTDECK_YOLO=1`)

- **Activation:** Launch with `flightdeck up --yolo` or `FLIGHTDECK_YOLO=1` (supported on both `agy` and `claude` backends). FlightDeck passes `--dangerously-skip-permissions` to the orchestrator CLI, propagates `FLIGHTDECK_YOLO=1` across panes, renders a bold red `[YOLO]` badge in `flightdeck dash` that survives Rex OSC 7577 Program Resume, and exposes a YOLO workspace launcher in `flightdeck.lua` (`ctrl+alt+d` then `y`, or `+ Launch New FlightDeck Workspace (YOLO)…`).
- **Merge-Policy Interaction:** YOLO mode defaults to immediate YOLO merge with zero escalations. Combining `--yolo` (or `FLIGHTDECK_YOLO=1`) with an explicit conflicting `--merge-policy` (`ci-green` or `human-approval`) fails fast.
- **Preserved Hierarchy & Non-Negotiable Safety Floor:** YOLO mode preserves the `CoS → CTO → Builders` hierarchy (CoS remains strictly no-hands-on-keyboard) and isolated worktree feature branches + PRs. It still strictly forbids destructive git operations (`git push --force`, `git reset --hard`, destructive branch/history rewrites) and committing secrets, credentials, or keys.

## Prerequisites

> **Before installing or launching FlightDeck:**
> - `Go 1.24+` (for building from source; or cross-compile with `make build-pi` for Linux ARM64)
> - `rex 1.0+` (Superlogical Rex CLI)
> - `agy` (`~/.local/bin/agy` v1.5+, authenticated interactively) for the default `agy` backend, **or** `claude` (Claude Code CLI with `--teammate-mode` Agent Teams support) for `--backend claude`
> - Authenticated `gh` CLI (`gh auth login`)
> - Run `flightdeck doctor` after installing to verify your local setup

## Installation

```bash
cd FlightDeck
./install.sh
```

`./install.sh` builds `~/.local/bin/flightdeck` (or uses an existing binary if `go` is absent), writes the global CoS rules to `~/.gemini/config/rules/flightdeck-cos.md`, registers the `rex-osc7501` hooks in `~/.gemini/config/hooks.json`, and bridges the Rex skill into `~/.gemini/config/skills/rex`.

For local development, enable the repo-tracked pre-push hook (`.githooks/pre-push`) to run `go vet ./...` and `go test -race -count=1 ./...` before pushing (on Linux `aarch64`/`arm64`, it probes `-race` on `./internal/rexosc` first and falls back to `go test -count=1 ./...` with a warning if unsupported):

```bash
git config core.hooksPath .githooks
```

## Claude Code (Agent Teams)

FlightDeck supports Claude Code as a first-class backend via `--backend claude` or `FLIGHTDECK_BACKEND=claude` (while `--backend agy` remains the default).

- **Hard requirement:** Claude Code CLI supporting `--teammate-mode` and `CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1`. FlightDeck fails fast if Agent Teams are unavailable — there is **zero fallback to standard subagents**.
- **Default Claude models:** `sonnet` (CoS), `opus` (CTO), and `sonnet` (Builders).
- **Local telemetry only:** The Claude backend reads local `~/.claude/projects/` JSONL transcripts and `~/.claude/teams/` metadata; it performs **no private Anthropic/Claude quota scraping**.

```bash
# Configure ~/.claude/settings.json, ~/.claude/flightdeck-cos.md, and Rex skill
flightdeck install --backend claude

# Verify Rex, Claude CLI + --teammate-mode, gh auth, settings.json, and CoS rules
flightdeck doctor --backend claude

# Launch FD-<repo> with Claude Code Agent Teams
flightdeck up --backend claude

# Smoke-test the dashboard or generate a post-run Agent Teams retro
flightdeck dash --backend claude --once
flightdeck retro --backend claude
```

## Usage

```bash
# Launch FD-<repo> for the current directory (defaults to --backend agy)
flightdeck up

# Launch for a specific directory and GitHub repo(s)
flightdeck up ~/Code/utilities/FlightDeck gofastercloud/FlightDeck

# Override CoS, CTO, or builder models
flightdeck up --cos-model "Gemini 4 Neon (Medium)" --cto-model gemini-4-neon-high --worker-model gemini-4-hydrogen-medium

# Enforce CI-green or human-approval PR merge guardrails
flightdeck up --merge-policy ci-green
flightdeck up --merge-policy human-approval

# Launch in YOLO mode (auto-approve, fast PRs, zero escalations)
flightdeck up --yolo
flightdeck up --backend claude --yolo

# Tag a workspace with a project and launch Pure PM Mode (4-pane FD-PM-<project>)
flightdeck up --project myproj
flightdeck up --project myproj --standalone
flightdeck up --pm --project myproj
flightdeck up --pm --project myproj --backend claude

# Promote a live standalone FD-<repo> session into FD-PM-<project> as a <repo> tab
flightdeck promote --project myproj --session FD-myrepo
flightdeck promote --project myproj --yolo

# Inspect, coordinate, and message your cross-host fleet & Fleet Board
flightdeck ls --project myproj
flightdeck fleet status --project myproj
flightdeck fleet dash --project myproj
flightdeck fleet post --project myproj --to FD-myrepo "Check PR #12"
flightdeck fleet read --project myproj --unread --mark-read
flightdeck fleet board --project myproj --drawer
flightdeck fleet send --project myproj FD-myrepo "Check PR #12"
flightdeck fleet send --project myproj --direct FD-myrepo "Urgent ping"
flightdeck prs --project myproj --once
flightdeck issues --project myproj --once
flightdeck issues --project myproj --all-repos --once

# Verify local or remote environment & inspect post-run telemetry
flightdeck --version
flightdeck doctor
flightdeck doctor --remote hobby-pi
flightdeck retro --last 2
flightdeck retro --last 2 --json
flightdeck retro --last 2 --jsonl
flightdeck retro --all --last 2
flightdeck fleet retro --project myproj --last 2
flightdeck fleet retro --project myproj --json --local-only

# Manage the serialised merge queue, run ledger, and worktree grants
flightdeck mq enqueue --pr 42 --branch feat/my-pr --task task-42 --priority 1
flightdeck mq status --json
flightdeck mq run --once
flightdeck ledger tail --since-seq 0 --limit 50 --json
flightdeck ledger snapshot --json
flightdeck grant init-key
flightdeck grant issue --worktree /path/to/wt --role builder --task task-42 --agent b1 --allow "cmd/**"
flightdeck grant verify --worktree /path/to/wt --json

# Open floating review layers (including Critic verdicts and Merge Queue)
flightdeck review --mode critic
flightdeck review --mode mq

# Store, copy, or open unwrapped command snippets in the floating Rex drawer
flightdeck clip --set "go test -race -count=1 ./..."
printf '%s\n' "line 1" "line 2" | flightdeck clip --set -
flightdeck clip --copy
flightdeck clip --host hobby-pi --last-response --stdout
flightdeck clip --last-response
flightdeck clip --last-response --stdout
flightdeck clip --drawer
flightdeck clip --close

# Cleanly replace a single pane in-place without disturbing sibling panes
flightdeck reset
flightdeck reset tests

# Run individual panes standalone / smoke-test with --once or --json
flightdeck dash --once
flightdeck dash --once --json
flightdeck prs --once gofastercloud/FlightDeck
flightdeck issues --once gofastercloud/FlightDeck
flightdeck tests --once .
```

### Tailscale Web Console (`flightdeck web`)

`flightdeck web` runs a loopback-bound (`127.0.0.1:19501`) HTTP/SSE console with a dual-channel approval engine and pure-stdlib Web Push notifications. Remote access across your tailnet is provided exclusively via `tailscale serve` (never Tailscale Funnel — `flightdeck doctor` fails if a public Funnel targets the web port while authentication is disabled).

```bash
# Initialise VAPID keys and subscription store
flightdeck web init

# Run in the foreground (with opt-in tailscale serve --bg)
flightdeck web serve --tailscale-serve

# Or configure Tailscale Serve manually
tailscale serve --bg http://127.0.0.1:19501

# Check health, Tailscale origin, push subscriptions, and Funnel state
flightdeck web status
```

#### Web Console Configuration Keys

| Config Key | Env Var (`FLIGHTDECK_*`) | CLI Flag | Default | Purpose |
| :--- | :--- | :--- | :--- | :--- |
| `web_listen_addr` | `FLIGHTDECK_WEB_LISTEN` | `--listen` | `127.0.0.1:19501` | Loopback HTTP bind address. |
| `web_public_origin` | `FLIGHTDECK_WEB_ORIGIN` | `--origin` | `""` (auto-discovered) | Public HTTPS origin (`https://` + `tailscale status --json` `CertDomains[0]`). |
| `web_poll_interval` | `FLIGHTDECK_WEB_POLL_INTERVAL` | `--poll-interval` | `2s` | Fleet & approval polling cadence. |
| `web_push_delay` | `FLIGHTDECK_WEB_PUSH_DELAY` | `--push-delay` | `1500ms` | Anti-flap grace window before emitting Web Push. |
| `web_push_ttl` | `FLIGHTDECK_WEB_PUSH_TTL` | `--push-ttl` | `1h` | HTTP `TTL` for Web Push notifications. |
| `web_vapid_subject` | `FLIGHTDECK_WEB_VAPID_SUBJECT` | `--vapid-subject` | `mailto:flightdeck@localhost` | VAPID contact subject (`mailto:` or `https://`). |
| `web_biometric` | `FLIGHTDECK_WEB_BIOMETRIC` | `--biometric` | `off` | Opt-in Face ID / Touch ID WebAuthn gate (`off`, `approvals`, or `destructive`). |

#### Opt-In Face ID / Touch ID Approval Gate (`--biometric`)

FlightDeck supports zero-CBOR ES256 WebAuthn step-up verification without adding external dependencies:

- `off` (default): WebAuthn step-up disabled.
- `approvals`: Every approval resolution requires a platform passkey assertion.
- `destructive`: `approve` and `choice` actions on `escalation`, `auth`, and `permission` items require a passkey assertion (`deny` and plain `text` replies do not).

Open **Settings** in the web console to enrol a device passkey (`$XDG_STATE_HOME/flightdeck/webauthn-creds.json`, mode `0600`). Open approvals pre-attach a single-use HMAC-bound challenge so Safari Face ID triggers on frame 1 with 0-RTT.

#### Always-On Daemon Setup (macOS & `hobby-pi`)

```bash
# Preview the generated launchd plist (macOS) or systemd --user unit (Linux)
flightdeck web daemon --print

# Install and start the background service
flightdeck web daemon --install

# Stop and remove the service unit (preserves VAPID keys and subscriptions)
flightdeck web daemon --uninstall
```

- **macOS (`launchd`):** Writes `~/Library/LaunchAgents/dev.flightdeck.web.plist` (`Label: dev.flightdeck.web`, `RunAtLoad`, `KeepAlive`) logging to `$XDG_STATE_HOME/flightdeck/web.log` and loads it with `launchctl bootstrap`.
- **Linux / `hobby-pi` (`systemd --user`):** Writes `~/.config/systemd/user/flightdeck-web.service` (`Restart=always`, `RestartSec=3`, `WantedBy=default.target`) and enables it with `systemctl --user enable --now`. To keep the service running after SSH logout on `hobby-pi`, enable lingering:
  ```bash
  sudo loginctl enable-linger "$USER"
  ```

### Environment Variables

All FlightDeck configuration follows a single precedence order: `CLI flag → environment variable (FLIGHTDECK_*) → per-repo .flightdeck.env → documented default`.

#### Core, Session & Models
- `FLIGHTDECK_BACKEND`: Agent backend (`agy` or `claude`, default: `agy`)
- `FLIGHTDECK_MERGE_POLICY`: CTO PR merge guardrail (`auto`, `ci-green`, or `human-approval`, default: `auto`)
- `FLIGHTDECK_YOLO`: Set to `1` to enable YOLO mode (`--yolo`, `--dangerously-skip-permissions`, immediate YOLO merge with zero escalations)
- `FLIGHTDECK_SESSION`: Override Rex session name (default: `FD-<repo>`, or `FD-PM-<project>` with `--pm`; falls back to deprecated `BUILDER_SESSION`)
- `FLIGHTDECK_ROLE`: Workspace role (`orchestrator` or `pm`, set automatically by `flightdeck up` / `flightdeck up --pm`)
- `FLIGHTDECK_PROJECT`: Default project tag for `up`, `dash`, and `fleet` (also read from `.flightdeck.env`)
- `FLIGHTDECK_COS_MODEL`: Interactive Chief of Staff model (default: `Gemini 4 Neon (Medium)` on `agy`, `sonnet` on `claude`)
- `FLIGHTDECK_CTO_MODEL`: Persistent CTO model (default: `gemini-4-neon-high` on `agy`, `opus` on `claude`)
- `FLIGHTDECK_CTO_WARN_CTX`: CTO context-token threshold that triggers a proactive rotation warning in `flightdeck hook` and at incoming PM `[dispatch]` epic boundaries (default: `150000`)
- `FLIGHTDECK_CTO_ROTATE_CTX`: CTO context-token threshold that triggers a mandatory rotation directive in `flightdeck hook` (default: `200000`)
- `FLIGHTDECK_WORKER_MODEL`: Default Builder model (default: `gemini-4-hydrogen-medium` on `agy`, `sonnet` on `claude`)
- `FLIGHTDECK_MAX_PARALLEL_BUILDERS`: Maximum parallel builder workers (default: `2`)
- `FLIGHTDECK_NATIVE_OSC7501`: Set to `1` to skip emitting OSC 7501 from `flightdeck hook` when the runtime handles it natively
- `BLINKT_ADDR`: Blinkt control API address (default: `127.0.0.1:8789`)
- `FLIGHTDECK_REPOS`: Space-separated `owner/repo` list for `flightdeck prs` and `flightdeck issues` (falls back to deprecated `AGY_REPOS`)
- `FLIGHTDECK_ISSUES_POLL`: Refresh poll interval for `flightdeck issues` (overridden by `--poll`, default: `30s`)
- `FLIGHTDECK_ISSUES_LIMIT`: Maximum open issues fetched per repository in `flightdeck issues` (overridden by `--limit`, default: `50`)

#### Tests & Fleet Coordination
- `FLIGHTDECK_TEST_CMD`: Override auto-detected test command in `flightdeck tests`
- `FLIGHTDECK_TEST_TIMEOUT`: Max duration for a single test run in `flightdeck tests` (default: `5m` on `linux/arm64`, `3m` elsewhere)
- `FLIGHTDECK_TESTS_STALE_AFTER`: Age threshold after which a failing or timed-out test result is marked `stale` in `flightdeck fleet status --verbose` and `flightdeck fleet dash` (default: `30m`)
- `FLIGHTDECK_FLEET_AUTO_WAKE`: Auto-wake `idle`/`waiting` target sessions on `[dispatch]` messages via `flightdeck fleet send` (default: `true`)
- `FLIGHTDECK_PM_REPORT_REMINDER`: Remind CoS on turn end (`Stop` hook) if a read PM `[dispatch]` has no subsequent `[done]` or `[blocked]` reply (default: `true`)
- `FLIGHTDECK_PM_REPORT_COOLDOWN`: Minimum interval between PM reporting reminders for the same dispatch and before reminding while workers are active (default: `15m`, `0s` disables cooldown)
- `FLIGHTDECK_FLEET_DISCOVER_CONCURRENCY`: Maximum concurrent host probes in `DiscoverFleet` (default: `6`)
- `FLIGHTDECK_CLOCK_SKEW_TOLERANCE`: Allowable clock skew across fleet hosts (default: `5s`)
- `FLIGHTDECK_RETRO_LAST`: Default `--last` session count for `flightdeck fleet retro` (default: `3`)
- `FLIGHTDECK_BOARD_MAX_RETRIES`: Maximum delivery retries for Fleet Board messages (default: `3`)

#### Remote Rex Transport
- `FLIGHTDECK_REX_TIMEOUT`: Default timeout for short Rex control-plane queries (default: `5s`)
- `FLIGHTDECK_REX_CP_TIMEOUT`: Timeout for `rex cp` transfers (default: `15s`)
- `FLIGHTDECK_REX_RUN_TIMEOUT`: Timeout for `rex run --wait` commands (default: `30s`)
- `FLIGHTDECK_REX_RECONNECT_INTERVAL`: Polling interval when waiting for Rex reconnects (default: `5s`)
- `FLIGHTDECK_REX_RECONNECT_TIMEOUT`: Overall timeout when reconnecting to a Rex host (default: `30s`)

#### Mechanical Policy & Hooks
- `FLIGHTDECK_HOOK_BUDGET`: Latency budget for `flightdeck hook` invocations (default: `15ms`)
- `FLIGHTDECK_GRANT_KEY_PATH`: Host-scoped HMAC worktree grant signing key path (default: `$XDG_STATE_HOME/flightdeck/grant.key` or `~/.local/state/flightdeck/grant.key`)
- `FLIGHTDECK_STRICT_POLICY`: Enable strict mechanical role/ownership policy enforcement (default: `true`)

#### Adversarial Critic
- `FLIGHTDECK_CRITIC_ENABLED`: Enable the zero-context adversarial critic pass (default: `true`)
- `FLIGHTDECK_CRITIC_MAX_ATTEMPTS`: Maximum builder–critic retry attempts (default: `3`)
- `FLIGHTDECK_CRITIC_BACKEND`: Agent backend for the adversarial critic (default: `agy`)
- `FLIGHTDECK_CRITIC_MODEL`: Model override for the adversarial critic (default: `""`)
- `FLIGHTDECK_CRITIC_EFFORT`: Reasoning effort level for the adversarial critic (default: `high`)
- `FLIGHTDECK_CRITIC_TIMEOUT`: Timeout for a single adversarial critic pass (default: `4m`)
- `FLIGHTDECK_CRITIC_REVERT_CHECK`: Enable anti-falsification revert check in the critic pass (default: `true`)

#### Serialised Merge Queue
- `FLIGHTDECK_MQ_BATCH_SIZE`: Maximum PR batch size for the merge queue (default: `4`)
- `FLIGHTDECK_MQ_VERIFY_TIMEOUT`: Verification timeout for a merge queue candidate (default: `5m`)
- `FLIGHTDECK_MQ_FLAKY_RETRIES`: Number of flaky-test retries in the merge queue (default: `1`)
- `FLIGHTDECK_MQ_MERGE_METHOD`: GitHub merge method used by the merge queue (default: `squash`)
- `FLIGHTDECK_MQ_CHECK_INTERVAL`: Polling interval for GitHub CI checks in the merge queue (default: `15s`)

#### Run Ledger, Watchdog & Recovery
- `FLIGHTDECK_WATCHDOG_INTERVAL`: Watchdog tick interval (default: `15s`)
- `FLIGHTDECK_WATCHDOG_STALL_AFTER`: Inactivity duration before a worker is marked stalled (default: `5m`)
- `FLIGHTDECK_WATCHDOG_MAX_RESETS`: Maximum automatic resets before watchdog escalation (default: `3`)
- `FLIGHTDECK_WATCHDOG_BACKOFF_BASE`: Base backoff duration between watchdog resets (default: `30s`)
- `FLIGHTDECK_WATCHDOG_ACTIVE_PROCS`: Comma-separated active process names that suppress stall detection (default: `go,compile,link,gcc,clang,rustc,cargo,pytest,node,tsc,make,ninja`)
- `FLIGHTDECK_LEDGER_COMPACT_EVERY`: Ledger record count triggering automatic snapshot compaction (default: `500`)
- `FLIGHTDECK_LEDGER_FSYNC`: Run ledger `fsync` policy (default: `always`)
- `FLIGHTDECK_RESET_BRIEFING_MAX_BYTES`: Maximum byte size of a recovery briefing capsule (default: `14000`)
- `FLIGHTDECK_RECONCILE_GH_TIMEOUT`: GitHub reconciliation timeout during startup (default: `10s`)

#### Ephemeral Port Leases & Orphan Reaper
- `FLIGHTDECK_PORT_RANGE_START`: Base TCP port for contiguous per-worktree port blocks (default: `20000`)
- `FLIGHTDECK_PORT_STRIDE`: Number of contiguous ports allocated per worktree slot (default: `10`)
- `FLIGHTDECK_PORT_MAX_SLOTS`: Maximum concurrent worktree port-block slots (default: `100`)
- `FLIGHTDECK_SCRATCH_ROOT`: Host-scoped root directory for per-worktree scratch directories (default: `$XDG_STATE_HOME/flightdeck/scratch` or `~/.local/state/flightdeck/scratch`)
- `FLIGHTDECK_REAP_GRACE`: `SIGTERM`-to-`SIGKILL` grace period for orphan process reaping (default: `2s`)
- `FLIGHTDECK_ALLOW_WILDCARD_BIND`: Permit wildcard (`0.0.0.0` / `::`) binds in policy checks (default: `false`)

## Licence

MIT — see [LICENSE](LICENSE).
