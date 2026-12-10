# Chapter 4: Measuring Output & Velocity

Running parallel agents without observability hides rework, context bloat, and flaky checks behind raw commit counts. BorderSquirrel exposes real-time operational panes alongside structured CLI and `Tailscale PWA` telemetry so operators and `PM` sessions can measure delivery quality directly.

---

## 4.1 Live Workspace Panes (`bsq dash`, `bsq prs`, `bsq tests`)

Inside every `Rex` workspace, three dedicated panes provide continuous situational awareness without interrupting `Chief of Staff (CoS)`:

- **`bsq dash` (Pane 2, `agents`):** Renders the live 3-tier `CoS → CTO → Builders` hierarchy, working vs waiting counts, a 10-minute tool-activity sparkline, prompt cache hit bar, `agy` quota burn rate, swarm board feed, recent events, and optional Blinkt! LED status output (`bsq dash --once --json` for scripting).
- **`bsq prs` (Pane 3, `prs`):** Displays clickable OSC 8 GitHub Pull Requests with open PR counts, recent merges, and `Approved by CTO` vs `Approved by Owner` badges (`r` refreshes on demand).
- **`bsq tests` (Pane 4, `tests`):** Runs the repository's greenfield-aware test command (resolving `.bsq.env`, `.flightdeck.env`, or project scripts) and reports `PASS`, `FAIL`, or amber `TIMEOUT` (`5m` default on `linux/arm64`, `3m` elsewhere; `r` re-runs immediately).

---

## 4.2 Executive Briefs (`bsq summary`)

When returning to a repository or checking a multi-repo fleet, `bsq summary [N]` renders a concise **Shipped**, **In Flight**, and **Up Next** brief:

```bash
bsq summary                     # single-repo brief for current working directory
bsq summary 10 --project myproj # fleet-wide brief across all repos in project myproj
bsq summary --repo owner/repo --json
```

`bsq summary` distils recent merged PRs, active branches/workers, and open issues into a scannable status report without dumping raw git logs.

---

## 4.3 Scoped Engineering Telemetry (`bsq stats` & PWA Stats Tab)

Introduced in `v0.9.2`, `bsq stats` aggregates verifiable engineering metrics across four pillars:

1. **Delivery:** Merged PRs, lead time, and queue throughput.
2. **Critic Quality & Rework:** `Adversarial Critic` first-pass acceptance rate, bounce counts, and `BLOCKING` vs `ADVISORY` findings.
3. **Layer-1 Automated Code Quality:** `bsq lint` and cartridge Layer-1 check pass/fail rates.
4. **Tokens & Efficiency:** Per-role and per-model token usage, cache hit efficiency, and `Run Ledger` `UsageAttribution` rollups.

```bash
bsq stats --scope repo --since 7d
bsq stats --scope project --project myproj --since 30d --json
```

Supported scopes are `--scope repo|project|user|team` across `--since 24h|7d|30d|all`. The exact same telemetry powers the **Stats** tab (`/api/stats`) inside the `Tailscale PWA`, giving operators mobile visibility into fleet health.

---

## 4.4 Post-Run & Cross-Project Retrospectives (`bsq retro`, `bsq fleet retro`)

At the end of an epic or milestone, `bsq retro` (single session) and `bsq fleet retro` (multi-repo project across local and remote `Rex` hosts) audit both efficiency and governance adherence:

```bash
bsq retro --last 2
bsq fleet retro --project myproj --json
```

Retrospectives report:

- Tool call counts, error rates, and context compactions.
- Prompt cache hit percentage and peak `CTO` context size.
- Role-adherence signals (`[!edit]` if `CoS` or `PM` touched repo files, `[inherit]` for verifier isolation).
- `Adversarial Critic` pass rates and `Merge Queue (mq)` telemetry.
- Hidden Fleet Board communication totals (`[done]`, `[blocked]`, `[escalate]`, `[status]`, and unread counts).

Both `--json` and streaming `--jsonl` outputs are supported for downstream automation.

Next: [Chapter 5: Beyond Code with Acorns](ch-05-acorns.md).
