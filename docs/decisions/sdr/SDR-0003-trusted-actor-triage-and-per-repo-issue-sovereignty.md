---
id: SDR-0003
title: Trusted-Actor Triage Gates and Per-Repo Issue Sovereignty
status: proposed
date: 2026-12-11
owners:
  - bordersquirrel-maintainers
tags:
  - security
  - triage
  - privacy
  - sovereignty
links:
  - NFR-103
  - security/threats/04-github-orgpack-remote.yaml
risk_level: high
threats:
  - "STRIDE: Information Disclosure, Elevation of Privilege, Tampering"
  - "OWASP Agentic: ASI01, ASI06, ASI10"
  - "MITRE ATT&CK: T1195.002, T1530"
  - "MITRE ATLAS: AML.T0051.000"
controls:
  - "Fail-closed VerifyLabelActorGate checking GitHub Timeline API actor provenance"
  - "EvaluatePRTrustGate quarantining external fork PRs and bot/Dependabot PRs into read-only triage"
  - "CheckMixedRepoVisibility and FormatMixedVisibilityWarning enforcing Per-Repo Issue Sovereignty"
review_by: 2027-06-11
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/fleet/watch.go:513-561"
  - "internal/fleet/watch.go:574-587"
  - "internal/session/pm.go:153-195"
  - "internal/session/doctor.go:896-905"
  - "PR #191, PR #197, PR #326"
---

# SDR-0003: Trusted-Actor Triage Gates and Per-Repo Issue Sovereignty

## Context

In public repositories and mixed public/private multi-repo projects, two distinct external-boundary risks arise: (1) untrusted contributors, external forks, or bots could trigger autonomous builders or test suites via issue labels or pull requests containing indirect prompt injections or malicious build scripts; and (2) a Pure Project Manager (`BSQ_ROLE=pm`) coordinating a project spanning both public and private repositories could inadvertently file private roadmap items, hostnames, or internal architecture details into a public repository's GitHub Issues.

## Decision

Enforce fail-closed actor provenance on GitHub automation triggers and strict repository-scoped issue isolation:

1. **Trusted-actor label gate:** `VerifyLabelActorGate` (`internal/fleet/watch.go:513-561`) queries the GitHub Issue/PR Timeline API to verify that the most recent label event for a trigger label was applied by a trusted human maintainer, failing closed on nil clients, API failures, empty timelines, unlabelled state, bots, or untrusted actors.
2. **Fork and bot PR quarantine:** `EvaluatePRTrustGate` (`internal/fleet/watch.go:574-587`) blocks autonomous builder or test execution for bot/Dependabot PRs, external fork PRs (`head.repo != base.repo`), and untrusted authors, routing them exclusively to read-only PM triage until explicitly approved by a trusted maintainer.
3. **Per-Repo Issue Sovereignty:** `CheckMixedRepoVisibility` and `FormatMixedVisibilityWarning` (`internal/session/pm.go:153-195`, surfaced in `bsq doctor` at `internal/session/doctor.go:896`) detect projects combining public and private repositories and enforce that every issue, label, and milestone is stored strictly inside its owning repository (`gh issue ... -R <owner>/<repo>`).

## Consequences

- **Positive:** Prevents untrusted external PRs or labels from achieving arbitrary code execution inside local builder worktrees and stops private-to-public roadmap leakage (`TM-EXT-005`).
- **Trade-offs:** External contributor PRs require an explicit maintainer triage/approval step before autonomous verification runs.
- **Verification:** Covered by `watch_test.go`, `pm_test.go`, and `doctor_test.go`, and tracked under `NFR-103`.
