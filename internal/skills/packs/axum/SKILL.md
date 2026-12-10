---
name: axum
description: Axum HTTP services in Rust, Tower middleware, extractors, and error handling.
category: framework
---

# Axum Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Architecture & Idioms
- Share application dependencies via `State<Arc<AppState>>` (or `FromRef` sub-states) rather than global mutable singletons.
- Implement `IntoResponse` for a domain `AppError` enum so handlers use `?` cleanly without leaking internal error details to clients.
- Compose cross-cutting concerns (timeouts, tracing, compression, rate limits) with `tower` / `tower-http` layers.

## Tooling & Testing
- Verify with `cargo check --message-format=short`, `cargo clippy --message-format=short`, and `cargo fmt -- --check`.
- Test routers in-process using `tower::ServiceExt::oneshot` without binding real TCP ports.

## Pitfalls & Security
- Order extractors carefully: body-consuming extractors (`Json<T>`, `Bytes`) must come last in handler signatures.
- Configure `DefaultBodyLimit` and `TimeoutLayer` so oversized payloads or slow clients cannot exhaust memory or tasks.
- Never block Tokio worker threads with synchronous I/O or heavy CPU work; offload to `tokio::task::spawn_blocking`.
