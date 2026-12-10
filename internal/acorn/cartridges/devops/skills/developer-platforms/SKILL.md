---
name: developer-platforms
description: Fly.io, Vercel, and Railway deployment patterns with health checks, rolling deploys, and preview-vs-prod secret isolation.
category: devops
---

# Developer Platforms (`developer-platforms`)

## Fly.io (`fly.toml`)
- Declare explicit `app`, `primary_region`, and `[http_service]` / `[[services]]` with `[[services.http_checks]]` or `[http_service.checks]` health probes.
- Use `strategy = "rolling"` or `"canary"` for zero-downtime releases; never use `"immediate"` in production without explicit justification.
- Manage sensitive values via `fly secrets set`, never in `[env]` inside `fly.toml`.

## Vercel (`vercel.json`)
- Keep `vercel.json` valid JSON with explicit `routes`/`rewrites`/`headers` security headers (`X-Content-Type-Options`, `Referrer-Policy`, `Content-Security-Policy` where applicable).
- Separate Preview and Production environment variables in Vercel project settings; never commit `.env.production` or Vercel tokens.

## Railway (`railway.json` / `railway.toml`)
- Configure explicit `healthcheckPath`, `healthcheckTimeout`, and `restartPolicyType` (`ON_FAILURE`) in `railway.json` / `railway.toml`.
- Keep service secrets in Railway environment variables rather than config files, and gate production environment promotions on explicit human approval.
