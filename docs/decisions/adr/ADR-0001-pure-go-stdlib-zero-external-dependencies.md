---
id: ADR-0001
title: Pure Go 1.24 Standard Library and Zero External Dependencies
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
tags:
  - architecture
  - stdlib
  - supply-chain
  - portability
links:
  - NFR-001
  - architecture/adrs/ADR-001-pure-go-stdlib-zero-deps.md
  - architecture/principles.md
source: backfill
inferred: true
confidence: high
evidence:
  - "go.mod:1-3"
  - "cmd/bsq/main.go:1-16"
  - "internal/acorn/embed.go:1-18"
  - "internal/acorn/governance_check.go:97-141"
  - "internal/bsq/gh_app.go:53-60"
---

# ADR-0001: Pure Go 1.24 Standard Library and Zero External Dependencies

## Context

BorderSquirrel (`bsq`) runs directly on developer macOS (`darwin/arm64`) workstations and headless `linux/arm64` hosts where it supervises privileged agent sessions, verifies cryptographic grants, and interacts with GitHub and local Rex sockets. Introducing third-party Go modules or a Node.js frontend build chain would expand the supply-chain attack surface, complicate cross-compilation (`CGO_ENABLED=0`), and break offline or restricted-host installations.

## Decision

Keep `go.mod` strictly dependency-free (`go.mod:1-3`), implementing all CLI commands, HTTP/SSE serving, WebAuthn ES256 verification, RFC 8030 Web Push encryption, GitHub App RS256 JWT signing (`internal/bsq/gh_app.go:53-60`), YAML governance frontmatter parsing (`internal/acorn/governance_check.go:97-141`), and embedded PWA/Acorn assets (`internal/acorn/embed.go:1-18`) using only the Go 1.24 standard library.

## Consequences

- **Positive:** Single static `CGO_ENABLED=0` binary for `darwin/arm64` and `linux/arm64`; zero transitive dependency CVEs; zero Node.js/npm toolchain required; instant offline builds and tests.
- **Negative:** Focused parsers (such as YAML frontmatter and Mermaid structural validation) and cryptographic helpers (WebAuthn CBOR/COSE, ECE) must be maintained and unit-tested directly inside the repository.

## Alternatives Considered

- **Adopt third-party Go libraries (`cobra`, `yaml.v3`, `go-github`, `go-webauthn`):** Rejected because each pulls a deep transitive dependency graph and weakens the single-binary supply-chain guarantee.
- **Split the mobile PWA into a separate React/Vite Node.js frontend:** Rejected because it requires a dual-toolchain build pipeline and complicates embedding and air-gapped deployment.
