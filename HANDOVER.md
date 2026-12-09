# HANDOVER.md — Rex + Google Antigravity (`agy`) Builder MVP (Historical Spec)

> **Status:** Historical MVP handover specification. FlightDeck has since evolved into a single zero-dependency Go binary (`cmd/flightdeck`) with a 4-pane layout (`orchestrator | agents / prs / tests`), two-tier `CoS → CTO → Builders` native `/swarm` orchestration, a 3-tier responsive agent dashboard with quota burn rate and Blinkt! integration, and greenfield-aware `tests` and `prs` panes. See [README.md](README.md) and [AGENTS.md](AGENTS.md) for current architecture and usage.

## 1. Objective
Build a lean, persistent 3-pane "Builder View" development environment running on a **Rex Server** (macOS or 64-bit ARM64/x64 Linux over Tailscale SSH) paired with **Google Antigravity CLI (`agy`)** on a personal **Google AI Ultra** subscription:

1. **Pane 1 — `orchestrator` (Left, 45% width, full height):** Interactive local `agy --model "Orchestrator (Neon)"` session where the human scopes work (`/plan`, `/grill-me`) and delegates execution.
2. **Pane 2 — `agents` (Top-Right, 55% width, 70% height):** Live `agy --remote-agent` TUI running in Google's cloud sandbox (with ability for the Orchestrator to split additional `agent-<n>` cloud worker blocks alongside it on demand).
3. **Pane 3 — `prs` (Bottom-Right, 55% width, 30% height):** Auto-refreshing GitHub Pull Request dashboard rendering **OSC 8 clickable terminal hyperlinks** (`Cmd+Click` on macOS / tap on iOS) via `gh pr list`.

Out of scope for MVP: OTel collectors, background Lua watchdogs, automated GitHub Issue polling, and custom web UIs.

---

## 2. Hard Architectural & ToS Constraints
- **Google Antigravity Additional Terms (Section 6 Compliance):**
  - Invoke **only** the unmodified `agy` binary (`agy`, `agy --remote-agent`, `agy -p`).
  - Use **only** supported extension surfaces (`~/.gemini/config/hooks.json`, `~/.gemini/config/skills/`, `AGENTS.md`).
  - **Never** extract OAuth tokens from the OS keyring, hit internal Cloud Code quota endpoints directly, or wrap `agy` as a raw model-inference proxy.
- **Remote Agent Boundaries:**
  - `agy --remote-agent` runs an interactive TUI inside a Google-managed cloud VM. It does **not** support `--print` (`-p`), `!` local shell escapes, or locally installed MCP servers/skills (only repo skills committed under `.agents/skills/` or uploaded in Antigravity Customizations load remotely).
  - Therefore, the local `orchestrator` drives remote-agent panes strictly via Rex terminal I/O (`rex send`, `rex send-key`, `rex capture`).

---

## 3. Prerequisites Check
Before writing files, verify the following binaries exist on the host (`command -v <bin>`):
- `rex` (Superlogical Rex CLI; if on headless Linux, ensure `rex server install` has been run once as the current user)
- `agy` (`~/.local/bin/agy`, v1.5+ authenticated once interactively)
- `gh` (GitHub CLI, authenticated via `gh auth status`)
- `jq`

Bridge the Rex Agent Skill into Antigravity's global skill discovery directory:
```bash
rex skill setup
mkdir -p ~/.gemini/config/skills
if [ -d ~/.agents/skills/rex ] && [ ! -e ~/.gemini/config/skills/rex ]; then
  ln -s ~/.agents/skills/rex ~/.gemini/config/skills/rex
fi
```

---

## 4. Deliverables to Implement

### Deliverable A: Passive OSC 7501 Status Hook (`~/.config/rex/agy-osc7501.sh`)
Create an executable script (`chmod +x`) that translates `agy` lifecycle events into Rex's **Program Status Protocol (`OSC 7501`)** so Rex tabs show live `working`, `done`, or `failed` indicators without polling.

- Must read JSON payload from `stdin`.
- When called with `working` (`PreInvocation`), emit `ESC ] 7501 ; state=working:app=agy ESC \` to `/dev/tty` (if writable).
- When called with `stop` (`Stop`), inspect `.terminationReason` from `stdin` JSON: if `"model_stop"` (or empty), emit `state=done:app=agy`; otherwise emit `state=failed:app=agy`.
- **CRITICAL:** Always print `{}` to `stdout` and exit `0` so `agy`'s protobuf hook unmarshaler never fails or blocks execution.

```bash
#!/usr/bin/env bash
set -u

EVENT="${1:-working}"
PAYLOAD="$(cat 2>/dev/null || true)"
STATE="working"

if [ "$EVENT" = "stop" ]; then
  REASON="$(printf '%s' "$PAYLOAD" | jq -r '.terminationReason // "model_stop"' 2>/dev/null || printf 'model_stop')"
  if [ "$REASON" = "model_stop" ] || [ "$REASON" = "null" ] || [ -z "$REASON" ]; then
    STATE="done"
  else
    STATE="failed"
  fi
fi

if [ -w /dev/tty ]; then
  printf '\033]7501;state=%s:app=agy\033\\' "$STATE" > /dev/tty 2>/dev/null || true
fi

printf '{}\n'
```

### Deliverable B: Global Hook Registration (`~/.gemini/config/hooks.json`)
Create or non-destructively merge (using `jq`) the `rex-osc7501` hook group into `~/.gemini/config/hooks.json` (do **not** place hooks in `~/.gemini/antigravity-cli/settings.json`, where `agy` ignores them, and do **not** add `PreToolUse` hooks for telemetry):

```json
{
  "rex-osc7501": {
    "PreInvocation": [
      {
        "type": "command",
        "command": "~/.config/rex/agy-osc7501.sh working",
        "timeout": 5
      }
    ],
    "Stop": [
      {
        "type": "command",
        "command": "~/.config/rex/agy-osc7501.sh stop",
        "timeout": 5
      }
    ]
  }
}
```

### Deliverable C: Clickable OSC 8 Pull Request Board (`~/.config/rex/pr-board.sh`)
Create an executable script (`chmod +x`) for Pane 3 (`prs`).
- Accept space-separated `owner/repo` arguments, falling back to `AGY_REPOS` env var, or auto-detecting the current directory's GitHub repo via `gh repo view --json nameWithOwner -q .nameWithOwner`.
- Export `FORCE_HYPERLINK=1` and `CLICOLOR_FORCE=1` so `gh`'s Go template `hyperlink` helper always emits clickable OSC 8 links inside Rex.
- Loop every `REFRESH_SECONDS` (default `30`), clearing the screen cleanly and listing open PRs with clickable `#number title`, branch name, draft/review status, and relative update time.

```bash
#!/usr/bin/env bash
set -u

export FORCE_HYPERLINK=1
REFRESH="${REFRESH_SECONDS:-30}"

if [ "$#" -gt 0 ]; then
  REPOS=("$@")
elif [ -n "${AGY_REPOS:-}" ]; then
  read -r -a REPOS <<< "$AGY_REPOS"
else
  DETECTED="$(gh repo view --json nameWithOwner -q .nameWithOwner 2>/dev/null || true)"
  REPOS=(${DETECTED:+"$DETECTED"})
fi

TEMPLATE='{{range .}}{{tablerow (hyperlink .url (printf "#%v" .number)) (truncate 48 .title) (.headRefName | autocolor "cyan") (or .reviewDecision (printf "DRAFT:%v" .isDraft)) (timeago .updatedAt)}}{{end}}{{tablerender}}'

while true; do
  printf '\033[H\033[2J'
  printf '\033[1;36mOPEN PULL REQUESTS (Cmd+Click #ID to review)\033[0m  •  %s\n' "$(date '+%H:%M:%S')"
  printf '──────────────────────────────────────────────────────────────────────────\n'

  if [ "${#REPOS[@]}" -eq 0 ]; then
    printf 'No repo configured. Pass owner/repo args or export AGY_REPOS="owner/repo1 owner/repo2".\n'
  else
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
  fi

  sleep "$REFRESH"
done
```

### Deliverable D: 3-Pane Session Launcher (`~/.local/bin/builder-up`)
Create an executable launcher (`chmod +x ~/.local/bin/builder-up`) that idempotently creates (or warns if already running) the `builder` Rex session with stable block labels (`orchestrator`, `agents`, `prs`).

Usage: `builder-up [REMOTE_PROJECT_NAME] [LOCAL_WORKDIR] [OWNER/REPO...]`

Key Rex CLI mechanics to respect:
- `rex new <session>` does not accept `--label` for its initial block, whereas `rex split --json` returns `.anchor_block_id` and `.block_ids[0]`. Use `.anchor_block_id` from the first split with `rex block rename -s "$SESSION" "$ANCHOR_ID" orchestrator` so all three panes have deterministic labels.
- Pass `--focus=false` on splits so keyboard focus stays in `orchestrator`.

```bash
#!/usr/bin/env bash
set -euo pipefail

SESSION="${BUILDER_SESSION:-builder}"
REMOTE_PROJECT="${1:-}"
WORKDIR="${2:-$PWD}"
shift $(( $# >= 2 ? 2 : $# ))

if rex ls --json | jq -e --arg s "$SESSION" '.[]? // .sessions[]? | select(.label == $s)' >/dev/null 2>&1; then
  printf 'Rex session "%s" already exists. Attach to it in Rex or kill it first with: rex kill %s\n' "$SESSION" "$SESSION"
  exit 0
fi

# 1. Left Pane (45%): Local Orchestrator (Neon + Hydrogen)
rex new "$SESSION" --window "builder" --cwd "$WORKDIR" \
  -- agy --model "Orchestrator (Neon)"

# 2. Top-Right Pane (55% width): Cloud Remote Agent TUI
REMOTE_CMD=(agy --remote-agent)
if [ -n "$REMOTE_PROJECT" ]; then
  REMOTE_CMD+=(--project "$REMOTE_PROJECT")
fi

SPLIT_JSON="$(rex split -s "$SESSION" --split=right --ratio 55 \
  --label agents --cwd "$WORKDIR" --focus=false --json \
  -- "${REMOTE_CMD[@]}")"

ANCHOR_ID="$(printf '%s' "$SPLIT_JSON" | jq -r '.anchor_block_id')"
rex block rename -s "$SESSION" "$ANCHOR_ID" orchestrator

# 3. Bottom-Right Pane (30% of right column): Clickable PR Board
rex split -s "$SESSION" -b agents --split=below --ratio 30 \
  --label prs --cwd "$WORKDIR" --focus=false \
  -- ~/.config/rex/pr-board.sh "$@"

printf 'Session "%s" ready: [orchestrator | agents / prs]\n' "$SESSION"
```

### Deliverable E: Orchestrator Playbook (`AGENTS.md` in Workspace Root)
Create (or append to) `AGENTS.md` in the local coordinator workspace so the `Orchestrator (Neon)` session knows how to operate the adjacent cloud-agent pane(s) without human micromanagement:

```markdown
# Builder View Orchestrator Rules

You are the lead Coordinator running inside the `orchestrator` block of the `builder` Rex session.

## Driving Cloud Remote Agents (`agents` pane)
- **Check live Remote Agent screen before dispatching:**
  `rex capture -s builder -b agents --trim | tail -n 40`
- **Dispatch a bounded engineering task to the Remote Agent:**
  `rex send -s builder -b agents --submit "/swarm <clear spec, acceptance tests, and instruction to open a branch/PR>"`
  *(If `--submit` does not trigger execution in the target TUI state, follow with `rex send-key -s builder -b agents enter`.)*
- **Scale out to a second parallel Remote Agent when needed:**
  `rex split -s builder -b agents --split=right --label agents-2 --focus=false -- agy --remote-agent --project "<project>"`
- **Interrupt a stuck Remote Agent:**
  `rex send-key -s builder -b agents ctrl+c`
- **Planning discipline:** When the user asks to design or scope a feature, present a concise plan first before sending execution prompts to `agents`.
- **Quota checks:** Run `/usage` interactively when requested rather than spawning repeated `agy -p` subprocesses (which incur cold-cache token overhead).
```

---

## 5. Verification Steps (Definition of Done)
1. Run `bash -n ~/.config/rex/agy-osc7501.sh ~/.config/rex/pr-board.sh ~/.local/bin/builder-up` to verify zero shell syntax errors.
2. Pipe sample JSON into `~/.config/rex/agy-osc7501.sh`:
   - `echo '{"terminationReason":"model_stop"}' | ~/.config/rex/agy-osc7501.sh stop` must output exact `{}` and exit `0`.
3. Validate `~/.gemini/config/hooks.json` with `jq empty ~/.gemini/config/hooks.json`.
4. Confirm `~/.gemini/config/skills/rex/SKILL.md` resolves cleanly.
5. Do a dry-run test of `~/.config/rex/pr-board.sh` (verify `gh pr list` renders rows without template errors) and print final launch instructions for `builder-up`.
