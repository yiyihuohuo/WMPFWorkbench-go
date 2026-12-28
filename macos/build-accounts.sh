#!/bin/bash
# Optional account service. Use a pinned source archive, not a platform-specific release.
set -euo pipefail
cd "$(dirname "$0")/.."
rev=0d5831a3d06fc99bebef20cb64f56a132691f123
sha=f9976fde88e36ea954a79676d937ccd57cf73c39b86e6faeebd98f33f0e7521e
base="$PWD/out/mac-accounts"
mkdir -p "$base"
# Some installations have a stable toolchain without the rustup shims on PATH.
if ! command -v cargo >/dev/null; then
  host=$(uname -m)
  if [[ "$host" == arm64 ]]; then host=aarch64; fi
  export PATH="${RUSTUP_HOME:-$HOME/.rustup}/toolchains/stable-$host-apple-darwin/bin:$PATH"
fi
command -v cargo >/dev/null || { echo "请安装 Rust stable 和 Cargo" >&2; exit 1; }
# An unpacked standard library can be used without modifying the user's
# installation. Prefer rustup's installed target where available.
version=$(rustc --version | awk '{print $2}')
target=x86_64-apple-darwin
local_std="$PWD/out/mac-sidecar/rust-std-$version-$target/rust-std-$target"
if [[ ! -d "$(rustc --print target-libdir --target "$target")" && -d "$local_std/lib/rustlib/$target/lib" && -z "${CARGO_TARGET_X86_64_APPLE_DARWIN_RUSTFLAGS:-}" ]]; then
  export CARGO_TARGET_X86_64_APPLE_DARWIN_RUSTFLAGS="--sysroot=$local_std"
fi
archive="$base/$rev.tar.gz"
if [[ ! -s "$archive" ]]; then
  curl -fsSL --retry 2 "https://codeload.github.com/yiyihuohuo/wx-dump/tar.gz/$rev" -o "$archive.part"
  mv "$archive.part" "$archive"
fi
[[ $(shasum -a 256 "$archive" | cut -d' ' -f1) == "$sha" ]] || { echo "wx-dump 源码校验失败" >&2; exit 1; }
work=$(mktemp -d "$base/build.XXXXXX")
trap 'rm -rf "$work"' EXIT
tar -xzf "$archive" -C "$work"
cd "$work/wx-dump-$rev"
export CARGO_TARGET_DIR="$base/target" MACOSX_DEPLOYMENT_TARGET=14.0 WAD_PUBLIC=1
# Keep metadata in build-time proc macros. Strip only the final executable.
export CARGO_PROFILE_RELEASE_STRIP=none CARGO_PROFILE_RELEASE_LTO=false CARGO_PROFILE_RELEASE_CODEGEN_UNITS=16
for arch in aarch64 x86_64; do
  cargo build --locked --release --target "$arch-apple-darwin" --bin wx-dump
done
xcrun lipo -create "$base"/target/{aarch64,x86_64}-apple-darwin/release/wx-dump -output "$work/wx-dump"
xcrun strip -x "$work/wx-dump"
codesign -s - --force --timestamp=none "$work/wx-dump"
cp LICENSE NOTICE "$base/"
mv "$work/wx-dump" "$base/"
echo "WMPF_ACCOUNTS_DIR='$base' bash macos/build.sh"
