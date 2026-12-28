#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
[[ $(uname -s) == Darwin ]] || { echo '需要 macOS' >&2; exit 1; }
export MACOSX_DEPLOYMENT_TARGET=14.0
# Include the target in Go's cgo cache keys as well as the final link.
minflag="-mmacosx-version-min=$MACOSX_DEPLOYMENT_TARGET"
export CGO_CFLAGS="${CGO_CFLAGS:--O2 -g} $minflag"
export CGO_CXXFLAGS="${CGO_CXXFLAGS:--O2 -g} $minflag"
export CGO_LDFLAGS="${CGO_LDFLAGS:--O2 -g} $minflag"
mkdir -p dist
work=$(mktemp -d "$PWD/dist/.mac-build.XXXXXX")
trap 'rm -rf "$work"' EXIT
app="$work/WMPFWorkbench.app"
res="$app/Contents/Resources"
mkdir -p "$app/Contents/MacOS" "$res"
cp macos/Info.plist "$app/Contents/"
cp LICENSE NOTICE docs/THIRD_PARTY_NOTICES.md "$res/"
if [[ -z "${WMPF_NODE_MODULES:-}" ]]; then
  (cd macos && npm ci --ignore-scripts --no-audit --no-fund)
fi
bash macos/build-host.sh "$res"
if [[ -n "${WMPF_ACCOUNTS_DIR:-}" ]]; then
  cp "$WMPF_ACCOUNTS_DIR/wx-dump" "$res/"
  cp "$WMPF_ACCOUNTS_DIR/LICENSE" "$res/wx-dump-LICENSE.txt"
  cp "$WMPF_ACCOUNTS_DIR/NOTICE" "$res/wx-dump-NOTICE.txt"
fi
# The packaged Mac GUI doesn't use the shared Backend's SQLite stores.
# -s -w strips nm's Go symbols but keeps runtime function names. Read the
# whole stream (pipefail), and fail closed if even main.main is missing.
check_desktop_sql() {
  LC_ALL=C /usr/bin/strings -a "$1" | LC_ALL=C awk '
    $0 == "main.main" { found = 1 }
    $0 == "database/sql.Open" || $0 == "database/sql.OpenDB" || $0 == "modernc.org/sqlite.init" { sql = 1 }
    END { exit !(found && !sql) }' || {
      echo "macOS 桌面包包含 SQLite 调用或无法校验 Go 函数名：$1" >&2
      return 1
    }
}

# Compile arm64 and amd64 Go binaries in parallel (~40% faster universal build).
(cd native && GOOS=darwin GOARCH=arm64 CGO_ENABLED=1 go build -tags production,wmpf_mac_desktop -trimpath -ldflags="-s -w" -o "$work/arm64" ./cmd/workbench-gui) &
pid_arm=$!
(cd native && GOOS=darwin GOARCH=amd64 CGO_ENABLED=1 go build -tags production,wmpf_mac_desktop -trimpath -ldflags="-s -w" -o "$work/amd64" ./cmd/workbench-gui) &
pid_amd=$!
wait "$pid_arm"
wait "$pid_amd"
check_desktop_sql "$work/arm64"
check_desktop_sql "$work/amd64"
xcrun lipo -create "$work/arm64" "$work/amd64" -output "$app/Contents/MacOS/WMPFWorkbench"

# Cache generated AppIcon.icns by source image SHA-256 to skip 10x sips on rebuilds.
icon_src="native/cmd/workbench-gui/assets/app_icon.jpg"
icon_hash=$(shasum -a 256 "$icon_src" | cut -c1-16)
icon_cache="dist/.icon-cache/${icon_hash}.icns"
if [[ -f "$icon_cache" ]]; then
  cp "$icon_cache" "$res/AppIcon.icns"
else
  mkdir -p "$work/AppIcon.iconset" "dist/.icon-cache"
  for n in 16 32 128 256 512; do
    for scale in 1 2; do
      size=$((n*scale))
      suffix=''
      if ((scale == 2)); then suffix='@2x'; fi
      sips -s format png -z "$size" "$size" "$icon_src" --out "$work/AppIcon.iconset/icon_${n}x${n}$suffix.png" >/dev/null
    done
  done
  iconutil -c icns "$work/AppIcon.iconset" -o "$res/AppIcon.icns"
  cp "$res/AppIcon.icns" "$icon_cache"
fi
codesign -s - --force --timestamp=none "$app"
bash macos/check-binaries.sh "$app"
archive=WMPFWorkbench-macOS-universal.zip
ditto -c -k --keepParent "$app" "$work/$archive"
if [[ -e dist/WMPFWorkbench.app ]]; then mv dist/WMPFWorkbench.app "$work/old.app"; fi
mv "$app" dist/
mv "$work/$archive" dist/
echo "$PWD/dist/WMPFWorkbench.app"
echo "$PWD/dist/$archive"
