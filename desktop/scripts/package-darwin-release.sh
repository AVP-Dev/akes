#!/usr/bin/env bash
set -euo pipefail

# Packages /Applications/AKES.app (or freshly built desktop bundle) into
# dist/akes-desktop-darwin-<arch>.tar.gz + dist/akes-desktop-SHA256SUMS.txt
# for attachment to GitHub Releases.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
DESKTOP_DIR="$(dirname "$SCRIPT_DIR")"
REPO_ROOT="$(dirname "$DESKTOP_DIR")"
OUT_DIR="${1:-$REPO_ROOT/dist}"

ARCH="$(uname -m)"
case "$ARCH" in
  arm64) TAR_ARCH="arm64" ;;
  x86_64) TAR_ARCH="amd64" ;;
  *) echo "Unsupported macOS arch: $ARCH" >&2; exit 1 ;;
esac

ASSET_NAME="akes-desktop-darwin-${TAR_ARCH}.tar.gz"
APP_SOURCE="/Applications/AKES.app"

if [ ! -d "$APP_SOURCE" ]; then
  echo "Missing $APP_SOURCE; build/install AKES.app first" >&2
  exit 1
fi

"$DESKTOP_DIR/scripts/prepare-sidecar.sh"
(cd "$DESKTOP_DIR/src-tauri" && cargo build --release)

cp "$DESKTOP_DIR/src-tauri/target/release/akes-desktop" "$APP_SOURCE/Contents/MacOS/akes-desktop"
cp "$DESKTOP_DIR/src-tauri/binaries/akes-core-"* "$APP_SOURCE/Contents/MacOS/akes-core"
chmod +x "$APP_SOURCE/Contents/MacOS/akes-desktop" "$APP_SOURCE/Contents/MacOS/akes-core"
PKG_VER="$(sed -n 's/^version = "\(.*\)"/\1/p' "$DESKTOP_DIR/src-tauri/Cargo.toml" | head -n1)"
if [ -n "$PKG_VER" ]; then
  plutil -replace CFBundleShortVersionString -string "$PKG_VER" "$APP_SOURCE/Contents/Info.plist"
  plutil -replace CFBundleVersion -string "$PKG_VER" "$APP_SOURCE/Contents/Info.plist"
fi
codesign --force --deep --sign - "$APP_SOURCE"
codesign --verify --deep --strict "$APP_SOURCE"

mkdir -p "$OUT_DIR"
COPYFILE_DISABLE=1 tar -C /Applications -czf "$OUT_DIR/$ASSET_NAME" AKES.app
(cd "$OUT_DIR" && shasum -a 256 "$ASSET_NAME" > akes-desktop-SHA256SUMS.txt)
echo "Packaged $OUT_DIR/$ASSET_NAME"
cat "$OUT_DIR/akes-desktop-SHA256SUMS.txt"
