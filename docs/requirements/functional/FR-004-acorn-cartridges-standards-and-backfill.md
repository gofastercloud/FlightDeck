---
id: FR-004
title: Embedded Acorn Cartridges, 4-Tier Monotonic Standards, and Declarative Backfill
status: proposed
date: 2026-12-11
owners:
  - cto
  - architect
tags:
  - acorn
  - standards
  - backfill
  - governance
links:
  - ADR-0004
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

# FR-004: Embedded Acorn Cartridges, 4-Tier Monotonic Standards, and Declarative Backfill

## Requirement Statement

BorderSquirrel MUST ship domain-specific workflow cartridges ("Acorns") embedded inside the `bsq` binary, resolve engineering standards across a 4-tier monotonic hierarchy, validate generated governance artefacts with the declarative 6-primitive Acorn verifier engine, and support declarative `bsq acorn backfill` workflows for retrofitting existing repositories.

## Functional Capabilities

1. **Embedded Acorn Cartridges (`internal/acorn/embed.go:1-18`, `internal/acorn/loader.go:31-70`):**
   - Built-in cartridges (`architect`, `devops`, `proof`, `qa-engineer`, `security`, `technical-writer`, `visual-reviewer`, `web-designer`, `press`, `studio`, with legacy aliases such as `software-architect`, `threat-model`, `web-agency`, `hostmaster`) are bundled via Go `embed.FS` and resolved in precedence order `org-pack → user → builtin`.
   - Each cartridge defines persona overlays (`cos`, `cto`, `builder`, `critic`), domain skills, a Critic rubric, grant defaults (`allowed_write_globs`, `locked_globs`), and Layer-1 verification rules/commands.
2. **4-Tier Monotonic Standards Resolution (`internal/standards/loader.go:13-70`):**
   - Standards layers load in strict precedence `org-pack → repo → user → builtin`, enforcing a `64 KiB` per-layer cap and canonical symlink containment so lower tiers cannot weaken higher-tier controls.
3. **Declarative 6-Primitive Verifier & Governance Backfill (`internal/acorn/verifier.go:42-117`, `internal/acorn/governance_check.go:15-58`, `internal/session/backfill.go:16-77`):**
   - `bsq acorn check <acorn> .` evaluates declarative `verify.rules` (`file_exists`, `regex_rule`, `frontmatter_schema`, `markdown_hygiene`, `json_schema`, `command_check`) and validates Mermaid diagrams, `file:line` codebase anchors, and canonical per-repo governance documents (`docs/requirements/functional/FR-*.md`, `docs/requirements/non-functional/NFR-*.md`, `docs/decisions/adr/ADR-*.md`, `docs/decisions/sdr/SDR-*.md`).
   - `bsq acorn backfill --acorn <name>` (compat alias `bsq backfill`) renders an agent-ready Markdown backfill specification (supporting `--dry-run`, `--json`, and live session dispatch) enforcing `source: backfill`, `inferred: true`, `status: proposed`, `confidence`, and verified `evidence` anchors.

## Acceptance Criteria

- Running `bsq acorn check architect .` exits with code 0 when all architecture diagrams, anchors, and governance frontmatter are valid, and reports deterministic `<file>:<line>:1: blocking:` diagnostics otherwise.
- Backfill drafts marked `accepted` or missing `evidence` anchors fail Layer-1 validation.
- Acorn and standards loading reject symlink escapes outside their canonical root directories.
