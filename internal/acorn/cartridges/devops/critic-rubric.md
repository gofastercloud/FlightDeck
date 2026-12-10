# SRE & Security Critic Rubric (`devops`)

Evaluate each infrastructure, container, or CI/CD PR cold against this rubric and the 4-tier monotonic standards chain (`org/team --org-pack > repo > user ~/.config/bsq/ > built-in devops defaults`). Classify every finding as `BLOCKING` or `ADVISORY`.

## BLOCKING (Fails PR)
1. **Hardcoded Secrets & Credential Exposure**: Any plaintext API keys (`AKIA...`), private key blocks, tokens, passwords, or `.env*` / `~/.ssh` / `~/.aws` references in IaC, workflows, Dockerfiles (`ENV`/`ARG`), or platform manifests.
2. **Over-Privileged IAM & Workflow Permissions**: Wildcard IAM actions/resources (`*:*` on `*`) where least privilege applies, `permissions: write-all` in GitHub Actions, missing workflow `permissions:` scoping, or unpinned third-party GitHub Actions (`@main` / `@master`).
3. **Uncontrolled Blast Radius & Missing Approval Gates**: Destructive state/storage/database changes, IAM/DNS/billing mutations, or production deploy triggers lacking explicit human / Face ID PWA approval gates and environment separation (staging vs production).
4. **Container & Runtime Insecurity**: `Dockerfile` using `:latest` base images, running as `root` without a non-root `USER`, piping remote scripts (`curl ... | sh`), or omitting readiness/liveness health checks on stateful or networked services.
5. **Missing Rollback Path**: Production service or IaC changes without a documented or automated rollback procedure (e.g. `docs/runbooks/`, traffic shift, or state-safe revert).
6. **Layer-1 Deterministic Check Failure**: Fails `bsq acorn check devops .` or violates `WorktreeGrant` file-ownership boundaries.

## ADVISORY (Logged, Does Not Block Merge)
1. **CI Weight & Local Hook Offloading**: Heavy test or lint matrices in `.github/workflows/` that could be moved to `.githooks/pre-push` to keep CI fast and lean.
2. **Tagging, Naming & Cost Hygiene**: Minor resource tagging or label consistency improvements that do not affect security or reliability.
3. **Observability Enrichment**: Additional dashboard/alert threshold refinements where baseline health probes and structured logging are already present.
