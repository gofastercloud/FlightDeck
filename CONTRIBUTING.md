# Contributing to BorderSquirrel

Thanks for wanting to help out! BorderSquirrel (`bsq`, with `flightdeck` symlink compatibility) is a single zero-dependency Go binary, so keeping the codebase small, fast, and easy to reason about matters a lot.

## Getting Started

1. Make sure you have **Go 1.24+** installed.
2. Clone the repo and enable the local `pre-push` hook so vet and race tests run before you push:

```bash
git clone https://github.com/gofastercloud/bordersquirrel.git
cd bordersquirrel
git config core.hooksPath .githooks
```

## Making Changes

- **Keep PRs focused:** Smaller, single-purpose PRs are much easier to review and merge cleanly.
- **Zero external dependencies:** BorderSquirrel builds from the Go standard library alone (`go.mod` has no third-party runtime dependencies). Please keep it that way.
- **Follow existing style:** Run `gofmt`, `go vet ./...`, and `go test -race -count=1 ./...` before opening a PR. (On Linux `arm64` hosts where `-race` stdlib compiles can be slow or unsupported, `.githooks/pre-push` probes a single package first and falls back cleanly.)
- **Cross-compile check:** Verify Linux ARM64 builds still pass:
  ```bash
  GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build ./...
  ```
- **Australian spelling:** Prose, docs, and comments use Australian spelling (`initialise`, `serialised`, `behaviour`, `recognise`, etc.).

## Reporting Bugs & Suggesting Features

Open a GitHub Issue with what you ran, what you expected, and what actually happened (output from `bsq doctor` and `bsq --version` — or the `flightdeck` symlink — helps heaps).
