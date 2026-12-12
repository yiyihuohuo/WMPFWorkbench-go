# mojo-parent 骨架（macOS 启动小程序的父端，实验性 RE 脚手架）

本目录是为"在 Mac 上原生启动微信小程序"逆向 WeChatAppEx 引擎启动链时写的实验脚手架，
**不参与产品构建**。背景与结论见 `../2026-12-09-macos-port-feasibility.md`（第九~十一节）。

对象是本机 `/Applications/WeChat.app/.../WeChatAppEx.app` 引擎（Chromium 144 内核）。
全部操作在**自有进程内**进行，不向微信进程注入，属个人互操作研究。

## 已验证的事实（端到端跑通到协议边界）

1. **引擎可独立 boot**：把完整 `WeChatAppEx.app`（含 Info.plist + Frameworks）拷到工作目录、
   ad-hoc 重签去掉 `com.apple.security.inherit`，即可被自建父进程拉起，加载全部子框架。
   （只拷可执行文件会因缺 Info.plist 早 abort——那不是 mojo 问题。）
2. **握手是标准 Chromium `MachPortRendezvous`**：子进程 `bootstrap_look_up`
   `<team>.<bundle>.MachPortRendezvousServer.<PARENT_pid>`（用**父进程**的 pid）。
3. **父端骨架（host.c）**：注册该 bootstrap 名 → `posix_spawn` 子进程 → 子进程查找成功(kr=0)
   → 子进程向我方 server port 发 rendezvous 请求并阻塞等回复。
4. **抓到请求格式**：`msgh_id=0x6D6A7636`，纯 header(24B) + 一个回复端口，无 payload。

## 文件

- `src/host.c`：父端骨架。注册 rendezvous 服务、spawn 引擎、收一条 rendezvous 请求并 dump。
- `src/machprobe.c`：注入子进程的 mach/bootstrap 插桩（看 `bootstrap_look_up/check_in` 等）。
- `src/abortprobe.c`：注入子进程拦 `abort/getenv/open`，用于定位早 abort 与其 I/O。

## 复现（需本机装有微信）

```sh
# 1) 备好完整、去 inherit 重签的 .app 副本（约 760MB）
cp -R "/Applications/WeChat.app/Contents/MacOS/WeChatAppEx.app" ./WeChatAppEx.app
cat > custom.entitlements <<'PL'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>com.apple.security.get-task-allow</key><true/>
  <key>com.apple.security.cs.disable-library-validation</key><true/>
  <key>com.apple.security.cs.allow-jit</key><true/>
</dict></plist>
PL
codesign --force --sign - --entitlements custom.entitlements ./WeChatAppEx.app/Contents/MacOS/WeChatAppEx

# 2) 编译并运行骨架
clang -o host src/host.c
clang -dynamiclib -o machprobe.dylib src/machprobe.c
DYLD_INSERT_LIBRARIES="$PWD/machprobe.dylib" ./host "$PWD/WeChatAppEx.app/Contents/MacOS/WeChatAppEx" /tmp/wmpf_root
```

## 下一步（多日长线）

1. **回复 rendezvous 请求**：按 Chromium `base/apple/mach_port_rendezvous.cc` 的 reply 格式，
   向请求里的回复端口发回 `(key -> mach port)` 集合，其中含 mojo `PlatformChannel` 的端口。
2. **mojo invitation 握手**：在该 channel 上实现/对齐 M144 的 `OutgoingInvitation` + node-channel，
   使引擎进入运行态。
3. **下发 LaunchApplet**：经 `EarlyLoadIpcGetLaunchProviderV1` 的版本化接口链（见可行性文档
   第十节）或 CDP `--allow-inspector` 下发启动，带 `--wmpf-appid=<appid>`。
4. **Gate 1 / f27**：验证明文包能否直接喂入，或需重新封装（可能无解）。
