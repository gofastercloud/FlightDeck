# Blind Visual & UX Critic Rubric (`visual-reviewer`)

Evaluate every UI/UX PR cold across desktop (`1440x900`) and mobile (`390x844`) viewports. Classify every finding strictly as `BLOCKING` or `ADVISORY`. This rubric focuses on visual presentation, layout integrity, accessibility, and browser health (distinct from functional API/E2E testing in `qa-engineer`).

## BLOCKING (Fails PR)
1. **Horizontal Overflow & Viewport Clipping**: Any horizontal scroll (`scrollWidth > clientWidth + 1`) or clipped primary content on desktop (`1440x900`) or mobile (`390x844`).
2. **Navigation Wrapping & Header Compression**: Navigation items wrapping unexpectedly onto multiple lines, overlapping header/nav controls, or zero-width/zero-height compressed header elements.
3. **Broken Media & Missing Assets**: Broken `<img>` elements (`!complete || naturalWidth === 0`), missing `alt` attributes on content images, or broken local relative asset references (`src`/`href`).
4. **Console & Network Errors**: Uncaught `pageerror` exceptions, console `error` messages, or HTTP 4xx/5xx failed network responses during page load.
5. **WCAG 2.2 Contrast & Focus Failures**: Visible text failing WCAG 2.2 AA contrast (`< 4.5:1` normal text, `< 3.0:1` large text) against an identifiable solid background, or missing `:focus-visible` / focus indicators when `outline: none` / `outline: 0` is applied without replacement.
6. **Missing Viewport Meta**: HTML documents lacking `<meta name="viewport" ...>` required for mobile responsiveness.

## ADVISORY (Logged, Does Not Block Merge)
1. **Indeterminate Gradient/Image Contrast**: Text rendered over gradients, background images, or translucent layers where automated contrast cannot be computed deterministically—flag for human visual check.
2. **Layout Polish & Hierarchy**: Excessive line lengths (`> 80ch` prose), minor spacing imbalances, or missing skip-to-content links.
3. **Playwright Unavailable**: When headless Playwright/Chromium is not installed in the local environment, static UI checks still run and browser checks are logged as skipped (`ADVISORY`).
