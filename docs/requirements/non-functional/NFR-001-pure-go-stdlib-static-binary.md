---
id: NFR-001
title: Pure Go 1.24 Stdlib Static Binary with Zero External Dependencies
status: proposed
date: 2026-12-11
owners:
  - cto
  - software-architect
tags:
  - portability
  - build
  - supply-chain
  - stdlib
links:
  - ADR-0001
  - architecture/principles.md
  - architecture/views/operations-nfrs-view.md
source: backfill
inferred: true
confidence: high
evidence:
  - "go.mod:1-3"
  - "cmd/bsq/main.go:1-16"
  - "internal/acorn/embed.go:1-18"
---

# NFR-001: Pure Go 1.24 Stdlib Static Binary with Zero External Dependencies

## Requirement Statement

BorderSquirrel (`bsq`) MUST compile as a single static binary (`CGO_ENABLED=0`) using only the Go 1.24 standard library with zero third-party module dependencies in `go.mod`, targeting both macOS (`darwin/arm64`) workstations and headless `linux/arm64` hosts without external runtime toolchains (such as Node.js or Python).

## Measurable Targets

| Metric | Target | Enforcement / Verification |
| :--- | :--- | :--- |
| External Go module dependencies | `0` (`go.mod` contains only `module` and `go` directives) | `go.mod:1-3` |
| Static compilation | `CGO_ENABLED=0 go build ./cmd/bsq` succeeds on `darwin/arm64` and `linux/arm64` | `cmd/bsq/main.go:1-16` |
| Embedded assets | All built-in Acorn cartridges, skills, and PWA assets bundled via `embed.FS` | `internal/acorn/embed.go:1-18` |
| Supply-chain surface | Zero npm/node build step; zero transitive Go CVEs | `go.mod:1-3` |

## Failure Boundary & Trade-Offs

- Cryptography (HMAC-SHA256, RSA JWT signing, WebAuthn ES256, AES-128-GCM ECE), YAML frontmatter parsing, and HTTP/SSE serving are implemented directly with Go stdlib packages, keeping binary builds deterministic and offline-capable at the cost of maintaining focused stdlib parsers.
