---
name: create-acorn
description: Guide authoring, scaffolding, validating, and installing Tier 4 custom and organisation-specific BorderSquirrel Acorn cartridges.
category: meta
---

# Create Acorn (Tier 4 Custom Cartridges)

> **Strictly additive:** Monotonic precedence applies (`org-pack BSQ_ORG_PACK_DIR/acorns/ > user ~/.config/bsq/acorns/ > built-in`). Org packs and repository rules always override user or built-in defaults.

## 1. Scaffold a Tier 4 Cartridge
Run `bsq acorn init` to generate a verified Tier 4 skeleton:
```sh
bsq acorn init my-acorn --mode code --tier 4
```
Modes: `code` (software/tests), `document` (docs/specs), `proof` (formal verification).

## 2. Cartridge Layout
- `acorn.json` — strict manifest (`DisallowUnknownFields`, `<= 64 KiB`).
- `personas/{cos,cto,builder,critic}.md` — role instructions (`<= 16 KiB` each, UTF-8).
- `critic-rubric.md` — blind Critic `BLOCKING` / `ADVISORY` criteria (`<= 16 KiB`).
- `skills/<name>/SKILL.md` — bundled progressive-disclosure skills (`<= 512 KiB` per skill).

## 3. `acorn.json` Schema Essentials
- `name`: lowercase `^[a-z0-9][a-z0-9_-]{0,63}$` matching directory name.
- `tier`: `4` for custom/3P Acorns (`1` core, `2` business, `3` external, `4` custom).
- `aliases`: optional deprecated alias names (must pass `ValidateName`).
- `grant_defaults`: narrow `allowed_write_globs`, `locked_globs`, `read_only_repo`, `allow_web_research`. Never reference credential paths (`~/.ssh`, `~/.aws`, `.env*`, `id_rsa`).
- `verify.layer1_commands`: explicit `command` + `args` (no `sh -c` or `..`), `severity: "blocking" | "advisory"`, `skip_if_missing: true` for optional tools.
- `backfill`: optional `{description, artifacts, inputs, provenance, guardrails, prompt}` for governance document inference (`prompt` required when `backfill` is set).
- Companion allowlists: declare external tools in `runtime.doctor_binaries` and `runtime.watchdog_active_procs`.

## 4. Validate & Install
- `bsq acorn verify ./my-acorn` — fail-closed check (schema, bounds, symlinks, `.git`, credential globs).
- `bsq acorn check <name> .` — run Layer-1 deterministic checks when configured.
- `bsq acorn install ./my-acorn` (or `https://github.com/<org>/<repo>@v1.0.0`) — installs to `~/.config/bsq/acorns/<name>`.
- For org-wide distribution, place the verified directory under `$BSQ_ORG_PACK_DIR/acorns/<name>`.
- See `acorn-builder` for publishing and tag-pinning guidelines.
