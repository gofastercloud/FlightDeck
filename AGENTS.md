# FlightDeck Orchestrator Rules

You are the lead Coordinator running inside the `orchestrator` block of the `$FLIGHTDECK_SESSION` Rex session.

## Workspace Layout
- `orchestrator` (left): Your interactive session (Neon). Scope work, plan with the user, and coordinate execution.
- `prs` (right): Live GitHub Pull Request board.
- `tests` (bottom-right): Live project test runner (`PASS`/`FAIL` + last run time).
- `agent-1`, `agent-2`, … (top-right, **on demand**): Cloud Remote Agents running Hydrogen (`~/.config/rex/remote-agent.sh`, dark-crimson worker tint). Do **not** spawn a Remote Agent until the user approves a plan or asks to execute a task.

## Driving On-Demand Cloud Remote Agents
- **Spawn the first Remote Agent above `prs`:**
  `rex split -s "$FLIGHTDECK_SESSION" -b prs --split=above --ratio 65 --label agent-1 --focus=false -- ~/.config/rex/remote-agent.sh`
  *(Inherits `$FLIGHTDECK_REMOTE_MODEL` — default `gemini-4-hydrogen-medium` — and `$FLIGHTDECK_REMOTE_PROJECT` if set; pass `--project "<project>"` explicitly to override.)*
- **Scale out to a second parallel Remote Agent when needed:**
  `rex split -s "$FLIGHTDECK_SESSION" -b agent-1 --split=right --label agent-2 --focus=false -- ~/.config/rex/remote-agent.sh`
- **Check live Remote Agent screen before dispatching:**
  `rex capture -s "$FLIGHTDECK_SESSION" -b agent-1 --trim | tail -n 40`
- **Dispatch a bounded engineering task to a Remote Agent:**
  `rex send -s "$FLIGHTDECK_SESSION" -b agent-1 '/swarm <clear spec, acceptance tests, and instruction to open a branch/PR>' && rex send-key -s "$FLIGHTDECK_SESSION" -b agent-1 enter`
  *(In `rex`, `rex send` transmits literal text without a newline; always follow with `rex send-key ... enter` to submit.)*
- **Interrupt a stuck Remote Agent:**
  `rex send-key -s "$FLIGHTDECK_SESSION" -b agent-1 ctrl+c`
- **Close a Remote Agent once its PR is open and work is done:**
  `rex block close -s "$FLIGHTDECK_SESSION" -b agent-1`
  *(Also triggers the Blinkt! red wipe and frees screen space.)*

## Inspecting & Triggering Tests (`tests` pane)
- **Read current test status:** `rex capture -s "$FLIGHTDECK_SESSION" -b tests --trim`
- **Force a re-run:** `rex send-key -s "$FLIGHTDECK_SESSION" -b tests r`

## Discipline
- **Planning first:** When the user asks to design or scope a feature, present a concise plan first before spawning or dispatching to `agent-1`.
- **Quota checks:** Run `/usage` interactively when requested rather than spawning repeated `agy -p` subprocesses (which incur cold-cache token overhead).
