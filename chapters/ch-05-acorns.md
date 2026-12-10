# Chapter 5: Beyond Code with Acorns

The `CoS → CTO → Builder → Adversarial Critic` loop is not limited to Go, Python, or TypeScript repositories. Any high-stakes knowledge artefact—a threat model, a technical whitepaper, or an executive slide deck—benefits from locked constraints, sharded parallel authoring, deterministic Layer-1 checks, and cold adversarial review.

BorderSquirrel generalises this pattern through **Acorns** (`--acorn <name>` / `BSQ_ACORN=<name>`): declarative domain cartridges that adapt the factory without polluting the core software workflow.

---

## 5.1 Zero-Pollution Architecture & 3-Tier Resolution

When `--acorn` is omitted, BorderSquirrel's software engineering factory runs completely untouched. When an `Acorn` cartridge is active, `internal/acorn` wires four layers declaratively:

1. **Role Persona Overlays & Isolated Skills:** Optional `personas/{cos,cto,builder,critic}.md` overlays (capped at `16 KB` each) and cartridge-bundled `skills/<name>/SKILL.md` directories symlinked into `.agents/skills/` and `.claude/skills/`.
2. **Mechanical `WorktreeGrant` Defaults:** `grant_defaults` (`read_only_repo`, `allowed_write_globs`, `locked_globs`, `allow_web_research`) enforced by `PreToolUse` hooks while preserving unconditional credential denylists and monotonic `Org Policy Pack` `forbidden_globs`.
3. **Verification Mode & Layer-1 Checks:** `artifact_mode` (`code`, `proof`, or `document`), `verify.revert_check` toggle, and declarative `layer1_commands` executed via `CustomLinterAdapter` alongside `critic-rubric.md` (`16 KB` max).
4. **Runtime Watchdog & Preview Port:** `watchdog_active_procs`, optional `BSQ_PORT_HTTP` preview port allocation (`preview_port: true`), and `bsq doctor --acorn <name>` binary checks.

Cartridges resolve in **3-tier precedence** (highest wins):

1. `$BSQ_ORG_PACK_DIR/acorns/<name>` (`org`)
2. `~/.config/bsq/acorns/<name>` (`user`)
3. Embedded built-ins (`builtin`)

---

## 5.2 Built-In Cartridges (`v0.9.2`)

BorderSquirrel ships three first-party `Acorn` cartridges out of the box (defined in `internal/acorn/cartridges/`):

| Cartridge | Purpose | `WorktreeGrant` Boundaries | Critic & Deterministic Checks |
| :--- | :--- | :--- | :--- |
| **`threat-model`** | STRIDE, OWASP Agentic Top 10 2026 (`ASI01`–`ASI10`), CSA MAESTRO, Mermaid DFDs, SARIF 2.1.0, NIST OSCAL v1.2.1 | `read_only_repo: true`; writes restricted to `security/**`; `allow_web_research: false` | Blind Red-Team Critic + `bsq acorn check threat-model .` (SARIF / MITRE / `file:line` anchor verifier) + optional `oscal-cli` |
| **`press`** | Long-form books, monographs, and whitepapers (`chapters/ch-XX.{qmd,typ,md}`) | `locked_globs`: `bible/style-sheet.md`, `bible/glossary.yaml`, `.vale.ini`, `styles/*.yml` | Blind Continuity & Copy Critic + optional `vale chapters`, `typst compile main.typ`, `quarto render --execute` |
| **`studio`** | Executive decks & visual explainers (`slides/NN-<section>.md`, `charts/*.svg`, `panels/level-N.js`) | `locked_globs`: `theme/*` | Blind Pyramid Principle Exec Critic + `bsq acorn check studio-density .` (`<=5` bullets, `<=45` words/slide) + `bsq acorn check studio-overflow .` (`BSQ_PORT_HTTP` + optional `marp`/`slidev`/`chromium`) |

---

## 5.3 Inspecting and Running Acorns

```bash
bsq acorn list                        # list available built-in, user, and org cartridges
bsq acorn show press                  # inspect persona overlays, grants, and Layer-1 checks
bsq doctor --acorn press              # verify optional/required binaries for a cartridge
bsq up --acorn press                  # launch a 4-pane workspace with the cartridge active
bsq acorn check studio-density .      # run deterministic Layer-1 cartridge checks directly
```

In fact, this whitepaper was authored and verified using `--acorn press` with locked [bible/style-sheet.md](../bible/style-sheet.md) and [bible/glossary.yaml](../bible/glossary.yaml) files.

---

## 5.4 Quickstart: Install & Launch in Two Commands

**Prerequisites:** [Rex 1.0+](https://www.superlogical.com/rex/docs), authenticated `gh` CLI (`gh auth login`), and either **`agy`** (`~/.local/bin/agy` v1.5+) or **`claude`** (Claude Code CLI with Agent Teams). Building from source requires **Go 1.24+**.

```bash
# 1. Install the pre-built binary (macOS & Linux, amd64 & arm64)
#    Installs ~/.local/bin/bsq plus a `flightdeck` compatibility symlink
curl -fsSL https://bordersquirrel.io/install.sh | sh

# 2. Launch in any repository (auto-detects agy/claude and installs hooks, rules, and Rex module)
bsq up
```

Or build from source and upgrade cleanly in-place:

```bash
go install github.com/gofastercloud/bordersquirrel/cmd/bsq@latest
bsq upgrade --check
bsq upgrade
```

Return to the [Table of Contents](README.md).
