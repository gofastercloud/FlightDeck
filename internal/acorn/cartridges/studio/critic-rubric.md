# Pyramid Principle & Exec Narrative Critic Rubric (`studio`)

Evaluate each deck PR cold under Barbara Minto's Pyramid Principle. Classify every finding as `BLOCKING` or `ADVISORY`.

## BLOCKING (Fails PR)
1. **Density Budget Violation**: Any slide exceeds `5` bullets or `45` visible words (`bsq acorn check studio-density .` failure).
2. **Topic Titles Instead of Action Titles**: Slide headings state a category (e.g. "Q3 Metrics") instead of the executive conclusion (e.g. "Q3 conversion rose 18% after onboarding simplification").
3. **Non-MECE or Broken Logic**: Supporting bullets overlap, miss an obvious gap, or fail to prove the slide's governing conclusion.
4. **Locked Theme or Scope Violation**: Modifies `theme/*` or files outside the builder's assigned `slides/NN-<section>.md`, `charts/*.svg`, or `panels/level-N.js` shard.
5. **Broken Visual Asset or Severe Overflow**: Referenced `charts/*.svg` or `panels/level-N.js` is missing, malformed, or overflows the viewport on `BSQ_PORT_HTTP`.

## ADVISORY (Logged, Does Not Block Merge)
1. **Visual Hierarchy & Whitespace**: Minor alignment, spacing, or contrast improvements that sharpen scanability.
2. **Wording Economy**: Opportunities to trim filler words or convert passive phrasing into stronger active verbs.
3. **Speaker Notes**: Optional presenter cues in HTML comments (`<!-- ... -->`) to aid live delivery.
