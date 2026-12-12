# Security and Trust Viewpoint (SABSA)

This viewpoint maps BorderSquirrel's SABSA security attributes, explicit trust boundaries, authentication surfaces, and secret isolation controls, aligning directly with the repository threat model in [security/README.md](../../security/README.md).

## 1. SABSA Trust Attributes

| Attribute | Architectural Realisation | Code Anchor |
| :--- | :--- | :--- |
| **Fail-Closed Authorisation** | Unrecognised, expired, or unsigned `WorktreeGrant` manifests deny all writes and shell mutations in-process. | `internal/policy/policy.go:35-60` |
| **Least Privilege & Containment** | Builders are restricted to explicit `AllowedGlobs` inside canonicalised `filepath.EvalSymlinks` worktree roots; `Critic` and `CoS` cannot edit repo code. | `internal/policy/grant.go:41-55` |
| **Cryptographic Non-Repudiation** | Human approvals record sanitised `BSQ-Approved-By` trailers (`Principal.ApprovedByTrailer`) backed by ES256 WebAuthn assertions. | `internal/web/auth.go:37-50`, `internal/web/webauthn.go:27-44` |
| **Credential Isolation** | Ephemeral secrets load from `0600` files into mutable byte slices zeroed via `Scrub`. | `internal/bsq/secrets.go:19-45` |
| **Input Canonicalisation** | Doc browser and Acorn verifiers resolve symlinks and enforce root containment (`ErrDocForbidden`, `MaxDocBytes = 512 KiB`). | `internal/web/browse.go:20-50`, `internal/acorn/verifier.go:45-68` |

## 2. Explicit Trust Boundaries

1. **TB-1 — Untrusted Repo / Prompt Content → Agent Runtime (`TM-ACP-001`..`TM-ACP-003`):**
   - Untrusted repository files and external PR diffs enter `agy` and `claude` agent context windows.
   - **Control:** `PreToolUse` hooks evaluate all tool actions and release tags in-process via `EvaluatePolicy` (`internal/policy/policy.go:35-60`) and `EvaluateSemVerGuard` (`internal/policy/semver_guard.go:289-305`), and Critics run in read-only plan mode (`internal/gate/critic.go:30-45`) with disallowed write tools.
2. **TB-2 — Agent Process → Host Filesystem & GitHub (`TM-GOV-001`..`TM-GOV-004`):**
   - `agy` and `claude` builders invoke tools under `PreToolUse` hooks.
   - **Control:** `WorktreeGrant` HMAC-SHA256 signatures prevent role spoofing; `MergeQueue` enforces `HeadSHA` parity with `--match-head-commit` (`internal/gate/mq.go:38-45`) and zero-context Critic verification (`internal/gate/critic.go:30-45`).
3. **TB-3 — Tailnet / Loopback Browser → `bsq web` (`TM-WEB-001`..`TM-WEB-005`, `TM-HCP-001`, `TM-HCP-003`):**
   - Mobile PWA traffic arrives over loopback (`127.0.0.1:19501`) or Tailscale Serve HTTPS.
   - **Control:** `ErrNonLoopbackBind` blocks accidental wildcard exposure (`internal/web/server.go:32`); `TailscaleHeaderIdentity` extracts `Tailscale-User-Login` (`internal/web/middleware.go:29-47`); Host/Origin middleware blocks DNS rebinding and CSRF; `WebAuthn` enforces ES256 `UP | UV` flags (`internal/web/webauthn.go:32-34`) with `ResidentKey: "preferred"` (`internal/web/webauthn.go:295`); `bsq doctor` flags public Tailscale Funnel with noop auth (`security/README.md:47`).
4. **TB-4 — External Packs & Remote Rex Hosts (`TM-EXT-001`..`TM-EXT-003`):**
   - `--org-pack` policies, GitHub App tokens, and remote Rex RPC (`hobby-pi`).
   - **Control:** `OrgPackPolicy` enforces monotonic `ForbiddenGlobs` and `RequiredChecks` (`internal/policy/org_pack.go:23-45`) with symlink-escape rejection and `64 KiB` layer caps (`internal/standards/loader.go:13-14`).

## 3. Secret-Handling Boundaries

- **HMAC Grant Signing Key:** Stored outside worktrees on the host; `PolicyRequest.GrantKeyPath` (`internal/policy/policy.go:47`) is denied to builder reads/writes.
- **Ephemeral Secret Bundles (`internal/bsq/secrets.go:17-45`):** Bounded at `maxSecretEnvBytes = 1 MiB`, loaded from `0600` files, exposed only by key name (`Keys()`), and scrubbed from memory after child process launch.
- **Web Push Payloads (`internal/webpush/sender.go:19-50`):** Encrypted via RFC 8291 AES-128-GCM with VAPID auth; payloads carry `ApprovalID`, `Session`, and `DeepLink` metadata only—never raw terminal buffers or secrets (`security/README.md:41`).
