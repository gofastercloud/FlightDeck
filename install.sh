#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LOCAL_BIN="$HOME/.local/bin"
DEST="$LOCAL_BIN/bsq"
SHIM="$LOCAL_BIN/flightdeck"

mkdir -p "$LOCAL_BIN"

if command -v go >/dev/null 2>&1; then
  VERSION="$(git -C "$REPO_DIR" describe --tags --always --dirty 2>/dev/null || echo dev)"
  (cd "$REPO_DIR" && go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o "$DEST" ./cmd/bsq)
elif [ -x "$DEST" ]; then
  printf 'go not found in PATH; using existing %s\n' "$DEST"
else
  printf 'Error: go is required to build bsq (or place a prebuilt binary at %s).\n' "$DEST" >&2
  exit 1
fi

chmod +x "$DEST"
ln -sfn bsq "$SHIM"
"$DEST" install --bin "$DEST"
