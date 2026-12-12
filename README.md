![BorderSquirrel](site/media/bordersquirrel-header.jpg)

# BorderSquirrel (`bsq`)

A single, zero-dependency Go binary for running AI coding teams in a persistent [Rex](https://www.superlogical.com/rex/docs) workspace, with first-class support for Google Antigravity CLI (`agy`, default) and Claude Code Agent Teams (`--backend claude` / `BSQ_BACKEND=claude`).

**Site:** [bordersquirrel.io](https://bordersquirrel.io/) · **Docs Hub:** [bordersquirrel.io/docs/](https://bordersquirrel.io/docs/) · **Constitution:** [CONSTITUTION.md](CONSTITUTION.md)

---

## Why BorderSquirrel?

When one agent tries to plan, edit, test, and review everything in a single context window, it slows down and starts forgetting constraints. BorderSquirrel (`bsq`) splits the job into a clean two-tier hierarchy inside Rex so your interactive session stays fast and responsive while background workers do the heavy lifting in isolated git worktrees.

## Workspace Layout & Role Badges

Sessions are named `BS-<repo>` (standalone) or `BS-PM-<project>` (default Pure PM mode). By default, CoS workspaces use a **30/70 split** that keeps `agents` spacious while keeping `orchestrator` focused:

| Pane | Label | Default Geometry | Purpose |
| :--- | :--- | :--- | :--- |
| **Pane 1** | `orchestrator` | Left (30% width, full height) | Interactive **Chief of Staff** (`agy` or `claude`) guided by `~/.gemini/config/rules/bsq-cos.md` (or `~/.claude/bsq-cos.md`) and [AGENTS.md](AGENTS.md). Stays light and responsive, delegating engineering work to a persistent `cto` worker. |
| **Pane 2** | `agents` | Top-Right (70% width, 68% height) | Live Go dashboard (`bsq dash`) showing the `CoS → CTO → Builders` hierarchy, role visual badges, working vs waiting counts, 10m activity sparkline, cache hit bar & regression alerts, quota burn rate (`agy`), swarm board feed, recent events, and optional Blinkt! LED control. Subscribes to `rex events --json` with `--interval` polling fallback. |
| **Pane 3** | `prs` | Bottom-Right Left (50% of 32% height) | Clickable OSC 8 GitHub Pull Request board (`bsq prs`) with open PR count, `r`-to-refresh, and automatic repo detection. |
| **Pane 4** | `tests` | Bottom-Right Right (50% of 32% height) | Greenfield-aware project test runner (`bsq tests`) with `bsq.env` / `.bsq.env` / script precedence, `PASS`/`FAIL`/amber `TIMEOUT` status, configurable timeout (`5m` default on `arm64`, `3m` elsewhere), and `r`-to-re-run. |

**Config-Driven Layouts (`.bsq/layout.json`):** Override either `cos` or `pm` pane trees declaratively in `.bsq/layout.json` (repo) or `~/.config/bsq/layout.json` (user), resolved in `repo → user → built-in` precedence.

**Role Visual Badges:** `bsq dash`, `bsq fleet`, and the Governance PWA render colour-coded role badges across every active agent: `[PM]`, `[CoS]`, `[CTO]`, `[BLDR]`, `[CRITIC]`, and `[SME:<acorn>]`.

## The Lean-CTO + Critic Pattern (`CoS → CTO → Builders`)

BorderSquirrel keeps orchestration strictly to **two management tiers** plus ephemeral verification:

1. **Chief of Staff (`orchestrator` pane):** Runs on a fast model (`--cos-model`, default `Gemini 4 Neon (Medium)` on `agy`, `sonnet` on `claude`). Turns rough ideas into crisp requirements, constraints, and acceptance criteria — never edits repo files or runs long builds.
2. **Lean CTO (`cto` persistent `/swarm` worker):** Runs on a higher-reasoning model (`--cto-model`, default `gemini-4-neon-high` on `agy`, `opus` on `claude`). Owns **architecture, worker recruitment/briefing, and final approval/merge ONLY** — never reading full `gh pr diff`s, editing files, or running test suites in its own context window (cutting peak CTO context ~3×). CoS reuses `cto` within an epic and rotates cleanly (`swarm kill cto` then `cto-2`, `cto-3`, etc.) between unrelated epics or when `bsq dash` flags high per-turn context.
3. **Builders & Zero-Context Critics:** `cto` decomposes work into parallel **Builders** (`--worker-model`, default `gemini-4-hydrogen-medium` on `agy`, `sonnet` on `claude`), where one builder = one `workspace: "share"` git worktree = one focused PR (`<~500` lines when feasible). Before merging, ephemeral zero-context **Critics** (`workspace: "inherit"`, via `bsq review --mode critic` or `/swarm`) verify the PR diff, run local checks, and guard against test falsification.

## Pure PM Mode, Codified Teams & Event-Driven Fleet Board

For multi-repository projects, BorderSquirrel launches a **Pure PM** coordinator (`BS-PM-<project>`) backed by an append-only **Hidden Fleet Board**:

- **Pure PM Mode by Default (`bsq up`):** `bsq up` defaults to `--pm=true`, launching a 4-pane `BS-PM-<project>` workspace (`orchestrator`, `fleet`, and a 50/50 split of `prs | issues` defaulting to `bsq issues --project <X> --all-repos` with `repo#N` badges) plus any `always_on` team tabs. If `--project` is omitted, `<project>` is resolved from `BSQ_PROJECT` / `bsq.env` or derived from the working directory name. Pass `--standalone` or `--pm=false` (or set `BSQ_UP_STANDALONE=true`) to opt out into a standalone `BS-<repo>` CoS session. Pure PM coordinates across project sessions via `bsq fleet` and enforces per-repo issue sovereignty (`gh issue ... -R <owner>/<repo>`) with a hard mixed-visibility privacy guardrail (`bsq doctor` checks this too) — zero repo edits, zero `/swarm` workers.
- **Codified Project Team Roster & On-Demand Specialists (`~/.config/bsq/projects/<project>.env`):** Define project-wide defaults (`BSQ_COS_MODEL`, `BSQ_CTO_MODEL`, `BSQ_WORKER_MODEL`, `BSQ_CRITIC_MODEL`, `BSQ_BACKEND`, `BSQ_MERGE_POLICY`, `BSQ_YOLO`, `BSQ_ORG_PACK_DIR`) and ordered `BSQ_TEAM_<N>` tabs (`mode=always_on|on_demand`, `dir`, `acorn`, and per-tab overrides). Default `bsq up` starts `always_on` tabs only; summon `on_demand` specialists anytime with `bsq up --member <name>`, inspect live tabs, and retire tabs cleanly when done:
  ```dotenv
  BSQ_TEAM_1='name=app dir=~/src/my-app mode=always_on'
  BSQ_TEAM_2='name=architect dir=~/src/my-app acorn=architect mode=on_demand'
  BSQ_TEAM_3='name=security dir=~/src/my-app acorn=security mode=on_demand'
  BSQ_TEAM_4='name=docs dir=~/src/my-app acorn=technical-writer mode=on_demand'
  ```
- **Idempotent Restore & Safe Pane Refresh (`bsq up --refresh`):** Re-running `bsq up` while `BS-PM-<project>` is live skips already-live tabs with zero disruption to active agents and restores any missing `always_on` tabs in roster order. Pass `--refresh` (or upgrade `bsq`) to safely bounce only non-agent TUI panes (`fleet`, `prs`, `issues`, `agents`, `tests`) — `orchestrator` panes are never touched.
- **Clean Shutdown (`bsq down`) & Promote (`bsq promote`):** `bsq down --project <X>` (or `--session <S>`, `--dry-run`, `--force`) cleanly tears down project fleets and standalone sessions. `bsq promote --project <X>` moves a live `BS-<repo>` session into `BS-PM-<X>` as a tab with zero agent restarts.
- **Event-Driven Fleet Board & Rolling Upgrades (`bsq fleet`):** PM ↔ CoS messages flow through `$XDG_STATE_HOME/bsq/boards/<project>.jsonl` with per-session read cursors (`<session>.seq`). High-signal posts (`[done]`, `[escalate]`, `[approval]`, `[blocked]`, `[dispatch]`) automatically wake `idle`/`waiting` sessions via zero-clobber hooks and `flock` wake deduplication, backed by a deterministic safety-net sweep in `bsq fleet dash` and `bsq watch` (`bsq fleet board` opens the live board). Use `bsq fleet rollout` for warn-first rolling upgrades across active local and remote Rex fleets with `bsq doctor` and version-parity verification.
- **Executive Summary, Scoped Stats, Eval & Retro (`bsq summary`, `bsq stats`, `bsq eval`, `bsq retro`):**
  - `bsq summary [N]` renders a concise **Shipped**, **In Flight**, and **Up Next** brief across a single repo or `--project <X>` fleet.
  - `bsq stats` aggregates Delivery, Critic Quality & Rework, Layer-1 Automated Code Quality, and Tokens & Efficiency across `--scope repo|project|user|team` (`--since 24h|7d|30d|all`, `--json`) with incremental transcript and disk-cached worktree rollups.
  - `bsq eval` runs the deterministic 5-task golden benchmark harness (`repomap-prefix`, `lsp-navigation`, `transcript-rollup`, `critic-gate`, `acorn-governance`) with `--baseline`, `--save`, and `--json`.
  - `bsq retro` / `bsq fleet retro` summarises swarm telemetry, cache efficiency, peak CTO context, errors, compactions, role adherence, and Merge Queue metrics (`--json`, `--jsonl`).

## Hardened Factory, Code Intelligence & Merge Queue

- **Pre-Build Spec Contract Gate (`bsq spec`):** `bsq spec init|check|show|verify-diff` generates and validates `.bsq/spec.json` contracts from flags or Markdown briefs, binding owned/denied globs mechanically into `bsq grant` and Critic diff checks before builders touch code.
- **Interactive Code Intelligence (`bsq lsp`) & AST Repo-Map (`bsq repomap`):**
  - `bsq lsp <def|refs|hover|syms|status|stop>` provides fast, pure-stdlib LSP navigation (`<file>:<line>:<col>`) with warm socket daemons and `--json` output for agents.
  - `bsq repomap` generates a deterministic AST/symbol repository map (`--budget`, `--lang`, `--prefix`, `--json`) tailored for immutable prompt prefixes.
- **Cache-Hit Regression Alerting:** `bsq dash` and `bsq stats` monitor per-turn prompt-cache hit rates against `BSQ_CACHE_HIT_MIN_PCT` (default `65%`) and flag regressions once a session has an established baseline (`>= 70%`).
- **Mechanical `PreToolUse` Grants (`bsq grant`):** Host-signed `.bsq/worktree-grant.json` manifests (`init-key`, `issue`, `verify`, `show`) enforce role, task, and file-ownership globs in-process across `agy` and `claude`.
- **Zero-Context Adversarial Critic & One-Command Landing (`bsq review --mode critic`, `bsq verify-and-land <PR#>`):** Runs isolated headless PR verification with anti-falsification revert checks against a **6-axis review rubric** (Contract & Correctness, Security & Trust Boundaries, Failure Boundaries/Concurrency/Cleanup, DRY & Minimum Surface, Maintainability & Readability, and Repo Standards) before candidates enter the merge queue. Findings split into **`BLOCKING`** (fails the PR) and **`ADVISORY`** (logged in the Critic receipt). Customise per-repo rules with `.bsq/critic-rubric.md` or `BSQ_CRITIC_RUBRIC`. `bsq verify-and-land <PR#>` automates the bounded Critic bounce loop, the `visual-reviewer` headless Playwright UI/UX gate (`--visual[=auto|on|off]`, desktop `1440x900` & mobile `390x844`), bisecting Merge Queue check, `Approved by CTO` comment, and `--match-head-commit` squash landing (omitting `--delete-branch`).
- **Serialised & Bisecting Merge Queue (`bsq mq`, `bsq review --mode mq`):** Zero-worktree `git merge-tree` conflict pre-checks, speculative batching, flaky-guarded binary bisect, `human-approval` partitioning, and `--match-head-commit` TOCTOU landing (`enqueue`, `status`, `run`, `eject`, `pause`, `resume`).
- **Crash-Durable Run Ledger, Stall Watchdog & Auto-Resume (`bsq ledger`):** Append-only CRC32-verified `.bsq/ledger.jsonl` with torn-tail repair, atomic snapshot compaction, incremental `tail` sync, `<4k`-token Recovery Briefings and post-reset auto-resume on `bsq reset`, stall detection (`BSQ_STALL_TIMEOUT`) with bounded auto-nudge, and per-worktree ephemeral port leases (`BSQ_PORT_*`) reaped by `PGID`.
- **Pluggable 6-Language Linters (`bsq lint`) & Unified Standards (`bsq standards`):** Auto-detected adapters for Go, Python, JS/TS, Rust, and Java plus declarative `.bsq/linters.json` (monotonically merged with `--org-pack`), wired into Critic Layer 1 and `.githooks/pre-push` (with smart test caching). Run `bsq standards init|analyze|show [--mode code|publishing|auto]` to generate `.bsq/standards.md`, `.bsq/publishing-standards.md`, and optional `.bsq/linters.json` / `.vale.ini` (4-tier monotonic loader: `org > repo > user > built-in`), backed by 15 embedded `SKILL.md` packs.

## Acorns Cartridge Engine (`--acorn`) — Tier 1–4 Taxonomy

BorderSquirrel organises domain cartridges into **four tiers** (`--acorn <name>` / `BSQ_ACORN=<name>`). Omitting `--acorn` guarantees zero-pollution behaviour: the pure software factory runs completely untouched.

- **Tier 1 (Software Core — shown by default in `bsq acorn list`):**
  - `architect` *(alias: `software-architect`)* — C4 diagrams, TOGAF viewpoints/NFRs, SABSA trust boundaries, MADR ADRs (`architecture/**`, `docs/decisions/adr/**`, `docs/requirements/**`)
  - `security` *(alias: `threat-model`)* — STRIDE, OWASP Agentic Top 10 (`ASI01`–`ASI10`), CSA MAESTRO, Mermaid DFDs, SARIF 2.1.0 / OSCAL, SDRs (`security/**`, `docs/decisions/sdr/**`)
  - `devops` — IaC (Terraform/OpenTofu/CDK), Cloudflare, Fly.io/Vercel/Railway, lean CI & `pre-push` hooks, rollback runbooks
  - `web-designer` *(aliases: `web-agency`, `hostmaster`)* — Design systems, static sites & publishing with WCAG 2.2 a11y, CWV/link checks, and monotonic publishing standards
  - `visual-reviewer` — Autonomous UI/UX visual inspection, responsive layout verification (`1440x900` desktop & `390x844` mobile), WCAG 2.2 colour contrast and focus checks, and headless Playwright browser diagnostics
  - `technical-writer` — In-repo docs, quickstarts, tutorials, changelogs, and API references with deterministic link/heading/fence checks
  - `proof` — Mathematical and formal verification (TLA+/Lean/Coq/Alloy models and proof-hygiene checks)
  - `qa-engineer` — End-to-end testing, exploratory QA, regression suites, and flake triage with `revert_check` enabled
- **Tier 2 (Business & Product):** Reserved for product/business domain cartridges (installable or via `--org-pack`).
- **Tier 3 (Externals & Publishing — shown with `bsq acorn list --all` or `--tier 3`):**
  - `press` — Long-form books and whitepapers (`chapters/ch-XX.{qmd,typ}`, locked style bible/glossary, `vale`/`typst`/`quarto`)
  - `studio` — Executive decks and visual explainers (`slides/NN-<section>.md`, `charts/*.svg`, `studio-density` & `studio-overflow`)
- **Tier 4 (Third-Party & Custom):** User-installed (`bsq acorn install`) and scaffolded (`bsq acorn init <name>`) cartridges.

**Per-Acorn Model Defaults & Precedence:** Cartridges can declare `models.{cos,cto,worker,critic}` in `acorn.json` (e.g. Neon defaults for `architect`, `security`, `proof`, `qa-engineer`, `devops`, `visual-reviewer`). Models resolve in strict 4-tier precedence (`CLI flag → team roster / bsq.env → Acorn manifest → global env / backend default`), with backend gating so Agy Gemini Acorn defaults are skipped when `--backend claude` or `--backend acp` is active.

```bash
bsq acorn list [--all] [--tier 1|2|3|4|all]        # list cartridges (Tier 1 by default)
bsq acorn show architect                          # inspect persona overlays, models, grants, and checks
bsq acorn check technical-writer .                # run deterministic Layer-1 cartridge checks
bsq acorn check visual-reviewer .                 # run UI/UX & headless Playwright viewport checks
bsq acorn init my-acorn --mode code               # scaffold a new Tier 4 custom cartridge
bsq acorn install <git-url|path>@v1.0.0           # fail-closed third-party install (tag/SHA pinned)
bsq acorn verify <name|path>                      # validate manifest, grants, and skills
bsq backfill --acorn architect --dry-run          # preview Acorn-guided FR/NFR/ADR/SDR backfill
```

Custom cartridges resolve in 3-tier precedence (`$BSQ_ORG_PACK_DIR/acorns/<name>` > `~/.config/bsq/acorns/<name>` > embedded built-ins). See [docs/acorns-authoring.md](docs/acorns-authoring.md) to build and publish your own.

## Always-On Watch, Scheduled Automation, GitHub App & Org Packs

- **Proactive Always-On Loop (`bsq watch`):** Continuously monitors GitHub `check_suite.failed`, PR review comments, and `bsq:ready` issues using headless ACP workers and `bsq verify-and-land`. Enforces a fail-closed **trusted-actor label & fork gate** (`BSQ_TRUSTED_ACTORS` + GitHub Issue/PR Timeline API verification) that blocks bots and untrusted fork/Dependabot PRs from autonomous execution, routing external items to a strictly read-only, prompt-injection-hardened PM triage loop with durable Yes/No owner approval cards. For recurring maintenance tasks, schedule `bsq` directly via native OS timers (`launchd` / `systemd --user`)—see [docs/guides/scheduled-automation.md](docs/guides/scheduled-automation.md).
- **Native GitHub App Auth (`bsq gh setup`, `bsq gh`, & `bsq git-credential`):** Run `bsq gh setup` (or `bsq gh setup --org <org>`) for guided GitHub App Manifest creation with `0600` key/env persistence in `~/.config/bsq/` (or `$BSQ_GH_APP_CONFIG_DIR`), then install on your chosen repositories and run `bsq gh setup --verify` (or `bsq doctor`). When unconfigured, `bsq` falls back to your local `gh` CLI.
- **Monotonic Organisation Packs (`--org-pack` / `BSQ_ORG_PACK_DIR`):** Point `bsq up`, `bsq review`, or `bsq lint` at a read-only org-pack directory containing `policy.json`, `critic-rubric.md`, `linters.json`, and `skills/<name>/SKILL.md`. Repo configs may tighten or extend org packs, never weaken them.

## Governance & Approval PWA (`bsq web`)

`bsq web` runs a loopback-bound (`127.0.0.1:19501`) HTTP/SSE console mounted at `--base-path` / `BSQ_WEB_BASE_PATH` (default `/bsq`), with optional Face ID / Touch ID step-up verification (`--biometric off|approvals|destructive`) served over `tailscale serve` (never public Tailscale Funnel):

- **Durable Mobile/Desktop Approvals:** File-backed `0600` IPC queue wired to `PreToolUse` hooks and ACP permissions, with 1:1 Web Push + Inbox sync and `approvals.snapshot` SSE resync.
- **Fleet & Session Browse:** Live multi-repo fleet status, role badges, stall alerts, and document browsing (`security/**`, `architecture/**`) with a zero-Node CSP-safe Mermaid SVG viewer.
- **Governance & Stats Views:** Read-only **Governance** viewer (`/api/governance`, `/api/governance/doc`) across `FR`, `NFR`, `ADR`, and `SDR` documents, plus scoped **Stats** (`/api/stats`) and one-tap **Status Update** (`/api/summary`).

```bash
bsq web init                       # Initialise VAPID keys and push store
bsq web serve --tailscale-serve    # Foreground server + tailscale serve --bg --set-path /bsq
bsq web status                     # Check health, Tailscale origin, and Funnel state
bsq web daemon --install           # Install launchd (macOS) or systemd --user (Linux)
```

## Native Rex Integration & Shortcuts

- **Atomic Layout & In-Place Reset:** `bsq up` provisions panes atomically, `bsq reset [orchestrator|agents|fleet|prs|issues|tests]` replaces a single pane in-place, `bsq review` toggles floating review drawers (`pr`, `git`, `retro`, `builder`, `critic`, `mq`, or custom commands), and `bsq clip` opens an unwrapped command-snippet / last-response copy drawer.
- **Rex Lua Module (`bordersquirrel.lua`):** `bsq install` writes `$XDG_CONFIG_HOME/rex/bordersquirrel.lua`. Add `require("bordersquirrel")` in `~/.config/rex/init.lua` and run `rex config reload` to enable OSC 7577 Program Resume, `BorderSquirrel:` Command Palette actions, and the `ctrl+alt+d` leader key mode (`a` escalations, `w` workspaces, `y` YOLO launch, `t`/`p`/`i`/`r` refresh panes, `d`/`x` review drawer, `c` rotate CTO, `s`/`l` clip drawer, `b` fleet board, `o` reset orchestrator, `h` shortcuts).

## Quickstart & Installation

**Prerequisites:** [Rex 1.0+](https://www.superlogical.com/rex/docs), `gh` CLI with GitHub App auth (`bsq gh setup`, or personal `gh auth login` fallback), and either **`agy`** (`~/.local/bin/agy` v1.5+, authenticated interactively) or **`claude`** (Claude Code CLI with `--teammate-mode` Agent Teams support). (Building from source requires **Go 1.24+**.)

```bash
# 1. Install the pre-built binary (macOS & Linux, amd64 & arm64)
curl -fsSL https://bordersquirrel.io/install.sh | sh

# 2. Launch in any repository (auto-detects agy/claude and installs hooks, rules, and Rex module)
bsq up
```

Alternative install via Go, or target Claude Code explicitly:

```bash
go install github.com/gofastercloud/bordersquirrel/cmd/bsq@latest
bsq up --backend claude
```

Upgrade in-place with `bsq upgrade` (or `bsq upgrade --check`), and enable the repo-tracked `pre-push` hook when developing on BorderSquirrel itself with `git config core.hooksPath .githooks`.

## Quick Command Reference

```bash
# Workspaces, Projects & Shutdown
bsq up [WORKDIR] [OWNER/REPO...]          # default: BS-PM-<project> + always_on team tabs
bsq up --standalone                       # standalone 4-pane BS-<repo> CoS session (or --pm=false)
bsq up --member architect                 # summon an on_demand team specialist into BS-PM-<project>
bsq up --refresh                          # safely bounce non-agent TUI panes (never orchestrator)
bsq up --merge-policy ci-green            # auto | ci-green | human-approval
bsq up --yolo                             # auto-approve, fast PRs, zero escalations
bsq down [--project myproj] [--session S] # cleanly shut down project fleet or single session
bsq promote --project myproj              # move live BS-<repo> into BS-PM-myproj as a tab

# Fleet, Panes & Diagnostics
bsq ls [--project myproj]
bsq fleet <status|dash|post|read|board|send|retro|rollout>
bsq issues [--project myproj] [--all-repos] [--once]
bsq prs [--project myproj] [--once]
bsq tests [--once .]
bsq dash [--once] [--json]
bsq doctor [--remote <host>] [--backend agy|claude] [--acorn <name>]
bsq summary [N] [--project myproj] [--repo owner/repo] [--json]
bsq stats [--scope repo|project|user|team] [--project myproj] [--since 24h|7d|30d|all] [--json]
bsq eval [--task ID] [--baseline PATH] [--save PATH] [--json]
bsq retro [--last 2] [--json|--jsonl]

# Code Intelligence, Specs & Hardened Controls
bsq lsp <def|refs|hover|syms|status|stop>
bsq repomap [dir] [--budget 2000] [--lang go,ts,py] [--prefix] [--json]
bsq spec <init|check|show|verify-diff>
bsq acorn <list|show|check|init|install|verify|remove>
bsq backfill --acorn <name> [--workdir <dir>] [--org-pack <dir>] [--dry-run] [--json]
bsq standards <init|analyze|show> [--mode code|publishing|auto]
bsq grant <init-key|issue|verify|show>
bsq verify-and-land <PR#> [--visual[=auto|on|off]] [--visual-cmd CMD] [--visual-url URL] [--dry-run]
bsq mq <enqueue|status|run|eject|pause|resume>
bsq ledger <tail|snapshot|compact|replay>
bsq lint [--workdir .] [--org-pack DIR] [--changed-only] [--skip-builtin] [--json]
bsq review --mode <pr|git|retro|builder|critic|mq>
bsq clip <--set|--copy|--last-response|--drawer|--close>
bsq reset [orchestrator|agents|fleet|prs|issues|tests]

# Always-On Daemon & GitHub App Helpers
bsq watch [--repos owner/repo,...] [--interval 2m] [--label bsq:ready] [--once] [--dry-run] [--json]
bsq gh setup [--org ORG] [--no-browser] [--verify]
bsq gh <args...>
bsq git-credential <get|store|erase>
```

## Configuration Precedence

All BorderSquirrel configuration resolves in one order:

1. **CLI flag** (e.g. `--merge-policy`, `--yolo`, `--project`)
2. **Environment variable** (`BSQ_*`)
3. **Per-repo `bsq.env`** (precedence: `bsq.env` > `.bsq.env` in the repository root)
4. **Per-project `~/.config/bsq/projects/<project>.env`** (project-wide defaults and `BSQ_TEAM_<N>` roster)
5. **Documented default** (defined in `internal/bsq/config.go`)

Key environment variables include `BSQ_BACKEND` (`agy`), `BSQ_MERGE_POLICY` (`auto`), `BSQ_YOLO`, `BSQ_PROJECT`, `BSQ_COS_MODEL`, `BSQ_CTO_MODEL`, `BSQ_WORKER_MODEL`, `BSQ_CRITIC_MODEL`, `BSQ_CTO_WARN_CTX` (`150000`), `BSQ_CTO_ROTATE_CTX` (`200000`), `BSQ_CACHE_HIT_MIN_PCT` (`65`), `BSQ_STALL_TIMEOUT`, `BSQ_MAX_PARALLEL_BUILDERS` (`2`, or `6` when `BSQ_YOLO=1`), `BSQ_TEST_CMD`, `BSQ_TEST_TIMEOUT` (`5m` on `linux/arm64`, `3m` elsewhere), `BSQ_CRITIC_ENABLED` (`true`), `BSQ_CRITIC_RUBRIC` (`.bsq/critic-rubric.md`), `BSQ_ORG_PACK_DIR`, `BSQ_GH_APP_CONFIG_DIR` (`~/.config/bsq`), `BSQ_WATCH_REPOS`, `BSQ_WATCH_INTERVAL`, `BSQ_WATCH_LABEL`, `BSQ_WATCH_MAX_CONCURRENT`, `BSQ_TRUSTED_ACTORS`, `BSQ_ORDERS_FILE`, `BSQ_STRICT_POLICY` (`true`), `BSQ_WEB_LISTEN` (`127.0.0.1:19501`), `BSQ_WEB_BASE_PATH` (`/bsq`), and `BSQ_WEB_BIOMETRIC` (`off`).

## Contributing & Security

- Guiding principles & governance — see the [BorderSquirrel Constitution](CONSTITUTION.md).
- Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md).
- To report a security issue, see [SECURITY.md](SECURITY.md).

## Licence

MIT — see [LICENSE](LICENSE).
