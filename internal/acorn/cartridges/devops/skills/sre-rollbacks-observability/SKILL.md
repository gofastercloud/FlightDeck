---
name: sre-rollbacks-observability
description: Rollback runbooks, readiness and liveness probes, structured logging, SLO guardrails, and zero-downtime release gates.
category: devops
---

# SRE Rollbacks & Observability (`sre-rollbacks-observability`)

## Core Invariants
1. **Explicit rollback runbook (`docs/runbooks/`):** Every production service or stateful infra change must have a tested rollback path (e.g. previous image tag/digest, `fly releases rollback`, `wrangler rollback`, or IaC state-safe revert) documented under `docs/runbooks/`.
2. **Readiness & liveness probes:** Separate `/healthz` (process liveness—fast, dependency-free) from `/readyz` (readiness—verifies critical downstream connections) with bounded timeouts and graceful shutdown (`SIGTERM` drain) before process exit.
3. **Structured logging & redaction:** Emit structured JSON logs to `stdout`/`stderr` with correlation/request IDs and latency, and scrub `Authorization`, `Cookie`, tokens, and PII before logging.
4. **SLO & alert guardrails:** Define clear error-rate, p95/p99 latency, and saturation thresholds alongside actionable runbook links so alerts page on symptoms rather than noisy causes.
5. **Zero-downtime release gates:** Require health checks to pass on new instances before draining old instances, and halt canary/rolling promotion automatically on 5xx spikes.
