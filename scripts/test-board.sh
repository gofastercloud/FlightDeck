#!/usr/bin/env bash
set -u

# Auto-refreshing project test dashboard for the FlightDeck "tests" pane.
# Re-runs automatically when the repo fingerprint changes, or manually on 'r'.
#
# Usage: test-board.sh [--once] [WORKDIR]
# Env:
#   FLIGHTDECK_TEST_CMD   Explicit test command (skips auto-detection)
#   TEST_POLL_SECONDS     Fingerprint poll interval in seconds (default: 3)

ONCE=0
if [ "${1:-}" = "--once" ]; then
  ONCE=1
  shift
fi

WORKDIR="${1:-$PWD}"
POLL="${TEST_POLL_SECONDS:-3}"

if [ -d "$WORKDIR" ]; then
  cd "$WORKDIR" || exit 1
fi

detect_test_cmd() {
  if [ -n "${FLIGHTDECK_TEST_CMD:-}" ]; then
    printf '%s' "$FLIGHTDECK_TEST_CMD"
    return 0
  fi
  if [ -x "./scripts/test.sh" ]; then
    printf '%s' "./scripts/test.sh"
    return 0
  fi
  if [ -f "Makefile" ] && grep -Eq '^[[:space:]]*test[[:space:]]*:' Makefile 2>/dev/null; then
    printf '%s' "make test"
    return 0
  fi
  if [ -f "pyproject.toml" ] || [ -f "pytest.ini" ] || [ -f "conftest.py" ]; then
    if command -v uv >/dev/null 2>&1; then
      printf '%s' "uv run pytest"
    else
      printf '%s' "pytest"
    fi
    return 0
  fi
  if [ -f "go.mod" ]; then
    printf '%s' "go test ./..."
    return 0
  fi
  if [ -f "package.json" ] && command -v jq >/dev/null 2>&1; then
    if jq -e '.scripts.test // empty' package.json >/dev/null 2>&1; then
      printf '%s' "npm test"
      return 0
    fi
  fi
  return 1
}

repo_fingerprint() {
  if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    local head status mtimes
    head="$(git rev-parse HEAD 2>/dev/null || echo "no-head")"
    status="$(git status --porcelain 2>/dev/null || true)"
    mtimes=""
    if [ -n "$status" ]; then
      # Hash mtimes of modified/untracked files so edits to already-dirty files trigger a re-run.
      mtimes="$(printf '%s\n' "$status" | awk '{print $NF}' | while IFS= read -r f; do
        if [ -e "$f" ]; then
          stat -c '%Y:%s' "$f" 2>/dev/null || stat -f '%m:%z' "$f" 2>/dev/null || true
        fi
      done)"
    fi
    printf '%s|%s|%s' "$head" "$status" "$mtimes" | cksum
  else
    find . -maxdepth 3 -not -path '*/.*' -type f -exec stat -c '%n:%Y' {} + 2>/dev/null \
      || find . -maxdepth 3 -not -path '*/.*' -type f -exec stat -f '%N:%m' {} + 2>/dev/null \
      | cksum
  fi
}

format_ago() {
  local now="$1"
  local then="$2"
  local diff=$((now - then))
  if [ "$diff" -lt 5 ]; then
    printf 'just now'
  elif [ "$diff" -lt 60 ]; then
    printf '%ds ago' "$diff"
  elif [ "$diff" -lt 3600 ]; then
    printf '%dm ago' $((diff / 60))
  else
    printf '%dh%dm ago' $((diff / 3600)) $(((diff % 3600) / 60))
  fi
}

STATUS="IDLE"
LAST_RUN_EPOCH=0
LAST_RUN_CLOCK="--:--:--"
LAST_DURATION="0s"
LAST_OUTPUT=""
TEST_CMD=""

render_screen() {
  if [ "$ONCE" -eq 0 ]; then
    printf '\033[H\033[2J'
  fi

  local badge
  case "$STATUS" in
    PASS)    badge='\033[1;32m● PASS\033[0m' ;;
    FAIL)    badge='\033[1;31m● FAIL\033[0m' ;;
    RUNNING) badge='\033[1;33m◌ RUNNING…\033[0m' ;;
    NONE)    badge='\033[1;90m○ NO TEST RUNNER\033[0m' ;;
    *)       badge='\033[1;36m○ IDLE\033[0m' ;;
  esac

  local ago_str="never"
  if [ "$LAST_RUN_EPOCH" -gt 0 ]; then
    ago_str="$(format_ago "$(date +%s)" "$LAST_RUN_EPOCH")"
  fi

  printf '\033[1;36mTESTS\033[0m  %b  •  Last run: %s (%s)  •  %s\n' \
    "$badge" "$LAST_RUN_CLOCK" "$ago_str" "$LAST_DURATION"
  if [ -n "$TEST_CMD" ]; then
    printf '\033[90mcmd: %s  (press r to re-run)\033[0m\n' "$TEST_CMD"
  else
    printf '\033[90mSet FLIGHTDECK_TEST_CMD or add scripts/test.sh / Makefile / pytest / go.mod\033[0m\n'
  fi
  printf '──────────────────────────────────────────────────────────────────────────\n'

  if [ -n "$LAST_OUTPUT" ]; then
    printf '%s\n' "$LAST_OUTPUT" | tail -n 22
  elif [ "$STATUS" = "RUNNING" ]; then
    printf 'Running test suite...\n'
  elif [ "$STATUS" = "NONE" ]; then
    printf 'No test runner detected in %s\n' "$PWD"
  fi
}

run_tests() {
  TEST_CMD="$(detect_test_cmd || true)"
  if [ -z "$TEST_CMD" ]; then
    STATUS="NONE"
    LAST_OUTPUT=""
    render_screen
    return 0
  fi

  STATUS="RUNNING"
  render_screen

  local start_s end_s elapsed out rc
  start_s="$(date +%s)"
  set +e
  out="$(bash -lc "$TEST_CMD" 2>&1)"
  rc=$?
  set -e
  end_s="$(date +%s)"
  elapsed=$((end_s - start_s))

  LAST_RUN_EPOCH="$end_s"
  LAST_RUN_CLOCK="$(date '+%H:%M:%S')"
  LAST_DURATION="${elapsed}s"
  LAST_OUTPUT="$out"

  if [ "$rc" -eq 0 ]; then
    STATUS="PASS"
  else
    STATUS="FAIL"
  fi
  render_screen
}

LAST_FP="$(repo_fingerprint)"
run_tests

if [ "$ONCE" -eq 1 ]; then
  [ "$STATUS" = "FAIL" ] && exit 1
  exit 0
fi

LAST_RENDER_EPOCH="$(date +%s)"
while true; do
  KEY=""
  if read -r -s -n 1 -t "$POLL" KEY 2>/dev/null; then
    if [ "$KEY" = "r" ] || [ "$KEY" = "R" ]; then
      LAST_FP="$(repo_fingerprint)"
      run_tests
      LAST_RENDER_EPOCH="$(date +%s)"
      continue
    fi
  fi

  CURR_FP="$(repo_fingerprint)"
  if [ "$CURR_FP" != "$LAST_FP" ]; then
    LAST_FP="$CURR_FP"
    run_tests
    LAST_RENDER_EPOCH="$(date +%s)"
    continue
  fi

  # Refresh relative "Xm ago" timestamp every 15s without re-running tests.
  NOW_EPOCH="$(date +%s)"
  if [ $((NOW_EPOCH - LAST_RENDER_EPOCH)) -ge 15 ]; then
    render_screen
    LAST_RENDER_EPOCH="$NOW_EPOCH"
  fi
done
