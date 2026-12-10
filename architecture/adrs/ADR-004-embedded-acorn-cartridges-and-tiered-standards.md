# ADR-004: Embedded Acorn Cartridges and 4-Tier Monotonic Standards

- **Status:** Accepted
- **Date:** 2026-12-11

## Context
Teams using `bsq` across diverse domains (security threat modelling, software architecture, web agencies, infrastructure operations) need specialised personas, skills, critic rubrics, and deterministic Layer-1 verifiers. Copying skill templates into every repository pollutes git history and drifts across versions, while allowing downstream repo configs to weaken organisation security rules breaks governance.

## Decision
Domain workflows are packaged as **embedded Acorn cartridges** (`internal/acorn/embed.go:8-18`) paired with a **monotonic standards resolver** (`internal/standards/loader.go:25-69`):
- **Zero-Pollution Embedding:** Built-in cartridges (including `software-architect`, `threat-model`, `hostmaster`, `press`, `studio`, `web-agency`) are compiled into `bsq` via `//go:embed all:cartridges` and loaded without writing files to target repositories unless explicitly installed or invoked.
- **3-Tier Acorn Precedence (`internal/acorn/loader.go:31-70`):** Cartridges resolve in `org -> user -> builtin` order using validated lowercase identifiers (`^[a-z0-9][a-z0-9_-]{0,63}$`).
- **4-Tier Monotonic Standards (`internal/standards/loader.go:28-33`):** Coding and publishing standards merge monotonically across `TierOrg` (`--org-pack`), `TierRepo`, `TierUser`, and `TierBuiltin` (capped at `MaxLayerBytes = 64 KiB`), with `OrgPackPolicy` (`internal/bsq/org_pack.go:23-26`) enforcing non-overridable `ForbiddenGlobs` and `RequiredChecks`.
- **Deterministic Layer-1 Verifiers:** Each cartridge declares `layer1_commands` (e.g. `bsq acorn check software-architect .` in `internal/acorn/check_software_architect.go:41-44`) that validate structural invariants, Mermaid syntax, ADR sections, and `file:line` anchors before Critic review.

## Consequences
- **Positive:** Repositories stay clean; upgrades to `bsq` immediately deliver updated verifiers and rubrics; organisation rules cannot be silently bypassed by repo-level overrides.
- **Negative:** Updating built-in cartridge defaults requires shipping a new `bsq` release (mitigated by `org` and `user` override tiers).
- **Failure Modes:** Invalid symlink escapes or oversized layers (`> 64 KiB`) are rejected fail-closed at load time.

## Alternatives Considered
- **Scaffolded `.agents/` directories committed to every repo:** Rejected because duplicated templates go stale and clutter repository diffs.
- **Last-writer-wins flat config merging:** Rejected because a downstream repo could accidentally or maliciously disable mandatory organisation security checks.
