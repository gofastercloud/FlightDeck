# Chapter 1: The Two-Tier Agentic Factory

Single-window AI coding sessions fail predictably as tasks grow. When one agent plans architecture, edits twenty files, runs builds, and reviews its own diffs in a single context window, context saturation sets in: constraint adherence drops, earlier instructions are forgotten, and the human operator is blocked behind multi-minute tool loops.

**BorderSquirrel** (`bsq`) solves this by separating interactive intent from background execution inside a persistent 4-pane [Rex](https://www.superlogical.com/rex/docs) workspace. Rather than building a deep organisational tree of middle-management agents, `bsq` enforces a strict **two-tier hierarchy** backed by ephemeral verification and isolated git worktrees.

---

## 1.1 Why Two Tiers (`CoS → CTO → Builder`)

Adding intermediate layers—product-owner agents, architect-review agents, and QA-coordinator agents—multiplies inter-agent message overhead and burns context on coordination chatter. BorderSquirrel keeps orchestration to **two management tiers** plus ephemeral, zero-context verification (see [README.md](../README.md)):

1. **Chief of Staff (CoS) — Pane 1 (`orchestrator`):**
   - Runs on a fast interactive model (`--cos-model`, defaulting to `Gemini 4 Neon (Medium)` on `agy` or `sonnet` on `claude`).
   - Stays light, responsive, and continuously available to the human operator.
   - Translates rough ideas into crisp requirements, constraints, acceptance criteria, and deliberate exclusions.
   - **Hard boundary:** The `Chief of Staff (CoS)` never edits repository files, never runs long builds or test suites, and never performs deep codebase debugging.

2. **Lean CTO (`cto`) — Persistent `/swarm` Worker:**
   - Runs on a higher-reasoning model (`--cto-model`, defaulting to `gemini-4-neon-high` on `agy` or `opus` on `claude`).
   - Owns **technical architecture, Builder recruitment and briefing, and final merge approval**.
   - Reused across related tasks within an epic, and rotated cleanly (`swarm kill cto`, then spawning `cto-2`, `cto-3`, etc.) between unrelated epics or when `bsq dash` flags high per-turn context (`BSQ_CTO_WARN_CTX=150000`, `BSQ_CTO_ROTATE_CTX=200000`).

3. **Builders — Ephemeral `/swarm` Workers:**
   - Run on a fast worker model (`--worker-model`, defaulting to `gemini-4-hydrogen-medium` on `agy` or `sonnet` on `claude`), bounded by `BSQ_MAX_PARALLEL_BUILDERS` (default `2`).
   - **One Builder = one `workspace: "share"` git worktree = one focused PR** (`<~500` lines when feasible) on a dedicated feature branch.
   - Never merge their own PRs or push directly to `main`.

```text
Human Operator
      │
      ▼  (interactive intent, constraints, exclusions)
Chief of Staff (CoS)  [Pane 1: orchestrator — never edits code]
      │
      ▼  (verbatim brief, merge policy)
   Lean CTO           [persistent /swarm worker — architecture & merge ONLY]
      │
      ├──► Builder 1  [workspace: "share" worktree -> feature branch -> PR #A]
      └──► Builder 2  [workspace: "share" worktree -> feature branch -> PR #B]
             │
             ▼  (cold verification before merge)
     Adversarial Critic [workspace: "inherit" — 6-axis rubric + anti-falsification]
```

---

## 1.2 Lean-CTO Context Discipline

In earlier multi-agent setups, the `CTO` acted as a bottleneck because it read full `gh pr diff` outputs, checked out branches, and ran `go test` suites inside its own context window. A single large diff could exhaust the `CTO` context mid-epic.

BorderSquirrel's **Lean-CTO** pattern eliminates that failure mode:

- The `CTO` **never** reads full PR diffs, edits files, or executes test suites in its own context window, cutting peak `CTO` context by approximately `~3×` (documented in [README.md](../README.md)).
- Instead, the `CTO` delegates diff inspection, test execution, and anti-falsification checks to ephemeral, zero-context **Adversarial Critics** (`bsq review --mode critic`), receiving concise structured verdicts (`PASS`, `BOUNCE`, or `BLOCKING` findings).
- When `CoS` itself approaches `BSQ_COS_WARN_CTX` (default `180_000` tokens), `bsq hook` emits a bounded `<2k`-token handover capsule prompting `/compact` or an in-place `bsq reset orchestrator` so the operator never loses state.

---

## 1.3 Isolated `workspace: "share"` Worktrees

Parallel coding agents editing the same working directory corrupt each other's builds, git index, and test outputs. BorderSquirrel requires every `Builder` to run in an isolated `workspace: "share"` git worktree:

- Each `Builder` receives an explicit brief naming its owned files, interface signatures, exact verification command, and exclusions.
- Ephemeral port leases (`FLIGHTDECK_PORT_*` / `BSQ_PORT_*`) prevent parallel test harnesses or preview servers from colliding on localhost ports and are reaped cleanly by process group ID (`PGID`) on teardown.
- Finished `Builder` workers are terminated cleanly with `swarm kill`, removing temporary worktrees while preserving the feature branch and PR history on GitHub.

---

## 1.4 The 4-Pane Rex Workspace

Running `bsq up` inside any git repository provisions a persistent 4-pane `Rex` session named `FD-<repo>` (for example, `FD-FlightDeck`):

| Pane | Label | Geometry | Purpose |
| :--- | :--- | :--- | :--- |
| **1** | `orchestrator` | Left (`45%` width, full height) | Interactive `Chief of Staff (CoS)` (`agy` or `claude`) |
| **2** | `agents` | Top-Right (`55%` width, `50%` height) | Live 3-tier dashboard (`bsq dash`) showing `CoS → CTO → Builders`, sparklines, cache hit bar, quota burn (`agy`), and swarm board feed |
| **3** | `prs` | Middle-Right (`55%` width, `25%` height) | Clickable OSC 8 GitHub Pull Request board (`bsq prs`) with `r`-to-refresh |
| **4** | `tests` | Bottom-Right (`55%` width, `25%` height) | Greenfield-aware test runner (`bsq tests`) with `PASS`/`FAIL`/amber `TIMEOUT` status and `r`-to-re-run |

Native `Rex` integration via `bordersquirrel.lua` (with a backwards-compatible `flightdeck.lua` shim) adds OSC 7577 Program Resume, `BorderSquirrel:` Command Palette entries, floating review drawers (`bsq review`), an unwrapped snippet drawer (`bsq clip`), and `ctrl+alt+d` leader shortcuts.

---

## 1.5 Local, `hobby-pi`, and Tailscale OSS First-Class Design

BorderSquirrel is built around a non-negotiable OSS principle: **local, `hobby-pi`, and Tailscale workflows remain first-class, complete, and unrestricted.**

- **Zero external control-plane dependencies:** `bsq` is a single compiled Go binary (`darwin`/`linux`, `amd64`/`arm64`) storing state locally in `.bsq/` (with `.flightdeck/` fallback) and `$XDG_STATE_HOME/bsq/`.
- **Backend choice:** Target `agy` (default), Claude Code Agent Teams (`--backend claude`), or headless ACP (`--backend acp` with `--runtime headless`) for zero-Rex container or `hobby-pi` execution.
- **Configuration transparency:** Every setting resolves cleanly across 4 documented tiers—CLI flag → `BSQ_*` (with `FLIGHTDECK_*` fallback) → `.bsq.env` / `.flightdeck.env` → compiled default in `internal/flightdeck/config.go`.

Next: [Chapter 2: Mechanical Governance & Adversarial Verification](ch-02-governance.md).
