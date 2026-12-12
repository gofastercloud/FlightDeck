---
id: ADR-0004
title: Embedded Acorn Cartridges, 4-Tier Monotonic Standards, and Declarative Backfill
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - acorn
  - standards
  - governance
  - backfill
links:
  - FR-004
  - NFR-006
  - architecture/adrs/ADR-004-embedded-acorn-cartridges-and-tiered-standards.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/acorn/embed.go:1-18"
  - "internal/acorn/loader.go:31-70"
  - "internal/acorn/governance_check.go:15-58"
  - "internal/standards/loader.go:13-70"
  - "internal/session/backfill.go:16-77"
  - "PR #211"
  - "PR #214"
---

# ADR-0004: Embedded Acorn Cartridges, 4-Tier Monotonic Standards, and Declarative Backfill

## Context

Engineering teams use BorderSquirrel across diverse domains (software architecture, threat modelling, DevOps, technical publishing, web delivery) and frequently onboard existing repositories that lack canonical FR, NFR, ADR, and SDR governance records. Copying bespoke prompts and scripts into every repository causes drift and weakens organisational compliance controls.

## Decision

Bundle built-in domain cartridges ("Acorns") directly into the `bsq` binary via `embed.FS` (`internal/acorn/embed.go:1-18`, `internal/acorn/loader.go:31-70`), layer engineering standards monotonically across `org-pack → repo → user → builtin` (`internal/standards/loader.go:13-70`), enforce deterministic Layer-1 validation via the declarative 6-primitive Acorn verifier engine (`internal/acorn/verifier.go:42-117`) and canonical governance checks (`internal/acorn/governance_check.go:15-58`), and drive repository retrofits through `bsq acorn backfill` (compat alias `bsq backfill`, `internal/session/backfill.go:16-77`) enforcing `status: proposed` and verified codebase `evidence` anchors.

## Consequences

- **Positive:** Zero boilerplate files needed in target repos to activate specialist workflows; org-pack guardrails cannot be weakened by repo or user overrides; backfilled governance docs remain strictly per-repo (enforcing Per-Repo Sovereignty) and machine-verified for anchor accuracy.
- **Negative:** Built-in cartridge updates ship on the `bsq` binary release cadence unless overridden via `--org-pack` or user-level Acorn directories.

## Alternatives Considered

- **Per-repository vendored prompt templates:** Rejected because templates drift rapidly across multi-repo fleets and make org-wide security or rubric updates expensive.
- **Hard-coded Go generators per Acorn for backfill:** Rejected in favour of declarative `Manifest.Backfill` specifications interpreted by agents and verified deterministically by Layer-1 checkers.
