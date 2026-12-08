# FlightDeck

A lean, persistent 3-pane **"Builder View"** workspace for [Rex](https://www.superlogical.com/rex/docs) and the Google Antigravity CLI (`agy`).

## Workspace Layout

Sessions are named `FD-<repo>` by default (e.g. `FD-FlightDeck`), so multiple workspaces can sit cleanly alongside other Rex sessions.

| Pane | Label | Geometry | Purpose |
| :--- | :--- | :--- | :--- |
| **Pane 1** | `orchestrator` | Left (45% width, full height) | Local `agy --model "Orchestrator (Neon)"` coordinator guided by `AGENTS.md`. |
| **Pane 2** | `prs` | Top-Right (55% width, 50% height) | Auto-refreshing GitHub Pull Request dashboard (`pr-board.sh`) with clickable OSC 8 hyperlinks via `gh pr list`. |
| **Pane 3** | `tests` | Bottom-Right (55% width, 50% height) | Live project test dashboard (`test-board.sh`) showing `PASS`/`FAIL`, last run time, and duration; re-runs on repo changes or `r`. |
| **On-Demand** | `agent-1`, `agent-2`, … | Top-Right above `prs` | Cloud `agy --remote-agent` workers running Hydrogen (`remote-agent.sh`, subtle dark-crimson background tint), spawned by the Orchestrator only when work is dispatched and closed when done. |

## Key Features

- **Passive OSC 7501 Status Hooks:** Antigravity `PreInvocation` and `Stop` hooks invoke `agy-osc7501.sh` to emit Rex Program Status Protocol sequences (`working`, `done`, `idle` on `USER_CANCELED`, and `error` on errors or limits) to `/dev/tty`.
- **Non-Destructive Symlink Installation:** `./install.sh` symlinks the scripts and launcher into `~/.config/rex/` and `~/.local/bin/`, `jq`-merges the `rex-osc7501` hook group into `~/.gemini/config/hooks.json` without overwriting existing hooks, and bridges the Rex Agent Skill into `~/.gemini/config/skills/rex`.
- **Clickable PR Dashboard:** `pr-board.sh` exports `FORCE_HYPERLINK=1`, `CLICOLOR_FORCE=1`, and `GH_FORCE_TTY="100%"` so `gh pr list` renders full-width tables with OSC 8 clickable `#ID` links (`Cmd+Click` on macOS / tap on iOS).
- **Optional Blinkt! LED Lease Integration:** When `blinkt-status` is running on localhost (`127.0.0.1:8789`), FlightDeck automatically leases the LED strip while a session is active and hands it back to Blocky as soon as the session ends:
  - Cyan LED bar showing the number of active Remote Agent panes (base session lease, auto-renewed with a 10s TTL)
  - Pulsing blue while the Orchestrator is working (`PreInvocation`)
  - Flashing red when the Orchestrator finishes a turn and needs a response (`Stop`) or hits an error
  - Green wipe-right when a Remote Agent pane is created; red wipe-left when one is destroyed
- **Supported Surfaces Only:** Invokes only the unmodified `agy` binary (`agy`, `agy --remote-agent`) and official customization surfaces (`~/.gemini/config/hooks.json`, `~/.gemini/config/skills/`, `AGENTS.md`).

## Prerequisites

- `rex` (Superlogical Rex CLI v1.0+, with `rex server install` configured on headless Linux)
- `agy` (`~/.local/bin/agy` v1.5+, authenticated interactively)
- `gh` (GitHub CLI, authenticated via `gh auth login`)
- `jq`

## Installation

Clone the repository and run the installer from inside it:

```bash
cd FlightDeck
./install.sh
```

`./install.sh` is idempotent and sets up:
- `~/.config/rex/agy-osc7501.sh` → `scripts/agy-osc7501.sh`
- `~/.config/rex/blinkt-watch.sh` → `scripts/blinkt-watch.sh`
- `~/.config/rex/pr-board.sh` → `scripts/pr-board.sh`
- `~/.config/rex/remote-agent.sh` → `scripts/remote-agent.sh`
- `~/.config/rex/test-board.sh` → `scripts/test-board.sh`
- `~/.local/bin/builder-up` → `bin/builder-up`
- `~/.gemini/config/hooks.json` (merges `config/hooks.rex-osc7501.json`)
- `~/.gemini/config/skills/rex` → `~/.agents/skills/rex`

## Usage

```bash
builder-up [REMOTE_PROJECT_NAME] [LOCAL_WORKDIR] [OWNER/REPO...]
```

### Examples

Launch with your default remote project and the current directory:

```bash
builder-up
```

Launch with a specific remote project, workspace directory, and PR repositories:

```bash
builder-up my-remote-project ~/Code/my-repo owner/repo1 owner/repo2
```

Use your default remote project (`""`) while overriding the workspace directory:

```bash
builder-up "" ~/Code/utilities/FlightDeck
```

### Environment Variables & Flags

- `BUILDER_SESSION`: Override Rex session name (default: `FD-<repo>`)
- `FLIGHTDECK_REMOTE_MODEL`: Model for on-demand Remote Agent workers (default: `gemini-4-hydrogen-medium`)
- `FLIGHTDECK_TEST_CMD`: Override auto-detected test command in `test-board.sh`
- `BLINKT_ADDR`: Blinkt control API address (default: `127.0.0.1:8789`)
- `AGY_REPOS`: Space-separated `owner/repo` list for `pr-board.sh` when no CLI repo args are given (falls back to `gh repo view`)
- `REFRESH_SECONDS`: PR board polling interval in seconds (default: `30`)
- `pr-board.sh --once` / `test-board.sh --once`: Render once and exit (useful for smoke tests)

## Repository Structure

| Path | Description |
| :--- | :--- |
| [`bin/builder-up`](bin/builder-up) | Idempotent `FD-<repo>` Rex session launcher (`orchestrator`, `prs`, `tests`). |
| [`scripts/agy-osc7501.sh`](scripts/agy-osc7501.sh) | `PreInvocation` / `Stop` hook translating `agy` lifecycle events to OSC 7501 and optional Blinkt! leases. |
| [`scripts/blinkt-watch.sh`](scripts/blinkt-watch.sh) | Lightweight background watcher renewing the Blinkt! session lease and triggering agent create/destroy wipe effects. |
| [`scripts/pr-board.sh`](scripts/pr-board.sh) | Auto-refreshing `gh pr list` dashboard emitting OSC 8 hyperlinks. |
| [`scripts/test-board.sh`](scripts/test-board.sh) | Auto-updating project test status dashboard (`PASS`/`FAIL`, last run time, `r` to re-run). |
| [`scripts/remote-agent.sh`](scripts/remote-agent.sh) | On-demand Hydrogen `agy --remote-agent` launcher with subtle crimson background tint (OSC 11). |
| [`scripts/test.sh`](scripts/test.sh) | FlightDeck's own shell & mock-API test suite. |
| [`config/hooks.rex-osc7501.json`](config/hooks.rex-osc7501.json) | Antigravity hook fragment merged into `~/.gemini/config/hooks.json`. |
| [`install.sh`](install.sh) | Idempotent installer for symlinks, `hooks.json` merge, and Rex skill bridge. |
| [`AGENTS.md`](AGENTS.md) | Orchestrator rules for inspecting and driving the `agents` pane via `rex`. |

## License

MIT — see [LICENSE](LICENSE).
