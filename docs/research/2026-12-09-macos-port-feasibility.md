# macOS 原生适配可行性调研（纯 Mac、不依赖 Windows）

> 2026-12-09。目标：在 macOS 上原生实现工作台的**完整功能**（扫码登录、搜索、
> 独立启动、运行时调试、代码还原、包导出、MCP 接入），机器上不运行任何 Windows。
> 本文是证据驱动的可行性判断与分阶段计划，不是实现。所有结论来自本机
> `WeChat.app 4.2.1` 二进制的真实观测（`nm` / `strings` / `codesign` / `file`）。

## 一、总判断

**从"撞死墙"修正为"可做，但是一个独立的逆向工程项目"。** 原先担心的两堵墙——引擎没有
Mac 版、f27 信封无解——第一堵不成立，第二堵性质变了：

- 引擎在 Mac 上**存在且同族**：`WeChat.app/Contents/MacOS/WeChatAppEx.app` 内的
  `WeChatAppEx Framework`（393 MB，universal x86_64+arm64）就是 Windows `flue.dll`
  的对应物，`wmpf_resources.pak`（32 MB，文件名与 Windows 完全一致）、
  `libvk_swiftshader`、`icudtl.dat`、`ilink2.framework` 全部齐备。
- 启动授权主体从"应用宝服务端"换成"微信自身的 iLink"：Mac 没有应用宝客户端，
  但 Mac 微信**本来就能原生拉起小程序**，走的是 `ilink2.framework` + WeChat 自己的
  握手，而不是应用宝的 f27 签发链。这是另一个（也更"原始"的）逆向问题，不是密钥墙。

**决定性利好**：Mac 引擎把 Windows 上需要硬逆的操作直接做成了一等 CDP 命令
（见 §3）。这意味着调试层和大部分控制层可以"用"而不是"凿"。

**结论**：纯 Mac 原生完整功能**可行性为中到中高**，但它不是"移植"现有代码，而是用现有
项目的方法论和 Go 骨架，针对一个不同的二进制（且很可能是 ARM64）重做宿主与启动层。
预估是以"周"为单位的逆向工程，存在两个必须先验证的 Go/No-Go 关卡（§5 的 Gate 1/2）。

## 二、各层可移植性

| 层 | Windows 现状 | Mac 证据 | 结论 |
|---|---|---|---|
| 引擎本体 | 应用宝 `flue.dll 5.10.7300.414`，SHA 锁死 | `WeChatAppEx Framework` 393 MB，同族 pak | ✅ 有，但**换二进制/换版本** |
| 宿主加载入口 | `GetBrowsingService` + host DLL | `_GetBrowsingService` 在 x86_64 与 arm64 **都导出** | ✅ 入口同名，内部重逆 |
| 宿主初始化 patch | 写死 RVA（`0x1635C0`、`+0x92`…）、IBC/QI/handler | Mach-O，地址/调用约定全不同 | ❌ **全部重逆** |
| 启动信封 | 应用宝 f27，服务端签发 | 引擎含 `\F27`、`force encrypt ... LaunchApplet` | ⚠️ 换成 WeChat iLink，待攻关 |
| 调试通道 | 自建桥把 CDP 封进 WMPF 私有协议 | 引擎原生 `CdpCommand*` + `--allow-inspector` | ✅ **大幅简化**，见 §3 |
| 运行时 hook | Frida + `base.add(RVA)` | Frida 支持 macOS（x64/arm64），但受签名约束 | ⚠️ 可做，有签名门槛 |
| 平台伪装 | hook `.rdata` "windows" 7 字节 | Mac 引擎平台字面量不同 | ❌ 重做（但 Mac 场景未必需要） |
| Go 外壳（MCP/配置/端口/日志） | Windows API + `_other.go` 空桩 | 已能在 Mac `go build ./...` | ✅ 基本可用，补实现 |
| 登录协议 | 复用 wx-dump（应用宝 iLink）Rust sidecar | Mac 微信用 `ilink2.framework` | ⚠️ 授权主体不同，待定 |
| 搜索 / 包导出 | 应用宝在线接口（wx-dump） | 与平台无关，纯网络协议 | ✅ Rust sidecar 可编 darwin |
| 离线解密 | `vendor/KillWxapkg`，纯 Go | 与平台无关 | ✅ 直接可用 |

## 三、关键利好：Mac 引擎的原生 CDP 自动化面

`WeChatAppEx Framework` 内含一整套为小程序自动化设计的 CDP 命令，几乎与本项目 MCP
工具一一对应：

```
CdpCommandLaunchApplet      CdpCommandCloseApplet      CdpCommandSearchApplets
CdpCommandOauth             CdpCommandRouteToPage      CdpCommandNavigateBack
CdpCommandEvaluateJavaScript CdpCommandGetDocument     CdpCommandGetOuterHTML
CdpCommandGetAppletConfig   CdpCommandGetAppletPageInfo CdpCommandGetShareInfo
CdpCommandCaptureScreenshot CdpCommandDispatchKeyEvent  CdpCommandDispatchTouchEvent
CdpCommandInsertText        CdpCommandSleep
```

对照关键日志串：`CdpCommandLaunchApplet::Execute: app_id=`、
`CdpCommandLaunchApplet: launch failed, result=`、`runtime not found after launch`，
以及 `applet::AppletRuntimeManager::OnReceivedQrInfo(...)`。

**含义**：Windows 上 `launch`/`route.navigate`/`cdp_evaluate`/截图/输入事件是靠宿主
vtable patch + Frida 硬做；Mac 引擎把它们暴露成 CDP 命令。只要能让引擎起来并开出
inspector 端口，这些能力多半"调命令"即可，无需复刻 Windows 宿主的全部 patch 序列。

## 四、必须正视的硬骨头与未知

1. **f27 / force-encrypt（最大未知）**。引擎含 `force encrypt enabled, rejecting
   non encrypted LaunchApplet`。需查清 Mac 下 `CdpCommandLaunchApplet` 的启动参数是否
   仍要求加密信封、该信封由谁签（WeChat 本地 iLink 态 vs 远端）。这是 Gate 1。
2. **宿主自起 vs 借微信进程**。SIP 开启、`WeChatAppEx` 为 hardened runtime
   (`flags=0x10000`) + `app-sandbox` 签名，**无法直接向微信进程注入 Frida**。正解沿用
   Windows 思路：**自己写宿主进程 `dlopen` 这个 framework**，用自己的 ad-hoc 签名
   （`allow-jit` + 关闭 library-validation），进程归我们、注入/patch 不受 SIP 限制。
   这是 Gate 2：framework 能否脱离微信主程序、在自建宿主里 `GetBrowsingService`
   初始化成功。
3. **ARM64 + 版本差**。本机是 Apple Silicon，引擎是 universal。文档里的反汇编全是
   x86。两条路：(a) 自建宿主以 x86_64 跑在 Rosetta 2 下、`dlopen` x86_64 切片，部分
   复用 x86 方法论；(b) 直接逆 arm64 切片。另外 Mac 是 4.2.x、Windows 是
   5.10.7300.414，偏移天然不同，Windows 的具体 RVA 只能当"找什么"的线索，不能直接用。
4. **登录授权主体**。wx-dump 走的是应用宝 iLink；Mac 要走 WeChat 自身 iLink
   (`ilink2.framework`)。搜索/包导出若也绑应用宝，则这两项在纯 Mac 下可能要换成
   WeChat 侧等价接口，或保留应用宝**在线接口**（纯网络、与平台无关，Rust sidecar 可
   编 darwin）——需确认应用宝在线接口是否对非 Windows 客户端可用。
5. **平台伪装多半不需要**：Mac 引擎本就是桌面端，按 `platform` 分流的小程序在 Mac
   微信里原本什么表现，就是适配后的表现；Windows 那套"伪装成 android"的 hook 不必移植。

## 五、分阶段计划（带 Go/No-Go 关卡）

**阶段 0 — Mac 可编译可运行的"离线子集"（低风险，先交付价值）**
- 修 `dumpclient/client.go:448` 的 `SysProcAttr.CreationFlags`（拆 `_windows.go`/`_other.go`）。
- `bundle.go` 与各处写死的 `*.exe`：按 `runtime.GOOS` 判平台与后缀。
- wx-dump sidecar 编 darwin（arm64）；`vendor/KillWxapkg` 直接可用。
- 产出：Mac 上能跑登录尝试、离线 `decrypt_wxapkg`、敏感扫描、路由解析、MCP 骨架。
- 用 Wails `darwin/arm64` 打包替代 `build-release.ps1`。

**阶段 1 — Gate 2：自建宿主拉起 framework（关键验证）**
- 写最小 Mach-O 宿主：`dlopen "WeChatAppEx Framework"` → `dlsym(GetBrowsingService)` →
  走通 IBC/QI。自签 `allow-jit` + `disable-library-validation` + `get-task-allow`。
- 先在 Rosetta 下用 x86_64 切片，便于对照 Windows 方法论。
- **No-Go 判据**：framework 强依赖微信主进程/独有 XPC 服务且无法在自建宿主内初始化。

**阶段 2 — Gate 1：开 inspector 端口 + CdpCommandLaunchApplet 启动**
- 让自建宿主带 `--allow-inspector` 开出 CDP 端口；用 `CdpCommandSearchApplets` /
  `CdpCommandLaunchApplet` 实际拉起一个小程序。
- 攻关 force-encrypt：确认启动参数是否需信封、信封来源（本地 iLink 登录态能否满足）。
- **No-Go 判据**：启动强制要求远端签发且本地登录态无法满足的加密信封。

**阶段 3 — 调试/控制层**
- 若 Gate 1/2 过：把 inspector 端口接到现有调试桥/MCP，`cdp_*`、`route.*`、截图、
  输入事件直接映射到原生 `CdpCommand*`。Frida 仅用于 CDP 覆盖不到的观测点。

**阶段 4 — 登录/搜索/导出对齐**
- 按 §4.4 结论决定 Mac 的登录与应用宝在线接口可用性，必要时换 WeChat iLink 等价路径。

## 六、现有项目能复用什么、必须重写什么

- **直接复用**：Go MCP 服务、工具编排、配置/端口/日志、离线解密、调试桥的 CDP 路由
  与多客户端 reqId 机制、整体产品形态与 MCP 工具契约。
- **方法论复用、代码重写**：宿主加载（入口同名 `GetBrowsingService`，内部全重逆）、
  启动流程、平台/窗口/appid hook（改到 Mac 引擎偏移，且多数可被原生 CdpCommand 取代）。
- **可能整体换实现**：登录授权（应用宝→WeChat iLink）、f27/force-encrypt 处理。
- **多半不再需要**：平台伪装（Mac 本就是桌面端引擎）、Windows 作业对象/窗口隐藏/
  netstat-tasklist 端口归属等 Windows 专属机制。

## 六点五、阶段 0 实施结果（2026-12-09，已完成并实测）

阶段 0（离线子集）已落地，在本机 macOS（Apple Silicon，arm64）上实测通过：

- **编译**：`go build ./...` 与 `go vet ./...` 全绿；`go test ./...` 全部通过。
  原先唯一的编译错误（`dumpclient` 用了 Windows 专属的 `SysProcAttr.CreationFlags`）
  已拆成 `detach_windows.go` / `detach_other.go`。
- **构建脚本**：新增 `native/build-mac.sh`，产出 41 MB arm64 `wmpf-gui`（GUI + 内嵌
  MCP），内嵌 darwin 版 `wxapkg-offline`。Wails 链接需 `-framework
  UniformTypeIdentifiers`（脚本已处理）。
- **跨平台构建修复**：`rsrc.syso`（Windows COFF 资源）无平台后缀会让 darwin 链接报
  `unknown file type`，已改名为 `rsrc_windows_amd64.syso`，仅在 windows/amd64 链接。
- **MCP 服务**：`-mcp http` 在 Mac 原生监听、协议握手成功，`tools/list` 全部 51 个
  工具注册正常。
- **本机包发现**：新增 Mac WeChat 布局发现
  （`~/Library/Containers/com.tencent.xinWeChat/Data/.wxapplet/packages/<appid>/<ver>`，
  可用 `WMPF_WECHAT_APPLET_DIR` 覆盖）。`index` 正确列出本机 4 个小程序、`package.resolve`
  正确解析。
- **离线解密/还原（头号能力，端到端实测）**：Mac 微信的包是**明文 wxapkg**（`0xBE`
  魔数，非 Windows 的 `V1MMWX` 加密），已放宽包选择（非 Windows 接受明文包）。通过 MCP
  `decrypt_wxapkg` 对真实本机包 `wx716bccc82e390690` 成功还原 70 个文件、头校验通过、
  `exit=0`；直接用 `wxapkg-offline` 对 `wx8111e39957a6dcc9` 还原出 241 文件完整工程。
- **其余离线工具**：`scan.rules`、`login_status`（正确报无账号，待 sidecar）均正常。

未做（阶段 0 范围外，符合预期）：真正的 GUI 窗口 `.app` 打包（Info.plist/图标）、
登录/搜索/包导出所需的 darwin 版 `wxapkg-dump` sidecar、以及 `launch`/CDP（Gate 1/2）。

改动文件：`dumpclient/{client,detach_*}.go`、`bundle/bundle.go`、`app/{paths,applets_*}.go`、
`wxapkg/manager.go`、`core/service.go`、`cmd/workbench-gui/rsrc_windows_amd64.syso`、
`native/build-mac.sh`、测试与 `.gitignore`。

## 六点八、Gate 2 实测进展（2026-12-10，自建宿主撞闸）

在本机对已安装的 WeChat 4.2.1 / WeChatAppEx（个人研究、仅在自有进程内 `dlopen` 自带
framework，不向微信进程注入）做了自建宿主 PoC，结论**比预期乐观**：

- **✅ 最怕的那关过了**：393 MB 的 `WeChatAppEx Framework` 能被我们自己的 ad-hoc
  签名进程 `dlopen` 加载——SIP 开启下，宿主带 `com.apple.security.cs.disable-library-validation`
  + `allow-jit` entitlement 即可，无需关 SIP、无需注入微信。
- **✅ 入口点确定**：真实启动链是 `WeChatAppEx`(102KB) → `dlopen libappextld.dylib`
  → `dlsym AppExtMain` → 调用。`AppExtMain(argc,argv)` 是正确的 bootstrap 入口，
  冷调 `GetBrowsingService` 必崩（跳 `0x0`，服务未初始化），与 Windows hostcpp 需先
  IBC 一致。
- **✅ 结构要求已摸清**：宿主二进制需放进**两层嵌套 .app**
  （`Outer.app/Contents/MacOS/WeChatAppEx.app/Contents/MacOS/<host>`，模仿
  `WeChat.app/.../WeChatAppEx.app/...`），并补三条 `@executable_path/../Frameworks*`
  的 `LC_RPATH`。满足后 `AppExtMain` 跑完整引擎 bootstrap：自研加载器
  `wcdyf_wrapper` 成功 `dlopen` 全部子框架（`MultiMediaDyn`/`ProtobufLite`/**`ilink2`
  登录栈**/`owl`/`ilink_wrapper`/`libffmpeg` 等，`modules=12 success=1`），并自报
  `product=WeChatAppEx, ext_param4=browser, xweb_version=2.5.9.26333`——即**以 browser
  进程身份完成了引擎装载**。
- **⚠️ 下一个硬骨头**：该 browser 进程被设计成**微信的子进程**，bootstrap 末期走
  `[early_load_ipc]` 并尝试**继承父进程的 mach 端口建立 IPC**（`ipc_available=1`），
  缺少父 IPC 通道后退出。等价于 Windows 上 hostcpp 处理的 mojo/auth 管道。独立拉起需
  满足或打桩这条父 IPC；crashpad_handler 缺失为非致命，可忽略。

**Gate 2 当前判定**：加载/签名/入口/依赖图/进程身份全部打通，**方向成立**；卡点收敛为
“如何让 browser 进程脱离微信父进程的 mach-port IPC 握手独立运行”。这是明确的下一步逆向
目标，但仍是未知数；其后才是 Gate 1（`CdpCommandLaunchApplet` + `force encrypt` 信封）。

PoC 产物与日志：`$scratch/gate2/`（`appext_probe.c`、嵌套 `Nest.app`、`nest.out`）。

## 六点九、父 IPC 握手已完全测绘（2026-12-10）

用高频 ps 轮询捕获了微信真实启动小程序时的全部 `WeChatAppEx` 进程 argv（env 被 macOS
限制读不到，但 argv 已足够）。完整脱敏记录见
`docs/research/2026-12-10-wechatappex-launch-argv.txt`。进程拓扑与 Windows 同构：

- **browser**（`WeChatAppEx`，父进程=微信主程序）：`--product-id=1002`
  `--client_version=...` `--wmpf_root_dir=.../app_data/radium`
  `--wechat-sub-user-agent=MicroMessenger/... MacWechat/...`
  `--bundle-id=5A4RE8SF68.com.tencent.xinWeChat`
  **`--mojo-platform-channel-handle=<继承的 mach 端口>`** ← 连回微信主程序的 mojo 通道。
- **WMPF 服务**：`--type=utility --utility-sub-type=flue.mojom.ILinkServiceHost`
  （“flue” 即引擎，与 Windows `flue.dll` 同名；ILink 为登录/网络栈），由 browser 派生。
- **network / gpu**：标准 Chromium 子进程。
- **小程序本体**：跑在专用 **`Helpers/WeApp.app`** renderer 里：
  `--type=renderer --wmpf-appid=<appid> --wmpf-render-type=1`（`render-type=4 +
  --wmpf-appid=preload-N` 为预加载 renderer）。
- 所有子进程经 `--mojo-named-platform-channel-pipe=<bundle>.mojo_sdk.<n>`（browser 注册
  的 mach bootstrap 服务名）连回 browser。真实启动**不含** `--remote-debugging-port`
  / `--allow-inspector`——默认 **CDP inspector 关闭**，launch 走 mojo，不走 CDP。

**启动链**：微信主程序 →(mojo LaunchApplet)→ `WeChatAppEx` browser →(按 appid)派生
`WeApp` renderer。

### Gate 结论（父 IPC 握手）

“父 IPC 握手”的本质已确定：**Chromium Mojo（EDK）承载在 mach bootstrap 通道上，其上叠加
微信私有的 WMPF/flue mojom 接口**（如 `flue.mojom.ILinkServiceHost` 及 applet 启动接口）。
微信主程序是 mojo 的父端，LaunchApplet 由它经该通道下发给 browser。

因此“脱离微信独立拉起”在 Mac 上的核心工作量是：**由自建宿主实现微信主程序那一侧的 mojo 端点**
——完成 Chromium mojo 的 invitation/握手，并逆向 + 实现 WMPF 的私有 launch mojom。这是
Windows 项目当年用 hostcpp 的 IBC/handler/mojo-pipe 啃下来的那块的 **Mac 直接对应物**，属
**以周计的逆向工程，本会话无法完成，且不保证成功**。其后仍有 Gate 1（`force encrypt` 的 f27
信封）。

潜在捷径（仍需先过 mojo 握手）：自建宿主以 `--allow-inspector` 拉起 browser 后用
`CdpCommandLaunchApplet` 经 CDP 下发——可省去逆向私有 launch mojom，但**省不掉** browser
bootstrap 所需的 mojo 父端握手。

**当前整体判定**：加载/签名/入口/依赖图/进程身份/启动参数/IPC 结构已全部测绘清楚，方向
成立；但把 mojo 父端实现出来是一个独立的大工程，不是一次会话内能“啃穿”的。

### 攻关 mojo 父端的靶已锁定（2026-12-10 续）

- **复用引擎 mojo 不可行**：`WeChatAppEx Framework` 只导出 `FlueMain`/`GetBrowsingService`/
  `AppExtMain` 及大量 `node::` 符号；mojo EDK 符号既不在导出表、也无任何 `mojo::` 内部
  符号（整表仅约 1.0 万符号，已 strip），无法像 Windows RVA 那样按符号/偏移复用。
- **引擎用的是标准 Chromium mojo（非魔改）**：二进制内可见
  `mojo::internal::MultiplexRouter`、`mojo::InterfaceEndpointClient`、
  `remote_cocoa::mojom::*` 等 stock 类型，以及 `mojo/public/mojom/base/version.mojom`。
- **目标版本**：**Chromium 144.0.7559.236**（`Chrome/144.0.7559.236`），Node 20.19/22.x，
  xweb 2.5.9.26333。独立实现的 mojo 父端必须对齐 **M144** 的 invitation + node-channel 线格式。

**mojo 父端的具体工作项（长线，分多次）**：
1. 取 Chromium `144.0.7559.236` 的 `//mojo` + `//base`，编成独立静态库（或重写 M144 的
   node-channel/invitation 握手）。
2. 自建宿主：建 `PlatformChannel`（mach 端口对）→ `posix_spawn` 真实 `WeChatAppEx` browser，
   传captured 的 WMPF argv（`--product-id=1002`、`--wmpf_root_dir=...`、
   `--client_version=...`、`--wechat-sub-user-agent=...`、`--bundle-id=...`）+
   `--mojo-platform-channel-handle=<child port>`。
3. 宿主侧跑 mojo node，`OutgoingInvitation::Send` 完成握手；browser 进入运行态。
4. 逆向/提取 WMPF 私有 mojom（`flue.mojom.ILinkServiceHost` 及 applet 启动接口），由宿主
   充当微信侧下发 `LaunchApplet(appid)`；或改以 `--allow-inspector` 起 browser 后用
   `CdpCommandLaunchApplet` 经 CDP 下发（省步骤 4 的 mojom 逆向，但步骤 1–3 省不掉）。
5. 过 Gate 1（`force encrypt` 的 f27 信封）。

**结论**：本关已从“未知”收敛为“已完全定义、目标版本已锁定的多周工程”。继续推进的最小单元
是“构建 M144 mojo 库 + 自建宿主做 mojo 父端”，无法在单次会话内完成。

## 七、下一步（需用户确认后执行）

建议从**阶段 0** 开始（低风险、立即可用、不触碰逆向），同时并行做**阶段 1 的最小宿主
PoC** 去撞 Gate 2——这是整个方向成立与否的第一道闸。两个阶段都不涉及对微信进程注入，
只在自有进程内 `dlopen` 自带 framework，属个人研究用途。

## 八、在线侧 sidecar 落地：登录/搜索/导出已 Mac 原生可用（2026-12-12）

关键认知修正：**登录 / 搜索 / 导出 不依赖本地微信引擎**，走的是 wxapkg-dump
sidecar 的 **应用宝 iLink 网络协议**（MMTLS over HTTP），与 mojo 父端那关完全解耦。
只有「启动 / 调试」才需要引擎。因此这半边无需等 Gate 1/2，可直接完成。

- **上游定位**：sidecar 即 `github.com/yiyihuohuo/wx-dump`（Rust workspace，CLI 二进制名
  `wx-dump`）。其 `serve --bind ADDR --workspace DIR` 接口、`/api/health`、
  `/api/ilink/{account/keepalive,login/qr,login/check,download,recent,status}` 路由、
  `x-api-protocol: 1` 响应头、`{ok,command,version,protocol,data}` Envelope 形状、
  `WXAPKG_REMOTE_HOME` 环境变量——与 `native/internal/dumpclient` 的期望**逐条吻合**，
  属 drop-in。无任何 Windows-only 依赖；TLS 走 `native-tls`（macOS 用 Security.framework）。
- **已构建并实测**：`cargo build --release -p wx-dump-cli` 在本机产出 arm64 Mach-O
  `wx-dump 1.0.0`；`serve` 起 server 后 `/api/health` 返回正确 Envelope + `x-api-protocol:1`，
  OPTIONS `/api/ilink/account/keepalive` 返回 `Allow: POST`（Go 端版本探测判定为兼容新版）。
- **已接入打包**：`build-mac.sh` 第 2 步自动发现/构建 sidecar（`WXAPKG_DUMP_EXE` 指定、
  或 `WX_DUMP_SRC` 现编、或自动找 `../wx-dump/target/release/wx-dump`），捆绑为 embed 的
  `wxapkg-dump`。GUI 启动时经 `bundle.Ensure` 释放到 `<data>/bin/versions/<ver>/wxapkg-dump`
  并可执行（实测 `-rwx`，`--version` 正常）。
- **可复现性**：wx-dump 源码已置于仓库同级 `/Users/<USER>/code/wx-dump`，build-mac.sh 免配置
  自动发现。登录本身需交互式应用宝扫码（网络行为），管线已完整，非代码问题。

**Mac 适配当前完成度**：
| 功能 | 状态 |
|------|------|
| 解包 / 还原 / 扫描 / 索引（离线） | ✅ 原生可用（阶段 0） |
| MCP server（stdio/http）+ GUI `.app`（图标/签名/起窗） | ✅ 原生可用 |
| 登录 / 搜索 / 导出（在线，iLink sidecar） | ✅ 管线打通，sidecar 实测兼容 |
| 启动 / 调试小程序（引擎 + mojo 父端 + Gate 1 f27） | ⛔ 多周工程，见第六/六点五/七节 |

## 九、启动/调试前置闸实测:沙箱 inherit 已破,引擎在 mojo 之前另有早 abort（2026-12-12）

对"自建父端能否直接 spawn 真实 WeChatAppEx browser"做了实测(拷贝可执行文件 + 重签，
临时数据目录，不触碰真实微信 app/数据):

1. **原样 spawn → SIGTRAP(退出 133),无输出。** WeChatAppEx 可执行文件带
   `com.apple.security.inherit`(继承父沙箱)+ hardened runtime(`flags=0x10000`)+
   Team `5A4RE8SF68`。被非沙箱的自建父进程拉起时，内核在 `libsystem_secinit` 阶段因
   "无可继承的父沙箱"直接 trap。**这是第 0 道前置闸。**

2. **去掉 inherit、ad-hoc 重签(加 `get-task-allow` + `disable-library-validation` +
   `allow-jit`)→ SIGTRAP 消失。** 进程正常启动、越过 secinit，推进到
   `dlopen @rpath/libappextld.dylib`。把 `@executable_path/../Frameworks` 指向真实
   Frameworks 后，`libappextld` **加载成功**(dlopen 报错消失)。
   **结论：launch/沙箱这道前置闸可由"自建宿主/重签去 inherit"解决，与 Gate 2 的
   `dlopen + AppExtMain` 自宿主路线一致。**

3. **但引擎随即在更深处静默 `abort()`(SIGABRT，退出 134，无 stderr/无崩溃报告)。**
   差分测试:`--mojo-platform-channel-handle=<bogus>`、`--mojo-named-platform-channel-pipe=<bogus>`、
   完全不传 mojo 参数——**四种情形退出码完全相同(134)**。说明此 abort 与 mojo 通道解析无关，
   发生在 **mojo 握手层之前**的某个确定性 bootstrap 检查(疑似缺真实启动才具备的数据目录/
   资源/必备启动项，或早期完整性检查)。`lldb` 挂载被 SIGILL 拒(框架含反调试)。

**对问题 A 的修订**：mojo 父端握手仍是核心长线工作(第六/六点五节不变)，但其**前面还多一道
"引擎 bootstrap 预检"闸**，必须先补齐引擎期望的启动环境让它越过这个早 abort、真正进入等待
mojo 父端的状态，才谈得上握手。定位该 abort 的确切位置需先绕过框架反调试。推进顺序因此明确为:
去 inherit 自宿主(已验证) → 补齐 bootstrap 环境越过早 abort(下一步，需反调试) →
实现 M144 mojo 父端握手(多周) → WMPF mojom / CDP 下发 LaunchApplet → Gate 1 f27。

## 十、定位早 abort → 发现引擎的进程内宿主 API（EarlyLoadIpc V1）（2026-12-12）

用 `DYLD_INSERT_LIBRARIES` 注入一个拦 `abort()` 的小 dylib(重签二进制带
`disable-library-validation`，可加载未签名 dylib；借此绕过挡住 lldb 的反调试)，抓到了
第九节那个静默 abort 的调用栈与确切位置，并顺藤摸到引擎的宿主集成接缝。

**abort 调用栈**：`abort ← AppExtMain+0x3a24(失败 thunk) ← AppExtMain+0x45c(判定点)`。
判定点 `libappextld.dylib` 内反汇编：
```
mov  w0, #4            ; 以 4 为参数
bl   0x4c560           ; 调门禁函数
cbnz w0, <继续>        ; 返回非0 → 正常启动
bl   0xbc74 (→abort)   ; 返回0   → abort
```
门禁函数 `0x4c560` 读取 `0x149970/0x149980/0x149988/0x149990` 几个全局量做版本/非空校验
（`cmp w0,#3 / ccmp 各全局,#0`）。这些全局量正是另一个函数写入的——

**引擎对外仅导出 3 个函数(libappextld 全部 `T` 符号)**：
| 导出符号 | 推断职责 |
|----------|----------|
| `AppExtMain` | 引擎主入口（browser 进程运行体） |
| `EarlyLoadIpcSetBrowserSinkV1` | **宿主注册 browser sink + IPC 版本**（写上面那些全局量） |
| `EarlyLoadIpcGetLaunchProviderV1` | **宿主取 launch provider**（下发 applet 启动的句柄） |

`EarlyLoadIpcSetBrowserSinkV1` 内部 `strb w0;strb w1;strb w2;strb w3;str x0,[+0x988]`——
即把 4 个字节(疑似 version_major/minor/flags + sink vtable 指针)存入门禁函数读取的全局量。
主程序 `WeChatAppEx`(102KB)并不按名字导入这些符号(它只 dlopen+dlsym `AppExtMain`)，
说明 `EarlyLoadIpc*V1` 是**专门留给外部宿主 dlsym 调用的集成接缝**。

**对问题 A 的重大修订（路线可能大幅缩短）**：
我们的单独启动之所以 abort，是因为**只调了 `AppExtMain` 而没先调 `EarlyLoadIpcSetBrowserSinkV1`
注册 sink**，门禁校验那些全局量为 0 → 返回 0 → abort。这强烈暗示：
**自建宿主也许无需从零重写 Chromium M144 的 mojo 父端**，而是走引擎自带的进程内宿主 API：
`dlopen libappextld → EarlyLoadIpcSetBrowserSinkV1(填 V1 sink/版本) → AppExtMain → 
EarlyLoadIpcGetLaunchProviderV1() → 经 provider 下发 LaunchApplet`。

**下一步（有界、单独会话可做）**：逆清 `EarlyLoadIpcSetBrowserSinkV1` 的 V1 ABI——
四个字节参数的语义(版本号多半要 ≥ 门禁阈值)、`x0` sink 对象的 vtable 布局与各回调签名；
以及 `EarlyLoadIpcGetLaunchProviderV1` 返回对象的接口。做出能让 AppExtMain **越过早 abort、
进入运行态**的最小宿主，即打通启动链的关键一跃。若该路成立，Gate 的"多周 mojo 父端"可能降为
"逆 V1 ABI + 实现 sink 回调"的小得多的工作量。原裸 mojo 路线(第六/六点五节)作为此路不通时的后备。

### 十·补：两个 EarlyLoadIpc 导出函数的 ABI 轮廓（2026-12-12 续）

反汇编两个导出本体(入口 0xbca0 / 0xbcb4；注意 objdump 的 `+0x4xxxx` 标注是 strip 后
就近符号假象，真正入口就是这两个地址)：

- `EarlyLoadIpcGetLaunchProviderV1(x0)`：`x0 = *(0x149800); tailcall helper_0xf588(x0, x0_in)`。
- `EarlyLoadIpcSetBrowserSinkV1(x0=sink, x1)`：`obj = *(0x149800); if(!obj) return -3;
  else { method_0xf5e0(obj, sink, x1); return 0; }`。

**要点**：两者都依赖内部全局对象 `0x149800`，该对象由 `AppExtMain` 自身早期创建；
`SetBrowserSinkV1` 在它为 NULL 时返回 **-3**。这意味着调用时序不是"先 Set 再 AppExtMain"，
而更可能是 **AppExtMain 内部在创建该对象后、经某回调回调到宿主**，或宿主需在 AppExtMain 的
某阶段(另一线程/回调)再调 Set。门禁函数 `0x4c560` 读的 `0x14997x~0x14999x` 与 `0x149800`
是同族状态。**下一步**:逆 `method_0xf5e0` 与 helper_0xf588 的参数、`sink`(x0)对象的 vtable
回调签名，以及 `0x149800` 的创建点与"回调宿主"的时机，确定正确调用时序——这是做出最小可用
宿主的最后一段 ABI 逆向，属多日工作量。

### 十·补二：GetLaunchProviderV1 的版本化结构体 ABI（2026-12-12 续）

`helper_0xf588`(GetLaunchProviderV1 的尾调目标)揭示启动提供者走版本化结构体约定：
```
EarlyLoadIpcGetLaunchProviderV1(out*):
  provider = *(0x149800)
  if (!provider || !out) return -1
  if (!([provider+0x20] & 1)) return -1           // provider 必须 ready
  if (out->size(u32@0x0) < 0x20) return -1         // 调用方结构体 ≥ 32 字节
  if (out->version(u32@0x4) != 2) return -1        // 版本必须 == 2
  out->obj(@0x8)   = provider
  out->fn0(@0x10)  = 0x1257c                        // 启动提供者方法指针 1
  out->fn1(@0x18)  = 0x12a80                        // 启动提供者方法指针 2
  return 0
```
即宿主传一个 `{u32 size; u32 version=2; …}` 头的 ≥32 字节缓冲，引擎回填 provider 对象 +
两个函数指针(`0x1257c`、`0x12a80`，待反汇编确认其中之一即 LaunchApplet 类接口)。
`SetBrowserSinkV1` 转发的 `method_0xf5e0` 则是把 sink 对象字段拷入 provider 内部并登记。
**最小宿主所需的 ABI 现已定位到"再逆 0x1257c/0x12a80 两个方法 + sink 对象 vtable + 0x149800
创建/ready 时机"即可**，仍属多日逆向，但目标函数地址均已锁定。

### 十·补三：provider 方法是分层版本化工厂（2026-12-12 续，收束）

反汇编 `0x1257c`(GetLaunchProvider 回填的方法指针之一)显示它本身又是一个版本化工厂:
要求入参 `{size≥0x18, version==2}`，内部 `malloc(0x40)`、生成 8 字节 id、把 provider 存入新
对象，再返回一个带 `0x12be4`/`0x12ce0` 两个方法指针的结果对象。即这套 EarlyLoadIpc 宿主 API
是**逐层嵌套的版本化接口链**(全链 `version==2`)，要抵达 `LaunchApplet` 须逐层逆下去并实现
sink 回调。**这从结构上确认了"多日逆向"的判断**：路线清晰、各层入口地址可逐一定位，但不是
单次会话可收尾的工作。启动/调试到此为可执行的长线项，目标与方法均已锁定。

### 十·补四：门面底下是应用层 mojo 序列化，传输层无需自建（2026-12-12 收束）

反汇编 `0x12be4` / `0x12ce0`(工厂返回对象的两个方法)显示它们是**消息序列化+发送**例程：
在栈上拼消息头(常量方法序号，`0x12ce0` 见 ordinal `5`)、以 `ldaddal` 原子自增
`[provider+0x78]` 的序列号(典型 mojo message seqno)、从入参 `x2` 读 `{ptr@0x8, len@0x10}`
载荷(疑似 appid/启动参数)、再经 `0x1195bc`(stub)发送。

**收束判断**：EarlyLoadIpc 宿主 API 是一层薄的版本化门面，底层是把**应用层 mojo 消息**
(方法序号 + seqno + 载荷)序列化后交给引擎。mojo 的**传输层**(invitation/node-channel 握手)
由 AppExtMain 进程内自行承担——**宿主无需重写第六/六点五节设想的 M144 mojo 父端传输层**，
只需：(1) 过 sink 注册门禁让 AppExtMain 进运行态；(2) 按各方法的版本化结构体 + 应用层序号/
载荷格式调用门面方法下发 LaunchApplet。这把启动链的剩余工作进一步限定为**应用层 ABI 逆向**
(各方法序号与载荷布局 + sink 回调签名 + 0x149800 ready 时机)，不再涉及底层 mojo 传输重写。
这是本会话对启动/调试这关能给出的最终结构判断；具体字节级逆向仍属多日长线。

### 十·补五：早 abort 的根因链彻底定位——缺"初始化消息"（2026-12-12）

把门禁根因逆到底：
- 门禁 `0x4c560(4)` 读全局 `0x149970/0x149980/0x149988`，为 0 即 abort。
- 这些全局由**初始化函数 `0x4c204`** 填入(`str arg[0]→0x149970`；`0x149980=min(arg,5)`；
  `str x0→0x149988`)。
- `0x4c204` 的调用者是 `0x137e0~0x13b8c` 一簇(单个函数内多个 `bl`)——这是 EarlyLoadIpc 的
  **消息/命令分发区**(多分支 switch 形态)。

**根因**：门禁全局只有当这个分发器处理到"初始化/配置消息"时才被 `0x4c204` 填上。真实启动里，
父进程(微信)在 mojo 握手后随即下发该初始化消息 → 分发器 → `0x4c204` → 门禁通过。我们单独
启动既无父进程也无任何消息 → 分发器从不触发 → 全局恒为 0 → AppExtMain 早 abort。

**对"现在卡在哪"的最终答复**：不是加载不了引擎(能)，也不是某个签名/沙箱(已解)，而是
**引擎在早期要求收到一条"EarlyLoadIpc 初始化消息"后才肯继续；该消息正常由父进程经 IPC 下发，
自建宿主尚未产生它**。两条可能的产生方式：(a) 通过导出的 `EarlyLoadIpcSetBrowserSinkV1` 在进程内
注入(需逆清其回调时序与 `0x149800` ready 条件)；(b) 完成足够的 mojo 握手让"父端"把该消息送进
分发器 `0x137e0`。无论哪条，剩余都是应用层 ABI/时序逆向(多日)，但根因与目标函数地址现已全部锁定。

### 十·补六：运行时插桩确证——init 消息只来自 mojo 通道（2026-12-12，修正）

用注入 dylib 拦 `getenv`/`open`/`abort` 跑 WeChatAppEx(重签去 inherit 版)到 abort，trace 显示
abort 之前引擎只做了：读 `<exe dir>/Info.plist`(我们的拷贝目录没有→失败)、读自身可执行、
创建 `<wmpf_root_dir>/cache/ldmain.mmap`(O_RDWR|O_CREAT)、读 `/dev/urandom`，随后撞门禁 abort。
**全程没有 getenv 任何 WMPF/IPC 初始化变量，也没 open 任何“初始化消息”文件。**

结合此前"传/不传/乱传 mojo handle，abort 退出码完全相同(134)"：门禁全局
(`0x149970/80/88`)**只有在真实 mojo 握手把 EarlyLoadIpc init 消息送进分发器 `0x137e0` 时**
才会被 `0x4c204` 填上。既不走 env、也不走文件。

**对第十节结论的修正(更保守)**：进程内走 `EarlyLoadIpcSetBrowserSinkV1` 的"捷径"**单独走不通**
——该导出在内部全局对象 `*(0x149800)` 建好前返回 -3，而那个对象是握手阶段才创建的。因此
**要越过早 abort，确实需要一个能完成 mojo invitation 握手、并下发那条 EarlyLoadIpc init 消息的
父端**，无法纯进程内注入绕过。这部分收回了"mojo 传输层可完全不自建"的早期乐观判断。

**最小父端的边界(仍小于完整 browser-process 父端)**：只需(1)建 mach PlatformChannel；
(2)posix_spawn 真实 WeChatAppEx 并补齐 `<exe dir>/Info.plist`、有效 `--mojo-platform-channel-handle`、
`wmpf_root_dir`;(3)实现 M144 mojo invitation + node-channel 握手到能收发应用层消息；
(4)下发 EarlyLoadIpc init 消息(字段布局见门禁/`0x4c204` 入参)让引擎过 abort。(3)是多日硬骨头。

## 十一、关键突破：引擎可独立 boot，握手是标准 Chromium MachPortRendezvous（2026-12-12）

搭父端骨架前先排除变量，结果连翻两项早先判断：

**1. 早 abort 的真因是缺 bundle，不是缺 mojo init（修正第十·补六）。**
之前只拷了可执行文件(无 Info.plist)。改为**拷贝完整 `WeChatAppEx.app`(含 Info.plist +
Frameworks，764MB)、ad-hoc 重签去 inherit** 后，进程**不再 abort，持续运行**：
加载全部子框架(`WeChatAppEx Framework`/`ilink2`/`owl`/`ilink_wrapper`/`libffmpeg` 等，均
`status=ready`)，并向真实系统服务(windowserver.active / CARenderServer / coreservicesd /
dock.server / configd)做 bootstrap 查找。**即：自建启动无需 mojo 父端即可越过早期初始化，
门禁 abort 纯粹是 bundle 解析失败所致。**

**2. 握手机制 = 标准 Chromium `MachPortRendezvousServer`（开源，非私有协议）。**
引擎运行到需要 mojo 通道时，执行：
```
bootstrap_look_up(name = 5A4RE8SF68.com.tencent.xinWeChat.MachPortRendezvousServer.<child_pid>)
  -> kr=1102 (BOOTSTRAP_UNKNOWN_SERVICE，我们没注册 → 随后退出)
```
这正是 Chromium `base/apple/mach_port_rendezvous.cc` 的 `MachPortRendezvousServer`：父进程以
`<team_id>.<bundle_id>.MachPortRendezvousServer.<child_pid>` 之名注册一个 bootstrap 服务，
子进程 `MachPortRendezvousClient` 查到后发一条带 audit token 的 mach 消息，父端回复一组
`(key -> mach port)`，mojo 的 `PlatformChannel` 端口即在其中一个约定 key 下传入。

**对剩余工作的再修正（路线进一步明确、且有开源参照）**：
父端骨架需要：
1. `posix_spawn` 完整 bundle 的(去 inherit 重签)WeChatAppEx，拿到 child_pid；
2. 以 `…MachPortRendezvousServer.<child_pid>` 注册 bootstrap 服务(serve 一次 rendezvous 请求)；
3. 按 Chromium MachPortRendezvous 协议回复 `(key->port)`，其中含 mojo PlatformChannel 的
   接收/发送端；
4. 在该 channel 上跑 mojo invitation(EDK)握手；
5. 下发 applet 启动。
传输层(1-3)对齐的是**公开的 Chromium 源码**，不再是黑盒私有协议——这是本关最大的降风险。

### 十一·补：父端骨架跑通到协议边界，抓到 rendezvous 请求（2026-12-12）

骨架源码见 `docs/research/mojo-parent-skeleton/`。已验证：
- 父端以 `bootstrap_check_in` 注册 `…MachPortRendezvousServer.<自身pid>` **成功(kr=0)**；
- `posix_spawn` 完整 bundle 的引擎后，子进程 `bootstrap_look_up` 该名 **成功(kr=0)**，
  连上我方 server port；
- 子进程随即发来 rendezvous 请求：`msgh_id=0x6D6A7636`，纯 header(24B)+ 回复端口，无 payload，
  然后阻塞等回复(我方未实现回复 → 子进程存活到被我们 SIGKILL，status=0x9)。

**关键更正**：服务名用的是**父进程 pid**（子进程以 `getppid()` 计算），无需挂起-取 pid-再注册。
至此"把引擎拉起来并被它当作 rendezvous 服务端"这段**完全打通**；剩余为按 Chromium
`mach_port_rendezvous.cc` 组装带 mojo 通道端口的回复 + mojo invitation 握手 + 下发 LaunchApplet。

### 十一·补二：rendezvous 回复成功，引擎进入 mojo bootstrap（2026-12-12）

对照 Chromium 144.0.7559.236 的 `base/apple/mach_port_rendezvous.{cc,h}` 实现了回复：
- 确认请求 id `'mrzv'`=0x6D727A76 **与抓到的一致**（实锤 stock Chromium M144）；回复 id `'MRZV'`=0x4D525A56。
- **macOS 上 `--mojo-platform-channel-handle=<N>` 的 N 就是 rendezvous key**：父端把 mojo 通道端口
  注册在 key=N 下，子进程用 N 取端口。N 由父端决定（骨架用 3）。
- 回复布局（无 info-plist 变体）：`mach_msg_base_t`(header `MRZV`+`MOVE_SEND_ONCE`+`COMPLEX`，
  body.descriptor_count=N) + N×`mach_msg_port_descriptor_t` + N×`uint32 key` + `uint64 额外数据长度(0)`，
  4 字节对齐。手工 pack。

**结果（里程碑）**：发出回复后子进程**接受并推进到 mojo 初始化**——随即
`bootstrap_check_in` 注册自己的 `…mojo_sdk.<n>` 通道与自己的
`…MachPortRendezvousServer.<child_pid>`（供其 renderer 子进程）。即引擎收下了我们经 key=3 交付的
mojo 通道端口，进入 mojo bootstrap。子进程保持存活（被我们 SIGKILL，status=0x9）。

**下一步**：按 mojo `OutgoingInvitation::Send`/`channel_mac` 由父端（inviter）先发 invitation。
端口方向需按 mojo channel_mac 调整（子进程 endpoint 应为 receive right，父端持 send right 先发）。
这是 mojo EDK 协议对齐，属多日工作，但传输层已完全连通。

### 十一·补三：mojo channel_mac 握手成功，通道双向建立（2026-12-12）

对照 M144 `mojo/core/channel_mac.cc` 修正端口方向并实现握手：
- 方向：**父端持 send right、子进程持 receive right**。父端 `mach_port_allocate` 得 R、
  `insert_right(MAKE_SEND)` 留 send 右，rendezvous 回复里以 **`MOVE_RECEIVE`** 把 R 的接收权
  交给子进程（key=3）。
- 握手：父端另建 `parent_recv`，发 `kChannelMacHandshakeMsgId='mjhs'`(0x6d6a6873)，
  `bits=MACH_MSGH_BITS(COPY_SEND, MAKE_SEND)`，`remote=send_port(R)`，`local=parent_recv`
  （MAKE_SEND → 子进程得到回父端的 send 右）。
- 普通消息 id：inline `'MOJO'`(0x4d4f4a4f)、OOL `'MOJ+'`(0x4d4f4a2b)。

**结果（里程碑）**：握手 `kr=0` 后，子进程**立即在 `parent_recv` 上回发一条 `'MOJO'` inline
消息(mach size=116)**——即 mojo node-channel 的首条消息。**父端↔引擎的 mojo 通道已双向建立、
开始交换 node 消息。** 首条消息 payload 已抓取（见提交历史/日志），含长度字段与疑似 64-bit
node name 片段。

**下一步**：实现 mojo **node-channel / invitation / ports** 协议层——解析这条消息、按 invitation
流程回 `ACCEPT_INVITEE`/`ACCEPT_INVITATION` 并建立 primary pipe，随后到 WMPF mojom 下发
LaunchApplet。这几层是 mojo EDK 的核心协议，属多日/多周工作，但传输与通道层已完全打通。

### 十一·补四：发送 ACCEPT_INVITEE；引擎首条 node 消息分帧待解（2026-12-12）

拿到 M144 `node_channel.{h,cc}` + `channel.h` 的权威格式后，实现了 inviter 侧 `ACCEPT_INVITEE`
发送（分层：channel_mac inline mach `'MOJO'` → `Channel::Header`(16B,num_header_bytes=16,
type=NORMAL=1,num_handles=0) → `NodeChannel::Header`(8B,type u32=ACCEPT_INVITEE=0) →
`AcceptInviteeData`(inviter_name 16 + token 16 + capabilities 8 = 40B)，num_bytes=64）。
`mach_msg` 发送 `kr=0`。

node 层枚举(非 Win)：ACCEPT_INVITEE=0, ACCEPT_INVITATION=1, ADD_BROKER_CLIENT=2,
BROKER_CLIENT_ADDED=3, ACCEPT_BROKER_CLIENT=4, EVENT_MESSAGE=5, REQUEST_PORT_MERGE=6,
REQUEST_INTRODUCTION=7, INTRODUCE=8, BROADCAST_EVENT=9, ACCEPT_PEER=10, BIND_BROKER_HOST=11。
NodeName = 两个 u64(v1,v2)，裸 memcpy，小端。

**结果**：引擎**未回** ACCEPT_INVITATION，仍只发它握手后那一条 116B `'MOJO'` 消息后静默
（保持存活）。该消息 mach body 92B，每次仅 off20 的 4 字节随机、余固定，但按
`Channel::Header`（num_bytes@0 / 带或不带 8B inline 长度前缀）的几种解读都**不自洽**
（num_bytes 解出 0 或 80 对不上头长校验）。原始字节样本：
`00 00 00 00 50 00 00 00  00 00 00 00 10 00 00 00  50 00 00 00 <rnd4>  01 00 00 00 18 00 01 00
 00*16  18 00 00 00 00..  08 00 00 00 30 00 00 00 00..  10 00 00 00 01 00 00 00 00..`
（4 字节一组可读出 80,16,80,1,24/1,24,8,48,16,1 等值）。

**推断/待办**：引擎首条消息可能带 **mac handle 扩展头**（`MachPortsExtraHeader`+`MachPortsEntry`，
使 num_header_bytes>16）或走 **OOL（`'MOJ+'`）** 封装，或角色/顺序与标准 Chromium 不同。
下一步须：(a) 写独立解析器按 `Channel::Header`+mac 扩展头严格解帧识别其 node type；
(b) 据此补齐 node-channel/ports/introduction 协议并回正确应答，建立 primary pipe；
(c) 再到 WMPF mojom 下发 LaunchApplet；(d) f27 门。这几层是 mojo EDK 核心协议重实现，
属多日~多周工作。**传输层与通道握手已完全打通**，阻点转为纯协议对齐。

### 十一·补五：关键修正——引擎用 ipcz 而非 legacy node/ports（2026-12-12）

修正了两处 channel_mac 组帧（权威来自 M144 `channel_mac.cc` `SendMessageLocked`/`OnMachMessageReceived`）：
inline mach body 实际布局是 **`[u32 desc_count][u64 data_num_bytes][Channel::Message]`**
（我此前漏了开头 4 字节 desc_count）。两个 bug：
- 发：ACCEPT_INVITEE 漏写 desc_count=0 → 引擎把 u64 长度低 4 字节读成 descriptor_count≠0、
  而 COMPLEX 位为 0 → 判 malformed → 关通道。（这是引擎收到后沉默的真因。）
- 收：payload 起点在 body+12，不是 body+0。

修正后正确解出：`desc_count=0, data_num_bytes=80`。但那 80 字节**不符合 legacy
`Channel::Message::Header`**（解出 num_header_bytes=80、num_handles=54288 等垃圾）。

**结论：WeChatAppEx(Chromium M144) 的 mojo 走 ipcz（MojoIpcz，M120+ 默认），不是 legacy
node/ports。** 之前的 ACCEPT_INVITEE / node_channel 路线用错了协议层。角色也吻合：ipcz 中
**非 broker 方（子进程）主动先发连接消息**，正是观察到的“握手后立刻发一条 80B”。

引擎首条消息（Channel::Message 80B，位于 body+12）原始字节：
`10 00 00 00  50 00 00 00  <rnd4>  01 00 00 00  18 00 01 00  00*16  18 00 00 00 00 00 00 00
 00 00 00 00  08 00 00 00  30 00 00 00 00 00 00 00  10 00 00 00  01 00 00 00  00..`
疑为 ipcz `ConnectFromNonBrokerToBroker`（含 protocol_version / num_initial_portals /
driver object 引用等）。

**下一步（协议重定向到 ipcz）**：取 `third_party/ipcz` 的 MessageHeader 与
node connect 消息（ConnectFromBrokerToNonBroker / ConnectFromNonBrokerToBroker）定义，
解析此 80B、回正确的 broker→non-broker 连接消息，建立 ipcz NodeLink 与初始 portal，
再到 WMPF mojom。ipcz 是独立且庞大的 IPC 协议，工作量不亚于 node/ports。

### 十一·补六：引擎首条 ipcz 消息已解码 = ConnectFromNonBrokerToBroker（2026-12-12）

取 `third_party/ipcz/src/ipcz/{message.h,node_messages.h,node_connector.cc}`（tag 144）后，
把那 80B（Channel::Message，位于 mach body+12）解码成功。参数区完全自洽：

| cm 偏移 | 字节 | 含义 |
|---|---|---|
| +36 | 18 00 00 00 | StructHeader.size = 24 |
| +40 | 00 00 00 00 | StructHeader.padding = 0 |
| +44 | 00 00 00 00 | V0.protocol_version = 0（= ipcz kProtocolVersion）|
| +48 | 08 00 00 00 | V0.num_initial_portals = 8 |
| +52 | 30 00 00 00 | V1.features = 偏移 48（指向数组）|
| +56 | 00 00 00 00 | V1.padding |
| +60 | 10 00 00 00 | ArrayHeader.num_bytes = 16 |
| +64 | 01 00 00 00 | ArrayHeader.num_elements = 1 |
| +68 | 00..(8B) | Features::Bitfield 元素 = 0 |

→ 确认是 ipcz **`ConnectFromNonBrokerToBroker`（message_id=1）**，非 broker 子进程主动发出。
ipcz 消息基址在 cm+12（features 偏移 48 = cm60−cm12 反推），MessageHeader 24 字节
（其 size/version/message_id 三元组落在 cm+16：`18 00 01 00` = size24/ver0/**id1**），
其前 cm[0..11](`10 00 00 00 50 00 00 00 <rnd4>`)是 mojo channel.cc 的 ipcz Channel 级封头
（头长16/总长80/序号）。引擎的 ipcz 快照头部 micro-layout 与 144 源码略有出入，但参数语义一致。

ipcz node 消息 id 表：0=ConnectFromBrokerToNonBroker, 1=ConnectFromNonBrokerToBroker,
7=ConnectFromBrokerToBroker, 10/11/12=Request/Accept/RejectIntroduction, 20=AcceptParcel …

**下一步（难点所在）**：回 **`ConnectFromBrokerToNonBroker`(id=0)**——它必须携带
`broker_name`+`receiver_name`（两个 16B NodeName）、protocol_version、num_initial_portals，
以及一个 **shared-memory driver object（link memory buffer）作为 `buffer` 字段**。这意味着要
实现 ipcz 的 driver object 序列化 + 初始 link-memory 共享缓冲（mac 上为 mach 内存端口）+
初始 portal。这是 ipcz 协议的实质重实现，多日~多周。传输/通道/首消息解码均已打通。

### 十一·补七：ipcz 封帧/结构/缓冲初始化 全部定稿（2026-12-12）

构造 `ConnectFromBrokerToNonBroker` 所需的权威格式已集齐（M144 源码）：

**Channel 层（mojo/core/channel.cc `IpczMessage`）**：ipcz 消息 = `IpczHeader` + ipcz bytes，
无第二层头。macOS 上 `SupportsMultipleNotifiers()`=false → 不写 experimental_v3，那 4 个“随机”
字节是未初始化的 v2 时间戳/填充，接收方忽略，broker 可填 0。
- `IpczHeader`：`size`(u32,=16=sizeof(IpczHeader)) @0；`num_bytes`(u32,含头) @4；`num_handles`(u16)；
  v2.creation_timeticks_us 等（mac 忽略）。接收校验 `size>=kMinIpczHeaderSize` 且 `num_bytes>=size`。
  payload（ipcz MessageHeader 起点）在 offset = sizeof(IpczHeader)=16。
  → 之前观察到 cm[0]=16、cm[4]=80 完全吻合（80=16头+64 ipcz）。
- handles 不写进 buffer，仅计入 `num_handles`；复杂 mach 封装（端口描述符）在 channel_mac.cc 决定（待取）。

**ipcz 线结构（third_party/ipcz/src/ipcz/message.h，#pragma pack(1)）**：
- `MessageHeader`(=MessageHeaderV0, sizeof=24)：size u8@0, version u8@1, message_id u8@2,
  reserved0[5]@3, node_sequence_number(SequenceNumber=u64)@8, driver_object_data_array u32@16,
  reserved1 u32@20。
- `StructHeader`{u32 size; u32 padding}(8)；`ArrayHeader`{u32 num_bytes; u32 num_elements}(8)；
  `DriverObjectData`{u32 driver_data_array; u16 first_driver_handle; u16 num_driver_handles}(8)；
  `DriverObjectArrayData`{u32 first_object_index; u32 num_objects}；kInvalidDriverObjectIndex=0xffffffff。
- 消息序布局：[MessageHeader 24][params: StructHeader+V0+V1][params 内数组]
  [DriverObjectData 数组 @header.driver_object_data_array][各 object 的 payload 数组]。
  `buffer` 字段存 driver object 索引（0）；handle 单独随 Transmit 传。

**NodeLinkMemory 主缓冲（node_link_memory.cc，128KiB）初始化**：清零后仅
`next_buffer_id=1`@0、`next_sublink_id=12`@8（kMaxInitialPortals=12），再对 6 个 BlockAllocator 区
各调 `InitializeRegion()`。
- `BlockAllocator::InitializeRegion()`：memset 0 全区 + 只改最后一块头
  `free_block_at(last).SetNextFreeBlock(0)`。BlockHeader{u16 version; i16 next}(4)，
  next 为相对（absolute-index-1），零区即每块指向后继；末块 next=-(L+1) 解析为 0=链尾哨兵；
  block0 永不分配、为链头。→ 复刻 = 清零 + 末块头写 {0, -(num_blocks)}（num_blocks=region/block_size）。
- driver object（shared_buffer.cc）：`BufferHeader`(32)：size=32@0, buffer_size=131072@4,
  mode=kUnsafe=2@8, padding@12, guid_low@16, guid_high@24；mac 上序列化带 1 个 mach send right。

**仍需（下次先取）**：`channel_mac.cc` 的 `WriteNextIpczMessage`/复杂消息——ipcz handle→
mach 端口描述符 + 是否带 mac 扩展头；`block_allocator.h` 的 `last_block_index()`/BlockHeader；
各 BlockAllocator 区的 block_size 与 num_blocks（由 PrimaryBuffer 各 mem_for_* 数组尺寸推出）。
集齐后即可实现并发送 ConnectFromBrokerToNonBroker（complex mach 消息，1 端口描述符=128KiB 共享内存）。
