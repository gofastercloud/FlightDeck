---
name: hono-express
description: Hono and Express TypeScript/JavaScript API design, middleware, validation, and testing.
category: framework
---

# Hono & Express Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Architecture & Idioms
- Validate request params, query strings, and JSON bodies at route boundaries (e.g. Zod / Valibot) before invoking domain handlers.
- Centralise error handling in a single error middleware (`app.onError` in Hono, 4-arg `(err, req, res, next)` in Express) and return consistent JSON error shapes.
- Keep handlers small and stateless; pass dependencies via context (`c.get`/`c.set` in Hono) or factory functions.

## Tooling & Testing
- Run `tsc --noEmit` and `biome check` / `eslint` before pushing.
- Test routes with `app.request(...)` in Hono or `supertest` in Express without requiring external network calls.

## Pitfalls & Security
- In Express 4, wrap async route handlers or use Express 5 so rejected promises do not crash the process.
- Apply `helmet` / explicit security headers, body-size limits, and rate limiting on public endpoints; never reflect raw `req.body` or `err.stack` to clients.
- Avoid `cors({ origin: '*' })` with `credentials: true`.
