# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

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
