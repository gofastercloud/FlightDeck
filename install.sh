#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LOCAL_BIN="$HOME/.local/bin"
DEST="$LOCAL_BIN/flightdeck"

mkdir -p "$LOCAL_BIN"

if command -v go >/dev/null 2>&1; then
  (cd "$REPO_DIR" && go build -trimpath -ldflags="-s -w" -o "$DEST" ./cmd/flightdeck)
elif [ -x "$DEST" ]; then
  printf 'go not found in PATH; using existing %s\n' "$DEST"
else
  printf 'Error: go is required to build flightdeck (or place a prebuilt binary at %s).\n' "$DEST" >&2
  exit 1
fi

chmod +x "$DEST"
"$DEST" install --bin "$DEST"
