#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
DESKTOP_DIR="$(dirname "$SCRIPT_DIR")"
REPO_ROOT="$(dirname "$DESKTOP_DIR")"
BIN_DIR="$DESKTOP_DIR/src-tauri/binaries"

TARGET_TRIPLE="${1:-}"
if [ -z "$TARGET_TRIPLE" ]; then
  TARGET_TRIPLE="$(rustc -vV | awk '/^host:/ {print $2}')"
fi

case "$TARGET_TRIPLE" in
  aarch64-apple-darwin)
    GOOS=darwin; GOARCH=arm64; EXT="" ;;
  x86_64-apple-darwin)
    GOOS=darwin; GOARCH=amd64; EXT="" ;;
  x86_64-unknown-linux-gnu)
    GOOS=linux; GOARCH=amd64; EXT="" ;;
  aarch64-unknown-linux-gnu)
    GOOS=linux; GOARCH=arm64; EXT="" ;;
  x86_64-pc-windows-msvc)
    GOOS=windows; GOARCH=amd64; EXT=".exe" ;;
  *)
    echo "Unsupported Tauri target triple: $TARGET_TRIPLE" >&2
    exit 1
    ;;
esac

mkdir -p "$BIN_DIR"
OUT_PATH="$BIN_DIR/akes-core-${TARGET_TRIPLE}${EXT}"

cd "$REPO_ROOT"
BUILD_COMMIT="$(git rev-parse HEAD 2>/dev/null || echo unknown)"
BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w -X=github.com/AVP-Dev/akes/internal/buildinfo.BuildCommit=${BUILD_COMMIT} -X=github.com/AVP-Dev/akes/internal/buildinfo.BuildDate=${BUILD_DATE}"

echo "Building AKES Core sidecar ($GOOS/$GOARCH) -> $OUT_PATH"
CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" go build -buildvcs=true -trimpath -ldflags="$LDFLAGS" -o "$OUT_PATH" ./cmd/akes
chmod +x "$OUT_PATH" 2>/dev/null || true
