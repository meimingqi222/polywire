#!/usr/bin/env bash
# Package Polywire.app (and optional .dmg / .zip) from prebuilt darwin desktop binaries.
#
# Usage:
#   scripts/package-macos.sh --arch arm64|amd64|universal2 --out-dir dist \
#     --arm64-bin path/to/arm64 --amd64-bin path/to/amd64 [--version 0.2.0] [--dmg]
#
# Environment:
#   MACOS_SIGN_IDENTITY  Optional codesign identity (e.g. "Developer ID Application: Name (TEAMID)").
#                        Defaults to "-" (ad-hoc local signature).
set -euo pipefail

arch="arm64"
out_dir="dist"
arm64_bin=""
amd64_bin=""
version="0.2.0"
build_number="1"
make_dmg=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --arch) arch="$2"; shift 2 ;;
    --out-dir) out_dir="$2"; shift 2 ;;
    --arm64-bin) arm64_bin="$2"; shift 2 ;;
    --amd64-bin) amd64_bin="$2"; shift 2 ;;
    --version) version="$2"; shift 2 ;;
    --dmg) make_dmg=1; shift ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

# Apple CFBundleShortVersionString must be numeric digits and dots
short_ver="$(echo "$version" | sed -E 's/[^0-9.]+/./g; s/^\.+//; s/\.+$//; s/\.{2,}/./g')"
if [[ -z "$short_ver" ]]; then short_ver="0.2.0"; fi

root_dir="$(cd "$(dirname "$0")/.." && pwd)"
desktop_dir="$root_dir/cmd/polywire-desktop"
out_abs="$out_dir"
if [[ "$out_abs" != /* ]]; then out_abs="$root_dir/$out_dir"; fi
mkdir -p "$out_abs"

app_dir="$out_abs/Polywire.app"
contents="$app_dir/Contents"
rm -rf "$app_dir"
mkdir -p "$contents/MacOS" "$contents/Resources"

case "$arch" in
  universal2)
    if [[ -z "$arm64_bin" || -z "$amd64_bin" ]]; then
      echo "universal2 requires --arm64-bin and --amd64-bin" >&2
      exit 1
    fi
    lipo -create "$arm64_bin" "$amd64_bin" -output "$contents/MacOS/polywire-desktop"
    ;;
  arm64)
    bin="${arm64_bin:-$out_abs/polywire-desktop-darwin-arm64}"
    cp "$bin" "$contents/MacOS/polywire-desktop"
    ;;
  amd64)
    bin="${amd64_bin:-$out_abs/polywire-desktop-darwin-amd64}"
    cp "$bin" "$contents/MacOS/polywire-desktop"
    ;;
  *) echo "unsupported darwin arch: $arch" >&2; exit 2 ;;
esac
chmod 755 "$contents/MacOS/polywire-desktop"

# Build icns icon set (only if sips/iconutil are available, i.e. macOS)
if command -v sips >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1; then
  iconset="$(mktemp -d)/Polywire.iconset"
  mkdir -p "$iconset"
  for size in 16 32 128 256 512; do
    sips -Z "$size" "$desktop_dir/icons/polywire.png" --out "$iconset/icon_${size}x${size}.png" >/dev/null
    sips -Z "$((size * 2))" "$desktop_dir/icons/polywire.png" --out "$iconset/icon_${size}x${size}@2x.png" >/dev/null
  done
  iconutil -c icns "$iconset" -o "$contents/Resources/Polywire.icns"
else
  echo "warning: sips/iconutil not found, skipping .icns generation" >&2
fi

# Render Info.plist with injected version
sed -e "s|<key>CFBundleShortVersionString</key><string>[^<]*</string>|<key>CFBundleShortVersionString</key><string>$short_ver</string>|g" \
    -e "s|<key>CFBundleVersion</key><string>[^<]*</string>|<key>CFBundleVersion</key><string>${GITHUB_RUN_NUMBER:-1}</string>|g" \
    "$desktop_dir/Info.plist" > "$contents/Info.plist"

if command -v codesign >/dev/null 2>&1; then
  sign_id="${MACOS_SIGN_IDENTITY:--}"
  args=(--force --sign "$sign_id")
  if [[ "$sign_id" != "-" ]]; then
    args+=(--options runtime --timestamp)
  fi
  codesign "${args[@]}" "$app_dir"
  codesign --verify --deep --strict "$app_dir"
fi

if [[ "$make_dmg" -eq 1 ]] && command -v hdiutil >/dev/null 2>&1; then
  dmg_dir="$(mktemp -d)"
  cp -R "$app_dir" "$dmg_dir/Polywire.app"
  ln -s /Applications "$dmg_dir/Applications"
  hdiutil create -volname "Polywire" -srcfolder "$dmg_dir" -ov -format UDZO \
    "$out_abs/Polywire-$version-macos-$arch.dmg" >/dev/null
  rm -rf "$dmg_dir"
fi

echo "macOS bundle ready: $app_dir"
