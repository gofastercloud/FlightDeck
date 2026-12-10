---
name: editorial-press
description: Author and verify sharded technical manuscripts and whitepapers using locked bible/style-sheet.md and bible/glossary.yaml with Vale, Typst, and Quarto workflows.
---

# Editorial Press Workflow

## Repository Layout
- `bible/style-sheet.md` — Locked voice, spelling, formatting, and citation conventions.
- `bible/glossary.yaml` — Locked canonical terminology and definitions.
- `.vale.ini` and `styles/*.yml` — Locked prose linting rules.
- `chapters/ch-XX.qmd` or `chapters/ch-XX.typ` — Sharded chapter files, one author per shard.
- `main.typ` / `_quarto.yml` — Top-level manuscript entrypoints.

## Authoring Rules
1. Read `bible/style-sheet.md` and `bible/glossary.yaml` before writing a single paragraph.
2. Edit only your assigned `chapters/ch-XX.{qmd,typ}` file; never modify locked bible or style configuration files.
3. Use canonical glossary terms verbatim and maintain consistent spelling throughout.
4. Cite concrete sources, benchmarks, or repository paths for every technical claim.
5. Keep cross-references (`@sec-...`, `@fig-...`, `<label>`) valid and scoped cleanly.

## Verification Commands
Run the applicable Layer 1 checks before opening a PR:
- **Prose lint**: `vale chapters`
- **Typst build**: `typst compile main.typ`
- **Quarto render**: `quarto render --execute`
