# Chapter 3: Mobile Approvals, Fleet Coordination & Unattended Runs

An agentic factory should not tether you to a desktop monitor. BorderSquirrel pairs local terminal workspaces with a tailnet-only mobile approval console, multi-repository fleet coordination, and low-power `hobby-pi` daemons that keep work moving safely while you step away.

---

## 3.1 The `Tailscale PWA` (`bsq web`)

`bsq web` runs a loopback-bound (`127.0.0.1:19501`) HTTP/SSE console mounted at `--base-path` / `BSQ_WEB_BASE_PATH` (default `/bsq`, with seamless `/flightdeck` compatibility so existing iOS Home Screen PWAs and passkeys continue working without re-enrolment).

```bash
bsq web init                       # Initialise VAPID keys and push store
bsq web serve --tailscale-serve    # Foreground server + tailscale serve --bg --set-path /bsq
bsq web status                     # Check health, Tailscale origin, and Funnel state
bsq web daemon --install           # Install launchd (macOS) or systemd --user (Linux)
```

Key security and UX guarantees:

- **Tailnet-only exposure:** Remote access travels exclusively over `tailscale serve`—never Tailscale Funnel (`bsq doctor` actively flags public Funnels on the web port).
- **Pure-stdlib Web Push & Explicit Sign-Off:** Uses Apple-compatible VAPID subjects (`mailto:<git user.email>` or `https://<tailscale host>`) to alert your phone. Tapping a push notification opens the Inbox and highlights the pending card; it **never** auto-approves—sign-off always requires an explicit tap on `Approve`.
- **Opt-in Biometric Step-Up (`--biometric off|approvals|destructive`):** Enforces Face ID / Touch ID WebAuthn verification before resolving approvals or destructive actions.
- **Dual-Channel Sync:** Resolves approvals cleanly across `Rex` OSC 7501 and `CTO` 4-line Escalation Cards with SSE reconnect re-sync and stale-card auto-dismissal.
- **Live Chat, Browse & Stats:** Inspect transcripts, browse repository files, and monitor `/api/stats` directly from iOS.

---

## 3.2 Multi-Repo `Fleet` & `Project Manager (PM)` (`bsq fleet`)

When a change spans multiple repositories, BorderSquirrel introduces a **Pure `Project Manager (PM)`** coordinator (`FD-PM-<project>`) backed by an append-only **Hidden Fleet Board**:

- **Pure PM Mode (`bsq up --pm --project <X>`):** Launches a 4-pane `FD-PM-<project>` workspace (`orchestrator`, `fleet`, and a 50/50 split of `prs | issues` via `bsq issues --project <X>`). The `PM` tracks dependencies in Master-repo GitHub Issues and coordinates across sessions—**zero repository edits and zero `/swarm` workers**. Single-PM uniqueness is enforced across local and remote `Rex` hosts (`--force` bypasses unreachable-host checks).
- **Multi-Tab Project Sessions & Promotion:** Running `bsq up --project <X>` on a `Rex` host where `FD-PM-<X>` is already live adds the repo's 4-pane workspace as a named `<repo>` tab inside `FD-PM-<X>` (pass `--standalone` for a separate `FD-<repo>` session). Existing standalone sessions can be promoted live with zero agent restarts via `bsq promote --project <X>`.
- **Hidden Fleet Board:** `PM ↔ CoS` messages flow through `$XDG_STATE_HOME/bsq/boards/<project>.jsonl` (falling back to `$XDG_STATE_HOME/flightdeck/boards/<project>.jsonl`) with per-session read cursors (`<session>.seq`). `bsq fleet send` posts to the board and auto-wakes `idle`/`waiting` sessions on `[dispatch]` unless `--no-wake` is passed (with `--direct` as a raw `rex send` escape hatch), while `SessionStart` and `PreInvocation` hooks inject unread messages cleanly.

---

## 3.3 Unattended `Watch` & `Orders` on `hobby-pi`

For always-on automation on a workstation or ARM64 `hobby-pi` node, `bsq watch` and `bsq orders` run headless ACP workers without requiring an interactive `Rex` session:

```bash
bsq watch --repos owner/repo --interval 2m --label bsq:ready --max-concurrent 2
bsq watch daemon install             # install launchd / systemd --user daemon
bsq orders list                      # inspect built-in and .bsq/orders.json schedules
bsq orders run --due                 # execute due recurring orders now
bsq orders daemon install            # install launchd / systemd --user orders timer
```

- **`bsq watch`:** Monitors GitHub `check_suite.failed`, PR review comments, and `bsq:ready` issues, dispatching headless ACP workers and `bsq verify-and-land`, and buzzing the `Tailscale PWA` only on green verified PRs or `K=3` escalations.
- **`bsq orders`:** Runs declarative recurring maintenance schedules—built-in `dep-vuln-sweep`, `retro-summary`, and `stale-worktree-reap`, plus custom `.bsq/orders.json` entries—persisted in the `Run Ledger`.
- **Native GitHub App Auth (with `gh` CLI Fallback):** Unattended daemons can use `0600`-verified `github-app.env` and `github-app.pem` in `~/.config/bsq/` (`BSQ_GH_APP_CONFIG_DIR` / `$XDG_CONFIG_HOME/bsq`) for 1-hour cached installation tokens, or fall back automatically to local `gh` CLI credentials when unconfigured.

---

## 3.4 Shared Team Defaults via `Org Policy Pack` (`--org-pack`)

Organisations running multiple repositories can centralise shared guardrails in a read-only `Org Policy Pack` directory (`--org-pack` / `BSQ_ORG_PACK_DIR`):

- `policy.json` — defines `forbidden_globs` and `required_checks`.
- `critic-rubric.md` — injects shared review standards into every `Adversarial Critic` run.
- `linters.json` — defines shared Layer-1 linter commands merged monotonically with `.bsq/linters.json`.
- `skills/<name>/SKILL.md` — symlinked cleanly into `.agents/skills/` and `.claude/skills/` for progressive disclosure without bloating root `AGENTS.md`.
- `acorns/<name>/` — custom organisation `Acorn` cartridges.

Because merging is strictly monotonic, individual repositories can tighten or extend an `Org Policy Pack`, never weaken it.

Next: [Chapter 4: Measuring Output & Velocity](ch-04-observability.md).
