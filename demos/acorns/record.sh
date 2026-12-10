#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT_DIR="$REPO_ROOT/demos/acorns"
OUT_DIR="$REPO_ROOT/site/media"
BIN_DIR="/tmp/bsq-demo-bin"
HOME_DIR="/tmp/bsq-demo-home"
FIXTURE_DIR="/tmp/bordersquirrel-demo"
RECORD_PY="${DEMO_BUILDER_SCRIPT:-$HOME/.gemini/config/skills/demo-builder/scripts/record_demo.py}"

cleanup() {
  rm -rf "$BIN_DIR" "$HOME_DIR" "$FIXTURE_DIR"
}
trap cleanup EXIT

# 1. Build fresh local bsq binary outside the repository
mkdir -p "$BIN_DIR" "$HOME_DIR/.gemini/config/rules" "$HOME_DIR/.local/state/bsq"
go build -o "$BIN_DIR/bsq" "$REPO_ROOT/cmd/bsq"

if command -v rex >/dev/null 2>&1; then
  ln -sf "$(command -v rex)" "$BIN_DIR/rex"
fi

# 2. Prepare clean OSS fixture workspace
rm -rf "$FIXTURE_DIR"
mkdir -p "$FIXTURE_DIR/src" "$FIXTURE_DIR/security"

cat <<'EOF' > "$FIXTURE_DIR/src/auth.go"
package src

func VerifyToken(token string) bool {
	return len(token) > 0
}
EOF

cat <<'EOF' > "$FIXTURE_DIR/security/threat-model.md"
# Threat Model — Sample Service

- **ASI01 / STRIDE Elevation of Privilege** (`ATT&CK: T1078`): Token check in `src/auth.go:99` lacks signature verification.
EOF

# 3. Record storyboard via demo-builder
python3 "$RECORD_PY" \
  "$SCRIPT_DIR/storyboard.json" \
  --out-dir "$OUT_DIR" \
  --crf 26 \
  --keep-tape

# 4. Move generated .tape and rename poster PNG to site/media/acorns-demo-poster.png
if [ -f "$OUT_DIR/acorns-demo.tape" ]; then
  mv -f "$OUT_DIR/acorns-demo.tape" "$SCRIPT_DIR/acorns-demo.tape"
  sed -i.bak 's|^Output .*|Output "acorns-demo.raw.mp4"|' "$SCRIPT_DIR/acorns-demo.tape"
  rm -f "$SCRIPT_DIR/acorns-demo.tape.bak"
fi
if [ -f "$OUT_DIR/acorns-demo.png" ]; then
  mv -f "$OUT_DIR/acorns-demo.png" "$OUT_DIR/acorns-demo-poster.png"
fi

ls -lh "$OUT_DIR/acorns-demo"*
