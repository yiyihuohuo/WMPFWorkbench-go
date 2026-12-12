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
- 子进程随即发来 rendezvous 请求：`msgh_id=0x6D727A76`，纯 header(24B)+ 回复端口，无 payload，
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

### 十一·补六：引擎首条 ipcz 消息解码（2026-12-12，按实测修订）

首条 `ConnectFromNonBrokerToBroker` 共 80 字节，含 16 字节通道头和 64 字节 ipcz 消息。
下表以通道头为起点，数组偏移以 ipcz 消息为起点。复现样本见 `tests/ipcz_test.c`。

| 通道内偏移 | 字段 | 实测值 |
|---|---|---|
| +0 / +2 / +4 | 头长 / 句柄数 / 总长 | 16 / 0 / 80 |
| +8 | creation_timeticks_us | 64 位时间戳 |
| +16 / +17 / +18 | MessageHeader.size / version / message_id | 24 / 0 / 1 |
| +40 / +44 | StructHeader.size / padding | 24 / 0 |
| +48 / +52 | protocol_version / num_initial_portals | 0 / 8 |
| +56 | features | 48，指向通道内 +64 |
| +64 / +68 | ArrayHeader.num_bytes / num_elements | 16 / 1 |
| +72 | feature_bits | 64 位特性字 |

ipcz node 消息 id 表：0=ConnectFromBrokerToNonBroker, 1=ConnectFromNonBrokerToBroker,
7=ConnectFromBrokerToBroker, 10/11/12=Request/Accept/RejectIntroduction, 20=AcceptParcel …

### 十一·补七：ipcz 封帧、结构与缓冲初始化（2026-12-12，按实测修订）

**Channel 层**：[M144 channel.h](https://github.com/chromium/chromium/blob/144.0.7559.236/mojo/core/channel.h)
定义的 `IpczHeader` 为 `u16 size`、`u16 num_handles`、`u32 num_bytes`、`i64 creation_timeticks_us`。
旧笔记把前两个字段合并成了一个 u32，只有零句柄时看起来一致。回包第一组字节为
`10 00 01 00`。句柄通过 Mach 描述符传递，无额外的 macOS 扩展头。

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

### 十一·补八：真实引擎接受 broker 回包并发送 NodeLink 消息（2026-12-12）

[父端骨架](mojo-parent-skeleton/README.md) 已完成一次性握手。实验中用测试副本和独立数据目录，
不加载探针。按 [channel_mac.cc](https://github.com/chromium/chromium/blob/144.0.7559.236/mojo/core/channel_mac.cc)
构造 `MOJO` 复杂消息，含 28 字节 Mach 基头、12 字节端口描述符、8 字节长度、184 字节通道帧。
共享内存使用一个 `MOVE_SEND` 端口。根据
[node_link_memory.cc](https://github.com/chromium/chromium/blob/144.0.7559.236/third_party/ipcz/src/ipcz/node_link_memory.cc)
在 256 字节保留头和 12 个 64 字节初始状态之后，依次设置 64×1484、256×9、512×8、
1024×4、2048×4、4096×4 六个分配区。

`ConnectFromBrokerToNonBroker` 的 ipcz 部分共 168 字节。以 MessageHeader 为基址，
参数区在 +24，features 在 +88，driver object 表在 +104，数据数组在 +120。
数据数组含 40 字节内容，前 8 字节是
[Transport 的 ObjectHeader](https://github.com/chromium/chromium/blob/144.0.7559.236/mojo/core/ipcz_driver/transport.cc)
（size=8、type=1），后 32 字节是 BufferHeader。

**实测结果**：父端按首包声明的 8 个 portal 回复，收到序号 0 至 14 的后续帧。
前两条为 `ReferNonBroker`（各带一个端口，分别请求 3、4 个 portal），接着是 13 条
`AcceptParcel`，涉及 sublink 1 和 12。这里的 15 条是主动观察上限。
[Mojo invitation.cc](https://github.com/chromium/chromium/blob/144.0.7559.236/mojo/core/ipcz_driver/invitation.cc)
保留 portal 0 供内部服务使用，应用附件从 1 开始。仅凭子链路编号暂不能确定 WMPF 方法。
父端尚未接管转介端口、维护路由或发送应用层初始化消息。

### 十一·补九：两个 Helper 转介完成，主接口 QueryVersion 往返成功（2026-12-12）

**本机测试环境**。早期测试副本只对主程序做了开发签名。普通 Helper 与 GPU Helper 仍要求
继承沙盒，在系统初始化时退出，主端仍能发出转介请求。改用临时完整副本，主程序和这两个
Helper 均使用独立开发签名，并使用空数据目录。当前工作目录需允许创建 `log/`。
运行期间仍能看到 crashpad 和 sandbox extension 警告，本次没有测试崩溃上报或沙盒文件访问。

**转介流程**。按 Chromium M144 的
[NodeConnectorForBrokerReferral](https://github.com/chromium/chromium/blob/144.0.7559.236/third_party/ipcz/src/ipcz/node_connector.cc)
及 [node_messages.h](https://github.com/chromium/chromium/blob/144.0.7559.236/third_party/ipcz/src/ipcz/node_messages.h)
实现。主通道与 Helper 通道放在同一个 Mach port set 内，独立维护收包序号。

1. 从 `ReferNonBroker`（id 2）接管一个发送权，发 `mjhs`，等待 Helper 的
   `ConnectToReferredBroker`（id 3）。超时向主引擎回 `NonBrokerReferralRejected`（id 6）。
2. 给 Helper 发 `ConnectToReferredNonBroker`（id 4，312 字节通道帧），依次传入
   broker 链路内存、直连端口接收权、直连链路内存。
3. 再给主引擎发 `NonBrokerReferralAccepted`（id 5，208 字节），传入直连端口发送权及同一份
   直连内存。两端共享新节点名称和直连内存 GUID。broker 链路内存独立。
4. 一次实测两组 portal 数为 3/8 和 4/8。直连内存中 `next_sublink` 从 12 增至 174 和 73，
   表明两条直连链路都在分配子链路。数值是观察时的快照。

**主接口往返**。依据
[Mojo 接口控制定义](https://github.com/chromium/chromium/blob/144.0.7559.236/mojo/public/interfaces/bindings/interface_control_messages.mojom)
和 [消息头布局](https://github.com/chromium/chromium/blob/144.0.7559.236/mojo/public/cpp/bindings/lib/message_internal.h)，
`--query-version` 在 sublink 1、interface 0 上发送 `Run(QueryVersion)`。
使用 64 字节内联 Mojo 请求，返回 96 字节消息，方法为 `0xffffffff`，flags=2，
请求号 65537 与发出时一致，接口版本为 0。主引擎共发来 53 条握手后消息，两个转介均成功。
这一步验证了应用管道双向可用，尚未确认 WMPF 方法语义。

| sublink | 方法 | 观察结果 |
|---|---|---|
| 1 | `0x4b3dfb94` | 内联 64 字节，要求响应，request=1 |
| 1 | `0x43f1d568` | 内联 64 字节，要求响应，request=2 |
| 1 | `0x7c3bfdc0` | 传入一个 RouterDescriptor，new_sublink=12 |
| 12 | 未解析 | 首个 parcel 又传入子链路 14 |

下一步需要确认前两条业务请求的接口定义和响应结构，并处理交付的路由。当前只记录元数据，
没有根据方法编号猜测业务响应，也没有验证小程序启动。


### 十一·补十：WeChatBrowser 只有两条单向方法（2026-12-12）

x86_64 切片里，`applet.mojom.WeChatBrowser` 的服务端分发在 `0x65fc650`。
它只识别两个方法序号，并且拒绝消息头版本 0 和 1。版本 2 及以上才继续，
载荷相对指针位于消息头偏移 32。

| 序号 | 方向 | 参数 |
|---|---|---|
| `0x44405922` | 单向 | 40 字节。偏移 8 是 `int32`，偏移 16 是字符串相对指针，偏移 24 的 16 字节 union 首 dword 为 0 时表示没有 union |
| `0x332c0fd9` | 单向 | 同样 40 字节。字符串在偏移 8，`int32` 在偏移 16，union 仍在偏移 24 |

`0x44405922` 的代理函数是 `0x65fc250`。`wechat_browser_host_impl.cc` 里的
`AddTab` 和 `AfterProcessLaunched` 都会调用它，整型值和字符串来自各自的调用参数，
代理本身没有常量 appid。`0x332c0fd9` 的代理在 `0x65fc450`。
两条都调用 `0x1b5b0` 发送，不分配响应回调。

`applet_manager_v3.cc` 的 `LaunchApplet` 位于 `0xad21130`。它记录 `app_id` 和
`launch_config` 后把任务交给 task runner，没有直接落到上述两个序号。
因此这两条已确认的线格式还不能当作启动调用发出。

父端的 `ipcz_wechat_notify` 按上面的 `0x44405922` 布局编码版本 2 消息，
空字符串和带字符串两种形式都有离线测试。`--bind-browser` 仍停在
`QueryVersion` 成功，不会发送这条业务消息。HostInterface 的 `0x7c3bfdc0`
以及它带出的 `flue.mojom.GeolocationHost` 管道也仍未处理。


### 十一·补十一：LaunchApplet 停在空的 runtime proxy（2026-12-12）

`WmpfBrowsingService` 的构造函数在 `0xad2d470`，对象虚表是 `0xd0b39a0`。
`IAppletManagerV3::LaunchApplet`（`0xad21130`）把实际工作投递到 `0xad1e720`。
那里读取单例偏移 `0x40` 的 runtime proxy。指针为空时只留下 `runtime proxy is null`，函数返回。

runtime proxy 由 `InitializeInternal`（`0xad36920`）创建。它的 handler 参数为空时留下
`s_handler is null`，不会创建对象。创建路径分配 `0x148` 字节，构造函数是 `0xad41980`，
旧对象的析构是 `0xad41f60`。`InitilizeAppletCore`（`0xad374f0`，二进制里的拼写）
把 `InitializeInternal` 投递到 task runner。

调用 `InitilizeAppletCore` 的两处都在 `applet_host_impl.cc`。
`AfterProcessLaunched` 位于 `0xad3ad30`，`LaunchAppletStandalone` 位于 `0xad3b270`。
同一虚表 `0xd0b36c0` 上还能看到 `CloseApplet`、`SetJsApiHandler`、`SetAppletEventHandler`、
`SendJsApiOrEventResponse`、`CallAppletCommand`、`SendAppletEvent` 和 `SendAppletEventNoCallback`。
这些是进程内的 `IAppletManagerV3` 方法，不是已经编码的两条 `WeChatBrowser` 单向消息。

`runtime_impl.cc` 收到名称为 `applet.mojom.WeChatBrowser` 的绑定请求后调用 `0x62656d0`，
日志文本是 `bind interface success`。现有的 `--bind-browser` 能到达这一步。
它还没有调用 `InitilizeAppletCore`，因此 runtime proxy 仍为空，`LaunchApplet` 不会继续。
在确认进入 `0xad3ad30` 或 `0xad3b270` 的 Mojo 消息之前，父端继续不发送 `0x44405922`。

### 十一·补八：IpczHeader 确认；引擎 ipcz 结构与上游 144 有实差（阻点转向反汇编）（2026-12-12）

`channel.h` 的 `IpczHeader`（#pragma pack(1), 16B, macOS）：
`uint16 size@0 | uint16 num_handles@2 | uint32 num_bytes@4 | int64 v2.creation_timeticks_us@8`。
`kMinIpczHeaderSize=offsetof(v2)=8`；experimental_v3 仅 Android/Linux-fuzz，mac 无。
→ 解析器核对子进程消息**完美吻合**：size=16, num_handles=0, num_bytes=80, v2=时间戳。

带 handle 的发送（channel_mac.cc `SendMessageLocked`）：handles 非空 → `MACH_MSGH_BITS_COMPLEX`，
msgh_id 仍 `'MOJO'`（除非总长≥一页才 `'MOJ+'` OOL）。布局顺序：
`mach_header | mach_body(desc_count=N) | N×port_descriptor | u64 data_num_bytes | payload`。
每个 handle：`type=MACH_MSG_PORT_DESCRIPTOR`，send right → `disposition=MACH_MSG_TYPE_MOVE_SEND`
（发送方交出该权；接收方只认 MOVE_SEND，COPY_SEND 会被拒）。ipcz 路径**不写** MachPortsExtraHeader，
handle 纯以端口描述符承载，数量由 IpczHeader.num_handles 指明。接收方校验
`COMPLEX 置位 ⟺ desc_count>0`。

BlockAllocator（block_allocator.{h,cc}）：`num_blocks=R/B`，`last_block_index=num_blocks-1`，
BlockHeader{u16 version; i16 next}(4)。`InitializeRegion()` = 全区清零 + 仅把末块头写
`SetNextFreeBlock(0)`（next 相对值 = 0-index-1 = -(last+1)，解析为绝对 0=链尾哨兵）。block0 为链头不分配。
各区 num_blocks：64B→1484, 256B→9, 512B→8, 1024B→4, 2048B→4, 4096B→4。

**阻点结论（关键）**：解出子进程 ConnectFromNonBrokerToBroker 的 ipcz MessageHeader
（size=24/ver0/id1/doda=0）后，紧跟的字节**与上游 params 布局对不齐**——本应为 0 的
`reserved1`(header+20) 处落着 `0x18=24`（= 下一层 StructHeader.size），且按 20B/24B 两种 header
解出的 protocol_version/num_initial_portals 都不合理（8 / 48）。**即 WeChat 引擎自带的 ipcz 快照
与 Chromium 144 上游源码的结构存在实差（约 4 字节错位）。** 照上游手工打包的
ConnectFromBrokerToNonBroker 会 offset 错位被引擎拒收。

→ **下一步必须换手段**：反汇编引擎的 libappextld / WeChatAppEx Framework 内 ipcz 的
MessageHeader 读写与 Connect 处理，拿到引擎真实结构；或抓多条字段已知的样本三角定位。
此后才能发 ConnectFromBrokerToNonBroker 建 NodeLink，再 WMPF mojom，再 f27。
传输/通道/IpczHeader/首消息识别均已确证；纯源码推进到此为止。

### 十一·补九：转折——引擎自带 host 端 C ABI SDK（libmojo_sdk.dylib），无需手写 ipcz（2026-12-12）

在引擎 bundle 的 `Contents/Frameworks/` 下发现 **`libmojo_sdk.dylib`(2.7MB)**，它导出一套
**干净的 C ABI host/broker API**（`nm -gU`，未 mangling）：

```
_mojo_sdk_host_prepare_named          // 准备命名通道（broker 侧）
_mojo_sdk_host_named_channel_argument // 取传给子进程的 --mojo-named-platform-channel-pipe=... 参数
_mojo_sdk_host_connect_named          // 连接到已 spawn 的引擎
_mojo_sdk_host_launch                 // ★ 启动（applet）
_mojo_sdk_host_request / _request_v2  // 下发请求（WMPF 操作）
_mojo_sdk_host_is_connected / _shutdown
_mojo_sdk_runtime_connect / _send_event(_v2) / _is_connected / _shutdown
_mojo_sdk_platform_handle_init / _close / _release
_mojo_sdk_received_message_take_handle / _free
_mojo_sdk_general_reply_free / _v2_free
```

- 库体为 **Rust cxx-bridge**（其余导出全是 `cxxbridge1$rust_vec$...`）；含 mojo/ipcz 实现
  （字符串：`mach_port_rendezvous.cc`、`ipcz_driver/transport.cc`、`mojo/public/cpp/system/invitation.cc`）。
- 关键：字符串 **`MojoIpczMemV2`** —— 引擎启用 ipcz **mem_v2**，这解释了补八里观察到的与上游
  默认布局 ~4 字节的差异（mem_v2 改了 ID 生成/布局）。
- 这套 C API 与真实 argv 吻合：子进程参数 `--mojo-named-platform-channel-pipe=<team>.com.tencent.xinWeChat.mojo_sdk.<n>`
  正是 `prepare_named`/`named_channel_argument` 产出的命名通道。
- `libappextld.dylib` 仅导出 `AppExtMain` / `EarlyLoadIpcGetLaunchProviderV1` / `EarlyLoadIpcSetBrowserSinkV1`。

**重大结论：不必手工重实现 ipcz。** 正确架构 = `dlopen("libmojo_sdk.dylib")` 后按序调用：
`runtime_connect` → `host_prepare_named` → `host_named_channel_argument`（拿参数）→ 带该参数
spawn 引擎 → `host_connect_named` → `host_launch`（启动 applet）→ `host_request_v2`（WMPF 操作）。
手写 host.c 骨架（rendezvous/channel_mac/ipcz 解码）已完成其历史使命（验证了链路、确认了
mem_v2），可作为理解材料保留。

**下一步**：反汇编这些 `mojo_sdk_host_*` 函数，恢复其 C 签名（参数个数/类型、返回/回调约定），
写一个 dlopen 它的 Go/C harness，跑通 prepare_named → spawn → connect → launch。
之后仍有 WMPF 请求语义（host_request_v2 的消息体）与 f27，但**协议层不再需要手写**，
可行性大幅提升。仓库现无该 API 绑定（Windows 版走 hostruntime 另一套编排）。

### 十一·补十：libmojo_sdk C ABI 签名反汇编（size-versioned 结构，可复刻）（2026-12-12）

`libmojo_sdk.dylib` 为 universal（x86_64+arm64）。反汇编 arm64 slice 恢复签名（入口参数校验）：

- `const char* mojo_sdk_host_named_channel_argument(HostHandle* h)`：单参；h==NULL→NULL；
  从 h 结构内 +0x158/+0x160（据 +0x16f 标志位）取通道参数 C 串。
- `int mojo_sdk_host_connect_named(HostHandle* h)`：单参；h==NULL→返回 1（错误）；读 h+0xf8。
- `? mojo_sdk_host_prepare_named(cfg* x0, Sized* x1)`：x0 首字节须非 0；**x1 首字段 uint32 size 须 ≥0x20(32)**
  （版本化输入结构）。
- `? mojo_sdk_host_launch(HostHandle* x0, LaunchParams* x1)`：同 prepare_named 模式，x1 size≥32。
- `? mojo_sdk_runtime_connect(int w0, void* x1, Sized* x2)`：w0≥1、x1≠NULL、x2 size≥32；
  疑似 (count/argc, argv, config)。
- `void mojo_sdk_host_request_v2(HostHandle* x0, Request* x1, Reply* x2/*out*/)`：
  x1 为 {uint32 size≥0x38(56); uint32 kind==2; …}；x2 为输出 reply，函数先清零并写
  状态=4、(version,size) tag `0x2_00000038`（version2|size56）。

**ABI 模式**：输入/输出均为 `{uint32 size; uint32 version|kind; …}` 的 size-versioned 结构 →
稳定、向后兼容、**可在 Go/C 侧定义同构结构直接调用**。

**落地计划（新主线，取代手写 ipcz）**：
1. `dlopen` libmojo_sdk.dylib，`dlsym` 这些 `mojo_sdk_*`。
2. 继续反汇编补齐：各 Sized 结构的字段（prepare_named 的 cfg、launch 的 LaunchParams、
   runtime_connect 的 config、request_v2 的 Request/Reply 全字段）、HostHandle 结构关键偏移
   （+0xf8、+0x158/+0x160/+0x16f）、host_request 的 JSON 载荷 schema（库内含 serde_json_lenient）。
3. 写 harness：runtime_connect/prepare_named → named_channel_argument（拿 --mojo-named-platform-channel-pipe）
   → host_launch（SDK 内部走 base/process/launch_mac.cc LaunchProcess 直接 spawn 引擎）→
   host_connect_named → host_request_v2（JSON WMPF 操作，如 LaunchApplet）。
4. 剩 f27 门与具体 WMPF 请求语义；但**协议层交给官方 SDK，不再手写 ipcz/mojom**，可行性高。

### 十一·补十一：Stage 1 — dlopen harness，20 个 host 符号全部解析（2026-12-12）

写了 `sdkharness.c`：`dlopen("…/Contents/Frameworks/libmojo_sdk.dylib", RTLD_NOW|RTLD_LOCAL)`
并 `dlsym` 全部 20 个 `mojo_sdk_*`。结果：**库独立加载成功，20 个符号 0 缺失**。
→ 证明官方 host SDK 可从自有进程直接驱动，无需引擎内环境。

prepare_named 入口细节：`mojo_sdk_host_prepare_named(x0, Sized* x1)` 中 x0 首字节须非 0
（疑为非空 C 串=命名通道名/前缀，如 com.tencent.xinWeChat），x1 为 size≥0x20 版本化参数；
内部先调公共 setup `0x4f28`。runtime_connect 的 config 结构：size≥0x20、最多 0x28(40)B、
偏移 16 与 32 处当前须为 0（前向兼容），随后分配 0x1c8(456)B 的 runtime handle 对象。

**下一步（Stage 2）**：反汇 prepare_named/0x4f28 补出 handle 创建与参数语义 → 调
prepare_named 取 named_channel_argument → spawn 引擎 → connect_named → host_launch。
用子进程/信号保护迭代（错误参数可能崩，但可快速逼近正确调用约定）。

### 十一·补十二：战略综合——Windows COM 宿主 vs Mac C ABI；启动真正需要什么（2026-12-12）

读 `hostcpp/main.cpp`（Windows WMPF 独立宿主，1457 行）后对 Mac 全局重新定位：

**Windows 架构**（非 Go 重写）：Go `hostruntime/manager.go` spawn C++ 宿主
`hostcpp/wmpfhost_integrated.exe`，该 exe 加载微信 `host/wmpf_host_export.dll`，经
**COM 式接口**（IBC=InitBrowsingCore、QI=QueryInterface、64 槽 vtable handler）+ **二进制 patch**
（+0x92/jne）+ 直接 call 内部地址（如 mod+0x1635C0）驱动，流程：
`加载 DLL → 伪造线程环境 → IBC(this, _, runtime_root, handler) → QI → handler → 登录 → LaunchApplet`。
官方 LaunchAppletV4 第 5 参=事件回调；参数含 `game_type`。启动三件套：
- **登录 buffer**（`yyb_login_buffer_live.txt`）：iLink/应用宝登录态序列化。
- **launch config 二进制**（`yyb_launch_config_run9.bin`）：描述待启 applet。
- runtime 目录（IBC arg3）+ handler。
Windows 侧是多周编号实验（E8/E18/E27/E46/E57…）得来的深度 RE。

**Mac 架构（本研究确立）**：对应物是 `libmojo_sdk.dylib`，但 ABI 不同——**扁平 C API**
（`mojo_sdk_host_prepare_named/connect_named/launch/request_v2`、`runtime_*`），size-versioned 结构，
`host_request` 走 JSON（serde_json_lenient）。即 Mac 不需 COM/vtable/patch，直接 dlopen 调 C 函数，
更干净。`mojo_sdk_host_launch(handle, LaunchParams)` 对应 LaunchApplet，内部自带
LaunchProcess spawn 引擎。

**关键协同**：Windows 的“登录 buffer”来自 iLink/应用宝登录——**正是 Mac 上已跑通的
wx-dump sidecar（登录/搜索/导出）所做的事**。登录态可望由 sidecar 提供，省去 Mac 重做登录链。

**到“能跑起小程序”仍需（多阶段，每阶段是子工程）**：
1. 补齐 libmojo_sdk C ABI：prepare_named 的 cfg(首字节非空串=通道名?)+LaunchParams 字段、
   runtime_connect 的 config、host_request_v2 的 Request/Reply 与 **JSON schema**、HostHandle 偏移。
2. launch config 载荷格式（Mac 版等价于 yyb_launch_config_*.bin；可能即 host_request JSON）。
3. 登录态注入（接 sidecar 的 iLink 登录 → mojo_sdk runtime/host 的登录事件）。
4. f27 门与具体 WMPF 方法语义。

**结论**：本 session 把 Mac 启动从“未知黑盒”彻底变为“已定位、已去风险的多周工程”，并找到正确载体
（官方 host SDK，非手写 ipcz）。离线+MCP+GUI+sidecar 现成可发。

### 十一·补十三：Stage 2 成功——实调 SDK 拿到命名通道启动参数（2026-12-12）

反汇确认：`0x54b8(handle, cfg)` 对 cfg `strlen`+拷贝 → **cfg 是 C 字符串**（通道名前缀）；
`0xa254(handle, params)` 把 params 40 字节**原样拷进 handle**（不解引用）→ params 除 size 外填 0 安全。

实调（fork 保护）：
```
prepare_named("5A4RE8SF68.com.tencent.xinWeChat", params{size=40,0…}) -> handle=0x1012…  非空
named_channel_argument(handle) -> "--mojo-named-platform-channel-pipe=5A4RE8SF68.com.tencent.xinWeChat.mojo_sdk.<random>"
child exit code=0（无崩溃）
```
**与真实 WeChatAppEx argv 格式完全一致。** 即我们已能正确驱动官方 host SDK 建立命名通道。

**下一步（Stage 3）**：带该参数 spawn WeChatAppEx（配合 2026-12-10 抓到的其余 argv）→
`mojo_sdk_host_connect_named(handle)` 完成连接 →（Stage 4）`mojo_sdk_host_launch` / `host_request_v2`。

### 十一·补十四：Stage 3 — SDK 驱动 spawn 引擎 + connect_named（2026-12-12）

harness 扩展为：`prepare_named` → `named_channel_argument` → `fork`+`execv` 引擎
（argv：--log-level/--lang/--product-id/--instance-index/--bundle-id + 临时 --wmpf_root_dir +
该 `--mojo-named-platform-channel-pipe=…`）→ `connect_named`（alarm(12) 限时）→ `is_connected`。

观察：
- prepare/channel-arg/spawn 全部成功；引擎加载 st 缓存 bundle、启动。
- `connect_named -> 4`（**即时返回、未阻塞、SDK 未崩溃** → API 行为正常，4=连接/握手失败类错误）；
  is_connected 始终 0；引擎 `exit(0)` 自行退出。
- 引擎内出现 **`Trying to load the allocator multiple times. *not* supported`** +
  ProtobufLite 等类在 **scratchpad 副本与 `/Applications/WeChat.app` 两处重复加载**的 objc 警告，
  以及 `failed to attach inherited crashpad handler port`。引擎二进制全为 @executable_path 相对路径、
  libmojo_sdk 不引用 /Applications → 双重加载疑与“真实 WeChat 正在运行、同 bundle-id/bootstrap
  命名空间”或插件按绝对路径加载有关，属环境卫生问题（对引擎致命）。

**待修（下一步调试，均属集成细节非协议黑盒）**：
1. 单一干净引擎镜像：确保 spawn 的引擎只加载一份 framework（排查 /Applications 重复加载源；
   可在无真实 WeChat 运行、或用隔离 bundle-id/数据目录的条件下测）。
2. connect 顺序：确认 bootstrap 命名服务的 check-in 时机——可能需在 spawn 前先 connect_named
   注册（或后台线程调用），使引擎查名时服务已就绪。
3. 补齐引擎存活所需最小 argv/env（crashpad、seatbelt 等）。
修通后 connect_named 应返回成功、is_connected=1，再进 Stage 4（host_launch / host_request_v2）。

### 十一·补十五：双重加载定性 + host_launch≡prepare_named 前半；连通模型待对齐（2026-12-12）

- **双重加载定性**：`DYLD_PRINT_LIBRARIES` 显示 harness dlopen 阶段即加载了 /Applications 那份
  ProtobufLite（与 scratchpad 并存，7 处）。因 WeChat 这些 framework **混用 @rpath + 绝对
  `/Applications` install_name**；把 harness 放进 bundle 内运行仍如此。属 WeChat 固有特性、
  objc 告警，**非 connect 失败主因**（引擎 exit(0) 多半是连不上后自行收场）。
- **host_launch 与 prepare_named 前半段逐字节相同**：都建 544B HostHandle、`0xa254` 以 params 初始化、
  建 "3" 串、校验 handle+0x150==1；仅尾部 finalizer 不同。→ 两者都是“按不同模式创建 handle”，
  **host_launch 本身不在此处 LaunchProcess**；spawn 由后续调用触发。SDK 模型：
  建 handle(named/launch 模式) → 通道 →（spawn）→ connect →（request）。
- **connect_named=4 主因假设**：真实根引擎(pid 22184)用 `--mojo-platform-channel-handle`(rendezvous)，
  而 named-pipe 是**子进程**通道；我们把 named-pipe 当根引擎主通道，引擎可能不接 → 连不上。

**下一步（续调）**：
1. 试 `host_launch` 路径（可能是 SDK 自 spawn + 正确通道的一体化入口），对比 connect 行为；
   或给根引擎补 rendezvous 通道，弄清 SDK 期望哪种。
2. 反汇 prepare_named/host_launch 各自的尾部 finalizer，确定 handle 的“模式”字段与 spawn 触发点。
3. 补 Request/Reply 的 JSON schema（host_request_v2），再 LaunchApplet。
4. 可能需注入 iLink 登录态（接 sidecar）+ 过 f27。
**结论**：Stage 1–3 已证明可从自有进程驱动官方 SDK（prepare→spawn→connect，返回明确错误码、SDK 不崩），
新主线端到端走到 connect；剩余均为已知集成任务而非黑盒。

### 十一·补十六：流程纠正——host_launch 才是正解（rendezvous 自 spawn），prepare_named 流程错了（2026-12-12）

给 spawn 的引擎注入 machprobe 追踪 bootstrap：引擎只 `check_in` **它自己的** `mojo_sdk.<n>` 与
`MachPortRendezvousServer.<自身pid>`（作为 broker 服务其子进程），**从不 `look_up` 我们 prepare_named
产生的那条 `mojo_sdk.<n>`**。即根(browser)引擎不把我们的 `--mojo-named-platform-channel-pipe` 当主通道。
且 `connect_named` 实为**阻塞式 accept**（给引擎时间后它 alarm 阻塞），在等一个永不到来的连接。

反汇确认：`host_launch` 与 `prepare_named` 仅差一个尾部函数——host_launch 调 `0x5120`、prepare_named 调
`0x54b8`。`0x5120(handle, cfg)`：strlen(cfg)、读 `handle+0xf8`(运行时对象)、投递异步 launch 任务。
SDK 字符串含 **`base/process/launch_mac.cc` / `LaunchProcess` / `%s.XPlayerMachPortRendezvousServer.%d`**。

**结论（流程纠正）**：**`host_launch` 才是正确入口**——它内部用 `LaunchProcess` 自 spawn 引擎，并以
**rendezvous**（SDK 自己的 `XPlayerMachPortRendezvousServer`）建通道，契合根 browser 引擎（真实 argv 用
`--mojo-platform-channel-handle`）。`prepare_named`+自 spawn+`connect_named`（named 通道）是错误流程，
故引擎不来连、connect_named 阻塞。

依赖：`0x5120` 读 `handle+0xf8`(运行时)，公共 setup `0x4f28` 检查全局运行时单例(数据段 0x129000+0xa80)。
→ 正确序列应为 **先 `runtime_connect` 建运行时，再 `host_launch(cfg, params)`**（cfg 疑为引擎路径/launch 规格）。

**下一步**：按 `runtime_connect → host_launch` 序列调用；补 runtime_connect 的 (w0,x1,config) 与
host_launch 的 cfg 语义；观察引擎是否经 SDK 的 rendezvous 连上（machprobe 应看到引擎 look_up
`XPlayerMachPortRendezvousServer`）。

### 十一·补十七：Stage 4 突破——host_launch 自 spawn 引擎，引擎 rendezvous 回连 broker（2026-12-12）

`host_launch(cfg=引擎绝对路径, params{size=40,0…})`：
- **确实 spawn 了引擎**（子进程 pid=11156，ppid=我们 11115；machprobe 注入经环境继承确认）。
- 引擎随即 `bootstrap_look_up(name=`**`com.tencent.flue.WeChatAppEx.MachPortRendezvousServer.<broker_pid=11115>`**`) -> kr=1102`（BOOTSTRAP_UNKNOWN_SERVICE，未注册）。
- `host_launch` 返回 **NULL**。反汇 host_launch 尾部：`bl 0x5120`(spawn)返回 bool，bit0=成功→返回 handle；
  bit0=失败→`0x5274` 清理 + `0x97ec/0x7a714` **销毁 handle** → 返回 NULL。本次 0x5120 报失败→NULL。

**解读（离可用启动最近的一步）**：host_launch 内部用 LaunchProcess 自 spawn 引擎，引擎按
**标准 rendezvous** 回连 broker，查 `com.tencent.flue.WeChatAppEx.MachPortRendezvousServer.<broker_pid>`
（前缀 `com.tencent.flue.WeChatAppEx`，非 bundle-id）。当前失败 = **broker 未注册/未服务该 rendezvous**
（我们进程里该 bootstrap 名不存在 → 引擎 1102 → 握手不成 → 0x5120 失败 → handle 销毁）。

**这正是本 session 开头 host.c 已实现的能力**（注册 MachPortRendezvousServer + 应答 MRZV）。缺口收敛为：
让 host_launch 内部的 rendezvous 注册成功。可能原因与下一步：
1. params 需要真实字段（rendezvous 前缀/wmpf 配置/数据目录等指针），零 params 导致注册步骤失败；
   反汇 `0x5120` 看它从 handle/params 读哪些字段、为何返回失败。
2. 或 broker 进程需处于正确 bootstrap 命名空间 / 具备 check-in 该名的权限。
3. 若 SDK 的 rendezvous 注册走不通，可回退：自行用 host.c 注册
   `com.tencent.flue.WeChatAppEx.MachPortRendezvousServer.<pid>` 服务 + 由 SDK 完成 ipcz(MemV2) 握手。

### 十一·补十八：精确诊断——rendezvous 命名不匹配，host_launch 需要正确 params（2026-12-12）

把 machprobe 注入 broker 自身，看到两边名字：
- broker(SDK) 注册：`org.chromium.Chromium.`**`XPlayer`**`MachPortRendezvousServer.<pid>`（kr=0）
- 引擎查找：`com.tencent.flue.WeChatAppEx.MachPortRendezvousServer.<pid>` → 1102

给 broker 套 CFBundleIdentifier=`com.tencent.flue.WeChatAppEx` 的最小 .app 后**仍注册
`org.chromium.Chromium.XPlayer...`** → SDK 的 rendezvous server 名是**硬编码**的，与引擎默认命名
（`<engine bundle id>.MachPortRendezvousServer`）两套不同，靠 bundle id 调不拢。

**根因链**：`host_launch` 失败返回 NULL（内部 0x5120 报失败）→ 没把正确的 rendezvous 配置/命令行
flags 传给引擎 → 引擎用自身默认命名 → 与 broker 注册名不匹配 → 永远连不上 → 0x5120 判失败。
而 0x5120 失败的直接原因：**传入的 params 为全零**。params(40B) 经 0xa254 原样拷进 handle+0x8..0x2f，
极可能是一组**指针字段**（引擎 argv/额外参数、wmpf_root、rendezvous 名/XPlayer 开关等）；零值使
launch 任务构造出不完整命令行，引擎既未被告知用 SDK 的 XPlayer rendezvous 方案，也缺 WMPF 运行参数。

**精确下一步**：反汇 `0x5120` 及其投递的 launch 任务，看它从 `handle+0x8..0x2f`（即 params）
读取哪些指针/字段 → 还原 `LaunchParams` 结构 → 用真实值（引擎路径已由 cfg 提供；params 补 argv/
wmpf 配置/rendezvous 方案）填充 → host_launch 应成功、引擎经 SDK 的 XPlayer rendezvous 连上。
进度：已从黑盒推进到“host_launch 能自 spawn 引擎，仅差一个正确填充的 params 结构即可对齐 rendezvous”。

### 十一·补十九：决定性反转——引擎是 Electron 且能独立运行；rendezvous 用标准名（2026-12-13）

反汇 436MB 真引擎（`Contents/Resources/.../WeChatAppEx Framework`，非 1.9MB shim）：
- 引擎是 **Electron 应用**（strings 含完整 Electron renderer/worker init webpack bundle、`electron_common_*`、
  `browser-service-name "MachPortRendezvousServer"`）。
- rendezvous 用 **标准** `%s.MachPortRendezvousServer.%d`，前缀 = BaseBundleID = `.app` 的
  `CFBundleIdentifier` = **`com.tencent.flue.WeChatAppEx`**。**无 `XPlayer`**（SDK 才有 XPlayer）。
- 引擎用 `mojo-platform-channel-handle`（根进程通道 flag）。

**纠正两件事**：
1. host.c 的 rendezvous 模型本就对（注册标准 MachPortRendezvousServer + 建 mojo primary channel +
   `--mojo-platform-channel-handle`），**只是前缀用错**（曾用 `5A4RE8SF68.com.tencent.xinWeChat`，
   应是引擎自身 bundle id `com.tencent.flue.WeChatAppEx`）。
2. libmojo_sdk 的 `XPlayerMachPortRendezvousServer` + `mojo_sdk.<n>` 命名通道是**另一套 WMPF 控制层**，
   不是桥接 Electron browser 进程的通道；故 host_launch 那条 rendezvous 与引擎不匹配属正常。

**引擎独立运行验证**：直接跑 `WeChatAppEx.app/Contents/MacOS/WeChatAppEx --log-level=0 --lang=en
--wmpf_root_dir=<tmp>`，**存活 6s+ 未退出/未崩**。stmeta loader 成功加载 WeChatAppEx Framework /
MultiMediaDyn / ilink2 / owl / ilink_wrapper / libffmpeg；ProtobufLite 双载、allocator、crashpad
均为已知良性告警（因 scratchpad 副本与 /Applications/WeChat.app 共存）。引擎并 `check_in` 了自身的
`com.tencent.flue.WeChatAppEx.MachPortRendezvousServer.<自身pid>`——**能充当自己的 broker**。

**意义**：拉起小程序不必手搓 ipcz/rendezvous——引擎作为 Electron app 可独立启动。缺口收敛为：
(1) 让引擎以 WMPF engine 身份接受 host 的控制通道（或我方连其自注册的 `mojo_sdk.<n>`）；
(2) 经 host_request_v2(LaunchApplet JSON) 下发启动；(3) 注入 iLink 登录态（ilink2.framework 在列）。
**下一步**：查引擎是否有“直接拉起 applet / 指定 appid”的命令行/env 入口，优先走最短路径。

### 十一·补二十：WMPF mojo 协议面已枚举——定位 LaunchApplet 等价物（2026-12-13）

引擎框架内枚举出 `wmpf.*` mojo 接口/消息（`wmpf.mojom` 模块），关键：
- **启动**：`wmpf.LaunchConfig`、`wmpf.AppletAgentRuntimeLaunchConfig` → `wmpf.AppletAgentRuntimeLaunchResponse`
  （= Windows 侧 `LaunchApplet` + 二进制 launch config 的 Mac 等价物）。
- **生命周期事件**：`wmpf.OnAppletOpeningEvent` / `OnAppletShowStateChangedEvent` / `OnAppletClosedEvent` /
  `OnAppletInvokeThird` / `OnAppletQueryCustomMenuConfig`。
- **JsApi / 能力**：`wmpf.JsApiBaseRequest/Response`、`OpenDocument`、`ChooseMessageFile`、
  `OpenChannelsLive`、`OpenADCanvas`、`AddShellLink`、`ShowUpdatableMessageSubscribeButton`、`WXWork*`、
  `Playable*`（广告/小游戏）、`CustomMenuConfig`、`OnCustomMenuItemClicked*`。

与 host SDK 对应：`libmojo_sdk` 的 `mojo_sdk_host_request_v2(Request{kind==2}, Reply)` 以
serde_json_lenient JSON 封装这些 wmpf 消息；**拉起小程序 = 发 `AppletAgentRuntimeLaunch`（携 LaunchConfig）**。

**至此三块拼齐**：(1) 引擎=Electron 可独立运行；(2) 完整 WMPF 协议面（含启动/事件/JsApi）；
(3) host SDK（prepare/connect/request_v2/runtime/send_event）。剩余集成：接通 WMPF 控制通道 →
host_request_v2 发 AppletAgentRuntimeLaunch(LaunchConfig JSON) → 注入 iLink 登录态（ilink2.framework）。
**下一步**：还原 `AppletAgentRuntimeLaunchConfig` / `LaunchConfig` 的字段（appid/path/scene/登录），
组出最小 launch JSON；并确定 host↔engine 控制通道的接通方式（engine 自注册名 vs host 传入名）。

### 十一·补二十一：传输层端到端打通——rendezvous 名 = --bundle-id；引擎发来首条 ipcz 消息（2026-12-13）

**关键纠正**：引擎的 MachPortRendezvous server 名前缀 = **`--bundle-id` 参数值**，不是 .app 的
CFBundleIdentifier。带 `--bundle-id=5A4RE8SF68.com.tencent.xinWeChat` 时引擎查
`5A4RE8SF68.com.tencent.xinWeChat.MachPortRendezvousServer.<ppid>`。（Stage 4 的 SDK 之所以默认
`com.tencent.flue.WeChatAppEx`，是因为 host_launch 零 params、没传 --bundle-id。）host.c 原来的
`5A4RE8SF68.com.tencent.xinWeChat` 本就对；名字必须与 --bundle-id 一致。

修正后 host.c 跑通**整条传输层**（machprobe 验证）：
- 引擎 `bootstrap_look_up(5A4RE8SF68.com.tencent.xinWeChat.MachPortRendezvousServer.<hostpid>) -> kr=0`（找到！）
- host 收到 `'mrzv'`(0x6d727a76) 请求 → 回 `MRZV` 应答（带 mojo port descriptor，key=3，总 52B）
- host 发 `'mjhs'` channel_mac 握手
- host **收到引擎首条 `MOJO`(0x4d4f4a4f) 消息：size=116、complex=0、body=92B**（= IpczHeader + ipcz
  ConnectFromNonBrokerToBroker）
- 引擎随后等 broker 的 ipcz 应答（host.c 尚未发）→ 超时。

**意义**：rendezvous + channel_mac 传输层已完全工作，引擎在用 ipcz 与我方通信。缺口精确收敛为
**ipcz 握手**：解析这 92B 的 `ConnectFromNonBrokerToBroker`，回 `ConnectFromBrokerToNonBroker`
（含 NodeLinkMemory 128KiB 共享缓冲 + 初始 portals），之后即可在 ipcz 之上跑 wmpf mojo（LaunchApplet）。

### 十一·补二十二：引擎首条 ConnectFromNonBrokerToBroker 完整解码（2026-12-13）

host.c 收到的 92B MOJO body 拆解（channel_mac frame: desc_count=0, data_num_bytes=80）：
- **IpczHeader(16B)**：size=16, num_handles=0, num_bytes=80, v2.creation_timeticks_us=0x50f0775b8
- **ipcz MessageHeader(24B)**：size=24, version=0, **message_id=1 (ConnectFromNonBrokerToBroker)**,
  reserved0=0, SequenceNumber=0, driver_object_data_array=0, reserved1=0
- **params(40B)**，StructHeader{size=0x18=24, version=0} 后：
  - 字段区(16B)：`00000000` `00000008` `00000030(=48)` `00000000`
  - 结构体后(16B)：`10 00 00 00 01 00 00 00`（疑 ArrayHeader{num_bytes=16, num_elements=1}）+ `00*8`

原始 hex（raw body 92B）：
`00000000 50000000 00000000 | 10000000 50000000 b875070f 05000000 | 1800 01 00 ...`

**下一步（ipcz 握手应答）**：构造 `ConnectFromBrokerToNonBroker`(message_id=0)：
IpczHeader + MessageHeader(id=0) + params（protocol_version、num_initial_portals 需与引擎字段对齐；
上面 `08`/`30` 待确证语义）+ 一个 NodeLinkMemory 主缓冲（128KiB 共享内存，作为 driver object / mach
send right 经 complex 消息 descriptor 传给引擎）。发出后引擎应建立 NodeLink，可在其上跑 wmpf mojo。
注意引擎 MemV2 布局与上游 M144 有 ~4B 差异，需按本条实测字节对齐，勿照搬上游 struct。

### 十一·补二十三：ipcz 应答的难点边界 + LaunchApplet 需加密（2026-12-13）

引擎内相关串：
- `../../mojo/core/ipcz_driver/transport.cc` / `mojo_trap.cc` / `wrapped_platform_handle.cc`
  —— mojo 的 ipcz driver 层；节点 connect 消息由 ipcz 核心处理。
- `received invalid params, dropped.` —— 校验失败路径；release 构建的 ipcz 校验多走 `DVLOG/DLOG`
  （编译期可能被裁剪），即**非法握手消息很可能被静默丢弃**，难以用"发错→看报错"的方式经验迭代。
- **`force encrypt enabled, rejecting non encrypted LaunchApplet`** —— **LaunchApplet 需加密**，
  印证 Mac 侧同样存在登录态/加密门（对应 Windows 的 f27 / iLink 登录缓冲）。

**对剩余工作的诚实判定**：
1. `ConnectFromBrokerToNonBroker` 必须按引擎 MemV2 的**精确字节布局**构造（含 128KiB NodeLinkMemory
   共享缓冲 + BlockAllocator 初始化 + 初始 portals），且因校验静默丢弃，需要可靠布局来源
   （反汇 ipcz 核心的 Deserialize/Connect 路径，或交叉比对上游并逐字段实测校正），不能靠猜。
2. 即便 NodeLink 建立，`AppletAgentRuntimeLaunch` 仍需**加密 + 登录态**（iLink）。

**结论**：传输层（rendezvous + channel_mac）已被证明可行且在运行；但"真正拉起小程序"仍需一段
谨慎的多回合构建（ipcz NodeLink 握手 → 加密/登录 → LaunchApplet）。不臆造字节、不伪称跑通。

### 十一·补二十四：发出 broker 应答 + 硬约束——引擎 ipcz 校验静默，无法经验迭代（2026-12-13）

host.c 新增 `send_broker_connect()`：建 128KiB NodeLinkMemory（next_buffer_id=1@0、
next_sublink_id=12@8）→ `mach_make_memory_entry_64` 取 send right → 构造
`ConnectFromBrokerToNonBroker`(id=0)（IpczHeader num_handles=1 + MessageHeader + params
{broker_name/receiver_name/protocol_version=8/num_initial_portals=1} + DriverObjectData +
BufferHeader）→ 作为 complex 消息（body.descriptor_count=1 + port descriptor + u64 len + data）
发到 send_port。发送 `kr=0`（引擎未因此崩，说明 mach 层/channel_mac 帧格式正确）。

**但引擎无任何后续消息**（parent_recv[1] 超时），且开 `--enable-logging=stderr
--vmodule=*ipcz*=3,...` 后引擎**不打印任何 mojo/ipcz/node 日志** —— release 构建的 ipcz 校验走
`DVLOG`，编译期裁剪，**非法握手消息被完全静默丢弃**。

**硬约束（方法论结论）**：不能用"发错→看报错"经验迭代 ipcz 握手；`ConnectFromBrokerToNonBroker`
的字节必须**一次性精确正确**（含 NodeLinkMemory 的 BlockAllocator 初始化与 portal 路由）。因此下一步
必须从**权威布局来源**还原，而非试错：反汇引擎（或 SDK）的 ipcz 节点消息**元数据表**（每消息的
`kVersions`/param {offset,size} 描述）与 `ConnectFromBrokerToNonBroker` 反序列化路径，拿到精确字段表
后再构造。对已解码的 NonBrokerToBroker（params 24B：字段 0/8/48 + 偏移指向 {ArrayHeader 16B, 1 elem}）
做交叉校正。此为较大工作量的纯静态 RE，需多回合。

### 十一·补二十五：共享内存写入探针——ipcz 握手是“全对才有信号”（2026-12-13）

既然引擎 ipcz 校验静默，新增一个真实反馈通道：**保留 128KiB NodeLinkMemory 映射，发完应答后轮询
它是否被引擎写入**（ipcz 建 NodeLink 后会往共享缓冲写 next_buffer_id/BlockAllocator/portal 数据）。

两次尝试（params 48B 版、修正后 56B 版——StructHeader+broker_name+receiver_name+protocol_version+
num_initial_portals+buffer索引+pad，DriverObjectData 数组 + SharedBuffer 32B state + mach 内存 entry 作
complex port descriptor）：mach 发送均 `kr=0`（引擎不崩，channel_mac complex 帧正确），但**引擎始终不写
共享内存** → 应答在"提取 buffer driver object / map"之前即被静默丢弃。

**结论（方法论）**：buffer-write 探针可用，但引擎映射 buffer 发生在反序列化**末段**，故"部分正确"没有任何
中间信号——是**全有全无**。盲猜 MemV2 布局不可行。要推进必须**反汇引擎(或 SDK)的 ipcz 节点消息反序列化/
`kVersions` 元数据**，拿到 `ConnectFromBrokerToNonBroker` 的精确字段表（含 SharedBuffer 的
`SerializedState` 精确布局、DriverObjectData/数组偏移基准），一次性构造正确。这是一段**专门的、较大工作量
的静态 RE**（stripped 206MB 无符号），非本会话内可凭盲试完成；其后仍有加密 LaunchApplet + iLink 登录。

**传输层已证明可行**（补二十一~二十二）；**ipcz NodeLink 握手是当前硬墙**，需专项静态 RE，不可臆造。

### 十一·补二十六：SDK 首次成功连接——引擎须作 --type 子进程（is_connected=1）（2026-12-13）

把引擎作为**真正的 non-broker 子进程**启动（`--type=utility
--utility-sub-type=network.mojom.NetworkService --service-sandbox-type=none
--disable-mojo-broker` + SDK 的 `--mojo-named-platform-channel-pipe=...mojo_sdk.<n>`）后：
- 子进程 `bootstrap_look_up(5A4RE8SF68.com.tencent.xinWeChat.mojo_sdk.<n>) -> kr=0`（连上我方命名通道）；
- **`mojo_sdk_host_connect_named -> 0`，`mojo_sdk_host_is_connected -> 1`**（SDK 首次连接成功！）。

此前 connect_named 失败/阻塞，是因为引擎**没带 `--type`** → 被 Chromium 当作 browser/main → 自建 broker、
忽略命名通道。带 `--type` + `--disable-mojo-broker` 即以子进程身份连入。

拦截器 `mojocap.dylib`（钩 `mach_msg`/`mach_msg_send`，仅自有进程）未捕获任何 `'MOJO'` mach 消息 →
**命名通道走 POSIX socket（channel_posix），ipcz 字节在 socket 上**，不是 mach channel_mac。

**重构认知**：`libmojo_sdk` 让**我方作为 broker 连接引擎的子进程**（与真实拓扑一致：根引擎是子进程们的
broker，子进程经 `mojo_sdk.<n>` 命名管道 + `--type` + `--disable-mojo-broker` 连入）。即 host_* API =
“作为 broker 托管/连接一个引擎进程”。**下一步**：在这条 is_connected=1 的活连接上调 `host_request_v2`
发 WMPF 请求，确认请求/响应机制与 JSON；并探明哪种 `--type`/`--wmpf-render-type`/`--wmpf-appid` 的子进程
能承载并渲染小程序（真实的小程序是 `WeApp --type=renderer --wmpf-render-type=1 --wmpf-appid=...`）。

### 十一·补二十七：SDK 通道传输 = _write + _mach_msg_send;捕获预言机思路（2026-12-13）

`nm -u libmojo_sdk` 的 I/O 导入只有:`_read`、`_write`、`_mach_msg_send`、`__dispatch_source_type_mach_recv`
(**无 sendmsg/recvmsg/sendto**)。即 SDK 的 mojo 通道:**用 `write()` 收发数据、`mach_msg_send` + 一个
mach_recv dispatch source 处理 mach 端(端口/句柄传递)**。

**捕获预言机思路**(完全合规,仅自有进程):既然 `connect_named` 能成(is_connected=1,见补二十六),
SDK 作为 broker 已把真实的 `ConnectFromBrokerToNonBroker` 等 ipcz 字节经 `write`/`mach_msg_send` 发出。
用 DYLD `__interpose` 钩这两个函数(`mojocap.dylib`)即可抓到**权威 MemV2 字节**,再回放到 host.c 的通道。

**本轮工具摩擦(如实记录)**:
- 钩 `mach_msg`(非 send)会因 `dlsym` 内部调用 mach_msg 造成无限递归 → 启动即挂;只能钩 `mach_msg_send`。
- 钩 `write` 必须加 `__thread` 重入保护并跳过 fd≤2 与日志 fd,否则拦截自身 stdio 递归崩溃。
- `mach_msg_send` 被 libdispatch 以 id=0 海量调用(单次运行 26 万+),须按 complex/非零 id 过滤。
- **`connect_named` 成功具非确定性**(引擎子进程有时不连,与独立引擎偶尔自退同源);且输出到文件是块缓冲,
  `kill -9` 丢缓冲 —— 使捕获窗口不稳定。

**下一步**:稳定住 connect(循环重试直到 is_connected=1 再继续,行缓冲/实时 flush),在稳定连接上触发
`host_request_v2`,用 mojocap 抓 `ConnectFromBrokerToNonBroker` + 请求帧的权威字节;并探明哪种 `--type`/
`--wmpf-*` 子进程承载小程序渲染。工具已就位(`mojocap.dylib`),属可续作的明确工程,非盲猜。
