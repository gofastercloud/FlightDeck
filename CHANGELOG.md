# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [1.4.0] - 2026-12-12

### Added
- **Mechanical SemVer Enforcement & Release Gate (`bsq release`, `#298`, `#365`)**:
  - Added `bsq release next|check|cut` (`internal/semver`) to compute the minimum legal next SemVer from Conventional Commits, validate SemVer monotonicity, clean `main`, `CHANGELOG.md` heading, and green CI, and cut annotated git tags and GitHub Releases.
  - Wired a `PreToolUse` release/tag guard (`bsq hook`) to block ad-hoc `git tag` or `gh release create` outside the verified `bsq release` gate.
- **Guided GitHub App Setup (`bsq gh setup`, `#294`, `#362`)**:
  - Added `bsq gh setup` (`--org`, `--no-browser`, `--verify`) for guided GitHub App Manifest creation with `0600` key/env persistence in `~/.config/bsq/` (or `$BSQ_GH_APP_CONFIG_DIR`) and aligned auth documentation.
- **Governance PWA Upgrades (`#296`, `#339`, `#340`, `#354`, `#363`, `#364`, `#366`)**:
  - Added a centralised responsive 6-column Kanban project board (`internal/web/kanban.go`, `kanban.js`, `kanban.css`) with ViewTransition `AbortError` handling on rapid updates.
  - Added intent-first approval summaries (`internal/web/approval_summary.go`) and fixed `rex_osc` false positives.
  - Added WebAuthn `residentKey` support (`#339`, `#357`) and persisted `--biometric` mode across `launchd`/`systemd` daemon restarts (`#354`).
- **Post-Rollout Recovery Capsule, Auto-Resume & PM-Mode Relaunch (`#299`, `#361`)**:
  - Added post-rollout recovery capsule injection, prompt-ready auto-resume, and PM-mode relaunch across `bsq fleet rollout`.

### Changed
- **Core Diet & 25-Package Layered Modular Architecture (`#289` Waves 1–7)**:
  - Reduced the codebase by `24,395` net lines across `483` files (`52,483` insertions, `76,878` deletions; `-26,111` net Go LoC across `386` Go files) into a 25-package layered DAG (`cmd/bsq` + `24` `internal/*` packages).
  - Extracted `internal/telemetry` (Layer 1 unified transcripts, rollups, pricing, paths, and cache regression), `internal/gh`, `internal/policy`, `internal/gate`, `internal/boards`, `internal/report`, `internal/hook`, `internal/fleet`, `internal/session`, and `internal/semver`.
  - Replaced hardcoded Acorn verifiers with a declarative 6-primitive verifier engine and Tier-1 rules (`internal/acorn/verifier.go`, `#318`, `#324`, `#325`) and replaced 16 hardcoded linter adapters with a declarative registry (`#327`).
  - Unified `launchd` and `systemd --user` daemon management (`internal/bsq/daemon.go`, `#354`), streamlined `internal/dash` (`-998` LoC in `#360` + `#315`), `internal/web` (`#359`), `internal/spec`, `internal/standards`, `internal/lsp`, `internal/repomap`, and `internal/ledger`.
  - Improved `SessionStart` hook performance with immutable-first KV ordering, worker CoS suppression, single `ScanBrain`, compact briefings, and `O(S)` repomap budgeting with a `git-HEAD` disk cache (`#304`, `#307`).
- **Simplified 14-Command Visible CLI Surface (`#355`, `#358`)**:
  - Consolidated `bsq --help` from `39` top-level commands down to `14` visible commands (`up`, `down`, `ls`, `reset`, `clip`, `fleet`, `web`, `review`, `report`, `acorn`, `install`, `upgrade`, `doctor`, `version`) plus `bsq internal` (`critic`, `eval`, `grant`, `ledger`, `repomap`) and `bsq help --all`, while preserving the full 39-command backwards-compatibility matrix.
  - Introduced shared CLI helpers and switched flag parsing from `ExitOnError` to `ContinueOnError` (`#355`).

### Removed
- **Dead Subsystems & Legacy Shims (`#289`, `#295`, `#297`, `#300`, `#302`, `#320`, `#326`, `#329`)**:
  - Removed `internal/acp`, `internal/runtime`, `bsq acp`, `internal/skills`, `internal/sitegen`, `cmd/sitegen` (`.github/workflows/pages.yml` now deploys static `site/` directly), `orders`/cron subsystems (`#320`), `triage.go` (inlined fail-closed trust gates into `watch`, `#326`), `specialist_lifecycle`, `stall`, and residual `flightdeck` runtime shims (`#300`, `#329`).

### Fixed
- **Hooks, Rollout & Test Hygiene (`#301`, `#310`, `#328`)**:
  - Resolved live Rex session targets instead of `_fd_rpc` during `bsq fleet rollout` (`#301`).
  - Isolated `HOME` during `go test` in `.githooks/pre-push` (`#328`) and resolved `qa-engineer` test skip findings (`#310`).

## [1.3.0] - 2026-12-12

### Added
- **Pre-Build Spec Contract Gate (`bsq spec`, `#271`)**:
  - Added `bsq spec init|check|show|verify-diff` to lock acceptance criteria and owned/denied path globs in `.bsq/spec.json` before builders touch code, binding them mechanically into `bsq grant` and Critic diff verification.
- **Deterministic AST Repo-Map & Cache-Hit Regression Alerting (`bsq repomap`, `#265`, `#270`, `#285`)**:
  - Added `bsq repomap` (`--budget`, `--lang`, `--prefix`, `--json`) to emit deterministic AST/symbol repository maps and inject an immutable repo-map prefix with `bsq lsp-first` navigation guidance on `SessionStart` hooks.
  - Added per-turn prompt-cache hit regression alerting (`BSQ_CACHE_HIT_MIN_PCT`, default `65%`) in `bsq dash` and `bsq stats` once a session establishes a `>= 70%` baseline.
- **Interactive Code Intelligence (`bsq lsp`, `#227`, `#260`, `#263`)**:
  - Added pure-stdlib `bsq lsp <def|refs|hover|syms|status|stop>` symbol navigation (`<file>:<line>:<col>`) with warm socket daemons, `--json` output, hardened error handling, and smart `pre-push` test caching.
- **Golden Benchmark Harness (`bsq eval`, `#284`)**:
  - Added `bsq eval` (`--json`, `--baseline`, `--save`, `--task`) running a deterministic 5-task golden benchmark harness (`repomap-prefix`, `lsp-navigation`, `transcript-rollup`, `critic-gate`, `acorn-governance`).
- **Warn-First Rolling Fleet Upgrade (`bsq fleet rollout`, `#282`, `#287`)**:
  - Added `bsq fleet rollout` (`--target`, `--projects`, `--remote`, `--timeout`, `--dry-run`, `--yes`, `--json`) to warn active project fleets, wait for in-flight builders behind a straight-edge gate, upgrade binaries across local and remote Rex hosts, and verify `bsq doctor` and version parity before posting `[done]`.
- **Tier 1–4 Acorn Taxonomy & `visual-reviewer` UI Gate (`#230`, `#264`, `#272`, `#274`, `#277`, `#278`)**:
  - Normalised Acorns into four tiers (`Tier 1: Software Core`, `Tier 2: Business & Product`, `Tier 3: Externals & Publishing`, `Tier 4: Third-Party & Custom`) with `architect` (alias `software-architect`), `web-designer` (aliases `web-agency`, `hostmaster`), and default Tier-1 filtering in `bsq acorn list`.
  - Added the Tier-1 `visual-reviewer` cartridge and `bsq verify-and-land --visual[=auto|on|off]` headless Playwright UI/UX gate across desktop (`1440x900`) and mobile (`390x844`) viewports.
- **Per-Acorn Model Defaults & Precedence (`#247`, `#255`, `#267`)**:
  - Added `models.{cos,cto,worker,critic}` in `acorn.json` resolved in strict 4-tier precedence (`CLI flag → team roster / bsq.env → Acorn manifest → global env / backend default`), with backend gating so Agy Gemini defaults are skipped on `--backend claude` or `acp`, plus `--critic-model`.
- **30/70 Config-Driven Layouts & Role Visual Badges (`#244`, `#245`, `#259`, `#261`, `#269`)**:
  - Switched CoS workspaces to a default 30/70 split (`orchestrator` left 30%, `agents` / `prs` / `tests` right 70%) with declarative `.bsq/layout.json` overrides (`repo → user → built-in`) and a redesigned `bsq dash`.
  - Added colour-coded role badges (`[PM]`, `[CoS]`, `[CTO]`, `[BLDR]`, `[CRITIC]`, `[SME:<acorn>]`) across `bsq dash`, `bsq fleet`, and the Governance PWA.
- **BorderSquirrel Constitution & Dynamic `/docs/` Generator (`#220`, `#253`, `#257`, `#275`, `#276`)**:
  - Added `CONSTITUTION.md` codifying core engineering and governance principles, linked from `README.md` and `bordersquirrel.io`.
  - Added `internal/sitegen` and `cmd/sitegen` to generate the searchable `/docs/` hub (ADRs, SDRs, FRs, NFRs, Constitution, Changelog, and live Acorn cartridge reference) alongside the rebuilt `bordersquirrel.io` site.

### Changed
- **Sub-Second Incremental `bsq stats` (`#268`, `#288`, `#290`)**:
  - Added incremental transcript parsing, pre-normalised cached transcript paths, disk-cached worktree discovery, and short-TTL PR rollup caches, bringing warm `bsq stats` runs down to `0.16s`.
  - Fixed transcript usage attribution, critic record counting, and GraphQL PR fetch formulas.
- **Governance PWA Polish & Nested Fleet (`#243`, `#254`, `#266`)**:
  - Polished the Governance PWA with nested project/session fleet views, scoped Stats switcher, mobile navigation, Browse Document race fixes, and nested fleet `BrainDir` discovery.

### Fixed
- **Zero-Clobber Fleet Auto-Wake (`#258`, `#262`, `#283`, `#291`)**:
  - Preserved unread board cursors across hooks, enforced leading wake markers, and added a zero-clobber prompt guard with `flock` wake deduplication so auto-wakes never interrupt active user prompts.
- **Deterministic Triage Clock & Test Hygiene (`#273`, `#286`)**:
  - Injected a deterministic clock into the `bsq watch` triage approval store and documented environment-guarded `t.Skip` calls across the test suite.

## [1.1.0] - 2026-12-11

### Added
- **Default Pure PM Mode & Codified Project Teams (`#203`)**:
  - Switched `bsq up` to default to Pure PM mode (`--pm=true`, launching `BS-PM-<project>` with `orchestrator`, `fleet`, and 50/50 `prs | issues`), while keeping `--standalone` / `--pm=false` / `BSQ_UP_STANDALONE=true` for standalone `BS-<repo>` sessions.
  - Added codified project team rosters (`~/.config/bsq/projects/<project>.env` with `BSQ_TEAM_<N>`, `mode=always_on|on_demand`, `acorn`, and project-wide defaults) plus idempotent restore and safe non-agent pane refresh (`bsq up --refresh`).
- **GitHub App Auth Everywhere & `bsq gh` (`#204`)**:
  - Extended scoped GitHub App token minting across all GitHub operations and added `bsq gh` and `bsq git-credential`, falling back automatically to local `gh` CLI auth when unconfigured.
- **Declarative `bsq backfill` & PWA Governance Viewer (`#205`)**:
  - Added `bsq backfill --acorn <name>` for Acorn-guided `FR`/`NFR`/`ADR`/`SDR` documentation backfill and a read-only **Governance** viewer (`/api/governance` & `/api/governance/doc`) in the PWA.
- **Event-Driven Rex & On-Demand Specialists (`#201`)**:
  - Added event-driven `rex events --json` subscriptions in `bsq dash` with automatic `--interval` polling fallback, plus milestone-driven summon (`bsq up --member <name>`) and idempotent tab retirement for `on_demand` specialists.
- **Mechanical Post-Merge Cleanup & Signed Leases (`#212`)**:
  - Added signed worktree leases and mechanical post-merge cleanup for completed builder worktrees and branches.
- **Stall Detection, Bounded Auto-Nudge & Post-Reset Auto-Resume (`#222`, `#232`, `#233`, `#236`)**:
  - Added `BSQ_STALL_TIMEOUT` stall detection with bounded auto-nudge for stalled workers, `STALLED` badges in `bsq dash`, `bsq fleet`, and the PWA, orphan lease reaping, and post-reset auto-resume following `bsq reset`.
- **Clean Project & Session Shutdown (`bsq down`, `#242`)**:
  - Added `bsq down` for clean teardown of project fleets and individual BorderSquirrel Rex sessions.
- **Event-Driven Fleet Auto-Wake & Safety-Net Sweep (`#240`, `#248`)**:
  - Added event-driven auto-wake for high-signal Fleet Board posts (`[done]`, `[escalate]`, `[approval]`, `[blocked]`, `[dispatch]`) plus a deterministic safety-net sweep in `bsq fleet dash` and `bsq watch`.
- **Shared GitHub ETag Cache & Rate-Limit Backoff (`#246`)**:
  - Added a shared GitHub ETag cache, rate-limit backoff, and longer jittered polling to reduce API quota consumption across `bsq prs`, `bsq issues`, and `bsq watch`.

### Changed
- **Clean BSQ Cutover (`#209`, `#231`)**:
  - Completed the clean cutover to `bsq`, `BSQ_*`, `bsq.env`, `.bsq/`, `BS-` / `BS-PM-`, `bsq-cos.md` / `bsq-pm.md`, and `bordersquirrel.lua` exclusively, removing legacy `flightdeck` runtime shims, `flightdeck.lua`, and `flightdeck_*` Rex palette aliases.
- **v1.1.0 Architecture & Threat-Model Backfill (`#250`, `#251`)**:
  - Backfilled `software-architect` (`FR`/`NFR`/`ADR` and v1.1.0 views) and security threat-model (`SDR` and security NFR) documentation for v1.1.0.

### Fixed
- **Daemon `PATH`/`HOME` Injection & Root `cwd=/` Fleet Discovery (`#235`)**:
  - Injected `PATH` and `HOME` into `launchd`/`systemd` daemon units and fixed fleet repo discovery when daemons run from `cwd=/`.
- **Fleet Local Permission Error Surfacing (`#241`)**:
  - Surfaced local `EPERM`/`EACCES` errors in `bsq fleet` instead of misreporting sessions as offline or empty.

### Migration Note (`v1.1.0`)
- Re-run `bsq install` to switch to `bsq-cos.md` / `bsq-pm.md` and remove legacy rules.
- Rename `.flightdeck.env` to `bsq.env` in repositories.
- Remove stale `~/.local/state/flightdeck`, `~/.config/flightdeck`, `.flightdeck/`, and `.env.flightdeck` directories/files.
- Update `~/.config/rex/init.lua` to `require("bordersquirrel")` (stale `flightdeck.lua` shims are removed automatically by `bsq install`).

## [1.0.0-rc2] - 2026-12-10

### Added
- **Built-in `--acorn software-architect` Cartridge & Self-Dogfooded OSS Architecture (`#184`, PR `#188`, PR `#190`)**:
  - Added the built-in `--acorn software-architect` domain cartridge (`C4` system/container/component diagrams, `TOGAF` viewpoints and NFRs, `SABSA` trust boundaries, and `MADR` ADRs) backed by 4-tier monotonic standards (`org > repo > user > built-in`).
  - Added the pure-Go `bsq acorn check software-architect` Layer-1 verifier and self-dogfooded BorderSquirrel's own OSS architecture under `architecture/**`.
- **Built-in `--acorn devops` Cartridge & Infra Standards Import (`#186`, PR `#193`)**:
  - Added the built-in `--acorn devops` cartridge covering hyperscalers (AWS, GCP, Azure, Terraform/OpenTofu), Cloudflare (Workers, Pages, R2, D1, Queues), Fly.io/Vercel/Railway, lean GitHub Actions paired with local `pre-push` hooks, container hardening, rollback runbooks, and Face ID / human approval gates on production, IAM, DNS, and billing mutations.
  - Added the pure-Go `bsq acorn check devops` Layer-1 verifier with optional dry-run hooks and `bsq standards init` infra/CI pattern import.
- **PWA Experience Upgrade (`#181`, PR `#192`)**:
  - Added a Project/Repo/User/Team stats switcher and project selector in the PWA **Stats** tab, plus `GET /api/summary` and `GET /api/v1/summary` powering a one-tap **Status Update** modal with Copy and Web Share.
  - Expanded **Browse Documents** to inspect `security/**` threat models and `architecture/**` docs (preserving the P0.2 credential denylist and 512 KB cap) with a zero-Node, pure-vanilla CSP/XSS-safe Mermaid SVG renderer supporting light/dark themes and a raw-source toggle.
  - Bumped the offline service worker shell cache to `bsq-shell-v8`.

### Security & Hardening
- **Trusted-Actor Label/Fork Gate & Read-Only PM Triage (`#194`, PR `#197`)**:
  - Added a mechanical fail-closed trusted-actor label and fork gate (`BSQ_TRUSTED_ACTORS` 6-tier config, GitHub Issue/PR Timeline API verification via `GHClient` + `gh api` fallback), rejecting bots and untrusted fork or Dependabot PRs from autonomous builder/test execution.
  - Added a strictly read-only, prompt-injection-hardened PM triage loop for external issues, external fork PRs, and Dependabot PRs that emits durable Yes/No owner approval cards (`APPROVAL_OPENED` / PWA Face ID Push & Inbox / CLI) before any label or dispatch occurs.

### Changed
- **Decoupled Non-Rex Durable Approval Loop (`#180`, PR `#189`)**:
  - Replaced Rex PTY scraping as the primary approval path with durable `APPROVAL_OPENED` / `APPROVAL_RESOLVED` ledger events and an atomic `0600` file-backed approval IPC queue.
  - Wired `PreToolUse` hooks and ACP `session/request_permission` directly into the durable queue with idempotent 1:1 Web Push + Inbox sync, monotonic `revision` tracking, `approvals.snapshot` SSE reconnect/`visibilitychange` resync (zero ghost cards), and Face ID WebAuthn step-up verification (demoting Rex PTY scraping to an optional legacy fallback).
- **Per-Repo Issue Sovereignty for Multi-Repo PMs (`#187`, PR `#191`)**:
  - Enforced per-repo GitHub Issue and Milestone ownership (`gh issue ... -R <owner>/<repo>`) with a hard privacy guardrail preventing private-repo roadmap or architecture details from leaking into public repositories.
  - Updated `bsq up --pm` to default the `issues` pane to `--all-repos` with `repo#N` labels, added multi-repo `bsq summary` rollups, and added a mixed-visibility guardrail to PM startup and `bsq doctor`.
- **Default Rex Session & PM Prefixes Cutover to `BS-` / `BS-PM-` (`#198`, PR `#200`)**:
  - Switched default Rex session and PM tab prefixes from `FD-<repo>` / `FD-PM-<project>` to `BS-<repo>` / `BS-PM-<project>` (`BS-headless` for headless ACP), while preserving 100% backwards-compatible discovery, promotion, and fleet routing for live legacy `FD-*` / `FD-PM-*` sessions.

## [1.0.0-rc1] - 2026-12-10

### Changed
- **Internal Go Package Rename (`internal/flightdeck/` → `internal/bsq/`, `#178`)**:
  - Completed the Milestone 11 internal Go package rename from `internal/flightdeck/` to `internal/bsq/` and refreshed security threat-model `file:line` anchors, while preserving 100% compatibility shims (`flightdeck -> bsq`, `FLIGHTDECK_*`, `.flightdeck.env`, `.flightdeck/`, `FlightDeck-*` Git trailers, `FD-*` session prefixes, and `flightdeck.lua`).
- **`bordersquirrel.io` Polish & WCAG/ARIA Accessibility (`#179`)**:
  - Added an absolute `og:image` URL, explicit `<video>` dimensions and `aria-label` attributes, `tablist`/`tabpanel` ARIA wiring, `bsq retro` proof tags, and the `v1.0.0-rc1` kicker, while removing dead retro CSS/JS.
- **RC1 Audit & Strict OSS-Only Threat-Model/Documentation Hygiene**:
  - Completed a zero-context RC1 audit across Go packages, the security threat model, documentation/CLI `--help`, and `bordersquirrel.io`.
  - Removed remaining hosted/cloud terminology from `security/` and `CHANGELOG.md`, refreshed `TM-ACP-003` and `TM-EXT-001` threat-model anchors and mitigations, and updated stale `internal/flightdeck/` references in docs.

### Added
- **RC1 Warn-First Live Rollout Readiness Skill (`#177`)**:
  - Added `.agents/skills/live-rollout/SKILL.md` documenting a warn-first coordinated live rollout runbook for upgrading `bsq` across active local and remote Linux Rex sessions without disrupting in-flight agents.

### Security & Hardening
- **Headless PTY Environment Allowlist, Org-Pack Skill Tree Validation & CLI Consistency (`#183`)**:
  - Hardened `TM-ACP-003` with an explicit headless PTY base-environment allowlist (`filterBlockBaseEnv` in `internal/runtime/env_filter.go`) so host credentials are never inherited by child blocks.
  - Hardened `TM-EXT-001` with recursive org-pack skill tree symlink validation (`validateSkillTree` in `internal/bsq/org_pack.go`).
  - Cleaned up OSS-only auth comments and aligned `bsq` `--help` usage output.

## [0.10.0] - 2026-12-10

### Added
- **Polyglot 6-Language Support, Web Framework Skills & Unified Standards Analyser (`#153`)**:
  - Extended `bsq lint` auto-detection to **Rust** (`cargo check`, `clippy`, `rustfmt`, `rust-analyzer`) and **Java** (`mvn`, `gradle`, `checkstyle`, `spotbugs`, `jdtls`) alongside Go, Python (`ruff`, `ty`/`pyright`, `pytest`), and JS/TS (`tsc`, `eslint`, `biome`).
  - Added 15 embedded progressive-disclosure `SKILL.md` packs (`go`, `python`, `javascript`, `typescript`, `rust`, `java`, `react-nextjs`, `vue-nuxt`, `svelte-sveltekit`, `astro`, `tailwind-modern-css`, `fastapi`, `spring-boot`, `axum`, `hono-express`) symlinked cleanly into `.agents/skills/` and `.claude/skills/`.
  - Added unified `bsq standards init|analyze|show [--mode code|publishing|auto]` generating `.bsq/standards.md`, `.bsq/publishing-standards.md`, and optional `.bsq/linters.json` / `.vale.ini`, backed by a monotonic 4-tier loader (`org > repo > user > built-in`).
- **First-Class Scheduled Orders & Built-in `--acorn hostmaster` (`#157`)**:
  - Added a pure-stdlib 5-field cron parser with `timezone` and `@hourly`/`@daily`/`@weekly`/`@monthly` macros, backwards-compatible `interval` support, idempotent run ledger + dedupe window + `bsq orders history`, Acorn-bound orders (`acorn`, `sources`, `approval: auto|pwa-faceid`), native OS calendar timers (`systemd --user` `OnCalendar` and macOS `launchd` `StartCalendarInterval`), and `bsq watch` scheduled orders tick.
  - Added the built-in `--acorn hostmaster` cartridge with deterministic Layer-1 verification (`bsq acorn check hostmaster`) and monotonic publishing standards integration.
- **First-Party `--acorn web-agency` Cartridge (`#162`)**:
  - Added the built-in `--acorn web-agency` brief-to-site web design & engineering cartridge (`Creative Director`, `Design Systems Architect`, `Page/Component Builders`, and `Design, A11y & Perf Critic`) with progressive-disclosure `modern-web-craft` and `provider-aware-imagery` skills and `BSQ_PORT_HTTP` live preview.
  - Added pure-Go Layer-1 HTML/a11y/link/CWV verification plus an optional loopback-only Lighthouse verifier (`bsq acorn check web-agency`) and monotonic coding + publishing standards integration.
- **Third-Party Acorn Lifecycle, Authoring Guide & `acorn-builder` Skill (`#166`)**:
  - Added fail-closed `bsq acorn install <git-url|local-path>[@tag|@sha]`, `bsq acorn remove <name>`, and `bsq acorn verify <name|path>` with zero-execution Git staging, `.git/` stripping, and source-tier labels (`org-pack`/`user`/`built-in`) in `bsq acorn list`.
  - Added the embedded `acorn-builder` progressive-disclosure skill and [docs/acorns-authoring.md](docs/acorns-authoring.md) authoring guide.

## [0.9.2] - 2026-12-10

### Added
- **Executive Summary CLI (`bsq summary [N]`, `#148`)**:
  - Added `bsq summary [N]` (`--project`, `--repo`, `--workdir`, `--json`, `-n N`) to render a concise **Shipped**, **In Flight**, and **Up Next** brief across single repositories or multi-repo `--project` fleets.
- **Scoped Engineering Stats CLI & PWA View (`bsq stats`, `/api/stats`, `#149`)**:
  - Added `bsq stats` (`--scope repo|project|user|team`, `--project`, `--since 24h|7d|30d|all`, `--json`) and the local/Tailscale PWA **Stats** tab (`/api/stats`) with rollups covering Delivery, Critic Quality & Rework, Layer-1 Automated Code Quality, and Tokens & Efficiency.
- **Local OSS Acorns Demo & `bordersquirrel.io` / `README.md` Launch Refresh (`#146`)**:
  - Added reproducible local OSS Acorns demo footage (`demos/acorns/` via `demo-builder` + `vhs`/`ffmpeg`) and embedded it on `bordersquirrel.io` (`site/index.html`) alongside a `v0.9.2` OSS-only refresh of `site/` and `README.md`.

### Changed
- **Rex BorderSquirrel UI, Command Palette & Lua Cutover (`#148`)**:
  - Migrated Rex Lua module (`bordersquirrel.lua`, `require("bordersquirrel")`), `BorderSquirrel:` Command Palette entries, and UI headers to BorderSquirrel while preserving a non-breaking `require("flightdeck")` / `flightdeck.lua` compatibility shim.

## [0.9.1] - 2026-12-10

### Changed
- **Repository & Go Module Cutover to `gofastercloud/bordersquirrel` (`#141`)**:
  - Completed the repository rename cutover from FlightDeck to `gofastercloud/bordersquirrel`, updating the Go module path, self-upgrade (`bsq upgrade`), release workflows, `site/install.sh`, `Makefile` (`BIN ?= bsq`, `./cmd/bsq`, `dist/bsq-linux-arm64`), GitHub Pages workflow, `site/index.html`, and repository documentation.
  - Preserved full backwards compatibility for existing installations via the `flightdeck -> bsq` CLI symlink shim, `FLIGHTDECK_*` / `.flightdeck.env` dual-read configuration, and `FLIGHTDECK_VERSION` support in `site/install.sh`.

## [0.9.0] - 2026-12-10

### Added
- **Acorns Cartridge Engine Core (`#127`)**:
  - Zero-pollution declarative cartridge loader (`internal/acorn/`) with 3-tier resolution (`$BSQ_ORG_PACK_DIR/acorns/<name>` > `~/.config/bsq/acorns/<name>` > embedded built-ins).
  - Four-layer hookup: role persona overlays and isolated `SKILL.md` symlinking into `.agents/skills/` and `.claude/skills/`, mechanical `WorktreeGrant` defaults preserving unconditional credential denylists and monotonic org-pack `ForbiddenGlobs`, `artifact_mode` + `verify.revert_check` toggle + Layer-1 commands via `CustomLinterAdapter`, and watchdog active procs + `BSQ_PORT_HTTP` preview port + opt-in `bsq doctor --acorn` binary checks.
  - `BSQ_ACORN` / `FLIGHTDECK_ACORN` 6-tier configuration, `--acorn` flags on `bsq up`, `bsq doctor`, `bsq review`, `bsq critic`, and `bsq lint`, plus `bsq acorn list|show|check`.
- **First-Party Acorn Cartridges — Wave 1 (`#128`)**:
  - Built-in `--acorn threat-model`: read-only repository with writes restricted to `security/**`, Mermaid DFDs, STRIDE + OWASP Agentic Top 10 2026 (`ASI01`–`ASI10`) + CSA MAESTRO, deterministic SARIF 2.1.0 / MITRE ATT&CK & ATLAS / `file:line` anchor verifier (`bsq acorn check threat-model`), optional `oscal-cli`, and a blind Red-Team Critic.
  - Built-in `--acorn press`: locked style bible/glossary, sharded `chapters/ch-XX.{qmd,typ}`, optional `vale`/`typst`/`quarto`, and a blind Continuity & Copy Critic.
  - Built-in `--acorn studio`: locked `theme/*`, sharded `slides/NN-<section>.md` / `charts/*.svg` / `panels/level-N.js`, deterministic `<=5` bullets / `<=45` words/slide verifier (`bsq acorn check studio-density`), `BSQ_PORT_HTTP` preview + optional `marp`/`slidev`/`chromium` overflow check (`bsq acorn check studio-overflow`), and a blind Pyramid Principle Exec Critic.

## [0.8.0] - 2026-12-10

### Added
- **Proactive Always-On Loop (`bsq watch` & `bsq orders`, `#109`)**:
  - Autonomous watcher for GitHub `check_suite.failed`, PR review comments, and `bsq:ready` issues using `#92` native GitHub App tokens (or `gh` CLI fallback), headless ACP worker dispatch, autonomous `bsq verify-and-land`, and selective BorderSquirrel PWA Face ID sign-off buzz (green verified PRs or `K=3` escalations only).
  - Declarative recurring maintenance orders (`dep-vuln-sweep`, `retro-summary`, `stale-worktree-reap`, custom `.bsq/orders.json`) persisted in `internal/ledger`, plus `systemd --user` / `launchd` daemon helpers (`bsq watch daemon`, `bsq orders daemon`) for remote ARM64/Linux hosts.
- **Native GitHub App Integration (`#92`)**:
  - Pure-stdlib GitHub REST client (`GHClient`) and thread-safe 1h cached installation token source (`GHAppTokenSource`) reading `0600`-verified `~/.config/bsq/github-app.{env,pem}` (honouring `BSQ_GH_APP_CONFIG_DIR` / `XDG_CONFIG_HOME/bsq`), wired into `bsq prs`, `bsq issues`, `bsq mq`, `bsq doctor`, and `bsq watch` with first-class local `gh` CLI fallback when unconfigured.
- **OSS Multi-Repo & Teams Seams (`#124`)**:
  - Monotonic `--org-pack` (`BSQ_ORG_PACK_DIR`) loader for shared read-only organisation policies (`ForbiddenGlobs`), Critic rubrics, `linters.json`, and progressive-disclosure `skills/<name>/SKILL.md` symlinking into `.agents/skills/` and `.claude/skills/` without bloating root `AGENTS.md`.
  - Expanded org- and group-aware `web.Principal` (`{OrgID, UserID, Email, Roles, Groups}` with `"local"` defaults), `APPROVAL_RESOLVED` ledger events, and `BSQ-Approved-By` Git commit trailers.
- **Pluggable LSP & Linter Integration (`#89`)**:
  - Declarative `.bsq/linters.json` (monotonically merged with `--org-pack`) and auto-detected pure-stdlib linter adapters for Go (`go vet`, `gofmt`, `golangci-lint`, `staticcheck`), Python (`ruff`, `ty`/`pyright`), and JS/TS (`biome`/`eslint`, `tsc --noEmit`) with graceful skips when absent, wired into Critic Layer 1, `bsq lint`, and `.githooks/pre-push`.

### Fixed
- **Multi-Tab `fleet send --wake` Ambiguous `orchestrator` Block Target (`#118`)**:
  - Always targets the exact `OrchestratorBlockID` (including parent PM sessions with multiple tabs) with live window-scoped `SessionView` fallback when metadata lacks a block ID.

## [0.7.5] - 2026-12-10

### Added
- **RFC-003 Headless Runtime Seams — Runtime Driver & Linux Headless PTY (`#97`)**:
  - Added the `internal/runtime` `Driver` seam (`rex` default and `headless` Linux `/dev/ptmx` PTY driver with OSC 7501 tap and ring buffer) alongside `BSQ_RUNTIME` / `--runtime` configuration.
- **Pluggable Web Auth, `0600` Secret Loader & Ledger Usage Attribution (`#97`)**:
  - Added pluggable web authentication (`--auth-mode`), `0600`-enforced secret file loading, and per-role/per-model token usage and cost attribution in the run ledger and `bsq retro`.
- **ACP v1 JSON-RPC 2.0 Client & Per-Role Model Router (`#97`)**:
  - Added pure-stdlib `internal/acp` bidirectional JSON-RPC 2.0 client (`opencode acp --cwd <worktree>` default) with `initialize`, `authenticate`, `session/new`, `session/prompt`, `session/update` streaming, and `session/request_permission` wired to `flightdeck.EvaluatePolicy` (`WorktreeGrant`) and `ApprovalForwarder`.
  - Added `BackendACP` (`--backend acp`), `BuildACPLaunchArgs`, and 6-tier `BSQ_MODEL_*` / `FLIGHTDECK_MODEL_*` / `BSQ_PROVIDER_ENDPOINT` / `BSQ_ACP_COMMAND` / `BSQ_ACP_TIMEOUT` per-role routing.
  - Wired `bsq up --runtime headless --backend acp --prompt "..."` and `bsq acp` for zero-Rex, zero-OAuth headless container execution.

### Fixed
- **Remote Doctor Probe (`#108`)**:
  - Fixed `bsq doctor --remote <host>` probe handling for remote Rex hosts.
- **Live `agy acp` v1.5.27 Protocol & Critic Worktree Hardening (`#120`)**:
  - Hardened `internal/acp` (`clientCapabilities: {}` wire guarantee, explicit `gemini-api-key` handshake when advertised + `GEMINI_API_KEY` present while keeping `opencode acp` env-auth skip, two-step `session/set_config_option` for `model` + `thought_level` with `session/set_model` fallback, `_meta` usage parsing, and multi-location `WorktreeGrant` checks).
  - Hardened `BuildACPLaunchArgs` / `BuildAgyACPLaunchArgs` to enforce `--sandbox --disable-telemetry` and strip/reject `--agent` flags, added isolated `WriteAgyGeminiSettings` for headless `agy -p` Critic API-key mode, and moved detached Critic worktrees out of `/tmp` under `$XDG_STATE_HOME/bsq/worktrees/`.
  - Wired `--thought-level`, `--auth-method`, `--grant`, `--max-parallel-builders`, and `EventTurnCompleted` `UsageAttribution` ledger recording in `bsq acp` / `bsq up`.
- **BorderSquirrel Mascot PWA/Dock Icons, Mobile Approval Hardening & YOLO Prompt Reduction (`#115`)**:
  - Replaced procedural PWA icons with crisp embedded BorderSquirrel mascot PNGs (`32x32`, `180x180`, `192x192`, `512x512`) and bumped the service worker cache (`bsq-shell-v7`).
  - Hardened mobile approval resolution across Rex OSC 7501 and CTO Escalation Cards with stale-state auto-dismissal, SSE reconnect re-sync, and 404/409 toast + refresh handling.
  - Propagated `BSQ_YOLO=1` alongside `FLIGHTDECK_YOLO=1`, suppressed non-safety-floor escalations in `bsq verify-and-land` / `bsq mq`, and documented single prefix-matchable commands in YOLO rules.

## [0.7.0] - 2026-12-10

### Added
- **BorderSquirrel CLI (`bsq`) & `flightdeck` symlink compatibility**:
  - Shipped the primary `bsq` binary alongside a `flightdeck` symlink shim so existing workflows, hooks, and scripts continue working seamlessly.
- **`BSQ_*` dual-read configuration & state migration**:
  - Added 6-tier precedence (`explicit` → `BSQ_*` → `FLIGHTDECK_*` → `.bsq.env` → `.flightdeck.env` → compiled defaults) and automatic `.bsq/` state resolution with legacy `.flightdeck/` fallback.
- **`BSQ-*` commit trailers**:
  - Updated commit-message hooks and merge-queue trailer extraction to emit canonical `BSQ-*` trailers while preserving compatibility with legacy `FlightDeck-*` trailers.
- **BorderSquirrel PWA `/bsq` + `/flightdeck` dual-prefix & Face ID origin preservation**:
  - Served the mobile PWA and API cleanly under both `/bsq` and `/flightdeck`, preserving WebAuthn/Face ID origin bindings across the transition.
- **`bordersquirrel.io` website & mascot refresh**:
  - Refreshed the landing page, install script, and BorderSquirrel mascot branding.
- **`bsq verify-and-land <PR#>` (#106)**:
  - Added an automated zero-context Critic bounce loop (bounded by `BSQ_VERIFY_LAND_MAX_BOUNCES`, default `3`), bisecting Merge Queue verification, GitHub CI checks, `Approved by CTO` comment, and `--squash --match-head-commit` landing (strictly omitting `--delete-branch`), with `human-approval` 4-line Escalation Card support, `--dry-run`, and concise YAML/JSON receipts.
- **Proactive CoS context handover boundary (`BSQ_COS_WARN_CTX`) (#106)**:
  - Added a bounded `<2k`-token handover capsule in `bsq hook` when the Chief of Staff crosses `BSQ_COS_WARN_CTX` (default `180_000` tokens), summarising active workers/CTOs, Merge Queue state, and parked/escalated items with cooldown dedupe and `/compact` or `bsq reset orchestrator` guidance.

## [v0.6.2] - 2026-12-10

### Fixed
- **PWA chat ordering (#103)**: assistant replies are no longer stamped with the time of the request. Chat now shows the last 20 user and assistant turns with their real transcript timestamps and stable IDs, so the order is always older reply, your message, newest reply.
- **No duplicate operator bubbles (#103)**: a message you send is matched against its echo in the transcript and shown once, and it stays visible until the transcript catches up.

### Added
- **Live assistant replies (#103)**: the Chat tab updates without a manual reload. The server announces new assistant replies over SSE (`chat.message`), and the PWA also refreshes when the session finishes working and when the app returns to the foreground. After you send a message it polls briefly (about 75 seconds at most) for clients where iOS suspends SSE. The feed only auto-scrolls if you are already near the bottom.
- `dash.ExtractRecentChatTurns` and a `Timestamp` on `LastResponseResult`; `flightdeck clip --last-response` behaves as before.
- Bumped the service worker cache to `flightdeck-shell-v5` so installed Home Screen apps update immediately.

## [v0.6.1] - 2026-12-10

### Added
- **iOS-grade PWA design polish (#99)**: native-feel layout, touch targets and styling for the iPhone PWA.
- **Push test endpoint (#100)**: `POST /api/v1/push/test` and a Settings "Send Test Push" button for verifying delivery.

### Fixed
- **PTY approval confirm and Funnel status parsing (#100)**: fixed PTY approval confirmation and the Tailscale Funnel status parser.
- **Notification taps never approve (#101)**: tapping a push notification only opens or focuses the PWA, switches to Inbox and highlights the approval card. Approving always needs an explicit tap on `Approve` (plus Face ID when enabled). Added regression tests.
- **Apple-compatible VAPID subject (#101)**: the subject now resolves from explicit flag/env/`.flightdeck.env`, then `mailto:<git user.email>` (real domain only), then `https://<tailscale host>`. `mailto:flightdeck@localhost` is used only as a last resort, with a startup warning, because APNs rejects it.
- **Header clutter (#101)**: moved the signed-in login out of the top bar into Settings so it no longer collides with the `Reconnecting` pill.
- **Chat persistence (#101)**: operator bubbles persist across reloads and refreshes, and stale chat fetches can no longer overwrite newer state.
- **Chat Markdown (#101)**: chat bubbles render headings, lists, code and tappable `http(s)` links through the safe DOM renderer.
- **Browse sizes (#101)**: document sizes show as `B`, `KB` or `MB`.
- Bumped the service worker cache to `flightdeck-shell-v4`.

## [v0.6.0] - 2026-12-10

### Added
- **Zero-Friction Onboarding & Self-Updater (`flightdeck up`, `flightdeck upgrade`)**:
  - `flightdeck up` auto-detects `agy` or `claude` and automatically installs hooks, CoS/PM rules, and the Rex Lua module on first run, enabling a 2-command Quickstart.
  - Pure-stdlib `flightdeck upgrade` (with `--check` support) downloads GitHub Release archives, verifies SHA-256 digests against `checksums.txt`, and atomically replaces the running binary.
- **Release Automation & One-Line Installer (`.goreleaser.yaml`, `site/install.sh`)**:
  - Added GoReleaser v2 multi-platform builds (`darwin`/`linux` × `amd64`/`arm64`) triggered on `v*` tags via `.github/workflows/release.yml`.
  - Added POSIX-compliant `site/install.sh` with OS/arch detection, SHA-256 checksum verification, and `~/.local/bin` installation.
- **6-Axis Critic Rubric & BYO Coding Standards (`flightdeck review --mode critic`)**:
  - Added structured 6-axis review rubric with `BLOCKING` vs `ADVISORY` findings and optional `.flightdeck/critic-rubric.md` / `FLIGHTDECK_CRITIC_RUBRIC` customisation.
- **Tailscale `DNSName` & `--base-path` (`flightdeck web`)**:
  - Added configurable `--base-path` / `FLIGHTDECK_WEB_BASE_PATH` (default `/flightdeck`) and Tailscale `DNSName` support for clean reverse-proxy and PWA routing.
- **AAA Landing Page (`site/`)**:
  - Added responsive product landing page with interactive policy preview, backend switcher, and 2-command Quickstart.

### Fixed
- **PWA Browse, Chat Selector & iPhone Polish (`internal/web/`)**:
  - Fixed Browse `501` error, added a unified Chat/Browse session selector, persisted outbound chat history, and refined iPhone PWA layout and touch interactions.

## [v0.5.1] - 2026-12-10

### Fixed
- **PM Retro Role-Adherence Scoping (`flightdeck fleet retro`)**:
  - Added `Session`, `Role`, and `StrictSession` filtering to `RetroOptions` (`retro.go`, `fleet_retro.go`) so `pm-spawned-workers` is only flagged when a swarm's coordinator transcript explicitly declares the PM session or `FLIGHTDECK_ROLE=pm`.
  - Eliminated false positives when a Pure PM session (`FD-PM-<project>`) shares a Master repository directory with a sibling `orchestrator` session (`FD-<project>`).

### Changed
- **Proactive PM Stewardship as Default (`pm.go`, `backend.go`, `hook.go`)**:
  - Made the 10–15 minute `schedule` check-in loop (`flightdeck fleet status` + `flightdeck fleet read --unread --mark-read`) and `flightdeck fleet send --direct` wake for stalled dispatches the default Pure PM operating loop whenever work is in flight, cancelling immediately once all dispatched work is complete (zero idle spam).
  - Tied wave progression cleanly to `--yolo` (`FLIGHTDECK_YOLO=1`): normal mode stays proactive on check-ins and wakes while asking before dispatching the next Milestone/wave, whereas `--yolo` auto-chains unblocked dependency waves within the approved roadmap (respecting explicitly parked issues/milestones).

## [v0.5.0] - 2026-12-10

### Added
- **PM-Led Cross-Project Retro (`flightdeck fleet retro`)**:
  - Unified retrospective across all project sessions (local and remote Rex hosts) with cross-project rollups for tool calls, errors, compactions, cache hit %, peak CTO context, and role-adherence flags (`[!edit]`, `[inherit]`).
  - Fleet Board communication telemetry aggregation (total messages, `[done]`, `[blocked]`/`[escalate]`, `[status]` updates, and unread state).
  - Executive Markdown/terminal table and `--json` output formats (`--project <X>`, `--last N`, `--json`, `--local-only`).
  - Pure PM rule integration (`pm.go`, `AGENTS.md`) for milestone-close cross-project retrospectives from `FD-PM-<project>`.
- **Structured Retro JSON (`flightdeck retro --json`)**:
  - Machine-readable `RetroReport` payload for local and remote retrospective aggregation.

## [v0.4.3] - 2026-12-10

### Fixed
- **Shared-Workdir PM/CoS Telemetry Isolation (`dash.ScanBrain`, `flightdeck fleet`)**:
  - Prevented conversations or swarms belonging to an explicit foreign `session:` (including workers/subagents without their own `SessionStart` header or swarms whose coordinator transcript fell outside the `Since` window) from matching another session via `workdir` fallback.
  - Enforced strict session and role scoping (`StrictSession` / `Role: "pm"`) in `ScanBrain`, `enrichLocalSession`, and `flightdeck dash` so Pure PM sessions (`FD-PM-<project>`) sharing a repository directory with an orchestrator (`FD-<project>`) never inherit sibling `cto` or builder worker counts, cleanly reporting `0` workers when no PM conversation is active yet.

## [v0.4.2] - 2026-12-10

### Added
- **In-Place Pane Reset (`flightdeck reset [block]`)**:
  - Extended `SessionMeta` (`$XDG_STATE_HOME/flightdeck/sessions/<session>.json`) with optional `yolo`, `cos_model`, `cto_model`, `worker_model`, and `merge_policy` fields (persisted by `flightdeck up` for both `orchestrator` and `pm` roles, with backwards-compatible defaults for older sessions).
  - Added `flightdeck reset [--session <S>] [orchestrator|agents|fleet|prs|tests]` (defaulting to `orchestrator`) to reconstruct the exact launch command and environment from `BuildSessionCreateRequest` / `BuildPMSessionCreateRequest` and cleanly replace only the target Rex pane in-place (`rex block ls` -> `rex run --split=left --ratio 50` -> `rex block close`).
  - Added Rex Lua Command Palette action `flightdeck_reset_orchestrator` (`FlightDeck: Reset Orchestrator Pane`) and leader shortcut `flightdeck/o` (`alt+cmd+d` then `o`) in `flightdeck.lua`.
- **Fleet Board Unread Badge (`flightdeck fleet dash`)**:
  - Added `UnreadMessages` (`unread_messages`) to `FleetSession`, populated non-destructively (`markRead = false`) during local fleet discovery, and rendered as a `<N> unread` indicator in `RenderFleetDash` within 80-column bounds.

## [v0.4.1] - 2026-12-10

### Added
- **Transcript-backed Last-Response Clipboard Extraction (`flightdeck clip --last-response`)**:
  - Added `dash.ExtractLastAssistantResponse` in `internal/dash/last_response.go` to locate the most recently active orchestrator (`chief`) conversation for the target `--session` / `--workdir` across both `agy` (preferring `transcript_full.jsonl` over `transcript.jsonl`) and `claude` JSONL transcripts, extracting the most recent non-empty assistant response as clean, unwrapped Markdown while skipping empty, thinking-only, and tool-only turns.
  - Added `flightdeck clip --last-response [--session <S>] [--workdir <DIR>] [--backend auto|agy|claude] [--stdout] [--view]` to copy the last orchestrator response directly to the system clipboard (or print to stdout / open in the snippet viewer).
  - Added Rex Lua Command Palette action `flightdeck_clip_last_response` (`FlightDeck: Copy Last Orchestrator Response`) and leader shortcut `flightdeck/l` (`alt+cmd+d` then `l`) in `flightdeck.lua`.

## [v0.4.0] - 2026-12-10 — Introducing FlightDeck PM

### Added
- **Hidden PM ↔ CoS Fleet Board (`$XDG_STATE_HOME/flightdeck/boards/<project>.jsonl`)**:
  - Append-only JSONL project board with per-session read cursors (`<project>.cursors/<session>.seq`) for non-intrusive, zero-clobber PM ↔ CoS coordination.
  - `flightdeck fleet post [--project <X>] [--to <session|@all>] <message...>`: Posts structured messages to the project's Fleet Board.
  - `flightdeck fleet read [--project <X>] [--since <N>] [--unread] [--mark-read] [--json]`: Reads board history or unread messages with optional cursor advancement and JSON output.
  - `flightdeck fleet board [--project <X>] [--drawer] [--close] [--limit N]`: Renders the project Fleet Board in the terminal or inside a full-width floating Rex drawer.
  - **Zero-clobber `flightdeck fleet send`**: Now posts to the Fleet Board by default instead of injecting keystrokes into an active prompt, with `--direct` retained as an escape hatch for direct `rex send` delivery.
  - **Hook-based unread delivery**: `SessionStart` and `PreInvocation` hooks inject unread Fleet Board messages for the active session via `systemMessage` without interrupting typed input.
  - **Rex Lua Fleet Board drawer (`flightdeck/b`)**: Added `flightdeck_fleet_board` Command Palette action and `alt+cmd+d` then `b` leader shortcut in `flightdeck.lua`.

### Changed
- **PM & CoS standing rules**: Updated Pure PM and member CoS rules (`pm.go`, `up.go`, `backend.go`, `AGENTS.md`) to use the Fleet Board as the primary coordination channel while preserving `[done]`, `[blocked]`/`[escalate]`, and periodic `[status]` reporting.
- **Comprehensive `README.md` technical reference**: Added detailed documentation for Pure PM Mode, the Hidden Fleet Board architecture, Master-repo GitHub Issues `roadmap` wave sequencing, `flightdeck clip`, and Rex Lua keybindings.
- **GitHub Pages site refresh**: Updated `site/index.html` for `v0.4.0` ("Introducing FlightDeck PM").

## [v0.3.0] - 2026-12-10

### Added
- **Unwrapped Command Snippet / Copy Drawer (`flightdeck clip`) (#37)**: Added `flightdeck clip` (`--set`, `--set -`, `--copy`, `--view`, `--drawer`, `--close`) with a full-width floating Rex layer (`[c]` copy via `pbcopy`/`wl-copy`/`xclip`/OSC 52, `[q]` close), Rex Lua leader binding `flightdeck/s` (`alt+cmd+d` then `s`) plus Command Palette action `flightdeck_clip_drawer`, and standing CoS/PM rules in `up.go`, `backend.go`, `pm.go`, and `AGENTS.md`.

### Fixed
- **Width-aware 1-line `fleet dash` & `prs` rendering (#38)**: Added dynamic column sizing and truncation in `RenderFleetDash` and `RenderPRBoardWithWidth` so headers, session rows, and `MERGED (Approved by CTO)` PR rows never wrap onto a second line at ~80 columns.
- **Greenfield Go repo test detection (#38)**: `flightdeck tests` now treats repositories with `go.mod` and zero `*.go` files (or `no packages to test`) cleanly as `NONE` instead of red `FAIL`.
- **Stale `[status]` cleanup (#38)**: `LatestStatus` now strips markdown code fences (```` ```yaml ```` / ```` ``` ````) and clears automatically when a newer `[done]` post supersedes `[status]`.
- **Repo-scoped `[!edit]` badge (#38)**: CoS `[!edit]` now only flags edits inside the session's repository workspace, ignoring `/tmp/`, `/var/folders/`, Antigravity brain, and `.claude` paths.

## [v0.2.2] - 2026-12-10

### Added
- **Mandatory CoS → PM Reporting Standing Rules**: Added **Project PM Reporting (`FLIGHTDECK_PROJECT`)** rules to `EnsureCosRules`, `EnsureClaudeCosRules`, and `AGENTS.md`, plus a project-aware `SessionStart` hook directive for `FLIGHTDECK_ROLE=orchestrator` when `FLIGHTDECK_PROJECT` is set, requiring member CoS sessions to report `[done]`, `[blocked]`/`[escalate]`, and periodic YAML `[status]` updates back to `FD-PM-$FLIGHTDECK_PROJECT` via `flightdeck fleet send`.

### Fixed
- **Pre-push worktree isolation & nested `flightdeck up` safety (#34)**: Isolated `.githooks/pre-push` from `GIT_*` worktree environment variables and prevented nested `flightdeck up` runs from inheriting parent session state.
- **Fleet offline-host footer & `rex hosts list --json` hardening (#35)**: Tidied the `flightdeck fleet dash` footer to render a clean `Offline (N): ...` summary and hardened `rex hosts list --json` parsing against unexpected output.

## [v0.2.1] - 2026-12-10

### Added
- **PM GitHub Issues Roadmap Pattern**: Updated Pure PM operating rules (`EnsurePMRules`, `EnsureClaudePMRules`) and the `FLIGHTDECK_ROLE=pm` `SessionStart` hook directive with a Master-repo GitHub Issues (`gh issue`) roadmap and backlog workflow using a minimal label set (`roadmap`, `P0`/`P1`/`P2`, `mod:<repo>`, `ready`/`dispatched`/`blocked`) and a `flightdeck fleet send` dispatch loop.

## [v0.2.0] - 2026-12-10

### Added
- **`--project <X>` tagging & session metadata**: Tag workspaces with `--project <X>`, `FLIGHTDECK_PROJECT`, or `.flightdeck.env` across `up`, `dash` (`--json`), `ls`, and `fleet`; attaches project, role, workdir, and host metadata to Rex sessions.
- **Cross-host fleet CLI (`flightdeck fleet`)**:
  - `flightdeck fleet status [--project <X>] [--json] [--local-only]`: Discovers and inspects active FlightDeck sessions across local and remote Rex hosts.
  - `flightdeck fleet dash [--project <X>] [--interval 5s] [--once] [--local-only]`: Live 1-row-per-session fleet dashboard.
  - `flightdeck fleet send [--project <X>] [--host <H>] <session> <message...>`: Delivers messages directly to a target session's `orchestrator` pane across local or remote hosts.
- **Pure PM Mode (`flightdeck up --pm --project <X>`)**: Launches a 3-pane `FD-PM-<project>` workspace (`orchestrator` with `FLIGHTDECK_ROLE=pm` and zero coding agents, `fleet` running `flightdeck fleet dash --project <X>`, and `prs` running `flightdeck prs --project <X>`) for both `agy` and `claude` backends.
- **Single-PM guardrail**: Prevents duplicate active PM sessions for the same `--project <X>` across local and remote Rex hosts, failing safe when remote hosts are unreachable unless `--force` is passed.
- **Project-aggregated PR board (`flightdeck prs --project <X>`)**: Aggregates open and recently merged pull requests across all repositories belonging to a tagged project.
- **Repo-tracked pre-push hook (`.githooks/pre-push`)**: Runs `go vet ./...` and `go test -race -count=1 ./...`, with a fast single-package `-race` probe (`./internal/rexosc`) on Linux `aarch64`/`arm64` that falls back to `go test -count=1 ./...` with a warning when `-race` is unsupported.

## [0.1.0] - 2026-12-10

### Added
- **Zero-dependency Go CLI (`flightdeck`)**: Single static binary providing `up`, `dash`, `prs`, `tests`, `review`, `hook`, `ls`, `install`, `doctor`, `retro`, and `version` (`--version`, `-v`).
- **4-pane Rex workspace (`flightdeck up`)**: Atomic `session.create` layout (`orchestrator`, `agents`, `prs`, `tests`) with `FD-<repo>` session naming and floating review layers (`flightdeck review`).
- **Dual-backend support (`--backend agy|claude`)**: Native Google Antigravity CLI (`/swarm`) and Claude Code Agent Teams (`--teammate-mode` + `CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1`) with local transcript scanning and zero unofficial API scraping.
- **3-tier responsive dashboard (`flightdeck dash`)**:
  - Adapts to `wide`, `medium`, and `compact` terminal widths with true per-turn context-window telemetry (`[ctx ...]` amber `>=150k`, red `>=250k`), cache hit rates, 10m activity sparkline, and inline role-adherence badges (`[!edit]`, `[inherit]`).
  - Session and working-directory scoping (`--session`, `--workdir`), `bg-cmd` (background command) state tracking, and `--once --json` structured snapshot output.
  - Structured 4-line Escalation Cards (`[escalate]` / `[approval]`) with a live `▲ APPROVAL NEEDED:` banner.
- **PR & test panes (`flightdeck prs`, `flightdeck tests`)**:
  - Clickable OSC 8 GitHub PR board with dynamic remote probing and 5-minute merged retention (`Approved by CTO` / `Approved by Owner`).
  - Greenfield-aware test runner with `.flightdeck.env` / script precedence, amber `TIMEOUT` state, and platform-aware default timeouts (`5m` on `arm64`, `3m` elsewhere).
- **Post-run telemetry & diagnostics (`flightdeck retro`, `flightdeck doctor`)**:
  - `retro` workspace scoping (`--cwd`, `--all`) and per-CTO telemetry breakdown alongside token/cache efficiency, errors, compactions, and role adherence.
- **YOLO mode (`--yolo` / `FLIGHTDECK_YOLO=1`)**: Fast auto-approved PRs and zero escalations while preserving the `CoS → CTO → Builders` hierarchy, isolated worktrees, and the destructive-git/secrets safety floor; surfaces a bold red `[YOLO]` header in `dash`, OSC 7577 resume trust, and a YOLO launcher in `flightdeck.lua`.
- **Native Rex & Blinkt! integrations**: Hierarchical OSC 7501 status, signed OSC 7577 Program Resume, optional `flightdeck.lua` Rex module (`install`), and optional localhost Blinkt! LED lease control.
- **Build & release version injection**: `Makefile` (`build`, `build-pi`) and `install.sh` inject `main.Version` via `-ldflags="-s -w -X main.Version=..."` with `dev` fallback.
- **CoS & CTO governance rules**: Periodic (`>=15m`) structured YAML `[status]` updates, lean CI with local `pre-push` hooks, and worktree merge hygiene (omitting `--delete-branch` on `workspace: "share"` PR merges).
