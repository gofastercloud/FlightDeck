---
id: FR-001
title: Two-Tier Swarm Orchestration, Codified Team Rosters, and Pure PM Coordination
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
tags:
  - orchestration
  - swarm
  - team-roster
  - pm
links:
  - ADR-0002
  - architecture/views/application-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "internal/bsq/up.go:1-80"
  - "internal/bsq/team.go:20-60"
  - "internal/bsq/specialist_lifecycle.go:15-79"
  - "PR #206"
  - "PR #213"
  - "PR #215"
---

# FR-001: Two-Tier Swarm Orchestration, Codified Team Rosters, and Pure PM Coordination

## Requirement Statement

BorderSquirrel (`bsq`) MUST coordinate multi-agent engineering through a strict two-tier management hierarchy (**Chief of Staff → CTO → isolated Builders**), support codified multi-repo project team rosters via `bsq up` (including idempotent restore, `--member`, `--refresh`, and default `--pm` Pure PM mode), and manage on-demand specialist tabs across project milestones.

## Functional Capabilities

1. **Two-Tier Management Hierarchy:**
   - The interactive Chief of Staff (`orchestrator` pane) translates operator intent, constraints, and deliberate exclusions into briefs without editing repository code or running test loops.
   - The persistent `cto` worker owns technical architecture, decomposes work into parallel `workspace: "share"` builders on feature branches, and delegates verification to zero-context Critics.
2. **Codified Project Team Rosters (`internal/bsq/team.go:20-60`):**
   - Repositories and projects declare ordered `TeamMember` entries via `BSQ_TEAM_*` configuration, specifying working directory, optional Acorn cartridge, launch mode (`always_on` or `on_demand`), model overrides, backend (`agy` or `claude`), YOLO mode, and merge policy.
   - `bsq up` defaults to launching the Pure PM host session (`BS-PM-<project>`) with `always_on` member tabs, supports idempotent restore of existing sessions, and summons individual on-demand members via `bsq up --member <name>`.
3. **On-Demand Specialist Lifecycle (`internal/bsq/specialist_lifecycle.go:15-79`):**
   - `SpecialistLifecycleController` listens for project milestones (`major_change`, `pre_minor_release`, `stage_resolved`, `specialist_done`) and drives the `idle → review_gate → documentation → completed` state machine to summon and cleanly retire `software-architect`, `threat-model`, and `press` specialist tabs.

## Acceptance Criteria

- `bsq up` reconciles codified `always_on` team tabs idempotently without duplicating live windows or clobbering active sessions.
- `on_demand` specialist tabs are omitted from default startup and summoned only on explicit `--member` invocation or milestone trigger, then retired when idle.
- Pure PM sessions enforce per-repo issue sovereignty and never spawn coding workers or edit repository files directly.
