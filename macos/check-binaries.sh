#!/bin/bash
# Check the final Mach-O headers, including any minimum raised at link time.
set -euo pipefail
app=${1:?请指定待检查的 WMPFWorkbench.app}
minimum=$(/usr/libexec/PlistBuddy -c 'Print :LSMinimumSystemVersion' "$app/Contents/Info.plist")
[[ $minimum == 14.0 ]] || { echo "部署版本不匹配 · $minimum" >&2; exit 1; }
for resource in acorn.js Acorn-LICENSE.txt GlassEasel-LICENSE.txt; do
  [[ -s "$app/Contents/Resources/$resource" ]] || { echo "缺少预览资源 · $resource" >&2; exit 1; }
done
res="$app/Contents/Resources"
bins=("$app/Contents/MacOS/WMPFWorkbench" "$res/TemplateCompiler" "$res/WebKitHost.app/Contents/MacOS/WebKitHost")
if [[ -e "$res/PreviewHost" || -e "$res/PreviewHost.plist" ]]; then
  [[ -s "$res/PreviewHost.plist" ]]
  bins+=("$res/PreviewHost")
fi
if [[ -e "$res/wx-dump" ]]; then
  [[ -s "$res/wx-dump-LICENSE.txt" && -s "$res/wx-dump-NOTICE.txt" ]]
  bins+=("$res/wx-dump")
fi
for exe in "${bins[@]}"; do
  arches=$(xcrun lipo -archs "$exe")
  for arch in arm64 x86_64; do
    [[ " $arches " == *" $arch "* ]] || { echo "缺少架构 · $exe · $arch" >&2; exit 1; }
    ver=$(xcrun vtool -arch "$arch" -show-build "$exe" | awk '$1=="minos" {print $2}')
    [[ "$ver" == "$minimum" ]] || { echo "最低系统要求不匹配 · $exe · $arch · $ver" >&2; exit 1; }
    echo "${exe##*/} · $arch · macOS $ver"
  done
  codesign --verify --strict --all-architectures "$exe"
done
codesign --verify --deep --strict --all-architectures "$app"
