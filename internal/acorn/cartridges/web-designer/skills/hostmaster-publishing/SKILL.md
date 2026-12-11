---
name: hostmaster-publishing
description: Synthesise scheduled news and repository updates into verified site, blog, and documentation posts under monotonic publishing standards.
---

# Hostmaster Publishing Workflow

## Monotonic Publishing Standards
Publishing rules resolve in strict order: `org > repo > user > built-in`.
Initialise repository publishing standards with:
`bsq standards init --mode publishing`
Never modify locked files (`.bsq/publishing-standards.md`, `bible/style-sheet.md`, `bible/glossary.yaml`, `.vale.ini`).

## Content & Frontmatter Schema
Write only inside `content/**`, `posts/**`, or `docs/**`.
Every article in `content/` or `posts/` requires YAML (`---`) or TOML (`+++`) frontmatter:
- `title`: Non-empty article title.
- `date`: `YYYY-MM-DD` or RFC3339 timestamp (`2026-12-10T09:00:00Z`).
- `draft`: Optional boolean (`draft: true` triggers an advisory reminder).

Maintain a single H1 (`# Heading`) per post, avoid empty headings, and ensure all relative markdown links resolve to existing files inside the repository.

## Source Verification & Prose Craft
1. Verify every URL, date, commit SHA, and release detail against primary sources before citing.
2. Never fabricate references, quotes, or timestamps.
3. Write clear, natural prose free of AI clichés and filler.

## Credential Safety
Web research is permitted for public source verification, but `~/.ssh`, `~/.aws`, and `.env*` remain strictly off-limits.

## Verification
Run the deterministic Layer-1 check before opening a PR:
`bsq acorn check web-designer .`
