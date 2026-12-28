#!/bin/bash
# Optional macOS wrapper that runs the official wx-search Linux x64 release
# inside an ephemeral Docker container (--platform linux/amd64).
#
# WMPFWorkbench does not bundle or auto-download wx-search. Obtain
# wx-search-*-linux-x64.zip manually from https://github.com/yiyihuohuo/wx-search-dist,
# place the Linux executable at:
#   ~/Library/Application Support/WMPFWorkbench/data/bin/wx-search-linux-x64
# and install this script as:
#   ~/Library/Application Support/WMPFWorkbench/data/bin/wx-search
set -euo pipefail

fail_json() {
  local msg="${1//\\/\\\\}"
  msg="${msg//\"/\\\"}"
  printf '{"ok":false,"error":"%s"}\n' "$msg"
  exit 1
}

linux_bin="${WMPF_WX_SEARCH_LINUX_BIN:-$HOME/Library/Application Support/WMPFWorkbench/data/bin/wx-search-linux-x64}"
image="${WMPF_WX_SEARCH_DOCKER_IMAGE:-debian:bookworm-slim}"

docker_bin="$(command -v docker 2>/dev/null || true)"
if [[ -z "$docker_bin" ]]; then
  for cand in /usr/local/bin/docker /opt/homebrew/bin/docker /Applications/Docker.app/Contents/Resources/bin/docker; do
    if [[ -x "$cand" ]]; then
      docker_bin="$cand"
      break
    fi
  done
fi

[[ -f "$linux_bin" ]] || fail_json "未找到 wx-search Linux 程序，请从 wx-search-dist 下载 wx-search-*-linux-x64.zip 并解压到 $linux_bin"
[[ -n "$docker_bin" ]] || fail_json "未找到 docker 命令，无法在 macOS 上运行 wx-search Linux 版"
"$docker_bin" info >/dev/null 2>&1 || fail_json "Docker Desktop 未启动，请先启动 Docker 后重试"

store_dir=""
mount_mode="ro"
forwarded=()

while [[ $# -gt 0 ]]; do
  case "$1" in
    --store)
      [[ $# -ge 2 ]] || fail_json "缺少 --store 参数"
      store_dir="$2"
      forwarded+=(--store /store)
      shift 2
      ;;
    --keyword|--limit|--appid)
      [[ $# -ge 2 ]] || fail_json "缺少 $1 参数"
      forwarded+=("$1" "$2")
      shift 2
      ;;
    --json|--no-refresh)
      forwarded+=("$1")
      shift
      ;;
    --save)
      mount_mode="rw"
      forwarded+=("$1")
      shift
      ;;
    *)
      fail_json "不支持的参数: $1"
      ;;
  esac
done

[[ -n "$store_dir" && -d "$store_dir" ]] || fail_json "账号目录不存在，请先扫码登录"

container_dump_url=""
if [[ -n "${WX_DUMP_URL:-}" ]]; then
  container_dump_url="$WX_DUMP_URL"
  container_dump_url="${container_dump_url/http:\/\/127.0.0.1:/http://host.docker.internal:}"
  container_dump_url="${container_dump_url/http:\/\/localhost:/http://host.docker.internal:}"
fi

# Warm resident container mode (default on for read-only searches): avoids
# ~1.5-2.5s container creation overhead per uncached query while auto-exiting
# after 900s of inactivity. Set WMPF_WX_SEARCH_DOCKER_WARM=0 to disable.
warm_mode="${WMPF_WX_SEARCH_DOCKER_WARM:-1}"
if [[ "$warm_mode" == "1" && "$mount_mode" == "ro" ]]; then
  hash_id="$(printf '%s|%s|%s' "$store_dir" "$linux_bin" "$image" | /usr/bin/shasum -a 256 | cut -c1-12)"
  cname="wmpf-wxsearch-${hash_id}"
  running="$("$docker_bin" inspect -f '{{.State.Running}}' "$cname" 2>/dev/null || true)"
  if [[ "$running" != "true" ]]; then
    "$docker_bin" rm -f "$cname" >/dev/null 2>&1 || true
    "$docker_bin" run -d --rm --name "$cname" --platform linux/amd64 \
      -e WXAPKG_REMOTE_HOME=/store \
      -v "$linux_bin:/usr/local/bin/wx-search:ro" \
      -v "$store_dir:/store:ro" \
      "$image" /bin/sh -c 'touch /tmp/.wmpf_active; while :; do now=$(date +%s); last=$(stat -c %Y /tmp/.wmpf_active 2>/dev/null || echo 0); [ $((now - last)) -ge 180 ] && exit 0; sleep 15; done' \
      >/dev/null 2>&1 || true
  fi
  exec_args=(exec -e WXAPKG_REMOTE_HOME=/store)
  if [[ -n "$container_dump_url" ]]; then
    exec_args+=(-e "WX_DUMP_URL=$container_dump_url")
  fi
  if "$docker_bin" "${exec_args[@]}" "$cname" /bin/sh -c 'touch /tmp/.wmpf_active && exec /usr/local/bin/wx-search "$@"' _ "${forwarded[@]}"; then
    exit 0
  fi
  # If the warm container expired right before exec, fall back transparently.
fi

docker_args=(run --rm --platform linux/amd64 -e WXAPKG_REMOTE_HOME=/store)
if [[ -n "$container_dump_url" ]]; then
  docker_args+=(-e "WX_DUMP_URL=$container_dump_url")
fi

exec "$docker_bin" "${docker_args[@]}" \
  -v "$linux_bin:/usr/local/bin/wx-search:ro" \
  -v "$store_dir:/store:$mount_mode" \
  "$image" /usr/local/bin/wx-search "${forwarded[@]}"
