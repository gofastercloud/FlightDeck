# BorderSquirrel OSS Launch Whitepaper & Architecture Guide

> **Edition:** `v0.9.2` (Open-Source Local & Tailscale Edition)  
> **Editorial Governance:** [Style Sheet](../bible/style-sheet.md) · [Canonical Glossary](../bible/glossary.yaml)

**BorderSquirrel** (`bsq`) is a single, zero-dependency Go binary for running AI coding and document agents inside a persistent 4-pane [Rex](https://www.superlogical.com/rex/docs) workspace, with first-class support for Google Antigravity CLI (`agy`, default), Claude Code Agent Teams (`--backend claude`), and headless ACP (`--backend acp`).

This whitepaper explains the architecture, mechanical governance, fleet coordination, observability, and declarative **Acorn** cartridge engine that keep local, `hobby-pi`, and Tailscale OSS workflows fast, verifiable, and unrestricted.

---

## Table of Contents

| Chapter | Title | Core Topics |
| :--- | :--- | :--- |
| [Chapter 1](ch-01-vision.md) | **The Two-Tier Agentic Factory** | `CoS → CTO → Builder` hierarchy, Lean-CTO context discipline (`~3×` peak context reduction), isolated `workspace: "share"` worktrees, 4-pane `Rex` layout, and first-class local/Tailscale OSS design |
| [Chapter 2](ch-02-governance.md) | **Mechanical Governance & Adversarial Verification** | Host-signed `WorktreeGrant` `PreToolUse` enforcement, Zero-Context `Adversarial Critic` & 6-axis rubric, `bsq verify-and-land`, bisecting `Merge Queue (mq)` with `--match-head-commit`, crash-durable `Run Ledger`, port leases, and `bsq lint` |
| [Chapter 3](ch-03-mobile-fleet.md) | **Mobile Approvals, Fleet Coordination & Unattended Runs** | `Tailscale PWA` (`bsq web`) with Face ID / Touch ID and Web Push, `Project Manager (PM)` & Hidden Fleet Board (`bsq fleet`), `bsq watch` & scheduled OS timers on `hobby-pi`, GitHub App auth, and monotonic `Org Policy Pack` (`--org-pack`) defaults |
| [Chapter 4](ch-04-observability.md) | **Measuring Output & Velocity** | Live `bsq dash`, `bsq prs`, `bsq tests`, executive `bsq summary`, scoped `bsq stats`, `Tailscale PWA` Stats view (`/api/stats`), and `bsq retro` / `bsq fleet retro` |
| [Chapter 5](ch-05-acorns.md) | **Beyond Code with Acorns** | Declarative `--acorn` cartridge engine, 3-tier resolution, zero-pollution defaults, `--acorn threat-model`, `--acorn press`, `--acorn studio`, `bsq acorn check`, and 2-command quickstart |

---

## Reading Paths

- **Solo & `hobby-pi` Operators:** Start with [Chapter 1](ch-01-vision.md) and [Chapter 2](ch-02-governance.md) to understand the local workspace and safety boundaries, then jump to [Chapter 3](ch-03-mobile-fleet.md) for unattended `bsq watch`, scheduled OS timers, and `Tailscale PWA` approvals.
- **Multi-Repo Team Leads:** Read [Chapter 2](ch-02-governance.md) (`WorktreeGrant`, `Merge Queue (mq)`), [Chapter 3](ch-03-mobile-fleet.md) (`Project Manager (PM)` and `Org Policy Pack`), and [Chapter 4](ch-04-observability.md) (`bsq summary`, `bsq stats`, `bsq fleet retro`).
- **Non-Code & Document Factory Authors:** Read [Chapter 1](ch-01-vision.md) for the two-tier orchestration pattern and [Chapter 5](ch-05-acorns.md) for building and verifying `--acorn` cartridges.
