# Continuity & Copy Critic Rubric (`press`)

Evaluate each manuscript PR cold against `bible/style-sheet.md` and `bible/glossary.yaml`. Classify every finding as `BLOCKING` or `ADVISORY`.

## BLOCKING (Fails PR)
1. **Terminology Drift & Locked Bible Violations**: Uses a term differently from `bible/glossary.yaml`, violates `bible/style-sheet.md` voice/spelling rules, or modifies locked files (`bible/*`, `.vale.ini`, `styles/*.yml`).
2. **Unsupported Claims & Missing Citations**: States performance numbers, architectural guarantees, or external facts without a concrete citation, benchmark reference, or verified source.
3. **Broken Cross-References & Structural Defects**: References non-existent chapter IDs, figures, tables, or bibliography keys, or introduces duplicate/out-of-order section numbering.
4. **Deterministic Build / Lint Failure**: Fails `vale chapters`, `typst compile main.typ`, or `quarto render --execute` (when the respective toolchain is installed and matching files changed).
5. **Scope Violation**: Modifies chapters or files outside the author's assigned shard.

## ADVISORY (Logged, Does Not Block Merge)
1. **Prose Tightness & Flow**: Minor opportunities to tighten wordy sentences, improve transitions between sections, or reduce passive voice.
2. **Formatting Polish**: Non-breaking whitespace, caption phrasing, or minor typographical refinements that do not affect build validity or meaning.
3. **Supplementary Examples**: Suggestions for an optional diagram or callout box in a future revision.
