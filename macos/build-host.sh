#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
sdk=${WMPF_SDK_HEADERS:-../out/mac-smoke/window-test/.sdk}
modules=${WMPF_NODE_MODULES:-node_modules}
dest=${1:-../out/mac-host}
mkdir -p "$dest"
check() {
  [[ -f "$sdk/$1" && "$(shasum -a 256 "$sdk/$1" | cut -d' ' -f1)" == "$2" ]] || {
    echo "请通过 WMPF_SDK_HEADERS 指定 2.4.4.51 头文件目录，缺少或不匹配 $1" >&2
    exit 1
  }
}
export MACOSX_DEPLOYMENT_TARGET=14.0
flags=(-arch arm64 -arch x86_64 -Wall -Werror=unguarded-availability-new -fobjc-arc)
webkit="$dest/WebKitHost.app"
mkdir -p "$webkit/Contents/MacOS"
sed 's/PreviewHost/WebKitHost/g' host/PreviewHost.plist >"$webkit/Contents/Info.plist"
xcrun clang++ -std=c++17 "${flags[@]}" -framework AppKit -framework WebKit host/webkit.mm -o "$webkit/Contents/MacOS/WebKitHost"
codesign --force -s - --timestamp=none --entitlements host/webkit.entitlements "$webkit"
if [[ -n "${WMPF_SDK_HEADERS:-}" || -f "$sdk/wmpf_host_interface.h" ]]; then
  check wmpf_host_interface.h 1abb11762ab86536676da80a1737469ea86bd391de4d6a56c8a02d3d620bd188
  check wmpf_interface_common_def.h 4e72411aa26c26358cfe5bdc3ed2a4de0f48822a49ac81eab03f096556d60cd3
  xcrun clang++ -std=c++17 "${flags[@]}" -DOS_MAC -framework AppKit -framework CoreGraphics -I"$sdk" host/main.mm -o "$dest/PreviewHost"
  codesign --force -s - --timestamp=none "$dest/PreviewHost"
  cp host/PreviewHost.plist "$dest/"
else
  echo "未配置 WMPF SDK，构建独立 WebKit 预览版"
  rm -f "$dest/PreviewHost" "$dest/PreviewHost.plist"
fi
xcrun clang "${flags[@]}" -framework Foundation -framework JavaScriptCore host/compiler.m -o "$dest/TemplateCompiler"
codesign --force -s - --timestamp=none "$dest/TemplateCompiler"
cp compile.js encoding.js "$dest/"
cp "$modules/acorn/dist/acorn.js" "$dest/acorn.js"
cp "$modules/acorn/LICENSE" "$dest/Acorn-LICENSE.txt"
cat automation.js page-runtime.js >"$dest/page-runtime.js"
cp "$modules/glass-easel-template-compiler/pkg/main.js" "$dest/template-compiler.js"
cp "$modules/glass-easel/dist/glass_easel.all.global.js" "$dest/engine.js"
cp "$modules/glass-easel-miniprogram-adapter/dist/glass_easel_miniprogram_adapter.js" "$dest/adapter.js"
cat "$modules/glass-easel/LICENSE" "$modules/glass-easel-miniprogram-adapter/LICENSE" "$modules/glass-easel-template-compiler/LICENSE" > "$dest/GlassEasel-LICENSE.txt"
cp -R sample "$dest/"
