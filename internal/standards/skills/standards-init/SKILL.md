---
name: standards-init
description: Inspect a repository's stack, editorial conventions, and CI/CD setup, then author tailored .bsq/standards.md and/or .bsq/publishing-standards.md under BorderSquirrel's 4-tier monotonic hierarchy.
---

# Standards Initialisation & Analysis

You are initialising or analysing repository standards for a BorderSquirrel workspace.

## 1. Detect Repository Signals
Inspect the repository root and key configuration files (without running destructive commands):

- **Code signals (`mode: code` or `auto`):**
  - Languages & package manifests: `go.mod`, `pyproject.toml`, `requirements.txt`, `package.json`, `tsconfig.json`, `Cargo.toml`, `pom.xml`, `build.gradle*`.
  - Frameworks & test runners: `go test`, `pytest`, `vitest`/`jest`, `cargo test`, `mvn test`/`gradle test`.
  - Linters & hooks: `.golangci.yml`, `ruff.toml`, `eslint.config.*`, `rustfmt.toml`, `checkstyle.xml`, `.githooks/pre-push`, `.git/hooks/pre-push`.
  - Infrastructure & CI/CD: `*.tf`/`*.tofu`, `cdk.json`, `template.yaml` (SAM), `Dockerfile`, `docker-compose.yml`, `wrangler.toml`, `fly.toml`, `vercel.json`, `railway.json`, `.github/workflows/*.yml`.
- **Publishing signals (`mode: publishing` or `auto`):**
  - Static site generators & docs: `hugo.toml`/`hugo.yaml`, `astro.config.*`, `_config.yml`, `eleventy.config.*`, `docusaurus.config.*`, `mkdocs.yml`, `.vale.ini`, `bible/style-sheet.md`.
  - Sample Markdown/MDX files under `content/`, `src/content/`, `docs/`, or `posts/` to infer:
    - Frontmatter format (`yaml` `---`, `toml` `+++`, or `json`) and common taxonomy keys (`tags`, `categories`, `series`).
    - Spelling locale (`en-AU` vs `en-US` — default to Australian English unless the repository clearly uses US English).
    - Heading style (`atx` `#` vs `setext`) and citation style (`inline-markdown`, `footnotes`, or `bibtex`).

## 2. Generate Target Files
Only write files when executing `init` (not dry-run analysis), and **respect the no-clobber rule**:
- Never overwrite existing `.bsq/standards.md`, `.bsq/publishing-standards.md`, `.bsq/linters.json`, or `.vale.ini` unless `Force Overwrite` is `true`.
- **NEVER** create or modify `AGENTS.md`.
- **NEVER** weaken or contradict Tier 1 Organisation Standards (`--org-pack` / `BSQ_ORG_PACK_DIR`). Repository standards are strictly additive.

### Coding Standards (`.bsq/standards.md`)
Include concise, actionable sections:
1. **Stack & Tooling**: detected languages, frameworks, linter configs, test runners, and CI workflows.
2. **Engineering Practices**: minimal cohesive changes, preserve existing docs/contracts, local verification before pushing, Australian spelling in prose/comments/docs.
3. **Infrastructure & CI/CD** (when infra signals exist): detected IaC tools, containers, deployment platforms, local `pre-push` hooks, and lean CI gates.
4. Optionally generate `.bsq/linters.json` (with `skip_if_missing: true` for portable checks) if requested or helpful.

### Publishing Standards (`.bsq/publishing-standards.md`)
Include concise, actionable sections:
1. **Editorial Profile**: site generator, content directories, frontmatter format and required fields, taxonomy keys.
2. **Voice, Spelling & Formatting**: spelling locale (`en-AU` / `en-US`), heading style, citation style, and Vale integration (`.vale.ini` if requested).
3. **Locked Artefacts**: note any protected style sheets or glossaries (`bible/style-sheet.md`, `bible/glossary.yaml`, `.vale.ini`) that agents must not alter without explicit approval.

## 3. Verify
Run `bsq standards show --mode code` (and `--mode publishing` if applicable) to confirm the 4-tier monotonic merge (`org > repo > user > builtin`) resolves cleanly without errors.
