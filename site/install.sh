#!/bin/sh
set -eu

REPO="gofastercloud/bordersquirrel"
INSTALL_DIR="${HOME}/.local/bin"
BINARY_NAME="bsq"
SHIM_NAME="flightdeck"

fail() {
  printf 'error: %s\n' "$1" >&2
  exit 1
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || fail "required command not found: $1"
}

need_cmd uname
need_cmd curl
need_cmd tar
need_cmd awk
need_cmd mktemp

UNAME_S=$(uname -s)
case "$UNAME_S" in
  Darwin) OS="darwin" ;;
  Linux)  OS="linux" ;;
  *)      fail "unsupported operating system: ${UNAME_S} (supported: Darwin, Linux)" ;;
esac

UNAME_M=$(uname -m)
case "$UNAME_M" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64)  ARCH="amd64" ;;
  *)             fail "unsupported architecture: ${UNAME_M} (supported: arm64, aarch64, x86_64, amd64)" ;;
esac

REQ_VERSION="${BSQ_VERSION:-${FLIGHTDECK_VERSION:-}}"
if [ -n "$REQ_VERSION" ]; then
  RAW_VER="${REQ_VERSION#v}"
  RAW_VER="${RAW_VER#V}"
  [ -n "$RAW_VER" ] || fail "BSQ_VERSION/FLIGHTDECK_VERSION is empty"
  TAG="v${RAW_VER}"
  VERSION="$RAW_VER"
else
  RELEASE_API="https://api.github.com/repos/${REPO}/releases/latest"
  TAG=$(curl -fsSL -H "Accept: application/vnd.github+json" "$RELEASE_API" | awk -F'"' '/"tag_name":/ { print $4; exit }')
  [ -n "$TAG" ] || fail "could not determine latest release tag from ${RELEASE_API}"
  VERSION="${TAG#v}"
  VERSION="${VERSION#V}"
fi

ARCHIVE="bsq_${VERSION}_${OS}_${ARCH}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"

WORK_DIR=$(mktemp -d)
cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT INT TERM

printf 'Downloading %s (%s/%s)...\n' "$TAG" "$OS" "$ARCH"
curl -fsSL -o "${WORK_DIR}/checksums.txt" "${BASE_URL}/checksums.txt" || fail "failed to download checksums.txt for ${TAG}"
curl -fsSL -o "${WORK_DIR}/${ARCHIVE}" "${BASE_URL}/${ARCHIVE}" || fail "failed to download ${ARCHIVE} for ${TAG}"

EXPECTED_SUM=$(awk -v target="$ARCHIVE" '$2 == target || $2 == ("*" target) { print $1; exit }' "${WORK_DIR}/checksums.txt")
[ -n "$EXPECTED_SUM" ] || fail "checksums.txt has no entry for ${ARCHIVE}"

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL_SUM=$(sha256sum "${WORK_DIR}/${ARCHIVE}" | awk '{ print $1 }')
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL_SUM=$(shasum -a 256 "${WORK_DIR}/${ARCHIVE}" | awk '{ print $1 }')
else
  fail "neither sha256sum nor shasum is available to verify checksum"
fi

if [ "$ACTUAL_SUM" != "$EXPECTED_SUM" ]; then
  fail "SHA-256 mismatch for ${ARCHIVE} (expected ${EXPECTED_SUM}, got ${ACTUAL_SUM})"
fi

tar -xzf "${WORK_DIR}/${ARCHIVE}" -C "$WORK_DIR" "$BINARY_NAME" || fail "failed to extract ${BINARY_NAME} from ${ARCHIVE}"

mkdir -p "$INSTALL_DIR"
cp "${WORK_DIR}/${BINARY_NAME}" "${INSTALL_DIR}/${BINARY_NAME}"
chmod +x "${INSTALL_DIR}/${BINARY_NAME}"
ln -sfn "$BINARY_NAME" "${INSTALL_DIR}/${SHIM_NAME}"

printf 'Installed %s %s to %s/%s (compatibility symlink: %s/%s -> %s)\n' "$BINARY_NAME" "$TAG" "$INSTALL_DIR" "$BINARY_NAME" "$INSTALL_DIR" "$SHIM_NAME" "$BINARY_NAME"

case ":${PATH:-}:" in
  *":${INSTALL_DIR}:"*) ;;
  *)
    printf '\nAdd %s to your PATH:\n' "$INSTALL_DIR"
    printf '  export PATH="$HOME/.local/bin:$PATH"\n'
    ;;
esac

printf '\nNext: run `bsq up` in any repository to launch your BorderSquirrel workspace.\n'
