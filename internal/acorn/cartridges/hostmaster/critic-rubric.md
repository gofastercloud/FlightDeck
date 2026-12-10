# Blind Editorial & Fact-Checker Critic Rubric (`hostmaster`)

Evaluate each publishing PR cold against the active monotonic publishing standards (`org > repo > user > built-in`). Classify every finding as `BLOCKING` or `ADVISORY`.

## BLOCKING (Fails PR)
1. **Factual Accuracy & Source Verification**: States facts, metrics, release notes, or quotes that contradict cited primary sources or lack a verifiable reference.
2. **Zero Fabricated Identifiers**: Invents or guesses URLs, publication dates, commit SHAs, issue numbers, or file paths.
3. **Monotonic Publishing Standards Violations**: Violates mandatory organisation, repository, or user publishing rules (voice, spelling, terminology, or structure) or modifies locked files (`.bsq/publishing-standards.md`, `bible/*`, `.vale.ini`).
4. **Frontmatter & Structural Defects**: Missing frontmatter, missing `title` or `date` in `content/` or `posts/`, invalid date format, broken relative links, empty headings, or multiple H1 headings.
5. **Deterministic Check Failure**: Fails `bsq acorn check hostmaster .` (or `vale` when configured as blocking).
6. **Write-Glob Scope Violation**: Modifies files outside `content/**`, `posts/**`, or `docs/**`.

## ADVISORY (Logged, Does Not Block Merge)
1. **Prose Naturalness & AI Clichés**: Repetitive phrasing, filler transitions, or robotic cadence that can be tightened for a more natural human voice.
2. **Draft Status**: Articles marked `draft: true` that are intentionally staged ahead of publication.
3. **Readability & Polish**: Minor headline, summary, or formatting refinements that do not affect accuracy or build validity.
