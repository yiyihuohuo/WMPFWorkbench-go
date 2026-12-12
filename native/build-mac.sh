#!/usr/bin/env bash
# Builds the macOS "offline subset" of the workbench (Phase 0 of the native port;
# see docs/research/2026-12-09-macos-port-feasibility.md).
#
# What this produces works on macOS today: the MCP server (stdio/http), offline
# wxapkg decryption/restore (decrypt_wxapkg), sensitive scanning, route/source
# analysis of local packages, and the Go/Wails shell.
#
# What it does NOT build (engine-dependent, Windows-only until Gate 1/2 land):
# the C++ self-host (hostcpp), the Frida observer worker, and runtime launch/CDP.
# Login / online search / package export additionally need the wxapkg-dump Rust
# sidecar; if a darwin build is found or passed via WXAPKG_DUMP_EXE it is bundled,
# otherwise the build still succeeds and those features report "sidecar missing".
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"   # native/
root="$(cd "$here/.." && pwd)"                          # repo root
build="$root/build"
bundle_bin="$here/internal/bundle/bin"
out="${OUT:-$root/dist}"
goos="$(go env GOOS)"
goarch="$(go env GOARCH)"
mkdir -p "$build" "$bundle_bin"

if [[ "$goos" != "darwin" ]]; then
  echo "build-mac.sh is for macOS; detected GOOS=$goos" >&2
  exit 1
fi

echo "==> 1/5 build wxapkg-offline ($goos/$goarch, pure Go)"
( cd "$root/vendor/KillWxapkg"
  go build -trimpath -ldflags='-s -w' -o "$build/wxapkg-offline" ./cmd/offline )
cp -f "$build/wxapkg-offline" "$bundle_bin/wxapkg-offline"

echo "==> 2/5 optional wxapkg-dump sidecar (login/search/export)"
# The sidecar is the upstream wx-dump CLI (github.com/yiyihuohuo/wx-dump): its
# `serve --bind --workspace` interface, /api/ilink routes, x-api-protocol header
# and WXAPKG_REMOTE_HOME env all match what internal/dumpclient expects, so a
# darwin `cargo build --release -p wx-dump-cli` is a drop-in sidecar. Point
# WXAPKG_DUMP_EXE at the built binary, or set WX_DUMP_SRC to its checkout to
# build it here. The binary is named wx-dump upstream; we bundle it as
# wxapkg-dump (filename is irrelevant to the CLI).
dump="${WXAPKG_DUMP_EXE:-}"
if [[ -z "$dump" && -n "${WX_DUMP_SRC:-}" && -f "$WX_DUMP_SRC/Cargo.toml" ]]; then
  echo "    building wx-dump from $WX_DUMP_SRC (cargo --release)"
  ( cd "$WX_DUMP_SRC" && cargo build --release -p wx-dump-cli >&2 )
  for c in "$WX_DUMP_SRC/target/release/wx-dump" "$WX_DUMP_SRC/target/release/wxapkg-dump"; do
    [[ -x "$c" ]] && { dump="$c"; break; }
  done
fi
if [[ -z "$dump" ]]; then
  for c in \
    "$root/../wxapkg-dump-bin/wxapkg-dump" \
    "$root/../wxapkg-dump/target/release/wxapkg-dump" \
    "$root/../wx-dump/target/release/wx-dump" \
    "$root/vendor/wxapkg-dump/wxapkg-dump"; do
    [[ -x "$c" ]] && { dump="$c"; break; }
  done
fi
if [[ -n "$dump" && -x "$dump" ]]; then
  cp -f "$dump" "$bundle_bin/wxapkg-dump"
  echo "    bundled wxapkg-dump: $dump"
else
  rm -f "$bundle_bin/wxapkg-dump"
  echo "    WARN: no darwin wxapkg-dump found; login/search/export disabled."
  echo "          build the upstream wx-dump (cargo build --release -p wx-dump-cli)"
  echo "          and pass WXAPKG_DUMP_EXE=<path>, or set WX_DUMP_SRC=<checkout>."
fi

echo "==> 3/5 drop Windows-only helpers from bundle/bin before embedding"
# //go:embed ships whatever is here; keep only the macOS helpers and .keep.
find "$bundle_bin" -maxdepth 1 -type f ! -name '.keep' \
  ! -name 'wxapkg-offline' ! -name 'wxapkg-dump' -print -delete || true

echo "==> 4/5 build wmpf-gui (GUI + embedded MCP), CGO for Wails/WebKit"
# Wails on macOS requires the UniformTypeIdentifiers framework (file dialogs);
# this mirrors its own build command / templates.
( cd "$here"
  CGO_ENABLED=1 CGO_LDFLAGS="-framework UniformTypeIdentifiers" \
    go build -trimpath -tags production -ldflags '-s -w' \
    -o "$build/wmpf-gui" ./cmd/workbench-gui )

stage="$out/trim-mac"
rm -rf "$stage"; mkdir -p "$stage"
cp -f "$build/wmpf-gui" "$stage/"
cp -f "$root/LICENSE" "$root/NOTICE" "$root/docs/THIRD_PARTY_NOTICES.md" "$stage/"

echo "==> 5/5 package GUI as a double-clickable .app bundle"
# Version is read from the Go source so the bundle never drifts from the binary.
version="$(sed -n 's/^const appVersion = "\(.*\)"/\1/p' "$here/cmd/workbench-gui/main.go")"
version="${version:-0.0.0}"
appname="WMPF Workbench"
appdir="$stage/$appname.app"
macos="$appdir/Contents/MacOS"
res="$appdir/Contents/Resources"
mkdir -p "$macos" "$res"
cp -f "$build/wmpf-gui" "$macos/wmpf-gui"

# Icon: convert the shipped JPEG into an .icns. sips needs a square source at a
# valid icns dimension, so normalize to 512x512 PNG first, then emit .icns.
# (iconutil is avoided: it rejects an iconset built from a small 251px source.)
icon_src="$here/cmd/workbench-gui/assets/app_icon.jpg"
icon_plist=""
if [[ -f "$icon_src" ]]; then
  itmp="$(mktemp -d)"
  if sips -z 512 512 -s format png "$icon_src" --out "$itmp/i512.png" >/dev/null 2>&1 \
     && sips -s format icns "$itmp/i512.png" --out "$res/appicon.icns" >/dev/null 2>&1; then
    icon_plist="    <key>CFBundleIconFile</key>
    <string>appicon</string>"
  fi
fi

cat > "$appdir/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleName</key>
    <string>$appname</string>
    <key>CFBundleDisplayName</key>
    <string>$appname</string>
    <key>CFBundleExecutable</key>
    <string>wmpf-gui</string>
    <key>CFBundleIdentifier</key>
    <string>io.github.wmpf.workbench</string>
    <key>CFBundlePackageType</key>
    <string>APPL</string>
    <key>CFBundleShortVersionString</key>
    <string>$version</string>
    <key>CFBundleVersion</key>
    <string>$version</string>
    <key>LSMinimumSystemVersion</key>
    <string>10.15</string>
    <key>NSHighResolutionCapable</key>
    <true/>
$icon_plist
</dict>
</plist>
PLIST

# Ad-hoc sign so Gatekeeper lets the user run it locally (no paid identity).
codesign --force --deep -s - "$appdir" >/dev/null 2>&1 \
  && echo "    ad-hoc signed: $appdir" \
  || echo "    WARN: codesign failed; the .app still runs after right-click > Open."

echo
echo "done. staged in: $stage"
echo "  GUI app:         open \"$appdir\""
echo "  run MCP (http):  $stage/wmpf-gui -mcp http  -root <data-dir>"
echo "  run MCP (stdio): $stage/wmpf-gui -mcp stdio -root <data-dir>"
echo "  (the same MCP modes work from inside the bundle:"
echo "    \"$macos/wmpf-gui\" -mcp stdio -root <data-dir>)"
