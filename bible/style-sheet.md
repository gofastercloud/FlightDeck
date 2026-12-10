# BorderSquirrel OSS Whitepaper — Editorial Style Sheet

> **Status:** Locked (`bible/style-sheet.md`)  
> **Scope:** All chapters under `chapters/` for the **BorderSquirrel OSS Launch Whitepaper & Architecture Guide** (`v0.9.2`).

## 1. Audience & Voice

- **Primary Audience:** Staff engineers, solo builders, homelab operators (`hobby-pi`), and engineering leads running local or tailnet-connected AI coding agent fleets.
- **Voice & Tone:** Direct, technical, and empirical. Explain *why* a mechanism exists (context decay, TOCTOU races, test falsification, merge contention) before showing *how* `bsq` solves it. Avoid marketing superlatives, vague adjectives, or hand-wavy claims.
- **Person:** Active voice, second person (`you`) for operator workflows and third person (`bsq`, `the CTO`, `the Builder`) for system architecture.

## 2. Spelling & Language (Australian English)

All prose, headings, comments, and table captions MUST use **Australian English** spelling:

| Canonical (AU) | Forbidden (US) | Notes |
| :--- | :--- | :--- |
| `organisation` | `organization` | Includes `organisational` |
| `authorise` | `authorize` | Includes `authorisation` |
| `serialise` | `serialize` | Includes `serialised`, `serialisation` |
| `behaviour` | `behavior` | Includes `behavioural` |
| `colour` | `color` | Includes `coloured` |
| `minimise` | `minimize` | Also `optimise`, `customise`, `recognise` |
| `modelling` | `modeling` | Includes `modelled` |
| `artefact` | `artifact` | Prose only; JSON key `artifact_mode` stays verbatim in code |
| `licence` (noun) / `license` (verb) | `license` (as noun) | MIT Licence |
| `analyse` | `analyze` | Includes `analysed` |
| `centre` | `center` | Includes `centred` |

*Exception:* Exact CLI flags, environment variables, Go identifiers, and JSON schema keys (e.g. `artifact_mode`, `--max-concurrent`, `color`) retain their literal code spelling inside backticks.

## 3. OSS-Only Editorial Guardrail (Zero-Cloud Rule)

This manuscript documents the **open-source BorderSquirrel (`bsq`) local and Tailscale workflow** exclusively:

- Keep local, `hobby-pi`, and Tailscale OSS workflows first-class, complete, and unrestricted.
- **Strictly forbidden:** Any mention of commercial or hosted offerings, non-OSS tiers, or external control planes.
- Every chapter must pass a case-insensitive audit confirming zero matches for forbidden commercial/hosted terms before merge.

## 4. Formatting & Structural Conventions

- **Sharded Chapters:** One Markdown file per chapter under `chapters/` (`ch-01-vision.md` through `ch-05-acorns.md`), indexed by `chapters/README.md`.
- **Section Numbering:** Every chapter uses `# Chapter N: Title` as its H1, followed by `## N.1 Section`, `### N.1.1 Subsection`. Never skip levels or duplicate numbers.
- **Cross-References:**
  - Between chapters: `` `[Chapter 2 (Mechanical Governance)](ch-02-governance.md)` `` or `` `[Section 2.3](ch-02-governance.md#23-one-command-landing--bisecting-merge-queue-mq)` ``.
  - Repository files: relative paths from `chapters/` (e.g. `[README.md](../README.md)`, `[internal/acorn/types.go](../internal/acorn/types.go)`).
- **Code & CLI Blocks:**
  - Tag fenced blocks with a language (`bash`, `yaml`, `json`, `text`).
  - Use `bsq` as the primary command in examples; mention the `flightdeck` compatibility symlink only where backwards compatibility is explicitly discussed.

## 5. Citation & Grounding Rules

- **Zero Invented Claims:** Every CLI subcommand, flag, environment variable, configuration precedence tier, port number, and architectural guarantee must be grounded in `README.md`, `CHANGELOG.md`, `internal/acorn/`, or `internal/flightdeck/` as of `v0.9.2`.
- **No Unverified Benchmarks:** Do not invent latency numbers, cost savings, or throughput figures. Only cite quantified behaviours documented in the repository (e.g. `~3×` peak CTO context reduction in `README.md`, `<~500` lines PR target, `<=5` bullets / `<=45` words per slide in `studio-density`).
- **Terminology Lock:** Every capitalised or domain-specific term must match `bible/glossary.yaml` verbatim.
