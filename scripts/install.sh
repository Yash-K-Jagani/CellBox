#!/usr/bin/env bash
set -euo pipefail

REPO="Yash-K-Jagani/CellBox"
BIN_DIR="${CELLBOX_BIN_DIR:-/usr/local/bin}"

if command -v go >/dev/null 2>&1; then
  echo "Building cellbox from source..."
  TMP_DIR="$(mktemp -d)"
  trap 'rm -rf "$TMP_DIR"' EXIT
  git clone --depth 1 "https://github.com/${REPO}.git" "$TMP_DIR/CellBox"
  (cd "$TMP_DIR/CellBox" && go build -o "${BIN_DIR}/cellbox" ./cmd/cellbox)
  echo "Installed cellbox to ${BIN_DIR}/cellbox"
  exit 0
fi

echo "Go toolchain not found. Install Go 1.22+ or download a release from https://github.com/${REPO}/releases"
exit 1
