---
name: vue-nuxt
description: Vue 3 Composition API and Nuxt 3 server/universal rendering best practices.
category: framework
---

# Vue & Nuxt Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Architecture & Idioms
- Use `<script setup lang="ts">` with `defineProps<T>()` and `defineEmits<T>()` for typed component contracts.
- Prefer `computed()` over watchers for derived state; clean up side effects in `onUnmounted` or `onWatcherCleanup`.
- In Nuxt, use `useFetch` / `useAsyncData` for SSR-safe data loading and `server/api/` handlers for server-only logic.

## Tooling & Testing
- Run `vue-tsc --noEmit` (or `nuxt typecheck`) alongside `eslint` / `biome check`.
- Test composables and components with Vitest and `@vue/test-utils`.

## Pitfalls & Security
- Avoid `v-html` on untrusted strings; escape or sanitise HTML before rendering.
- Keep secrets in `runtimeConfig` (server-only) rather than `runtimeConfig.public`.
- Avoid mutating props directly; emit events or use `defineModel()` cleanly.
