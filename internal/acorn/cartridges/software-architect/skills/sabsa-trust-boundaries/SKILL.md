---
name: sabsa-trust-boundaries
description: Apply SABSA security and trust attributes, explicit trust boundaries, authentication/authorisation surfaces, and secret isolation to software architectures.
---

# SABSA Trust Boundaries & Security Attributes

Integrate SABSA security-architecture attributes directly into system design rather than bolting security on afterwards.

## Required Trust-Boundary Analysis
1. **Explicit Trust Boundaries:** Name every boundary separating untrusted inputs, local user processes, privileged daemons, worktrees/sandboxes, and external remotes.
2. **Authentication & Authorisation Surfaces:** Document how identity is established and verified at every boundary crossing (e.g. peer UID/PID checks, signed manifests, capability grants, token scopes) and where fail-closed defaults apply.
3. **Secret & Credential Isolation:** Specify where secrets live, how environment allowlists strip credentials from untrusted subprocesses, and ensure secrets never enter logs, prompts, or version-controlled artefacts.
4. **Input Validation & Containment:** Detail path-canonicalisation, symlink-escape prevention, bounded reads, and schema validation at every parser/IPC boundary (citing `file:line` anchors in existing codebases).
5. **Threat-Model Alignment:** Cross-reference `security/` threat models when present so architectural mitigations and residual risks remain consistent.
