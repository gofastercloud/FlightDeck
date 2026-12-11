![BorderSquirrel](site/media/bordersquirrel-header.jpg)

# BorderSquirrel (`bsq`)

A single, zero-dependency Go binary for running AI coding agents in a persistent 4-pane [Rex](https://www.superlogical.com/rex/docs) workspace, with first-class support for Google Antigravity CLI (`agy`, default) and Claude Code Agent Teams (`--backend claude` / `BSQ_BACKEND=claude`).

**Site & Demo:** [bordersquirrel.io](https://bordersquirrel.io/) · [Why BorderSquirrel loves Rex](https://davebarton.cc/blog/2026-12-09-why-flightdeck-loves-rex/)

---

## Why BorderSquirrel?

When one agent tries to plan, edit, test, and review everything in a single context window, it slows down and starts forgetting constraints. BorderSquirrel (`bsq`) splits the job into a clean two-tier hierarchy inside Rex so your interactive session stays fast and responsive while background workers do the heavy lifting in isolated git worktrees.

## Workspace Layout

Sessions are named `BS-<repo>` by default (for example `BS-bordersquirrel`, with backwards-compatible discovery for legacy `FD-*` sessions), so multiple workspaces sit neatly alongside your other Rex sessions.

| Pane | Label | Geometry | Purpose |
| :--- | :--- | :--- | :--- |
| **Pane 1** | `orchestrator` | Left (45% width, full height) | Interactive **Chief of Staff** (`agy` or `claude`) guided by `~/.gemini/config/rules/flightdeck-cos.md` (or `~/.claude/flightdeck-cos.md`) and [AGENTS.md](AGENTS.md). Stays light and responsive, delegating engineering work to a persistent `cto` worker. |
| **Pane 2** | `agents` | Top-Right (55% width, 50% height) | Live 3-tier Go dashboard (`bsq dash`) showing the `CoS → CTO → Builders` hierarchy, working vs waiting counts, 10m activity sparkline, cache hit bar, quota burn rate (`agy`), swarm board feed, recent events, and optional Blinkt! LED control. Subscribes to `rex events --json` for immediate updates with slow safety-net reconciliation and automatic `--interval` polling fallback when Rex events are unavailable. |
| **Pane 3** | `prs` | Middle-Right (55% width, 25% height) | Clickable OSC 8 GitHub Pull Request board (`bsq prs`) with open PR count, `r`-to-refresh, and automatic repo detection once a GitHub remote is added. |
| **Pane 4** | `tests` | Bottom-Right (55% width, 25% height) | Greenfield-aware project test runner (`bsq tests`) with `.bsq.env` / `.flightdeck.env` / script precedence, `PASS`/`FAIL`/amber `TIMEOUT` status, configurable timeout (`5m` default on `arm64`, `3m` elsewhere), and `r`-to-re-run. |

## The Lean-CTO + Critic Pattern (`CoS → CTO → Builders`)

BorderSquirrel keeps orchestration strictly to **two management tiers** plus ephemeral verification:

1. **Chief of Staff (`orchestrator` pane):** Runs on a fast model (`--cos-model`, default `Gemini 4 Neon (Medium)` on `agy`, `sonnet` on `claude`). Turns rough ideas into crisp requirements, constraints, and acceptance criteria — never edits repo files or runs long builds.
2. **Lean CTO (`cto` persistent `/swarm` worker):** Runs on a higher-reasoning model (`--cto-model`, default `gemini-4-neon-high` on `agy`, `opus` on `claude`). Owns **architecture, worker recruitment/briefing, and final approval/merge ONLY** — never reading full `gh pr diff`s, editing files, or running test suites in its own context window (cutting peak CTO context ~3×). CoS reuses `cto` within an epic and rotates cleanly (`swarm kill cto` then `cto-2`, `cto-3`, etc.) between unrelated epics or when `bsq dash` flags high per-turn context.
3. **Builders & Zero-Context Critics:** `cto` decomposes work into parallel **Builders** (`--worker-model`, default `gemini-4-hydrogen-medium` on `agy`, `sonnet` on `claude`), where one builder = one `workspace: "share"` git worktree = one focused PR (`<~500` lines when feasible). Before merging, ephemeral zero-context **Critics** (`workspace: "inherit"`, via `bsq review --mode critic` or `/swarm`) verify the PR diff, run local checks, and guard against test falsification.

## Pure PM Mode, Multi-Tab Sessions & Hidden Fleet Board

For multi-repository projects, BorderSquirrel includes a **Pure PM** coordinator (`BS-PM-<project>`) backed by an append-only **Hidden Fleet Board**:

- **Pure PM Mode by Default (`bsq up`):** `bsq up` defaults to `--pm=true`, launching a 4-pane `BS-PM-<project>` workspace (`orchestrator`, `fleet`, and a 50/50 split of `prs | issues` defaulting to `bsq issues --project <X> --all-repos` with `repo#N` badges) plus any `always_on` team tabs. If `--project` is omitted, `<project>` is resolved from `BSQ_PROJECT` / `bsq.env` or derived from the working directory name. Pass `--standalone` or `--pm=false` (or set `BSQ_UP_STANDALONE=true` in env / `bsq.env`) to opt out into a standalone `BS-<repo>` CoS session. Pure PM coordinates across project sessions via `bsq fleet` and enforces per-repo issue sovereignty (`gh issue ... -R <owner>/<repo>`) with a hard mixed-visibility privacy guardrail (`bsq doctor` checks this too) — zero repo edits, zero `/swarm` workers. Enforces single-PM uniqueness across local and remote Rex hosts (`--force` to bypass unreachable-host checks).
- **Codified Project Team Roster & On-Demand Specialists (`~/.config/bsq/projects/<project>.env`):** Define project-wide defaults (`BSQ_COS_MODEL`, `BSQ_CTO_MODEL`, `BSQ_WORKER_MODEL`, `BSQ_BACKEND`, `BSQ_MERGE_POLICY`, `BSQ_YOLO`, `BSQ_ORG_PACK_DIR`) and ordered `BSQ_TEAM_<N>` tabs (`mode=always_on|on_demand`, `dir`, `acorn`, and per-tab overrides). Default `bsq up` starts `always_on` tabs only; summon `on_demand` specialists anytime with `bsq up --member <name>`, and `NewRexSpecialistLifecycleController` wires milestone-driven summon (`bsq up --member <name> --project <project>`), live tab inspection (`rex api call session.view`), and idempotent tab retirement (`rex window close`) for `BS-PM-<project>`:
  ```dotenv
  BSQ_TEAM_1='name=app dir=~/src/my-app mode=always_on'
  BSQ_TEAM_2='name=architect dir=~/src/my-app acorn=software-architect mode=on_demand'
  BSQ_TEAM_3='name=security dir=~/src/my-app acorn=threat-model mode=on_demand'
  BSQ_TEAM_4='name=docs dir=~/src/my-app acorn=press mode=on_demand'
  ```
- **Idempotent Restore & Safe Pane Refresh (`bsq up --refresh`):** Re-running `bsq up` while `BS-PM-<project>` is live skips already-live tabs with zero disruption to active agents and restores any missing `always_on` tabs in roster order. Pass `--refresh` (or upgrade `bsq`, which detects binary version changes via `SessionMeta`) to safely bounce only non-agent TUI panes (`fleet`, `prs`, `issues`, `agents`, `tests`) — `orchestrator` panes are never touched.
- **Multi-Tab Project Sessions:** Running `bsq up --pm=false --standalone=false --project <X>` on a Rex host where `BS-PM-<X>` (or legacy `FD-PM-<X>`) is already live adds the repository's 4-pane workspace as a named `<repo>` tab inside `BS-PM-<X>`.
- **Promote Live Sessions (`bsq promote`):** Run `bsq promote --project <X> [--session BS-<repo>] [--yolo]` (or use the Rex Command Palette action `"BorderSquirrel: Convert Session to Project…"`) to persist `BSQ_PROJECT=<X>` in `bsq.env`, launch `BS-PM-<X>` if needed, and move the live window into `BS-PM-<X>` as a `<repo>` tab with zero agent restarts (legacy `FD-*` / `FD-PM-*` sessions remain fully supported).
- **Hidden Fleet Board:** PM ↔ CoS messages flow through `$XDG_STATE_HOME/bsq/boards/<project>.jsonl` (falling back to legacy `$XDG_STATE_HOME/flightdeck/boards/<project>.jsonl` if present) with per-session read cursors (`<session>.seq`). `bsq fleet send` posts to the board by default (auto-waking `idle`/`waiting` sessions on `[dispatch]` unless `--no-wake` is passed, with `--direct` as a raw `rex send` escape hatch), and `SessionStart`/`PreInvocation` hooks inject unread messages cleanly via `systemMessage`.
- **Cross-Project Retro (`bsq retro` / `bsq fleet retro`):** Summarises scoped swarms, token/cache efficiency, peak CTO context, errors, compactions, role adherence (`[!edit]`, `[inherit]`), Critic pass rates, and Merge Queue telemetry (`--json` and `--jsonl` supported).
- **Executive Summary & Scoped Stats (`bsq summary` & `bsq stats`):**
  - `bsq summary [N]` renders a concise **Shipped**, **In Flight**, and **Up Next** brief for a single repo or across all repos in a `--project <X>` fleet (`--repo`, `--workdir`, `--json`, `-n N`).
  - `bsq stats` aggregates Delivery, Critic Quality & Rework, Layer-1 Automated Code Quality, and Tokens & Efficiency across `--scope repo|project|user|team` (`--project`, `--since 24h|7d|30d|all`, `--json`).

## Hardened Factory & Merge Queue

- **Mechanical `PreToolUse` Grants (`bsq grant`):** Host-signed `.flightdeck/worktree-grant.json` manifests (`init-key`, `issue`, `verify`, `show`) enforce role, task, and file-ownership globs in-process across `agy` and `claude`.
- **Zero-Context Adversarial Critic & One-Command Landing (`bsq review --mode critic`, `bsq verify-and-land <PR#>`):** Runs isolated headless PR verification with anti-falsification revert checks against a **6-axis review rubric** (Contract & Correctness, Security & Trust Boundaries, Failure Boundaries/Concurrency/Cleanup, DRY & Minimum Surface, Maintainability & Readability, and Repo Standards) before candidates enter the merge queue. Findings are split into **`BLOCKING`** (fails the PR) and **`ADVISORY`** (recorded in the Critic receipt while still letting clean work pass without an extra bounce). Drop an optional `.flightdeck/critic-rubric.md` into any repo (or point `BSQ_CRITIC_RUBRIC` / `FLIGHTDECK_CRITIC_RUBRIC` at your own file, capped at 16 KB) to plug in your team's coding standards with zero code changes. `bsq verify-and-land <PR#>` automates the bounded Critic bounce loop, bisecting Merge Queue check, `Approved by CTO` comment, and `--match-head-commit` squash landing (omitting `--delete-branch`).
- **Serialised & Bisecting Merge Queue (`bsq mq`, `bsq review --mode mq`):** Zero-worktree `git merge-tree` conflict pre-checks, speculative batching, flaky-guarded binary bisect, `human-approval` partitioning, and `--match-head-commit` TOCTOU landing (`enqueue`, `status`, `run`, `eject`, `pause`, `resume`).
- **Crash-Durable Run Ledger & Watchdog (`bsq ledger`):** Append-only CRC32-verified `.flightdeck/ledger.jsonl` with torn-tail repair, atomic snapshot compaction, incremental `tail` sync, `<4k`-token Recovery Briefings on `bsq reset`, and per-worktree ephemeral port leases (`FLIGHTDECK_PORT_*`) reaped by `PGID`.
- **Pluggable 6-Language Linters (`bsq lint`) & Unified Standards (`bsq standards`):** Auto-detected adapters for Go (`go vet`, `gofmt`, `golangci-lint`, `staticcheck`), Python (`ruff`, `ty`/`pyright`, `pytest`), JS/TS (`biome`/`eslint`, `tsc --noEmit`), Rust (`cargo check`, `clippy`, `rustfmt`, `rust-analyzer`), and Java (`mvn`, `gradle`, `checkstyle`, `spotbugs`, `jdtls`) plus declarative `.bsq/linters.json` (monotonically merged with `--org-pack`), wired into Critic Layer 1 and `.githooks/pre-push`. Run `bsq standards init|analyze|show [--mode code|publishing|auto]` to generate `.bsq/standards.md`, `.bsq/publishing-standards.md`, and optional `.bsq/linters.json` / `.vale.ini` (4-tier monotonic loader: `org > repo > user > built-in`), backed by 15 embedded progressive-disclosure `SKILL.md` packs (`go`, `python`, `javascript`, `typescript`, `rust`, `java`, `react-nextjs`, `vue-nuxt`, `svelte-sveltekit`, `astro`, `tailwind-modern-css`, `fastapi`, `spring-boot`, `axum`, `hono-express`).
  ```bash
  bsq lint [--workdir .] [--org-pack /path/to/pack] [--changed-only] [--skip-builtin] [--json]
  bsq standards init --mode auto
  ```

## Acorns Cartridge Engine (`--acorn`)

BorderSquirrel supports 7 built-in declarative domain cartridges (`devops`, `hostmaster`, `press`, `software-architect`, `studio`, `threat-model`, `web-agency`) via `--acorn <name>` / `BSQ_ACORN=<name>` that adapt role personas, skills, `WorktreeGrant` globs, Layer-1 checks, and runtime ports for specialised workflows. Omitting `--acorn` guarantees zero-pollution behaviour: the pure software factory runs completely untouched.

```bash
bsq acorn list                                    # list built-in, user, and org-pack cartridges
bsq acorn show threat-model                       # inspect persona overlays, grants, and Layer-1 checks
bsq doctor --acorn threat-model                   # verify optional/required binaries for a cartridge
bsq up --acorn threat-model                       # launch a 4-pane workspace with the cartridge active
bsq acorn check web-agency .                      # run deterministic Layer-1 cartridge checks directly
bsq acorn install <git-url|path>@v1.0.0           # fail-closed third-party Acorn install (tag/SHA pinned)
bsq acorn verify <name|path>                      # validate cartridge manifest, grants, and skills
bsq acorn remove <name>                           # remove a user-installed Acorn
bsq backfill --acorn software-architect --dry-run # preview Acorn-guided FR/NFR/ADR/SDR backfill plan
```

| Cartridge | Purpose | Writes / Locks | Critic & Deterministic Checks |
| :--- | :--- | :--- | :--- |
| `threat-model` | STRIDE, OWASP Agentic Top 10 (`ASI01`–`ASI10`), CSA MAESTRO, Mermaid DFDs, SARIF 2.1.0 | Read-only repo; writes restricted to `security/**` | Blind Red-Team Critic + `threat-model` SARIF / MITRE / `file:line` anchor verifier |
| `press` | Long-form books & technical monographs (`chapters/ch-XX.{qmd,typ}`) | Locked style bible & glossary | Blind Continuity & Copy Critic + optional `vale` / `typst` / `quarto` |
| `studio` | Executive decks & visual explainers (`slides/NN-<section>.md`, `charts/*.svg`, `panels/level-N.js`) | Locked `theme/*` | Blind Pyramid Principle Exec Critic + `studio-density` (`<=5` bullets, `<=45` words/slide) + `studio-overflow` (`BSQ_PORT_HTTP`) |
| `hostmaster` | Scheduled editorial/research briefings & Acorn-bound digests | Output/digest paths + monotonic publishing standards | Deterministic `bsq acorn check hostmaster` + publishing Critic |
| `web-agency` | Brief-to-site web design & engineering (`Creative Director`, `Design Systems Architect`, `Page/Component Builders`) | `BSQ_PORT_HTTP` live preview + `modern-web-craft` / `provider-aware-imagery` skills | Design, A11y & Perf Critic + pure-Go Layer-1 HTML/a11y/link/CWV & optional loopback Lighthouse (`bsq acorn check web-agency`) |
| `software-architect` | C4 diagrams, TOGAF viewpoints/NFRs, SABSA trust boundaries, MADR ADRs (see [architecture/README.md](architecture/README.md)) | Writes restricted to `architecture/**` + 4-tier monotonic standards | Blind Architecture Critic + deterministic `bsq acorn check software-architect` Layer-1 verifier |
| `devops` | Hyperscalers (AWS/GCP/Azure/Terraform/OpenTofu), Cloudflare, Fly.io/Vercel/Railway, lean CI & `pre-push` hooks, rollback runbooks | Face ID / human gates on prod, IAM, DNS & billing mutations + `bsq standards init` infra import | Blind DevOps Critic + deterministic `bsq acorn check devops` Layer-1 verifier (optional dry-run hooks) |

Custom cartridges resolve in 3-tier precedence (highest wins): `$BSQ_ORG_PACK_DIR/acorns/<name>` > `~/.config/bsq/acorns/<name>` > embedded built-ins. Third-party Acorns install fail-closed via zero-execution Git staging (`.git/` stripped), and you can scaffold your own with the embedded `acorn-builder` skill and [docs/acorns-authoring.md](docs/acorns-authoring.md). For reproducible local demo footage (`vhs` + `ffmpeg` via `demo-builder`), see [demos/acorns/README.md](demos/acorns/README.md).

## Always-On Watch, Orders, GitHub App & Org Packs

- **Proactive Always-On Loop (`bsq watch` & `bsq orders`):** Continuously watches GitHub `check_suite.failed`, PR review comments, and `bsq:ready` issues using headless ACP workers and `bsq verify-and-land`, buzzing the PWA only on green verified PRs or `K=3` escalations. Enforces a fail-closed **trusted-actor label & fork gate** (`BSQ_TRUSTED_ACTORS` + GitHub Issue/PR Timeline API verification) that blocks bots and untrusted fork/Dependabot PRs from autonomous execution, routing external items to a strictly read-only, prompt-injection-hardened PM triage loop with durable Yes/No owner approval cards (`APPROVAL_OPENED` / PWA Face ID). Recurring and scheduled orders (`dep-vuln-sweep`, `retro-summary`, `stale-worktree-reap`, or custom `.bsq/orders.json`) support 5-field cron expressions (`timezone`, `@hourly`/`@daily`/`@weekly`/`@monthly`), Acorn bindings (`acorn`, `sources`, `approval: auto|pwa-faceid`), idempotent ledger dedupe (`bsq orders history`), and native OS calendar timers (`systemd --user` `OnCalendar` / macOS `launchd` `StartCalendarInterval`):
  ```bash
  bsq watch [--repos owner/repo,...] [--interval 2m] [--label bsq:ready] [--max-concurrent 2] [--once] [--dry-run] [--json]
  bsq watch daemon install             # install launchd / systemd --user daemon (hobby-pi friendly)
  bsq orders list                      # inspect built-in and .bsq/orders.json schedules
  bsq orders run --due                 # execute due recurring orders now
  bsq orders history                   # inspect idempotent scheduled order run ledger
  bsq orders daemon install            # install launchd / systemd --user orders timer
  ```
- **Native GitHub App Auth (`bsq gh` & `bsq git-credential`, Optional `gh` CLI Fallback):** For unattended daemons (`bsq watch`, `bsq prs`, `bsq issues`, `bsq mq`) and agent GitHub/Git operations, place `github-app.env` (`BSQ_GH_APP_ID`, `BSQ_GH_APP_INSTALLATION_ID`, `BSQ_GH_APP_PRIVATE_KEY_PATH`) and `github-app.pem` in `~/.config/bsq/` (or `$BSQ_GH_APP_CONFIG_DIR` / `$XDG_CONFIG_HOME/bsq`) with `chmod 0600` and verify with `bsq doctor`. Use `bsq gh <args...>` to run `gh` with scoped installation tokens injected (`GH_TOKEN`), and `bsq git-credential <get|store|erase>` (e.g. `git config --global credential.https://github.com.helper "bsq git-credential"`) for HTTPS Git authentication. When unconfigured, `bsq` falls back automatically to your local `gh` CLI.
- **Monotonic Organisation Packs (`--org-pack` / `BSQ_ORG_PACK_DIR`):** Point `bsq up`, `bsq review`, or `bsq lint` at a read-only org-pack directory containing `policy.json` (`forbidden_globs`, `required_checks`), `critic-rubric.md`, `linters.json`, and `skills/<name>/SKILL.md` (symlinked cleanly into `.agents/skills/` and `.claude/skills/`). Repo configs may tighten or extend org packs, never weaken them.

## Tailscale Push Approval PWA (`bsq web`)

`bsq web` runs a loopback-bound (`127.0.0.1:19501`) HTTP/SSE console mounted at `--base-path` / `BSQ_WEB_BASE_PATH` / `FLIGHTDECK_WEB_BASE_PATH` (default `/bsq`, with seamless `/flightdeck` compatibility so existing iOS Home Screen PWAs and Face ID passkeys keep working with zero re-enrolment). It pairs a **decoupled durable approval loop** (`APPROVAL_OPENED`/`APPROVAL_RESOLVED` ledger events, atomic `0600` file-backed IPC queue wired directly to `PreToolUse` hooks and ACP `session/request_permission`, idempotent 1:1 Web Push + Inbox sync, and `approvals.snapshot` SSE resync with zero ghost cards; Rex PTY scraping is an optional legacy fallback) with a Project/Repo/User/Team **Stats** switcher (`/api/stats`), a one-tap **Status Update** modal (`/api/summary` & `/api/v1/summary` with Copy/Web Share), **Browse Documents** for `security/**` and `architecture/**` with a zero-Node CSP-safe Mermaid SVG viewer, a read-only **Governance** (Decisions & Requirements) viewer (`/api/governance` & `/api/governance/doc` across `FR`, `NFR`, `ADR`, and `SDR` docs with repo/type/status/inferred-backfill filters and symlink-confined Markdown rendering), and opt-in Face ID / Touch ID step-up verification (`--biometric off|approvals|destructive`). Remote access across your tailnet goes exclusively through `tailscale serve` (never Tailscale Funnel — `bsq doctor` flags public Funnels on the web port).

```bash
bsq web init                       # Initialise VAPID keys and push store
bsq web serve --tailscale-serve    # Foreground server + tailscale serve --bg --set-path /bsq (+ /flightdeck)
bsq web status                     # Check health, Tailscale origin, and Funnel state
bsq web daemon --install           # Install launchd (macOS) or systemd --user (Linux)
```

## Native Rex Integration & Shortcuts

- **Atomic Layout & In-Place Reset:** `bsq up` provisions panes atomically, `bsq reset [orchestrator|agents|fleet|prs|issues|tests]` replaces a single pane in-place, `bsq review` toggles floating review drawers (`pr`, `git`, `retro`, `builder`, `critic`, `mq`, or custom commands), and `bsq clip` opens an unwrapped command-snippet / last-response copy drawer (`--set`, `--copy`, `--last-response`, `--drawer`, `--host`).
- **Rex Skill Bridge:** BorderSquirrel wraps routine `rex` calls for you, and `bsq install` automatically bridges Superlogical's `rex` skill if `rex skill setup` is installed.
- **Rex Lua Module (`bordersquirrel.lua`):** `bsq install` writes `$XDG_CONFIG_HOME/rex/bordersquirrel.lua` alongside a backwards-compatible `flightdeck.lua` shim. Add `require("bordersquirrel")` (or keep `require("flightdeck")`) in `~/.config/rex/init.lua` and run `rex config reload` to enable OSC 7577 Program Resume, `BorderSquirrel:` Command Palette actions, and the `ctrl+alt+d` leader key mode:

| Leader Sequence | Command Palette Action | Description |
| :--- | :--- | :--- |
| `ctrl+alt+d` then `a` | `bordersquirrel_escalations` | Jump to active escalations |
| `ctrl+alt+d` then `w` | `bordersquirrel_workspaces` | Open workspace switcher / searchable repo picker |
| `ctrl+alt+d` then `y` | `bordersquirrel_launch_yolo` | Launch new BorderSquirrel workspace (YOLO) |
| `ctrl+alt+d` then `t` | `bordersquirrel_refresh_tests` | Refresh `tests` pane |
| `ctrl+alt+d` then `p` | `bordersquirrel_refresh_prs` | Refresh `prs` pane |
| `ctrl+alt+d` then `i` | `bordersquirrel_refresh_issues` | Refresh `issues` pane |
| `ctrl+alt+d` then `r` | `bordersquirrel_refresh_all` | Refresh `tests`, `prs`, and `issues` panes |
| `ctrl+alt+d` then `d` | `bordersquirrel_review_toggle` | Toggle floating review layer |
| `ctrl+alt+d` then `x` | `bordersquirrel_review_close` | Close floating review layer |
| `ctrl+alt+d` then `c` | `bordersquirrel_rotate_cto` | Rotate `cto` worker |
| `ctrl+alt+d` then `s` | `bordersquirrel_clip_drawer` | Open Command Snippet / Copy Drawer |
| `ctrl+alt+d` then `l` | `bordersquirrel_clip_last_response` | Copy last orchestrator response |
| `ctrl+alt+d` then `b` | `bordersquirrel_fleet_board` | Open Hidden Fleet Board drawer |
| `ctrl+alt+d` then `o` | `bordersquirrel_reset_orchestrator` | Reset `orchestrator` pane in-place |
| `ctrl+alt+d` then `h` | `bordersquirrel_shortcuts` | Open interactive keyboard shortcuts cheat sheet |

## Quickstart & Installation

**Prerequisites:** [Rex 1.0+](https://www.superlogical.com/rex/docs), authenticated `gh` CLI (`gh auth login`), and either **`agy`** (`~/.local/bin/agy` v1.5+, authenticated interactively) or **`claude`** (Claude Code CLI with `--teammate-mode` Agent Teams support). (Building from source requires **Go 1.24+**.)

```bash
# 1. Install the pre-built binary (macOS & Linux, amd64 & arm64)
#    Installs ~/.local/bin/bsq plus a `flightdeck` compatibility symlink
curl -fsSL https://bordersquirrel.io/install.sh | sh

# 2. Launch in any repository (auto-detects agy/claude and installs hooks, rules, and Rex module on first run)
bsq up
```

Alternative install via Go:

```bash
go install github.com/gofastercloud/bordersquirrel/cmd/bsq@latest
```

To target Claude Code Agent Teams explicitly:

```bash
bsq up --backend claude
```

To upgrade an existing installation in-place:

```bash
bsq upgrade          # downloads, SHA-256 verifies, and replaces the binary (+ flightdeck symlink)
bsq upgrade --check  # check if a newer release is available without modifying anything
```

For local development on BorderSquirrel itself, enable the repo-tracked `pre-push` hook:

```bash
git config core.hooksPath .githooks
```

## Quick Command Reference

```bash
# Workspaces & Projects
bsq up [WORKDIR] [OWNER/REPO...]          # default: BS-PM-<project> + always_on team tabs
bsq up --standalone                       # standalone 4-pane BS-<repo> CoS session (or --pm=false)
bsq up --member architect                 # summon an on_demand team specialist into BS-PM-<project>
bsq up --refresh                          # safely bounce non-agent TUI panes (never orchestrator)
bsq up --merge-policy ci-green            # auto | ci-green | human-approval
bsq up --yolo                             # auto-approve, fast PRs, zero escalations
bsq up --pm=false --standalone=false --project myproj  # add <repo> tab to live BS-PM-myproj
bsq promote --project myproj              # move live BS-<repo> into BS-PM-myproj as a tab

# Fleet, Panes & Diagnostics
bsq ls [--project myproj]
bsq fleet <status|dash|post|read|board|send|retro>
bsq issues [--project myproj] [--all-repos] [--once]
bsq prs [--project myproj] [--once]
bsq tests [--once .]
bsq dash [--once] [--json]
bsq doctor [--remote <host>] [--backend agy|claude] [--acorn <name>]
bsq summary [N] [--project myproj] [--repo owner/repo] [--json]
bsq stats [--scope repo|project|user|team] [--project myproj] [--since 24h|7d|30d|all] [--json]
bsq retro [--last 2] [--json|--jsonl]

# Hardened Controls, Review & Snippets
bsq acorn <list|show|check|install|verify|remove>
bsq backfill --acorn <name> [--workdir <dir>] [--org-pack <dir>] [--session <S>] [--dry-run] [--json]
bsq standards <init|analyze|show> [--mode code|publishing|auto]
bsq grant <init-key|issue|verify|show>
bsq verify-and-land <PR#> [--dry-run]
bsq mq <enqueue|status|run|eject|pause|resume>
bsq ledger <tail|snapshot|compact|replay>
bsq lint [--workdir .] [--org-pack DIR] [--changed-only] [--skip-builtin] [--json]
bsq review --mode <pr|git|retro|builder|critic|mq>
bsq clip <--set|--copy|--last-response|--drawer|--close>
bsq reset [orchestrator|agents|fleet|prs|issues|tests]

# Always-On Daemon, Orders & GitHub App Helpers
bsq watch [--repos owner/repo,...] [--interval 2m] [--label bsq:ready] [--once] [--dry-run] [--json]
bsq orders <list|run --due|history|daemon install>
bsq gh <args...>
bsq git-credential <get|store|erase>
```

## Configuration Precedence (4-Tier)

All BorderSquirrel configuration resolves in one order:

1. **CLI flag** (e.g. `--merge-policy`, `--yolo`, `--project`)
2. **Environment variable** (`BSQ_*` with automatic fallback to `FLIGHTDECK_*`)
3. **Per-repo `bsq.env`** (precedence: `bsq.env` > `.bsq.env` > `.flightdeck.env` in the repository root)
4. **Per-project `~/.config/bsq/projects/<project>.env`** (project-wide defaults and `BSQ_TEAM_<N>` roster)
5. **Documented default** (defined in `internal/bsq/config.go`)

Key environment variables include `BSQ_BACKEND` / `FLIGHTDECK_BACKEND` (`agy`), `BSQ_MERGE_POLICY` / `FLIGHTDECK_MERGE_POLICY` (`auto`), `BSQ_YOLO` / `FLIGHTDECK_YOLO`, `BSQ_PROJECT` / `FLIGHTDECK_PROJECT`, `BSQ_COS_MODEL` / `FLIGHTDECK_COS_MODEL`, `BSQ_CTO_MODEL` / `FLIGHTDECK_CTO_MODEL`, `BSQ_WORKER_MODEL` / `FLIGHTDECK_WORKER_MODEL`, `BSQ_CTO_WARN_CTX` (`150000`), `BSQ_CTO_ROTATE_CTX` (`200000`), `BSQ_MAX_PARALLEL_BUILDERS` (`2`, or `6` via `DefaultYOLOMaxParallelBuilders=6` when `BSQ_YOLO=1` unless explicitly overridden), `BSQ_TEST_CMD`, `BSQ_TEST_TIMEOUT` (`5m` on `linux/arm64`, `3m` elsewhere), `BSQ_CRITIC_ENABLED` (`true`), `BSQ_CRITIC_RUBRIC` (`.flightdeck/critic-rubric.md`), `BSQ_ORG_PACK_DIR`, `BSQ_GH_APP_CONFIG_DIR` (`~/.config/bsq`), `BSQ_WATCH_REPOS`, `BSQ_WATCH_INTERVAL`, `BSQ_WATCH_LABEL`, `BSQ_WATCH_MAX_CONCURRENT`, `BSQ_TRUSTED_ACTORS`, `BSQ_ORDERS_FILE`, `BSQ_STRICT_POLICY` (`true`), `BSQ_WEB_LISTEN` (`127.0.0.1:19501`), `BSQ_WEB_BASE_PATH` (`/bsq`), and `BSQ_WEB_BIOMETRIC` (`off`).

## Contributing & Security

- Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md).
- To report a security issue, see [SECURITY.md](SECURITY.md).

## Licence

MIT — see [LICENSE](LICENSE).
