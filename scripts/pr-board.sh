#!/usr/bin/env bash
set -u

export FORCE_HYPERLINK=1
export CLICOLOR_FORCE=1
export GH_FORCE_TTY="100%"

REFRESH="${REFRESH_SECONDS:-30}"
ONCE=0

if [ "${1:-}" = "--once" ]; then
  ONCE=1
  shift
fi

REPOS=()
if [ "$#" -gt 0 ]; then
  REPOS=("$@")
elif [ -n "${AGY_REPOS:-}" ]; then
  read -r -a REPOS <<< "$AGY_REPOS"
elif command -v gh >/dev/null 2>&1; then
  DETECTED="$(gh repo view --json nameWithOwner -q .nameWithOwner 2>/dev/null || true)"
  if [ -n "$DETECTED" ]; then
    REPOS=("$DETECTED")
  fi
fi

TEMPLATE='{{range .}}{{tablerow (hyperlink .url (printf "#%v" .number)) (truncate 48 .title) (.headRefName | autocolor "cyan") (or .reviewDecision (printf "DRAFT:%v" .isDraft)) (timeago .updatedAt)}}{{end}}{{tablerender}}'

render_board() {
  if [ "$ONCE" -eq 0 ]; then
    printf '\033[H\033[2J'
  fi
  printf '\033[1;36mOPEN PULL REQUESTS (Cmd+Click #ID to review)\033[0m  •  %s\n' "$(date '+%H:%M:%S')"
  printf '──────────────────────────────────────────────────────────────────────────\n'

  if ! command -v gh >/dev/null 2>&1; then
    printf 'GitHub CLI (gh) is not installed. Install gh and run "gh auth login" to populate PRs.\n'
    return 0
  fi

  if [ "${#REPOS[@]}" -eq 0 ]; then
    printf 'No repo configured. Pass owner/repo args or export AGY_REPOS="owner/repo1 owner/repo2".\n'
    return 0
  fi

  for repo in "${REPOS[@]}"; do
    printf '\n\033[1m[%s]\033[0m\n' "$repo"
    OUT="$(gh pr list -R "$repo" --state open \
      --json number,title,url,headRefName,reviewDecision,isDraft,updatedAt \
      --template "$TEMPLATE" 2>&1)"
    if [ -z "$OUT" ]; then
      printf '  No open pull requests.\n'
    else
      printf '%s\n' "$OUT"
    fi
  done
}

while true; do
  render_board
  if [ "$ONCE" -eq 1 ]; then
    break
  fi
  sleep "$REFRESH"
done
