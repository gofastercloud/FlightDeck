---
name: cloudflare-edge
description: Cloudflare Workers, Pages, R2, D1, and Queues patterns with wrangler environment separation and secret bindings.
category: devops
---

# Cloudflare Edge (`cloudflare-edge`)

## Core Invariants
1. **Environment separation:** Define explicit `[env.staging]` and `[env.production]` blocks in `wrangler.toml` / `wrangler.jsonc` with distinct route patterns, KV/R2/D1 bindings, and worker names so staging deploys never touch production bindings.
2. **Zero plaintext secrets:** Never place API tokens, signing keys, or database passwords in `wrangler.toml`, `wrangler.json`, `wrangler.jsonc`, or `[vars]`. Bind secrets via `wrangler secret put <NAME> --env <env>` or local `.dev.vars` (git-ignored).
3. **Compatibility pinning:** Pin `compatibility_date` explicitly in Wrangler configs and test Workers runtime updates in staging before promoting to production.
4. **D1 & R2 safety:** Require explicit human / Face ID PWA approval before running destructive D1 migrations or R2 bucket/lifecycle deletions against production.
5. **Dry-run validation:** Validate configuration and bundle output (`wrangler deploy --dry-run`) before proposing production rollouts.
