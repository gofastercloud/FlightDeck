# Chapter 2: Mechanical Governance & Adversarial Verification

Prompt instructions alone do not stop a rushed agent from editing out-of-scope files, weakening an assertion to make a test pass, or merging a stale commit. BorderSquirrel replaces polite reminders with **mechanical enforcement** across tool calls, code review, merge queues, and crash recovery.

---

## 2.1 Host-Signed `WorktreeGrant` (`bsq grant`)

Every `Builder` and `CTO` operates under a host-signed `.flightdeck/worktree-grant.json` manifest managed by `bsq grant` (`init-key`, `issue`, `verify`, `show`):

- **In-process `PreToolUse` enforcement:** Before a file edit or command executes in `agy` or `claude`, the hook verifies the grant signature and evaluates role, task scope, and writable file globs (`allowed_write_globs`, `locked_globs`, `read_only_repo`).
- **Unconditional credential protection:** Sensitive credential paths and secret files remain unconditionally denied regardless of task brief.
- **Monotonic policy layering:** When an `Org Policy Pack` (`--org-pack`) or an `Acorn` cartridge (`--acorn`) is active, grant restrictions merge monotonically—local configurations can tighten boundaries, never weaken them.

---

## 2.2 Zero-Context Adversarial Critic & 6-Axis Rubric

An author agent should never be the sole judge of its own PR. Before a candidate PR enters the merge queue, `bsq review --mode critic` spawns an ephemeral, **zero-context Adversarial Critic** (`workspace: "inherit"`) that evaluates the diff cold against a structured **6-axis review rubric**:

1. **Contract & Correctness** (including **Anti-Falsification**: verifying the PR did not delete assertions, mock out real checks, or relax test conditions; Layer-1 revert checks can re-run tests against the base state to prove new tests actually fail without the fix).
2. **Security & Trust Boundaries** (input validation, secret handling, privilege boundaries).
3. **Failure Boundaries, Concurrency & Cleanup** (error propagation, race safety, resource and `PGID` cleanup).
4. **DRY & Minimum Surface** (no duplicated logic, no unnecessary flags or speculative abstractions).
5. **Maintainability & Readability** (shallow nesting, clear helpers, preserved docstrings).
6. **Repo Standards** (formatting, linting, commit hygiene, and optional team rules).

Findings are split into two severity tiers:

- **`BLOCKING`:** Fails the PR and bounces it back to the `Builder` with concrete remediation items.
- **`ADVISORY`:** Logged in the Critic receipt for future cleanup while allowing clean, verified work to merge without an extra bounce round.

Teams can drop a custom `.flightdeck/critic-rubric.md` into any repository—or set `BSQ_CRITIC_RUBRIC` / `FLIGHTDECK_CRITIC_RUBRIC` (capped at `16 KB`)—to inject domain-specific standards with zero Go code changes.

---

## 2.3 One-Command Landing & Bisecting `Merge Queue (mq)`

Once a `Builder` opens a PR (`gh pr create`), the `CTO` lands it using `bsq verify-and-land <PR#>` (or drives the queue directly via `bsq mq`):

```bash
bsq verify-and-land 142
bsq verify-and-land 142 --dry-run
```

`bsq verify-and-land` orchestrates the full landing lifecycle:

1. **Bounded Critic Bounce Loop:** Runs `bsq review --mode critic`, bounding automatic remediation bounces to `BSQ_VERIFY_LAND_MAX_BOUNCES` (default `3`).
2. **Serialised & Bisecting `Merge Queue (mq)`:** Enqueues verified candidates into `bsq mq` (`enqueue`, `status`, `run`, `eject`, `pause`, `resume`), which performs:
   - Zero-worktree `git merge-tree` conflict pre-checks against `main`.
   - Speculative batching with flaky-guarded binary bisect to isolate a broken PR without stalling healthy siblings.
   - `human-approval` partitioning under `FLIGHTDECK_MERGE_POLICY=human-approval`.
3. **CI-Green & CTO Approval Marker:** Verifies GitHub checks (`gh pr checks`), posts the `Approved by CTO` PR comment (so `bsq prs` distinguishes `Approved by CTO` from `Approved by Owner`), and emits `BSQ-*` Git commit trailers.
4. **TOCTOU-Safe Squash Landing:** Merges with `--squash --match-head-commit` to prevent time-of-check-to-time-of-use races, strictly omitting `--delete-branch` so `workspace: "share"` worktrees remain intact until `swarm kill` cleans them up.

Under `BSQ_YOLO=1` (`--yolo`), non-safety-floor Escalation Cards are suppressed and verified PRs land immediately, while preserving the `CoS → CTO → Builder` hierarchy, isolated worktrees, and the non-negotiable safety floor (never force-pushing, hard-resetting, or committing secrets).

---

## 2.4 Pluggable Linters (`bsq lint`) & Lean CI

To keep GitHub Actions fast and inexpensive, BorderSquirrel shifts heavy test and lint suites into local `.githooks/pre-push` hooks and Critic Layer-1 verification via `bsq lint`:

```bash
bsq lint [--workdir .] [--org-pack /path/to/pack] [--changed-only] [--skip-builtin] [--json]
```

- **Built-in pure-stdlib adapters:** Auto-detects Go (`go vet`, `gofmt`, `golangci-lint`, `staticcheck`), Python (`ruff`, `ty`/`pyright`), and JS/TS (`biome`/`eslint`, `tsc --noEmit`), skipping absent tools gracefully.
- **Declarative `.bsq/linters.json`:** Extends Layer-1 checks per repository and merges monotonically with `--org-pack`.

---

## 2.5 Crash-Durable `Run Ledger` (`bsq ledger`)

Long-running agentic workflows must survive terminal disconnects, OOM kills, and machine reboots without corrupting state:

- **CRC32-Verified Append-Only Log:** `.flightdeck/ledger.jsonl` records turn completions, usage attributions, `APPROVAL_RESOLVED` events, and queue transitions with automatic torn-tail repair.
- **Compaction & Sync:** `bsq ledger snapshot`, `compact`, `tail --since-seq`, and `replay` keep ledger size bounded while preserving full auditability.
- **Recovery Briefings:** Running `bsq reset` reconstructs the exact pane command from `SessionMeta` (`$XDG_STATE_HOME/bsq/sessions/<session>.json`) and injects a `<4k`-token Recovery Briefing capsule so the replacement agent resumes immediately.

Next: [Chapter 3: Mobile Approvals, Fleet Coordination & Unattended Runs](ch-03-mobile-fleet.md).
