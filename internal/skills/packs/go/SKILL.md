---
name: go
description: Idiomatic Go engineering, stdlib-first patterns, tooling, and concurrency safety.
category: language
---

# Go Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Idioms & Design
- Prefer the standard library before adding third-party dependencies; keep packages small and cohesive.
- Accept interfaces, return concrete structs; define narrow interfaces at the consumer side.
- Propagate `context.Context` as the first parameter on I/O, RPC, and cancellable operations; never store contexts in structs.
- Handle every error explicitly with `fmt.Errorf("action: %w", err)` and inspect with `errors.Is` / `errors.As`.

## Tooling & Verification
- Format with `gofmt` (`gofmt -l`); run `go vet ./...` as a blocking gate before pushing.
- Use `go test -race -count=1 ./...` for concurrency verification; run `staticcheck ./...` or `golangci-lint run` when configured.
- LSP: `gopls`.

## Security & Pitfalls
- Avoid `exec.Command("sh", "-c", ...)`; pass binary and arguments separately to `exec.CommandContext`.
- Close `http.Response.Body`, files, and rows with `defer` after checking errors; bound response/input sizes with `io.LimitReader`.
- Never leak goroutines: tie background loops to `ctx.Done()` or an explicit shutdown channel.
