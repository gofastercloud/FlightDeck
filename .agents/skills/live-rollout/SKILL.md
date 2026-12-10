---
name: live-rollout
description: Warn-first coordinated live rollout runbook for upgrading bsq across active local and remote (hobby-pi) Rex projects without disrupting in-flight agent sessions. Use when rolling out a new bsq release or verifying fleet version parity across live sessions.
---

# Live Rollout Runbook (`bsq`)

> **Warn-first invariant:** Never upgrade or restart binaries underneath active builders or mid-merge CTOs. Always enumerate, warn, and wait for a safe window before replacing `bsq`.

## 1. Enumerate Active Rex Projects & Fleet Sessions

Inspect all local and remote sessions before touching any binary:

```sh
rex ls
rex -S hobby-pi ls
bsq ls
bsq fleet status --verbose
```

Record:
- Active Pure PMs (`FD-PM-*`), CoS orchestrators (`FD-*`), and running builder counts.
- Any sessions currently mid-build, mid-PR, or holding dirty worktrees.

## 2. Warn First & Agree a Safe Rollout Window

Notify every active PM and CoS orchestrator of the upcoming `bsq` upgrade and agree an idle/safe window before proceeding.

Via Fleet Board (preferred for project-scoped PM/CoS sessions):

```sh
bsq fleet send --project <project> <session> "[status] Planned bsq upgrade to <version>; please pause new dispatches and reply when safe to roll out."
```

Via direct Rex pane input (when messaging an independent session outside a project fleet):

```sh
rex send -s <session> -b orchestrator "[status] Planned bsq upgrade to <version>; please confirm when builders are idle for a brief rollout."
rex send-key -s <session> -b orchestrator enter
```

Wait until active builders finish or reach a clean checkpoint before upgrading.

## 3. Upgrade `bsq` Cleanly on Local & Remote (`hobby-pi`) Hosts

Check for the target release first, then upgrade on the local macOS/Linux workstation and remote `hobby-pi` host:

```sh
# Local workstation
bsq upgrade --check
bsq upgrade

# Remote host (over SSH)
ssh hobby-pi 'bsq upgrade --check && bsq upgrade'
```

If installing from a tagged GitHub release tarball manually, place the new `bsq` binary in `PATH` and verify the `flightdeck -> bsq` compatibility symlink remains intact:

```sh
ls -l "$(command -v bsq)" "$(command -v flightdeck)"
```

If `flightdeck` is missing or not a symlink to `bsq`, restore it (`ln -sf bsq "$(dirname "$(command -v bsq)")/flightdeck"`).

## 4. Verify Health & Built-in Packs

Confirm binary parity, Rex connectivity, backend hooks, and built-in Acorn/skill baselines on both hosts:

```sh
bsq doctor
bsq doctor --remote hobby-pi
bsq acorn list
bsq summary --project <project>
```

Confirm:
- Local and `hobby-pi` `bsq` versions match.
- `bsq doctor` reports clean Rex, Git/GH, and backend hook checks on both hosts.
- `bsq acorn list` lists expected built-in cartridges cleanly.
- `bsq summary` resolves repository/project status without errors.

## 5. Coordinate Cross-Project Dogfood Tests & Report Back

Run non-destructive verification checks across active projects to confirm real-world parity before closing the rollout window:

- Verify `FD-homepage` with the `hostmaster` cartridge (`bsq acorn list` / `bsq summary --project homepage`).
- Verify `FD-PM-phasorlock` with the `threat-model` cartridge (`bsq summary --project phasorlock`).

Once verified, report completion back to every notified PM/CoS session so normal dispatch resumes:

```sh
bsq fleet send --project <project> <session> "[done] bsq upgraded to <version> on local + hobby-pi; doctor, acorn list, summary, and dogfood checks passed."
```

## Rollback & Safety Floor

- **Never force-kill in-flight builders** (`kill -9`, `rex kill`, or `bsq reset`) to rush an upgrade.
- **Immediate rollback:** If `bsq doctor`, `bsq doctor --remote hobby-pi`, or dogfood verification fails, re-install the previous release tag binary on the affected host(s), verify `flightdeck -> bsq` symlink parity, and re-run `bsq doctor` before resuming fleet dispatches.
