#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REX_CONF_DIR="$HOME/.config/rex"
LOCAL_BIN_DIR="$HOME/.local/bin"
GEMINI_CONF_DIR="$HOME/.gemini/config"
HOOKS_FILE="$GEMINI_CONF_DIR/hooks.json"
HOOKS_FRAGMENT="$REPO_DIR/config/hooks.rex-osc7501.json"

for bin in jq rex; do
  if ! command -v "$bin" >/dev/null 2>&1; then
    printf 'Error: required binary "%s" not found in PATH.\n' "$bin" >&2
    exit 1
  fi
done

# Ensure repo scripts are executable
chmod +x \
  "$REPO_DIR/scripts/agy-osc7501.sh" \
  "$REPO_DIR/scripts/blinkt-watch.sh" \
  "$REPO_DIR/scripts/pr-board.sh" \
  "$REPO_DIR/scripts/remote-agent.sh" \
  "$REPO_DIR/scripts/test-board.sh" \
  "$REPO_DIR/scripts/test.sh" \
  "$REPO_DIR/bin/builder-up" \
  "$REPO_DIR/install.sh"

# 1. Symlink scripts and launcher from FlightDeck repo
mkdir -p "$REX_CONF_DIR" "$LOCAL_BIN_DIR" "$GEMINI_CONF_DIR/skills"
ln -sfn "$REPO_DIR/scripts/agy-osc7501.sh" "$REX_CONF_DIR/agy-osc7501.sh"
ln -sfn "$REPO_DIR/scripts/blinkt-watch.sh" "$REX_CONF_DIR/blinkt-watch.sh"
ln -sfn "$REPO_DIR/scripts/pr-board.sh" "$REX_CONF_DIR/pr-board.sh"
ln -sfn "$REPO_DIR/scripts/remote-agent.sh" "$REX_CONF_DIR/remote-agent.sh"
ln -sfn "$REPO_DIR/scripts/test-board.sh" "$REX_CONF_DIR/test-board.sh"
ln -sfn "$REPO_DIR/bin/builder-up" "$LOCAL_BIN_DIR/builder-up"

# 2. Non-destructively jq-merge rex-osc7501 into ~/.gemini/config/hooks.json
if [ -s "$HOOKS_FILE" ]; then
  if ! jq empty "$HOOKS_FILE" >/dev/null 2>&1; then
    printf 'Error: existing %s is not valid JSON; refusing to overwrite.\n' "$HOOKS_FILE" >&2
    exit 1
  fi
  TMP_HOOKS="$(mktemp "${HOOKS_FILE}.tmp.XXXXXX")"
  trap 'rm -f "$TMP_HOOKS"' EXIT
  jq -s '.[0] * .[1]' "$HOOKS_FILE" "$HOOKS_FRAGMENT" > "$TMP_HOOKS"
  mv "$TMP_HOOKS" "$HOOKS_FILE"
  trap - EXIT
else
  jq . "$HOOKS_FRAGMENT" > "$HOOKS_FILE"
fi

# 3. Bridge Rex Agent Skill into Antigravity global skill discovery
if [ ! -f "$HOME/.agents/skills/rex/SKILL.md" ]; then
  rex skill setup
fi
if [ -d "$HOME/.agents/skills/rex" ] && [ ! -e "$GEMINI_CONF_DIR/skills/rex" ]; then
  ln -s "$HOME/.agents/skills/rex" "$GEMINI_CONF_DIR/skills/rex"
fi

printf 'FlightDeck MVP installed:\n'
printf '  - %s -> %s\n' "$REX_CONF_DIR/agy-osc7501.sh" "$(readlink "$REX_CONF_DIR/agy-osc7501.sh")"
printf '  - %s -> %s\n' "$REX_CONF_DIR/blinkt-watch.sh" "$(readlink "$REX_CONF_DIR/blinkt-watch.sh")"
printf '  - %s -> %s\n' "$REX_CONF_DIR/pr-board.sh" "$(readlink "$REX_CONF_DIR/pr-board.sh")"
printf '  - %s -> %s\n' "$REX_CONF_DIR/remote-agent.sh" "$(readlink "$REX_CONF_DIR/remote-agent.sh")"
printf '  - %s -> %s\n' "$REX_CONF_DIR/test-board.sh" "$(readlink "$REX_CONF_DIR/test-board.sh")"
printf '  - %s -> %s\n' "$LOCAL_BIN_DIR/builder-up" "$(readlink "$LOCAL_BIN_DIR/builder-up")"
printf '  - %s (merged rex-osc7501)\n' "$HOOKS_FILE"
printf '  - %s/skills/rex\n' "$GEMINI_CONF_DIR"
