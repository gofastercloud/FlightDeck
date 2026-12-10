---
name: hyperscalers-iac
description: AWS, GCP, Azure, Terraform, and OpenTofu IaC guardrails with OIDC federation, state locking, least-privilege IAM, and blast-radius isolation.
category: devops
---

# Hyperscalers & Infrastructure-as-Code (`hyperscalers-iac`)

## Core Invariants
1. **Plan before apply:** Always run `terraform plan` / `tofu plan` / `cdk diff` / `sam deploy --no-execute-changeset` and review the resource diff before applying. Never auto-approve destructive changes in CI without explicit human / Face ID PWA sign-off.
2. **Remote state locking & encryption:** Store Terraform/OpenTofu state in encrypted remote backends with locking enabled (e.g. S3 + DynamoDB or native S3 lockfile, GCS versioning, Azure Blob lease). Never commit `*.tfstate` or `*.tfstate.backup` to Git.
3. **Least-privilege IAM & OIDC:** Use short-lived OIDC federation (GitHub OIDC -> AWS STS / GCP Workload Identity / Azure Federated Credentials) instead of long-lived static access keys. Avoid `*` actions or `*` resources in IAM policies.
4. **Blast-radius isolation:** Separate state files and accounts/projects by environment (`dev`, `staging`, `prod`) and lifecycle tier (shared network/IAM vs application compute). Protect stateful resources (`prevent_destroy = true` on databases, buckets, KMS keys).
5. **Consistent tagging:** Apply standard ownership tags (`environment`, `service`, `owner`, `managed_by = "terraform"|"tofu"|"cdk"`) across all provisioned resources.
