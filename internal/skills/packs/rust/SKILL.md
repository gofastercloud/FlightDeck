---
name: rust
description: Idiomatic Rust ownership, error handling, cargo check/clippy/fmt, and safety.
category: language
---

# Rust Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Idioms & Design
- Embrace ownership and borrowing: accept `&str` / `&[T]` rather than `&String` / `&Vec<T>`, and clone only when ownership is genuinely required.
- Model errors with `Result<T, E>` and `?`; reserve `unwrap()` / `expect()` for tests or proven invariants.
- Keep `unsafe` blocks minimal, isolated, and documented with explicit `// SAFETY:` invariants.

## Tooling & Verification
- Run `cargo check --message-format=short` as a fast blocking compile gate.
- Run `cargo clippy --message-format=short` for lint hygiene and `cargo fmt -- --check` for consistent formatting.
- Verify behaviour with `cargo test`; keep `Cargo.lock` committed for binaries.
- LSP: `rust-analyzer`.

## Security & Pitfalls
- Avoid `std::process::Command::new("sh")`; pass executable and arguments directly.
- Use checked arithmetic or saturating operations where integer overflow on untrusted input could misbehave.
- Prefer bounded channels and explicit timeouts in async (`tokio`) tasks to prevent backpressure deadlocks.
