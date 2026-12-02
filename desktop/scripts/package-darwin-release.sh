#!/usr/bin/env bash
set -euo pipefail

# Packages AKES.app for macOS (<arch> = arm64 | amd64) into
# <out_dir>/akes-desktop-darwin-<arch>.tar.gz + <out_dir>/akes-desktop-SHA256SUMS.txt.
# Also updates /Applications/AKES.app if INSTALL_TO_APPLICATIONS=1.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
DESKTOP_DIR="$(dirname "$SCRIPT_DIR")"
REPO_ROOT="$(dirname "$DESKTOP_DIR")"
OUT_DIR="${1:-$REPO_ROOT/dist}"

TARGET_TRIPLE="${2:-}"
if [ -z "$TARGET_TRIPLE" ]; then
  case "$(uname -m)" in
    arm64) TARGET_TRIPLE="aarch64-apple-darwin" ;;
    x86_64) TARGET_TRIPLE="x86_64-apple-darwin" ;;
    *) echo "Unsupported macOS arch: $(uname -m)" >&2; exit 1 ;;
  esac
fi

case "$TARGET_TRIPLE" in
  aarch64-apple-darwin) TAR_ARCH="arm64" ;;
  x86_64-apple-darwin) TAR_ARCH="amd64" ;;
  *) echo "Unsupported target triple: $TARGET_TRIPLE" >&2; exit 1 ;;
esac

ASSET_NAME="akes-desktop-darwin-${TAR_ARCH}.tar.gz"
TAURI_DIR="$DESKTOP_DIR/src-tauri"

"$DESKTOP_DIR/scripts/prepare-sidecar.sh" "$TARGET_TRIPLE"
(cd "$TAURI_DIR" && cargo build --release --target "$TARGET_TRIPLE")

DESKTOP_BIN="$TAURI_DIR/target/$TARGET_TRIPLE/release/akes-desktop"
CORE_BIN="$TAURI_DIR/binaries/akes-core-$TARGET_TRIPLE"
if [ ! -f "$DESKTOP_BIN" ]; then
  echo "Missing built desktop binary: $DESKTOP_BIN" >&2
  exit 1
fi
if [ ! -f "$CORE_BIN" ]; then
  echo "Missing built sidecar binary: $CORE_BIN" >&2
  exit 1
fi

STAGE_DIR="$(mktemp -d)"
trap 'rm -rf "$STAGE_DIR"' EXIT
APP_BUNDLE="$STAGE_DIR/AKES.app"
mkdir -p "$APP_BUNDLE/Contents/MacOS" "$APP_BUNDLE/Contents/Resources"
cp "$TAURI_DIR/Info.plist" "$APP_BUNDLE/Contents/Info.plist"
cp "$TAURI_DIR/icons/icon.icns" "$APP_BUNDLE/Contents/Resources/icon.icns"
cp "$DESKTOP_BIN" "$APP_BUNDLE/Contents/MacOS/akes-desktop"
cp "$CORE_BIN" "$APP_BUNDLE/Contents/MacOS/akes-core"
chmod +x "$APP_BUNDLE/Contents/MacOS/akes-desktop" "$APP_BUNDLE/Contents/MacOS/akes-core"

PKG_VER="$(sed -n 's/^version = "\(.*\)"/\1/p' "$TAURI_DIR/Cargo.toml" | head -n1)"
PLIST="$APP_BUNDLE/Contents/Info.plist"
set_plist_string() {
  local key="$1" val="$2"
  plutil -replace "$key" -string "$val" "$PLIST" 2>/dev/null || plutil -insert "$key" -string "$val" "$PLIST"
}
set_plist_bool() {
  local key="$1" val="$2"
  plutil -replace "$key" -bool "$val" "$PLIST" 2>/dev/null || plutil -insert "$key" -bool "$val" "$PLIST"
}
set_plist_string CFBundleExecutable "akes-desktop"
set_plist_string CFBundleIdentifier "com.avpdev.akes"
set_plist_string CFBundleName "AKES"
set_plist_string CFBundleDisplayName "AKES"
set_plist_string CFBundlePackageType "APPL"
set_plist_string CFBundleInfoDictionaryVersion "6.0"
set_plist_string CFBundleIconFile "icon.icns"
set_plist_string CFBundleDevelopmentRegion "en"
set_plist_string LSMinimumSystemVersion "12.0"
set_plist_bool NSHighResolutionCapable YES
if [ -n "$PKG_VER" ]; then
  set_plist_string CFBundleShortVersionString "$PKG_VER"
  set_plist_string CFBundleVersion "$PKG_VER"
fi
plutil -lint "$PLIST"

codesign --force --deep --sign - "$APP_BUNDLE"
codesign --verify --deep --strict "$APP_BUNDLE"

mkdir -p "$OUT_DIR"
COPYFILE_DISABLE=1 tar -C "$STAGE_DIR" -czf "$OUT_DIR/$ASSET_NAME" AKES.app
(cd "$OUT_DIR" && shasum -a 256 "$ASSET_NAME" > akes-desktop-SHA256SUMS.txt)

if [ "${INSTALL_TO_APPLICATIONS:-0}" = "1" ]; then
  rm -rf /Applications/AKES.app.bak
  if [ -d /Applications/AKES.app ]; then
    mv /Applications/AKES.app /Applications/AKES.app.bak
  fi
  if cp -R "$APP_BUNDLE" /Applications/AKES.app; then
    codesign --force --deep --sign - /Applications/AKES.app
    codesign --verify --deep --strict /Applications/AKES.app
    rm -rf /Applications/AKES.app.bak
    LSREGISTER="/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
    [ -x "$LSREGISTER" ] && "$LSREGISTER" -f /Applications/AKES.app || true
    echo "Updated /Applications/AKES.app to v${PKG_VER:-unknown}"
  else
    [ -d /Applications/AKES.app.bak ] && mv /Applications/AKES.app.bak /Applications/AKES.app
    exit 1
  fi
fi

echo "Packaged $OUT_DIR/$ASSET_NAME"
cat "$OUT_DIR/akes-desktop-SHA256SUMS.txt"
