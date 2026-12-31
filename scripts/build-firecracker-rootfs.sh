#!/usr/bin/env bash
set -euo pipefail

OUT_IMG="${1:-rootfs.ext4}"
SIZE_MB="${2:-512}"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

echo "Building static cellbox-guest..."
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o "$TMP_DIR/cellbox-guest" ./cmd/cellbox-guest

dd if=/dev/zero of="$OUT_IMG" bs=1M count="$SIZE_MB" status=none
mkfs.ext4 -F "$OUT_IMG" >/dev/null

MNT="$TMP_DIR/mnt"
mkdir -p "$MNT"
mount -o loop "$OUT_IMG" "$MNT"
trap 'umount "$MNT" || true; rm -rf "$TMP_DIR"' EXIT

mkdir -p "$MNT/usr/local/bin" "$MNT/workspace" "$MNT/tmp"
cp "$TMP_DIR/cellbox-guest" "$MNT/usr/local/bin/cellbox-guest"
chmod +x "$MNT/usr/local/bin/cellbox-guest"
echo "Created Firecracker rootfs image: $OUT_IMG (${SIZE_MB}MB)"
