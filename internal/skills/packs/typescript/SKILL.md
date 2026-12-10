---
name: typescript
description: Strict TypeScript patterns, type-safe boundaries, tsc --noEmit, and Biome/ESLint.
category: language
---

# TypeScript Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Idioms & Design
- Enable `strict: true` and `noUncheckedIndexedAccess` where feasible; avoid `any` and unsafe `as` casts.
- Model domain states with discriminated unions and exhaustive `switch` checks (`never` helper).
- Validate untrusted runtime inputs (HTTP bodies, env vars, JSON) with schema parsers or type guards at boundaries.

## Tooling & Verification
- Run `tsc --noEmit` to verify type soundness across the workspace.
- Lint with `biome check` or `eslint`; keep imports organised and dead code removed.
- Run unit/integration tests (`vitest`, `jest`, or `node --test`) alongside type checks.
- LSP: `typescript-language-server`.

## Security & Pitfalls
- Distinguish compile-time types from runtime validation: TypeScript types vanish at runtime.
- Avoid `innerHTML` / `dangerouslySetInnerHTML` without sanitisation; use parameterised queries for persistence.
- Minimise barrel (`index.ts`) re-exports that cause circular dependencies or slow type-checking.
