#!/usr/bin/env bash
set -u

EVENT="${1:-working}"
PAYLOAD="$(cat 2>/dev/null || true)"
STATE="working"

if [ "$EVENT" = "stop" ]; then
  REASON="$(printf '%s' "$PAYLOAD" | jq -r '.terminationReason // ""' 2>/dev/null || printf '')"
  ERR_MSG="$(printf '%s' "$PAYLOAD" | jq -r '.error // ""' 2>/dev/null || printf '')"

  if [ "$REASON" = "USER_CANCELED" ]; then
    STATE="idle"
  elif [ -n "$ERR_MSG" ]; then
    STATE="error"
  else
    case "$REASON" in
      ""|null|NO_TOOL_CALL|INJECTED_RESPONSE|TERMINAL_STEP_TYPE|model_stop)
        STATE="done"
        ;;
      *)
        STATE="error"
        ;;
    esac
  fi
fi

if [ -w /dev/tty ]; then
  printf '\033]7501;state=%s:app=agy\033\\' "$STATE" > /dev/tty 2>/dev/null || true
fi

# Mirror FlightDeck Orchestrator state onto the local Blinkt! service if present.
if [ "${FLIGHTDECK_ROLE:-}" = "orchestrator" ] && [ -n "${FLIGHTDECK_SESSION:-}" ] && command -v curl >/dev/null 2>&1; then
  raw_addr="${BLINKT_ADDR:-127.0.0.1:8789}"
  case "$raw_addr" in
    http://*|https://*) blinkt_url="${raw_addr%/}" ;;
    *)                  blinkt_url="http://${raw_addr%/}" ;;
  esac
  safe_session="$(printf '%s' "$FLIGHTDECK_SESSION" | tr -cd 'A-Za-z0-9._-')"
  [ -z "$safe_session" ] && safe_session="builder"
  orch_source="flightdeck-${safe_session}-orchestrator"

  case "$STATE" in
    working)
      body="$(jq -cn --arg src "$orch_source" \
        '{source:$src, mode:"pulse", color:"blue", period:2.0, priority:20, ttl_seconds:300, label:"working"}' 2>/dev/null || true)"
      if [ -n "$body" ]; then
        curl -sf --connect-timeout 0.2 --max-time 0.5 \
          -X POST -H 'Content-Type: application/json' \
          -d "$body" "${blinkt_url}/v1/lease" >/dev/null 2>&1 || true
      fi
      ;;
    done)
      body="$(jq -cn --arg src "$orch_source" \
        '{source:$src, mode:"flash", color:"red", period:0.6, priority:50, ttl_seconds:300, label:"needs-response"}' 2>/dev/null || true)"
      if [ -n "$body" ]; then
        curl -sf --connect-timeout 0.2 --max-time 0.5 \
          -X POST -H 'Content-Type: application/json' \
          -d "$body" "${blinkt_url}/v1/lease" >/dev/null 2>&1 || true
      fi
      ;;
    error)
      body="$(jq -cn --arg src "$orch_source" \
        '{source:$src, mode:"flash", color:"red", period:0.35, priority:60, ttl_seconds:300, label:"error"}' 2>/dev/null || true)"
      if [ -n "$body" ]; then
        curl -sf --connect-timeout 0.2 --max-time 0.5 \
          -X POST -H 'Content-Type: application/json' \
          -d "$body" "${blinkt_url}/v1/lease" >/dev/null 2>&1 || true
      fi
      ;;
    idle)
      curl -sf --connect-timeout 0.2 --max-time 0.5 \
        -X DELETE "${blinkt_url}/v1/lease/${orch_source}" >/dev/null 2>&1 || true
      ;;
  esac
fi

printf '{}\n'
exit 0
