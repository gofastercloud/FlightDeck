---
name: react-nextjs
description: React and Next.js App Router patterns, Server Components, caching, and security.
category: framework
---

# React & Next.js Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Architecture & Idioms
- Default to Server Components; add `'use client'` only at interactive leaf boundaries requiring hooks or browser APIs.
- Keep state minimal and derived values computed during render rather than synchronised via `useEffect`.
- Validate Server Action and Route Handler inputs at the boundary; never trust client-supplied IDs or roles without server-side auth checks.

## Tooling & Testing
- Verify types with `tsc --noEmit` and lint with Next/ESLint or Biome (`eslint-plugin-react-hooks`).
- Test pure components and hooks with Vitest/React Testing Library and critical routes with Playwright.

## Pitfalls & Security
- Never leak server secrets via `NEXT_PUBLIC_` variables or pass sensitive server props into Client Components.
- Sanitise any HTML rendered via `dangerouslySetInnerHTML` and configure `next/image` `remotePatterns` explicitly.
- Be explicit with `fetch` caching and `revalidatePath`/`revalidateTag` so stale data does not surprise users.
