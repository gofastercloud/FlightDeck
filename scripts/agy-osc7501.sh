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

printf '{}\n'
exit 0
