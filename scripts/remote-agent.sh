#!/usr/bin/env bash
set -euo pipefail

# Launches an agy --remote-agent worker pane with a subtle dark-crimson
# background tint (OSC 11) so it is visually distinct from the Orchestrator.
#
# Usage: remote-agent.sh [--project NAME] [--model MODEL] [extra agy args...]
# Env:
#   FLIGHTDECK_REMOTE_MODEL    Default model (default: gemini-4-hydrogen-medium)
#   FLIGHTDECK_REMOTE_PROJECT  Default remote project name/ID (optional)
#   FLIGHTDECK_WORKER_BG       Hex background tint (default: #241010, empty disables)

BG="${FLIGHTDECK_WORKER_BG-#241010}"
if [ -n "$BG" ] && [ -w /dev/tty ]; then
  printf '\033]11;%s\033\\' "$BG" > /dev/tty 2>/dev/null || true
fi

CMD=(agy --remote-agent)

HAS_MODEL=0
HAS_PROJECT=0
for arg in "$@"; do
  case "$arg" in
    --model|--model=*) HAS_MODEL=1 ;;
    --project|--project=*) HAS_PROJECT=1 ;;
  esac
done

if [ "$HAS_MODEL" -eq 0 ]; then
  CMD+=(--model "${FLIGHTDECK_REMOTE_MODEL:-gemini-4-hydrogen-medium}")
fi
if [ "$HAS_PROJECT" -eq 0 ] && [ -n "${FLIGHTDECK_REMOTE_PROJECT:-}" ]; then
  CMD+=(--project "$FLIGHTDECK_REMOTE_PROJECT")
fi

exec "${CMD[@]}" "$@"
