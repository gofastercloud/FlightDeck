---
id: NFR-103
title: Per-Repo Issue Sovereignty and Untrusted Contributor Triage Quarantine
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - nfr
  - triage
  - privacy
links:
  - SDR-0003
  - security/threats/04-github-orgpack-remote.yaml
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/fleet/watch.go:634-687"
  - "internal/fleet/watch.go:701-715"
  - "internal/session/pm.go:153-195"
  - "internal/session/doctor.go:873-873"
---

# NFR-103: Per-Repo Issue Sovereignty and Untrusted Contributor Triage Quarantine

## Requirement

Multi-repository orchestration and GitHub watch automation MUST protect local hosts from untrusted external code execution and prevent private-to-public metadata leakage:

1. **Fail-closed label provenance:** Trigger labels MUST be verified via the GitHub Timeline API (`internal/fleet/watch.go:634-687`) to confirm the most recent label actor is a trusted human maintainer; API errors, empty timelines, bots, or untrusted users MUST fail closed.
2. **Fork and bot PR quarantine:** External fork PRs and bot/Dependabot PRs MUST be blocked from autonomous builder or test execution (`internal/fleet/watch.go:701-715`) and routed to read-only PM triage until explicitly approved.
3. **Per-Repo Issue Sovereignty:** Multi-repo projects mixing public and private repositories MUST be detected (`internal/session/pm.go:153-195`, `internal/session/doctor.go:873-873`), and private roadmap items, internal architecture details, personal hostnames, or workstation paths MUST NEVER be written to public repositories.

## Verification Criteria

- Unit tests in `watch_test.go` and `pm_test.go` verify fail-closed label/fork/bot gating and mixed-visibility privacy warnings.
