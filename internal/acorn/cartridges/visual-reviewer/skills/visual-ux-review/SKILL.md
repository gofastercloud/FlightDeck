---
name: visual-ux-review
description: Capture desktop (1440x900) and mobile (390x844) screenshots, run automated DOM/a11y/console/HTTP assertions, and report structured visual findings.
---

# Visual & UX Review Workflow

## 1. Run Deterministic Visual Check
Run the Layer-1 visual checker in the repository root:
- Static UI checks only (always works offline without Playwright):
  `bsq acorn check visual-reviewer .`
- Live preview URL (loopback only):
  `bsq acorn check visual-reviewer . --url http://127.0.0.1:$BSQ_PORT_HTTP`
- Managed preview command (uses `BSQ_PORT_HTTP` and reaps PGID automatically):
  `bsq acorn check visual-reviewer . --cmd "npm run preview -- --port $BSQ_PORT_HTTP"`

## 2. Inspect Captured Artifacts
When headless Playwright runs, screenshots are written to the output directory (`--out`, defaulting to `.bsq/visual-review`):
- `desktop-1440x900.png`
- `mobile-390x844.png`

Inspect both screenshots for:
- Layout hierarchy, typography balance, and above-the-fold clarity.
- Navigation alignment, wrapping, or header compression.
- Image/icon rendering and spacing consistency.

## 3. Automated Browser Assertions
The headless harness verifies on both `1440x900` and `390x844`:
- **Horizontal overflow** (`scrollWidth > clientWidth + 1`) -> `BLOCKING`
- **Nav wrapping / header compression** -> `BLOCKING`
- **Broken images** (`!complete || naturalWidth === 0`) -> `BLOCKING`
- **Console errors & uncaught `pageerror`** -> `BLOCKING`
- **HTTP 4xx/5xx network responses** -> `BLOCKING`
- **WCAG 2.2 AA contrast** (`< 4.5:1` normal / `< 3:1` large) -> `BLOCKING` (or `ADVISORY` when background is gradient/image/indeterminate)
- **Polish notes** (long prose lines, missing skip-link) -> `ADVISORY`

## 4. Reporting Findings
Report findings in structured `file/viewport:line: severity: [rule] message` format. Never ignore `BLOCKING` findings, and log `ADVISORY` notes in the verification receipt.
