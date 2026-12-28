#!/bin/bash
# Verify the deliverable rather than launching stale binaries from a development directory.
set -euo pipefail
cd "$(dirname "$0")/.."
archive="$PWD/dist/WMPFWorkbench-macOS-universal.zip"
[[ -f $archive ]] || { echo '请先运行 bash macos/build.sh' >&2; exit 1; }
work=$(mktemp -d "$PWD/dist/.mac-verify.XXXXXX")
trap 'rm -rf "$work"' EXIT
unzip -tq "$archive"
unzip -Z1 "$archive" >"$work/files"
if grep -E 'WeChatAppEx|\.framework/|/node_modules/|\.(h|exe)$|/config\.json$' "$work/files"; then
  echo '构建包包含非预期文件' >&2
  exit 1
fi
ditto -x -k "$archive" "$work"
app="$work/WMPFWorkbench.app"
res="$app/Contents/Resources"
exe="$app/Contents/MacOS/WMPFWorkbench"
bash macos/check-binaries.sh "$app"
# Run both slices where possible. Never install a translator during tests.
native=$(uname -m)
other=x86_64
if [[ "$native" == x86_64 ]]; then other=arm64; fi
unset WMPF_TEST_ACCOUNTS WMPF_PREVIEW_ENGINE WMPF_RUNTIME_DIR WMPF_TEST_PROJECT WMPF_TEST_ARCH WMPF_TEST_RESOURCES WMPF_TEST_APP
check_desktop() {
  /usr/bin/arch "-$1" "$exe" -root "$work/selfcheck-$1" -selfcheck | grep -F 'macOS desktop ready'
}
check_desktop "$native"
cd native
go test -count=1 ./...
go vet ./...
if [[ -x "$res/wx-dump" ]]; then
  WMPF_TEST_FLOWS=1 WMPF_TEST_ACCOUNTS="$res/wx-dump" go test -race -count=1 -v -run '^Test(Mac(Account|Online|QR|Login|Capture)|ManagerLease)' ./cmd/workbench-gui
fi
# Run serially. A standalone build has no WMPF host. Never stop WeChat for tests.
engines=(webkit)
if [[ -x "$res/PreviewHost" && -d /Applications/WeChat.app/Contents/MacOS/WeChatAppEx.app/Contents/Resources/WeChatAppEx\ Framework.framework ]] && ! pgrep -x 'WeChat|WeChatAppEx' >/dev/null; then
  engines+=(wmpf)
else
  echo "微信运行中或 WMPF 组件不可用，跳过 WMPF 集成测试"
fi
for engine in "${engines[@]}"; do
  echo "验证 $native · $engine"
  WMPF_PREVIEW_ENGINE="$engine" WMPF_TEST_ARCH="$native" WMPF_TEST_RESOURCES="$res" \
    go test -race -count=1 -v ./internal/macpreview
  WMPF_PREVIEW_ENGINE="$engine" WMPF_TEST_ARCH="$native" WMPF_TEST_RESOURCES="$res" WMPF_TEST_APP="$exe" \
    go test -race -count=1 -v -run 'TestMac(Preview|HTTP|Desktop|Workbench|Analysis|OnlineNative)' ./cmd/workbench-gui
done
if /usr/bin/arch "-$other" /usr/bin/true 2>/dev/null; then
  echo "验证另一架构 · $other"
  check_desktop "$other"
  goarch=$other
  if [[ "$goarch" == x86_64 ]]; then goarch=amd64; fi
  if [[ -x "$res/wx-dump" ]]; then
    WMPF_TEST_FLOWS=1 WMPF_TEST_ACCOUNTS="$res/wx-dump" GOARCH="$goarch" CGO_ENABLED=1 \
      go test -count=1 -v -run '^Test(Mac(Account|Online|QR|Login|Capture)|ManagerLease)' ./cmd/workbench-gui
  fi
  for engine in "${engines[@]}"; do
    echo "验证 $other · $engine"
    WMPF_PREVIEW_ENGINE="$engine" WMPF_TEST_ARCH="$other" WMPF_TEST_RESOURCES="$res" GOARCH="$goarch" CGO_ENABLED=1 \
      go test -count=1 -v -run '^Test(Native(SampleLaunchResult|ReleaseHandshake)|LoginOnly.*|Release.*)$' ./internal/macpreview
    WMPF_PREVIEW_ENGINE="$engine" WMPF_TEST_ARCH="$other" WMPF_TEST_APP="$exe" \
      go test -race -count=1 -v -run '^TestMacWorkbenchTools$' ./cmd/workbench-gui
  done
else
  echo "本机无法运行 $other，已检查二进制和签名，未执行该架构的运行测试。"
fi
