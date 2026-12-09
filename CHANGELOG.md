# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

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
