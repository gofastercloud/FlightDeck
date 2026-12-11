---
name: modern-web-craft
description: Build bespoke, accessible, high-performance sites using modern HTML/CSS, WCAG 2.2 AA/AAA, humanised copy, and monotonic standards.
---

# Modern Web Craft

## Monotonic Coding & Publishing Standards
Standards resolve strictly as `org > repo > user > built-in`.
Initialise repository standards before authoring site code or copy:
- `bsq standards init --mode coding`
- `bsq standards init --mode publishing`
Never modify locked files (`design-system/**`, `styles/tokens.*`, `bible/**`).

## Bespoke Frontend Design (Zero AI-Slop)
- Reject generic SaaS templates (purple-gradient hero + 3 symmetrical cards + generic icons).
- Establish an intentional typographic hierarchy, purposeful whitespace, and cohesive colour tokens in `styles/tokens.*`.
- Design each section around real content hierarchy and user journeys rather than decorative filler.

## Modern Web Platform Standards
- **Semantic HTML**: Use `<header>`, `<nav>`, `<main>`, `<article>`, `<section>`, `<footer>`, native `<dialog>`, and `popover` before reaching for JS widgets.
- **Modern CSS**: Prefer `@layer`, CSS custom properties, `@container` queries, `:has()`, CSS Grid/Subgrid, `anchor-name` / CSS anchor positioning, and View Transitions (`@view-transition`) with `prefers-reduced-motion` guards.
- **Core Web Vitals (100/100 Targets)**:
  - **LCP <= 2.5s**: Inline critical CSS or keep stylesheets lean; set `fetchpriority="high"` on the hero image; avoid client-side render waterfalls.
  - **INP <= 200ms**: Ship minimal vanilla JS; defer non-critical scripts; avoid layout thrashing.
  - **CLS <= 0.1 (aim 0.0)**: Declare explicit `width` and `height` (or `aspect-ratio`) on all media and reserve space for dynamic slots.

## WCAG 2.2 AA/AAA Accessibility
- Declare `<html lang="...">`, unique non-empty `<title>`, and `<meta name="viewport" content="width=device-width, initial-scale=1">`.
- Maintain a single `<h1>` per page with strict heading order (`h1` -> `h2` -> `h3`, never skipping levels).
- Guarantee >= 4.5:1 body contrast (aim 7:1 AAA for long-form copy), visible `:focus-visible` outlines, logical tab order, and >= 24x24px (prefer 44x44px) interactive tap targets.
- Every `<button>` and `<a href>` must have clear accessible text or `aria-label`.

## Humanised Copywriting
- Write crisp, concrete, active-voice prose tailored to the brief and `bible/**`.
- Ban AI clichés ("delve", "leverage", "tapestry", "unlock", "game-changer", "seamless").

## Verification
Run `bsq acorn check web-designer .` (and `--url http://127.0.0.1:$BSQ_PORT_HTTP` when previewing) before opening a PR.
