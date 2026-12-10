---
name: javascript
description: Modern ESM JavaScript idioms, tooling with Biome/ESLint, and runtime safety.
category: language
---

# JavaScript Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Idioms & Design
- Prefer ES modules (`import`/`export`), `const` by default, `let` only for reassignment, and strict equality (`===`).
- Use `async`/`await` with `try`/`catch` and `AbortController` for cancellable fetches or timers; avoid unhandled promise rejections.
- Keep modules focused; prefer explicit JSDoc types when TypeScript is not enabled.

## Tooling & Verification
- Lint and format with `biome check` or `eslint` using the project's local `node_modules/.bin` binary when available.
- Run the project's configured test runner (`node --test`, `vitest`, or `jest`) before opening a PR.
- LSP: `typescript-language-server`.

## Security & Pitfalls
- Never pass unsanitised user input to `eval`, `new Function`, `innerHTML`, or shell-invoking child processes.
- Validate external JSON payloads at boundaries and guard against prototype pollution (`Object.hasOwn`, `Map`).
- Do not commit `.env` files, API tokens, or generated `node_modules/` artefacts.
