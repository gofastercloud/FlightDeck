# ADR-001: Pure Go 1.24 Stdlib and Zero External Dependencies

- **Status:** Accepted
- **Date:** 2026-12-11

## Context
BorderSquirrel (`bsq`) operates across developer macOS workstations (`darwin/arm64`) and headless Raspberry Pi nodes (`linux/arm64` `hobby-pi` hosts). It acts as a local control plane for multi-agent coding sessions, terminal multiplexing, cryptographic policy enforcement, WebAuthn step-up verification, and Declarative Web Push. Introducing third-party Go modules, CGo bindings, or Node.js frontend toolchains increases supply-chain attack surface, complicates cross-compilation, and slows local builds. At `go.mod:1-3`, the module declares `go 1.24` with zero `require` directives.

## Decision
The entire `bsq` binary (`cmd/bsq/main.go:1-16`) is implemented in pure Go 1.24 standard library with `CGO_ENABLED=0` and zero external Go module dependencies:
- **Cryptography & Auth:** HMAC-SHA256 `WorktreeGrant` signing (`internal/policy/grant.go:6-55`), ES256 P-256 WebAuthn verification (`internal/web/webauthn.go:4-44`), and VAPID + AES-128-GCM Encrypted Content-Encoding (`internal/webpush/sender.go:1-50`) are built directly on `crypto/*`.
- **Persistence:** Append-only JSONL storage uses `os.File`, `syscall.Flock`, `hash/crc32`, and `encoding/json` (`internal/ledger/store.go:4-30`).
- **Asset Delivery:** Acorn cartridges (`internal/acorn/embed.go:8-18`) and the vanilla PWA (`internal/web/static/`) are compiled into the binary via `embed.FS`.

## Consequences
- **Positive:** Single static binary deployment with zero runtime dependencies; deterministic cross-compilation to `linux/arm64` and `darwin/arm64`; zero third-party CVE churn in `go.mod`.
- **Negative:** Complex protocols such as WebAuthn CBOR/COSE parsing (`internal/web/webauthn.go:27-44`), HTTP/ECE encryption (`internal/webpush/ece.go`), and shell lexing (`internal/policy/shell_lex.go`) must be maintained in-house with thorough unit test coverage.
- **Operational:** All contributor PRs adding any `require` entry to `go.mod` are rejected by policy unless an explicit ADR supersedes this decision.

## Alternatives Considered
- **Adopt third-party libraries (e.g. `go-webauthn`, `cobra`, `modernc.org/sqlite`):** Rejected because transitive dependency trees inflate binary size, introduce supply-chain review overhead, and complicate `CGO_ENABLED=0` static builds on `hobby-pi`. Revisited only if a future protocol requires cryptographic primitives absent from the Go standard library.
- **Separate Node.js frontend build for `bsq web`:** Rejected because requiring `npm` or Vite on `hobby-pi` or developer hosts breaks single-binary ergonomics.
