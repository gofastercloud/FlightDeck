# FlightDeck

A single, zero-dependency Go binary powering a persistent 4-pane **"Chief of Staff"** workspace for [Rex](https://www.superlogical.com/rex/docs) and the Google Antigravity CLI (`agy`).

## Workspace Layout

Sessions are named `FD-<repo>` by default (e.g. `FD-FlightDeck`), so multiple workspaces sit cleanly alongside other Rex sessions.

| Pane | Label | Geometry | Purpose |
| :--- | :--- | :--- | :--- |
| **Pane 1** | `orchestrator` | Left (45% width, full height) | Local `agy --model "Orchestrator (Neon)"` Chief of Staff guided by [AGENTS.md](AGENTS.md), launching native local `/swarm` Hydrogen workers. |
| **Pane 2** | `agents` | Top-Right (55% width, 50% height) | Live Go agent dashboard (`flightdeck dash`) showing Chief of Staff + `/swarm` workers, state badges, 10m activity sparkline, cache efficiency bar, and recent events. |
| **Pane 3** | `prs` | Middle-Right (55% width, 25% height) | Clickable OSC 8 GitHub Pull Request board (`flightdeck prs`) with open PR count and `r`-to-refresh. |
| **Pane 4** | `tests` | Bottom-Right (55% width, 25% height) | Auto-updating project test runner (`flightdeck tests`) showing `PASS`/`FAIL`, last run time, and `r`-to-re-run. |

## Key Features

- **Zero-Dependency Go Binary (`flightdeck`):** Single static executable (`up`, `dash`, `prs`, `tests`, `hook`, `ls`, `install`) — no `jq`, `curl`, or `python3` required at runtime.
- **Native Local `/swarm` Observability:** `flightdeck dash` reads local `~/.gemini/antigravity/brain/*/transcript.jsonl` logs to display live worker states, models, tool counts, tokens, cache hit rate, activity sparkline, and recent tool events.
- **Optional Blinkt! LED Lease Integration:** When `blinkt-status` is running on localhost (`127.0.0.1:8789`), FlightDeck automatically leases the LED strip while a session is active and hands it back to Blocky on exit:
  - Quiet dim base lease when idle; cyan LED bar showing active `/swarm` worker count
  - Pulsing blue while Chief of Staff is working (`PreInvocation`); flashing red when it needs your response (`Stop`) or hits an error
  - Green wipe-right when a worker starts; red wipe-left when a worker finishes
- **Passive OSC 7501 Hooks:** `flightdeck hook working|stop` emits Rex Program Status Protocol sequences to `/dev/tty` and updates Blinkt! Orchestrator state.
- **Supported Surfaces Only:** Invokes only the unmodified `agy` binary and official customisation surfaces (`~/.gemini/config/hooks.json`, `~/.gemini/config/skills/`, `AGENTS.md`).

## Prerequisites

- `rex` (Superlogical Rex CLI v1.0+)
- `agy` (`~/.local/bin/agy` v1.5+, authenticated interactively)
- `gh` (GitHub CLI, authenticated via `gh auth login`)
- `go` 1.24+ (for building from source; or cross-compile with `make build-pi` for Linux ARM64)

## Installation

```bash
cd FlightDeck
./install.sh
```

`./install.sh` builds `~/.local/bin/flightdeck` (or uses an existing binary if `go` is absent), registers the `rex-osc7501` hooks in `~/.gemini/config/hooks.json`, and bridges the Rex skill into `~/.gemini/config/skills/rex`.

## Usage

```bash
# Launch FD-<repo> for the current directory
flightdeck up

# Launch for a specific directory and GitHub repo(s)
flightdeck up ~/Code/utilities/FlightDeck gofastercloud/FlightDeck

# List active FlightDeck sessions
flightdeck ls

# Run individual panes standalone / smoke-test with --once
flightdeck dash --once
flightdeck prs --once gofastercloud/FlightDeck
flightdeck tests --once .
```

### Environment Variables

- `BUILDER_SESSION`: Override Rex session name (default: `FD-<repo>`)
- `FLIGHTDECK_WORKER_MODEL`: Default Hydrogen model for `/swarm` workers (default: `gemini-4-hydrogen-medium`)
- `FLIGHTDECK_TEST_CMD`: Override auto-detected test command in `flightdeck tests`
- `BLINKT_ADDR`: Blinkt control API address (default: `127.0.0.1:8789`)
- `AGY_REPOS`: Space-separated `owner/repo` list for `flightdeck prs`

## Licence

MIT — see [LICENSE](LICENSE).
