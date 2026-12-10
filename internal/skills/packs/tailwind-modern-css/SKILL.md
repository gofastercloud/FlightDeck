---
name: tailwind-modern-css
description: Tailwind CSS v3/v4, design tokens, accessible contrast, and modern CSS layout.
category: framework
---

# Tailwind & Modern CSS Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Architecture & Idioms
- Prefer semantic design tokens (`@theme` in Tailwind v4 or CSS custom properties) for colours, spacing, and typography rather than arbitrary one-off values.
- Use native CSS Grid, Flexbox, `gap`, container queries (`@container`), and `:has()` where appropriate before adding JS layout logic.
- Extract repeated multi-class patterns into components (not sprawling `@apply` sheets).

## Tooling & Testing
- Keep `prettier-plugin-tailwindcss` or Biome/Stylelint configured consistently; verify production CSS builds purge unused utilities cleanly.
- Check responsive breakpoints, `prefers-reduced-motion`, and `prefers-color-scheme` behaviour in browser tests.

## Pitfalls & Accessibility
- Never construct dynamic Tailwind class names via string concatenation (`bg-${color}-500`); static class names are required for scanning.
- Preserve visible `:focus-visible` outlines and WCAG AA colour contrast across light and dark themes.
- Avoid `!important` overrides unless isolating third-party widget styles.
