---
name: madr-decision-records
description: Author MADR Architecture Decision Records under architecture/adrs/ADR-NNN-slug.md with mandatory sections and exact file:line codebase anchors.
---

# MADR Architecture Decision Records (`architecture/adrs/ADR-NNN-slug.md`)

Record significant architectural choices as numbered Markdown Architectural Decision Records under `architecture/adrs/ADR-NNN-slug.md` (e.g. `ADR-001-pure-go-stdlib-ledger.md`).

## Mandatory Sections (Enforced by `bsq acorn check software-architect`)
Every `ADR-*.md` file MUST contain non-empty bodies under these four headings:

```markdown
# ADR-001: <Short Decision Title>

- **Status:** Proposed | Accepted | Superseded
- **Date:** YYYY-MM-DD

## Context
Describe the architectural problem, constraints, NFRs, and relevant codebase state
(citing exact `file:line` anchors such as `internal/ledger/ledger.go:24`).

## Decision
State the chosen design clearly and concretely, including interfaces, boundaries, and invariants.

## Consequences
Document positive outcomes, operational costs, migration/compatibility impacts, and new failure modes.

## Alternatives Considered
List at least one concrete alternative, why it was rejected, and under what conditions it would be revisited.
```

## Quality Rules
- Keep each ADR focused on one decision.
- Never omit downsides in `Consequences` or straw-man `Alternatives Considered`.
- Ground existing-system claims in exact `file:line` anchors.
