---
name: svelte-sveltekit
description: Svelte 5 runes, SvelteKit load/form actions, and SSR boundary safety.
category: framework
---

# Svelte & SvelteKit Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Architecture & Idioms
- Use Svelte 5 runes (`$state`, `$derived`, `$effect`, `$props`) cleanly; prefer `$derived` over `$effect` for computed values.
- Keep database queries, secrets, and auth checks in `+page.server.ts` / `+server.ts` (`$env/static/private`), never in universal `+page.ts` or client code.
- Use SvelteKit form actions (`+page.server.ts` `actions`) with progressive enhancement (`use:enhance`) for mutations.

## Tooling & Testing
- Run `svelte-check --tsconfig ./tsconfig.json` and `eslint` / `biome check`.
- Test load functions and actions directly with Vitest, and critical user flows with Playwright.

## Pitfalls & Security
- Never use `{@html ...}` on unsanitised user input.
- Avoid importing `$lib/server/*` modules into client-reachable files (SvelteKit enforces this at build time).
- Validate form `FormData` fields explicitly and return `fail(400, ...)` rather than throwing 500s on user input errors.
