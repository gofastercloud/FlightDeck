---
name: studio-deck
description: Build and verify sharded executive slide decks and visual explainers with locked theme/*, strict slide density budgets (<=5 bullets, <=45 words), and BSQ_PORT_HTTP preview.
---

# Studio Deck Workflow

## Repository Layout
- `theme/*` — Locked typography, colour tokens, and slide CSS.
- `slides/NN-<section>.md` — Sharded Markdown slide decks separated by `---` horizontal rules.
- `charts/*.svg` — Standalone vector diagrams and data visualisations.
- `panels/level-N.js` — Interactive explainer panels.

## Slide Authoring Rules
1. **Pyramid Principle**: Lead every slide with an action title stating the conclusion, supported by MECE bullets.
2. **Strict Density Budget**: Keep every slide at `<=5` bullets and `<=45` visible words (HTML comments `<!-- ... -->`, fenced code blocks, and Markdown link URLs are excluded from the word count).
3. **Sharded Ownership**: Edit only your assigned `slides/NN-<section>.md`, `charts/*.svg`, or `panels/level-N.js` files; never touch `theme/*`.
4. **Visuals Over Prose**: Replace dense tables or paragraphs with crisp `charts/*.svg` visuals or split across multiple slides.

## Verification & Preview
- **Deterministic density gate (blocking)**: `bsq acorn check studio-density .`
- **Live preview**: Serve on `BSQ_PORT_HTTP` via `marp` or `slidev`.
- **Headless overflow check (advisory)**: `bsq acorn check studio-overflow .` (uses headless Chromium against `BSQ_PORT_HTTP` when both are available).
