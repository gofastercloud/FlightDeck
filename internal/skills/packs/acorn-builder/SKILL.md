---
name: acorn-builder
description: Design, scaffold, verify, and publish third-party BorderSquirrel Acorn cartridges with fail-closed security invariants.
category: meta
---

# Acorn Builder Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org-pack > user ~/.config/bsq/acorns/ > built-in`). Org packs and repository rules always override user or built-in defaults.

## 4-Layer Cartridge Layout
- `acorn.json` — strict manifest (`name`, `version`, `description`, `artifact_mode`: `code|proof|document`, `grant_defaults`, `verify`, `runtime`). Unknown JSON fields fail closed.
- `personas/{cos,cto,builder,critic}.md` — optional role-specific instructions (`<= 16 KiB` each, valid UTF-8).
- `critic-rubric.md` — optional domain-specific Critic review criteria (`<= 16 KiB`, valid UTF-8).
- `skills/<name>/SKILL.md` — optional progressive-disclosure skills (`<= 512 KiB` per skill dir).

## Design & Scaffold Checklist
1. Choose a lowercase identifier (`^[a-z0-9][a-z0-9_-]{0,63}$`) matching the cartridge directory name.
2. Set `grant_defaults` narrowly (`allowed_write_globs`, `locked_globs`); never reference credential paths (`~/.ssh`, `~/.aws`, `.env*`, `/etc/shadow`, `id_rsa`, `id_ed25519`).
3. Declare deterministic `verify.layer1_commands` with explicit binary + `args` (never `sh -c` or `..` traversal).
4. Align repo standards with `bsq standards init` so generated code follows monotonic project conventions.

## Verify, Test & Publish
- `bsq acorn verify <dir|name>` — checks manifest schema, UTF-8/size bounds, symlinks, `.git/`, credential globs, and shell commands.
- `bsq acorn check <name>` — exercises cartridge verification checks locally.
- `bsq up --acorn <name>` — launches a session with the cartridge active.
- Publish to a Git repository, tag a release (`v1.0.0`), and install via `bsq acorn install https://github.com/<org>/<repo>@v1.0.0`.
