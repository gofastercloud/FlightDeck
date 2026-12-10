# FlightDeck

A single, zero-dependency Go binary for running AI coding agents in a persistent 4-pane [Rex](https://www.superlogical.com/rex/docs) workspace, with first-class support for Google Antigravity CLI (`agy`, default) and Claude Code Agent Teams (`--backend claude` / `FLIGHTDECK_BACKEND=claude`).

**Site & Demo:** [gofastercloud.github.io/FlightDeck](https://gofastercloud.github.io/FlightDeck/)

---

## Why FlightDeck?

When one agent tries to plan, edit, test, and review everything in a single context window, it slows down and starts forgetting constraints. FlightDeck splits the job into a clean two-tier hierarchy inside Rex so your interactive session stays fast and responsive while background workers do the heavy lifting in isolated git worktrees.

## Workspace Layout

Sessions are named `FD-<repo>` by default (for example `FD-FlightDeck`), so multiple workspaces sit neatly alongside your other Rex sessions.

| Pane | Label | Geometry | Purpose |
| :--- | :--- | :--- | :--- |
| **Pane 1** | `orchestrator` | Left (45% width, full height) | Interactive **Chief of Staff** (`agy` or `claude`) guided by `~/.gemini/config/rules/flightdeck-cos.md` (or `~/.claude/flightdeck-cos.md`) and [AGENTS.md](AGENTS.md). Stays light and responsive, delegating engineering work to a persistent `cto` worker. |
| **Pane 2** | `agents` | Top-Right (55% width, 50% height) | Live 3-tier Go dashboard (`flightdeck dash`) showing the `CoS → CTO → Builders` hierarchy, working vs waiting counts, 10m activity sparkline, cache hit bar, quota burn rate (`agy`), swarm board feed, recent events, and optional Blinkt! LED control. |
| **Pane 3** | `prs` | Middle-Right (55% width, 25% height) | Clickable OSC 8 GitHub Pull Request board (`flightdeck prs`) with open PR count, `r`-to-refresh, and automatic repo detection once a GitHub remote is added. |
| **Pane 4** | `tests` | Bottom-Right (55% width, 25% height) | Greenfield-aware project test runner (`flightdeck tests`) with `.flightdeck.env` / script precedence, `PASS`/`FAIL`/amber `TIMEOUT` status, configurable timeout (`5m` default on `arm64`, `3m` elsewhere), and `r`-to-re-run. |

## The Lean-CTO + Critic Pattern (`CoS → CTO → Builders`)

FlightDeck keeps orchestration strictly to **two management tiers** plus ephemeral verification:

1. **Chief of Staff (`orchestrator` pane):** Runs on a fast model (`--cos-model`, default `Gemini 4 Neon (Medium)` on `agy`, `sonnet` on `claude`). Turns rough ideas into crisp requirements, constraints, and acceptance criteria — never edits repo files or runs long builds.
2. **Lean CTO (`cto` persistent `/swarm` worker):** Runs on a higher-reasoning model (`--cto-model`, default `gemini-4-neon-high` on `agy`, `opus` on `claude`). Owns **architecture, worker recruitment/briefing, and final approval/merge ONLY** — never reading full `gh pr diff`s, editing files, or running test suites in its own context window (cutting peak CTO context ~3×). CoS reuses `cto` within an epic and rotates cleanly (`swarm kill cto` then `cto-2`, `cto-3`, etc.) between unrelated epics or when `flightdeck dash` flags high per-turn context.
3. **Builders & Zero-Context Critics:** `cto` decomposes work into parallel **Builders** (`--worker-model`, default `gemini-4-hydrogen-medium` on `agy`, `sonnet` on `claude`), where one builder = one `workspace: "share"` git worktree = one focused PR (`<~500` lines when feasible). Before merging, ephemeral zero-context **Critics** (`workspace: "inherit"`, via `flightdeck review --mode critic` or `/swarm`) verify the PR diff, run local checks, and guard against test falsification.

## Pure PM Mode, Multi-Tab Sessions & Hidden Fleet Board

For multi-repository projects, FlightDeck includes a **Pure PM** coordinator (`FD-PM-<project>`) backed by an append-only **Hidden Fleet Board**:

- **Pure PM Mode (`flightdeck up --pm --project <X>`):** Launches a 4-pane `FD-PM-<project>` workspace (`orchestrator`, `fleet`, and a 50/50 split of `prs | issues` via `flightdeck issues --project <X>`). Pure PM coordinates across project sessions via `flightdeck fleet` and tracks dependencies in Master-repo GitHub Issues — zero repo edits, zero `/swarm` workers. Enforces single-PM uniqueness across local and remote Rex hosts (`--force` to bypass unreachable-host checks).
- **Multi-Tab Project Sessions:** Running `flightdeck up --project <X>` on a Rex host where `FD-PM-<X>` is already live adds the repository's 4-pane workspace as a named `<repo>` tab inside `FD-PM-<X>` (pass `--standalone` or set `FLIGHTDECK_STANDALONE=1` for a separate `FD-<repo>` session).
- **Promote Live Sessions (`flightdeck promote`):** Run `flightdeck promote --project <X> [--session FD-<repo>] [--yolo]` (or use the Rex Command Palette action `"FlightDeck: Convert Session to Project…"`) to persist `FLIGHTDECK_PROJECT=<X>` in `.flightdeck.env`, launch `FD-PM-<X>` if needed, and move the live window into `FD-PM-<X>` as a `<repo>` tab with zero agent restarts.
- **Hidden Fleet Board:** PM ↔ CoS messages flow through `$XDG_STATE_HOME/flightdeck/boards/<project>.jsonl` with per-session read cursors (`<session>.seq`). `flightdeck fleet send` posts to the board by default (auto-waking `idle`/`waiting` sessions on `[dispatch]` unless `--no-wake` is passed, with `--direct` as a raw `rex send` escape hatch), and `SessionStart`/`PreInvocation` hooks inject unread messages cleanly via `systemMessage`.
- **Cross-Project Retro (`flightdeck retro` / `flightdeck fleet retro`):** Summarises scoped swarms, token/cache efficiency, peak CTO context, errors, compactions, role adherence (`[!edit]`, `[inherit]`), Critic pass rates, and Merge Queue telemetry (`--json` and `--jsonl` supported).

## Hardened Factory & Merge Queue

- **Mechanical `PreToolUse` Grants (`flightdeck grant`):** Host-signed `.flightdeck/worktree-grant.json` manifests (`init-key`, `issue`, `verify`, `show`) enforce role, task, and file-ownership globs in-process across `agy` and `claude`.
- **Zero-Context Adversarial Critic (`flightdeck review --mode critic`):** Runs isolated headless PR verification with anti-falsification revert checks against a **6-axis review rubric** (Contract & Correctness, Security & Trust Boundaries, Failure Boundaries/Concurrency/Cleanup, DRY & Minimum Surface, Maintainability & Readability, and Repo Standards) before candidates enter the merge queue. Findings are split into **`BLOCKING`** (fails the PR) and **`ADVISORY`** (recorded in the Critic receipt while still letting clean work pass without an extra bounce). Drop an optional `.flightdeck/critic-rubric.md` into any repo (or point `FLIGHTDECK_CRITIC_RUBRIC` at your own file, capped at 16 KB) to plug in your team's coding standards with zero code changes.
- **Serialised & Bisecting Merge Queue (`flightdeck mq`, `flightdeck review --mode mq`):** Zero-worktree `git merge-tree` conflict pre-checks, speculative batching, flaky-guarded binary bisect, `human-approval` partitioning, and `--match-head-commit` TOCTOU landing (`enqueue`, `status`, `run`, `eject`, `pause`, `resume`).
- **Crash-Durable Run Ledger & Watchdog (`flightdeck ledger`):** Append-only CRC32-verified `.flightdeck/ledger.jsonl` with torn-tail repair, atomic snapshot compaction, incremental `tail` sync, `<4k`-token Recovery Briefings on `flightdeck reset`, and per-worktree ephemeral port leases (`FLIGHTDECK_PORT_*`) reaped by `PGID`.

## Tailscale Push Approval PWA (`flightdeck web`)

`flightdeck web` runs a loopback-bound (`127.0.0.1:19501`) HTTP/SSE console mounted at `--base-path` / `FLIGHTDECK_WEB_BASE_PATH` (default `/flightdeck`) with a dual-channel approval engine, pure-stdlib Web Push notifications, and opt-in Face ID / Touch ID step-up verification (`--biometric off|approvals|destructive`). Remote access across your tailnet goes exclusively through `tailscale serve` (e.g. `tailscale serve --bg --set-path /flightdeck http://127.0.0.1:19501`, never Tailscale Funnel — `flightdeck doctor` flags public Funnels on the web port).

```bash
flightdeck web init                       # Initialise VAPID keys and push store
flightdeck web serve --tailscale-serve    # Foreground server + tailscale serve --bg --set-path /flightdeck
flightdeck web status                     # Check health, Tailscale origin, and Funnel state
flightdeck web daemon --install           # Install launchd (macOS) or systemd --user (Linux)
```

## Native Rex Integration & Shortcuts

- **Atomic Layout & In-Place Reset:** `flightdeck up` provisions panes atomically, `flightdeck reset [orchestrator|agents|fleet|prs|issues|tests]` replaces a single pane in-place, `flightdeck review` toggles floating review drawers (`pr`, `git`, `retro`, `builder`, `critic`, `mq`, or custom commands), and `flightdeck clip` opens an unwrapped command-snippet / last-response copy drawer (`--set`, `--copy`, `--last-response`, `--drawer`, `--host`).
- **Rex Skill Bridge:** FlightDeck wraps routine `rex` calls for you, and `flightdeck install` automatically bridges Superlogical's `rex` skill if `rex skill setup` is installed.
- **Optional Rex Lua Module (`flightdeck.lua`):** `flightdeck install` writes `$XDG_CONFIG_HOME/rex/flightdeck.lua`. Add `require("flightdeck")` to `~/.config/rex/init.lua` and run `rex config reload` to enable OSC 7577 Program Resume, Command Palette actions, and the `ctrl+alt+d` leader key mode:

| Leader Sequence | Command Palette Action | Description |
| :--- | :--- | :--- |
| `ctrl+alt+d` then `a` | `flightdeck_escalations` | Jump to active escalations |
| `ctrl+alt+d` then `w` | `flightdeck_workspaces` | Open workspace switcher / searchable repo picker |
| `ctrl+alt+d` then `y` | `flightdeck_launch_yolo` | Launch new FlightDeck workspace (YOLO) |
| `ctrl+alt+d` then `t` | `flightdeck_refresh_tests` | Refresh `tests` pane |
| `ctrl+alt+d` then `p` | `flightdeck_refresh_prs` | Refresh `prs` pane |
| `ctrl+alt+d` then `i` | `flightdeck_refresh_issues` | Refresh `issues` pane |
| `ctrl+alt+d` then `r` | `flightdeck_refresh_all` | Refresh `tests`, `prs`, and `issues` panes |
| `ctrl+alt+d` then `d` | `flightdeck_review_toggle` | Toggle floating review layer |
| `ctrl+alt+d` then `x` | `flightdeck_review_close` | Close floating review layer |
| `ctrl+alt+d` then `c` | `flightdeck_rotate_cto` | Rotate `cto` worker |
| `ctrl+alt+d` then `s` | `flightdeck_clip_drawer` | Open Command Snippet / Copy Drawer |
| `ctrl+alt+d` then `l` | `flightdeck_clip_last_response` | Copy last orchestrator response |
| `ctrl+alt+d` then `b` | `flightdeck_fleet_board` | Open Hidden Fleet Board drawer |
| `ctrl+alt+d` then `o` | `flightdeck_reset_orchestrator` | Reset `orchestrator` pane in-place |
| `ctrl+alt+d` then `h` | `flightdeck_shortcuts` | Open interactive keyboard shortcuts cheat sheet |

## Quickstart & Installation

**Prerequisites:** [Rex 1.0+](https://www.superlogical.com/rex/docs), authenticated `gh` CLI (`gh auth login`), and either **`agy`** (`~/.local/bin/agy` v1.5+, authenticated interactively) or **`claude`** (Claude Code CLI with `--teammate-mode` Agent Teams support). (Building from source requires **Go 1.24+**.)

```bash
# 1. Install the pre-built binary (macOS & Linux, amd64 & arm64)
curl -fsSL https://gofastercloud.github.io/FlightDeck/install.sh | sh

# 2. Launch in any repository (auto-detects agy/claude and installs hooks, rules, and Rex module on first run)
flightdeck up
```

Alternative install via Go:

```bash
go install github.com/gofastercloud/FlightDeck/cmd/flightdeck@latest
```

To target Claude Code Agent Teams explicitly:

```bash
flightdeck up --backend claude
```

To upgrade an existing installation in-place:

```bash
flightdeck upgrade          # downloads, SHA-256 verifies, and replaces the binary
flightdeck upgrade --check  # check if a newer release is available without modifying anything
```

For local development on FlightDeck itself, enable the repo-tracked `pre-push` hook:

```bash
git config core.hooksPath .githooks
```

## Quick Command Reference

```bash
# Workspaces & Projects
flightdeck up [WORKDIR] [OWNER/REPO...]
flightdeck up --merge-policy ci-green       # auto | ci-green | human-approval
flightdeck up --yolo                         # auto-approve, fast PRs, zero escalations
flightdeck up --pm --project myproj          # 4-pane Pure PM workspace
flightdeck up --project myproj               # add <repo> tab to live FD-PM-myproj (or --standalone)
flightdeck promote --project myproj          # move live FD-<repo> into FD-PM-myproj as a tab

# Fleet, Panes & Diagnostics
flightdeck ls [--project myproj]
flightdeck fleet <status|dash|post|read|board|send|retro>
flightdeck issues [--project myproj] [--all-repos] [--once]
flightdeck prs [--project myproj] [--once]
flightdeck tests [--once .]
flightdeck dash [--once] [--json]
flightdeck doctor [--remote <host>] [--backend agy|claude]
flightdeck retro [--last 2] [--json|--jsonl]

# Hardened Controls, Review & Snippets
flightdeck grant <init-key|issue|verify|show>
flightdeck mq <enqueue|status|run|eject|pause|resume>
flightdeck ledger <tail|snapshot|compact|replay>
flightdeck review --mode <pr|git|retro|builder|critic|mq>
flightdeck clip <--set|--copy|--last-response|--drawer|--close>
flightdeck reset [orchestrator|agents|fleet|prs|issues|tests]
```

## Configuration Precedence (4-Tier)

All FlightDeck configuration resolves in one order:

1. **CLI flag** (e.g. `--merge-policy`, `--yolo`, `--project`)
2. **Environment variable** (`FLIGHTDECK_*`)
3. **Per-repo `.flightdeck.env`** (key=value in the repository root)
4. **Documented default** (defined in `internal/flightdeck/config.go`)

Key environment variables include `FLIGHTDECK_BACKEND` (`agy`), `FLIGHTDECK_MERGE_POLICY` (`auto`), `FLIGHTDECK_YOLO`, `FLIGHTDECK_PROJECT`, `FLIGHTDECK_COS_MODEL`, `FLIGHTDECK_CTO_MODEL`, `FLIGHTDECK_WORKER_MODEL`, `FLIGHTDECK_CTO_WARN_CTX` (`150000`), `FLIGHTDECK_CTO_ROTATE_CTX` (`200000`), `FLIGHTDECK_MAX_PARALLEL_BUILDERS` (`2`), `FLIGHTDECK_TEST_CMD`, `FLIGHTDECK_TEST_TIMEOUT` (`5m` on `linux/arm64`, `3m` elsewhere), `FLIGHTDECK_CRITIC_ENABLED` (`true`), `FLIGHTDECK_CRITIC_RUBRIC` (`.flightdeck/critic-rubric.md`), `FLIGHTDECK_STRICT_POLICY` (`true`), `FLIGHTDECK_WEB_LISTEN` (`127.0.0.1:19501`), and `FLIGHTDECK_WEB_BIOMETRIC` (`off`).

## Contributing & Security

- Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md).
- To report a security issue, see [SECURITY.md](SECURITY.md).

## Licence

MIT — see [LICENSE](LICENSE).
