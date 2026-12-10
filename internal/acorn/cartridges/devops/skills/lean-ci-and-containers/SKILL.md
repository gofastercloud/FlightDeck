---
name: lean-ci-and-containers
description: Lean GitHub Actions workflows with OIDC and pinned actions, local pre-push hooks, and multi-stage hardened Dockerfiles.
category: devops
---

# Lean CI & Hardened Containers (`lean-ci-and-containers`)

## Lean GitHub Actions + Local `pre-push`
1. **Offload heavy checks locally:** Run full unit/race/integration suites, formatting, and heavy linters in `.githooks/pre-push` (`git config core.hooksPath .githooks`) so CI stays fast and focused on high-stakes merge/release gates.
2. **Least-privilege `permissions:`:** Always declare an explicit top-level `permissions:` block (e.g. `permissions: { contents: read }`) and grant elevated scopes (like `id-token: write`) only at the specific job that needs OIDC. Never use `permissions: write-all`.
3. **Pin third-party actions:** Reference third-party actions by full commit SHA (or immutable release tag when SHA is unavailable in-repo), never `@main` or `@master`.
4. **OIDC over static keys:** Authenticate cloud deploys with OIDC (`id-token: write`) and GitHub Environments with required reviewers for production.

## Hardened Multi-Stage Dockerfiles
1. **Pin base images:** Never use `:latest`; pin an explicit version tag (and digest where practical), e.g. `FROM golang:1.24-alpine`.
2. **Non-root `USER`:** Create and switch to a non-root `USER` (e.g. `USER nonroot:nonroot` or `USER 65532:65532`) before `ENTRYPOINT`/`CMD`.
3. **Zero secrets in `ARG`/`ENV`:** Never pass passwords, tokens, API keys, or private keys via `ARG` or `ENV` (they persist in image layers). Use BuildKit `--mount=type=secret` for build-time credentials.
4. **No `curl | sh` & add `HEALTHCHECK`:** Avoid piping remote scripts directly to a shell, and define a `HEALTHCHECK` instruction for networked services.
