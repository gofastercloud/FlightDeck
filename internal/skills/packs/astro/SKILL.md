---
name: astro
description: Astro zero-JS-by-default islands architecture, content collections, and SSR.
category: framework
---

# Astro Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Architecture & Idioms
- Keep pages and layouts as zero-JS `.astro` components by default; hydrate interactive UI islands selectively (`client:visible`, `client:idle`, `client:load`).
- Model Markdown/MDX/JSON content with typed Content Collections (`src/content/config.ts` and Zod schemas).
- Keep server endpoints (`src/pages/api/*.ts`) and middleware focused on request validation and explicit response headers.

## Tooling & Testing
- Run `astro check` for template and TypeScript diagnostics alongside `biome` or `eslint`.
- Verify static builds (`astro build`) and link/route integrity in CI or local `pre-push` hooks.

## Pitfalls & Security
- Avoid `set:html` on untrusted content and never expose `import.meta.env` secrets without the `PUBLIC_` distinction in mind.
- Minimise `client:load` islands on content-heavy pages to preserve fast first paint and low bundle size.
- Standardise image optimisation with `astro:assets` (`<Image />`) to prevent layout shifts.
