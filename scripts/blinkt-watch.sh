#!/usr/bin/env bash
set -u

# Lightweight Blinkt! lease & effect watcher for a FlightDeck Rex session.
# Usage: blinkt-watch.sh <SESSION_ID> [SESSION_LABEL]
#
# While the Rex session exists, this script:
#   - Renews a base lease showing the active Remote Agent count (cyan bar).
#   - Triggers a green wipe-right effect when a Remote Agent pane is created.
#   - Triggers a red wipe-left effect when a Remote Agent pane is destroyed.
#   - Clears all FlightDeck leases for the session immediately when it ends.
#
# Exits silently if the Blinkt control API is unreachable at startup or if
# required tools (curl, jq, rex) are missing.

SESSION_ID="${1:-}"
SESSION_LABEL="${2:-${BUILDER_SESSION:-builder}}"
POLL_SECONDS="${BLINKT_POLL_SECONDS:-2}"
LEASE_TTL="${BLINKT_LEASE_TTL:-10}"

if [ -z "$SESSION_ID" ]; then
  printf 'Usage: %s <SESSION_ID> [SESSION_LABEL]\n' "$0" >&2
  exit 2
fi

for bin in curl jq rex; do
  if ! command -v "$bin" >/dev/null 2>&1; then
    exit 0
  fi
done

raw_addr="${BLINKT_ADDR:-127.0.0.1:8789}"
case "$raw_addr" in
  http://*|https://*) BLINKT_URL="${raw_addr%/}" ;;
  *)                  BLINKT_URL="http://${raw_addr%/}" ;;
esac

# Sanitise session label for safe URL path usage.
SAFE_LABEL="$(printf '%s' "$SESSION_LABEL" | tr -cd 'A-Za-z0-9._-')"
[ -z "$SAFE_LABEL" ] && SAFE_LABEL="builder"

BASE_SOURCE="flightdeck-${SAFE_LABEL}"
ORCH_SOURCE="flightdeck-${SAFE_LABEL}-orchestrator"

blinkt_reachable() {
  curl -sf --connect-timeout 0.3 --max-time 0.8 "${BLINKT_URL}/v1/state" >/dev/null 2>&1
}

blinkt_post() {
  local path="$1"
  local body="$2"
  curl -sf --connect-timeout 0.3 --max-time 1.0 \
    -X POST -H 'Content-Type: application/json' \
    -d "$body" "${BLINKT_URL}${path}" >/dev/null 2>&1 || true
}

blinkt_clear() {
  local source="$1"
  curl -sf --connect-timeout 0.3 --max-time 1.0 \
    -X DELETE "${BLINKT_URL}/v1/lease/${source}" >/dev/null 2>&1 || true
}

cleanup() {
  blinkt_clear "$ORCH_SOURCE"
  blinkt_clear "$BASE_SOURCE"
}

# Only take over the Blinkt if the service is actually running.
if ! blinkt_reachable; then
  exit 0
fi

trap 'cleanup; exit 0' EXIT INT TERM HUP

# Count remote agent blocks in the session (labels matching agents, agents-*, agent-*).
# Prints the integer count on stdout; returns non-zero if the session no longer exists.
count_agents() {
  local out
  if ! out="$(rex --autostart=false block ls -s "$SESSION_ID" --json 2>/dev/null)"; then
    return 1
  fi
  printf '%s' "$out" | jq -r '
    ((if type == "array" then . else (.blocks // []) end)
      | map(select((.label // "") | test("^agents?(-|$)")))
      | length)
  ' 2>/dev/null
}

renew_base_lease() {
  local agent_count="$1"
  local leds="$agent_count"
  if [ "$leds" -gt 8 ]; then
    leds=8
  fi
  local payload
  if [ "$leds" -gt 0 ]; then
    payload="$(jq -cn \
      --arg src "$BASE_SOURCE" \
      --argjson count "$leds" \
      --argjson ttl "$LEASE_TTL" \
      --arg label "agents:${agent_count}" \
      '{source:$src, mode:"bar", color:"cyan", background:"off", count:$count, priority:10, ttl_seconds:$ttl, label:$label}')"
  else
    payload="$(jq -cn \
      --arg src "$BASE_SOURCE" \
      --argjson ttl "$LEASE_TTL" \
      '{source:$src, mode:"solid", color:"#002030", priority:10, ttl_seconds:$ttl, label:"idle"}')"
  fi
  blinkt_post "/v1/lease" "$payload"
}

trigger_effect() {
  local mode="$1"
  local color="$2"
  local label="$3"
  local payload
  payload="$(jq -cn \
    --arg mode "$mode" \
    --arg color "$color" \
    --arg src "$BASE_SOURCE" \
    --arg label "$label" \
    '{mode:$mode, color:$color, duration_seconds:0.9, source:$src, label:$label}')"
  blinkt_post "/v1/effect" "$payload"
}

# Start at 0 so the initial remote agent pane triggers a green welcome wipe.
PREV_AGENTS=0
MISSES=0

while true; do
  if CURRENT_AGENTS="$(count_agents)" && [[ "$CURRENT_AGENTS" =~ ^[0-9]+$ ]]; then
    MISSES=0
    renew_base_lease "$CURRENT_AGENTS"

    if [ "$CURRENT_AGENTS" -gt "$PREV_AGENTS" ]; then
      trigger_effect "wipe-right" "green" "agent-created"
    elif [ "$CURRENT_AGENTS" -lt "$PREV_AGENTS" ]; then
      trigger_effect "wipe-left" "red" "agent-destroyed"
    fi
    PREV_AGENTS="$CURRENT_AGENTS"
  else
    MISSES=$((MISSES + 1))
    # Two consecutive misses confirm the session is gone (avoids transient hiccups).
    if [ "$MISSES" -ge 2 ]; then
      exit 0
    fi
  fi

  sleep "$POLL_SECONDS"
done
