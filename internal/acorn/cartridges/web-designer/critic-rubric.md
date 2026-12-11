# Design, Accessibility, Performance, Publishing & Copy Critic Rubric (`web-designer`)

Evaluate each PR cold against rendered preview output, Lighthouse/a11y reports, copy diffs, and monotonic coding + publishing standards (`org > repo > user > built-in`). Classify every finding as `BLOCKING` or `ADVISORY`.

## BLOCKING (Fails PR)
1. **Accessibility & WCAG 2.2 AA/AAA Failures**: Missing `<html lang>`, `<title>`, viewport meta, `<main>` landmark, or `alt` attributes; broken heading hierarchy (multiple `<h1>` or skipped levels); insufficient colour contrast; missing keyboard focus indicators or ARIA/label defects on interactive controls; undersized tap targets.
2. **Lighthouse & Core Web Vitals Regressions**: Scores below 100/100 targets on Performance, Accessibility, Best Practices, or SEO (when Lighthouse runs locally), or unmitigated LCP/INP/CLS regressions such as missing image dimensions or render-blocking assets.
3. **Generic AI-Slop Layouts & Visual Drift**: Cookie-cutter hero-three-card grids, unmotivated gradients, off-token colours/typography, or edits to locked `design-system/**`, `styles/tokens.*`, `bible/**`, `.bsq/publishing-standards.md`, or `.vale.ini` files.
4. **Broken Links, Frontmatter & Unoptimised Media**: Missing or malformed frontmatter (`title`, `date`) in `content/` or `posts/`, broken relative `href`/`src` or Markdown links, unoptimised multi-megabyte images, missing `srcset` on hero/content imagery, or missing `assets/IMAGE-BRIEFS.md` when image generation is unavailable.
5. **Monotonic Standards & Deterministic Check Failures**: Violates `org > repo > user > built-in` coding or publishing standards, or fails `bsq acorn check web-designer .`.
6. **Robotic or Cliché Prose**: Unedited AI-slop phrasing ("delve", "tapestry", "elevate your journey", "seamless synergy") or factual claims contradicting the brief.

## ADVISORY (Logged, Does Not Block Merge)
1. **Copy Tightening**: Minor rhythm, conciseness, or scannability improvements that do not affect brand voice or accuracy.
2. **Progressive Enhancement Polish**: Optional view-transition, popover, or container-query refinements where baseline behaviour already passes.
3. **Vale Style Suggestions**: Non-blocking Vale prose advisories when `vale` is installed locally.
