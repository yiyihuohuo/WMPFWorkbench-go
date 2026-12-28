# macOS 开发预览版

通用包包含 Apple Silicon（arm64）和 Intel（x86_64）两个架构，部署目标为 macOS 14.0。工作台用系统 WebKit 或本机微信的 WMPF 内核预览可信的本地小程序，支持多页跳转、鼠标点击、窗口缩放和 MCP。内置计数示例不需要登录或后台授权。

## 打开与验证

1. 关闭其他工作台预览。可保持微信打开，也可以不安装微信。
2. 在项目根目录执行 `open dist/WMPFWorkbench.app`。如果拿到的是 `WMPFWorkbench-macOS-universal.zip`，先解压，再打开应用。开发包使用本机临时签名，未经 Apple 公证。其他机器上建议从源码构建。
3. 点击「启动预览」。等待状态变为「已就绪」，检查原生窗口、非零窗口标识 和初始视口 390 × 540。点击「计数加一」两次，页面应显示 2。点击「查看详情」，应显示首页传入的计数 2，工作台应显示 `pages/detail/detail` 和栈深度 2。返回后计数仍为 2，访问次数为 1。拖动窗口边缘，工作台应同步显示新尺寸。工作台统计整个页面收到的鼠标点击，示例只统计按钮点击。
4. 点击底部「统计」，应看到首页计数 2、打开详情 1 次。点击「返回计数页」，原来的计数应保留。用工作台的「隐藏窗口」再恢复，检查 widget_id 和页面数据保持不变。
5. 在工作台选择目标页面 `pages/detail/detail`，在页面参数栏输入 `count=37`，选择「打开新页」，点击「跳转」。详情页应显示 37。选择标签页时，工作台会自动使用 `switchTab` 并禁用参数输入。
6. 停止预览，点击「选择项目…」，选中 [sample](sample) 或自己的源码目录。可选择含 `app.json` 的源码目录，也可以选择在 `project.config.json` 中配置了 `miniprogramRoot` 的项目根目录。修改文件后停止并重新启动预览，即可加载新内容。点击「使用示例」切回内置项目。⌘W 可关闭预览窗口。
7. 在「搜索与打开」页可直接在线检索小程序以获取 `AppID`（默认内置应用宝来源，支持 10 分钟关键词缓存、复制 AppID 以及一键「填入联调」跳转到「线上联调」；若本机按下方说明安装了可选组件 `wx-search`，还会出现「微信」来源）。下方本地项目库可收藏最多 99 个本地项目目录（仅保存本地路径到工作目录的 `mac-projects.json`，移除收藏不会删除源文件），支持按名称、标题或 AppID 筛选并直接选择或启动预览。勾选「共享」可将额外项目开放给本机桌面 HTTP MCP 客户端搜索与启动，退出工作台后自动取消共享。
8. 在「静态分析」页可对当前选中或运行中的本地项目一键提取候选接口与页面路由图谱（`route → handlers / open-type / apis / cloud_functions`），并基于 26 条内置规则及自定义规则执行敏感信息扫描，生成本地 HTML 报告并在浏览器中打开。也支持点击「选择并解包…」直接解密并解包本地 `.wxapkg`（支持 Mac/Android 明文包及 Windows `V1MMWX` 加密包），解包后可直接对 `app.json` 或 `app-config.json` 目录执行静态接口提取与敏感扫描。

应用内置 GlassEasel 模板编译器和 Acorn 脚本解析器。预览内置和自选项目都无需安装 Node.js 或微信开发者工具。工作目录默认是 `~/Library/Application Support/WMPFWorkbench`，可用 `WMPF_HOME` 指定。若微信安装在其他位置，用 `WMPF_RUNTIME_DIR` 指向含 `WeChatAppEx.app` 的目录。

## 预览引擎

在「本地预览」页按需选择引擎。切换前先停止正在运行的预览。选择随本次工作台进程生效，复制 stdio 配置时一并写入。命令行可用 `WMPF_PREVIEW_ENGINE` 设置初始选择。

| 选择 | 行为 |
| --- | --- |
| `auto`（默认） | 优先使用 WMPF。微信正在运行、组件缺失、进程检查失败或 WMPF 在创建视图前初始化失败时使用 WebKit。页面脚本出错时直接报错，避免重跑项目。 |
| `webkit` | 使用内置的 [WebKitHost](host/webkit.mm)。不加载微信，不需要运行期签名或 APFS 克隆。 |
| `wmpf` | 要求包内有 PreviewHost、本机有兼容的 Mac 微信且微信已退出。失败时保留 WMPF 错误信息。 |

两种模式都使用 App Sandbox。WebKit 宿主启动 WebContent 需要网络客户端权限，使用非持久化数据存储、内容拦截规则、内容安全策略和导航限制。页面仅通过管道传入，不会开启本地页面服务器。预览用于可信项目，不能作为运行未知代码的安全保证。WMPF 模式的宿主权限见下方原生窗口验证记录。

## 可选账号服务

含 `wx-dump` 的构建会显示「扫码与账号」。点击「启动服务」后，工作台运行随包签名的本机服务，绑定系统分配的回环端口，每次生成新访问令牌。选择可用渠道并点击「生成登录二维码」，用本人微信完成确认。服务会在 `data/mac-login` 中保存账号，运行期间可能联网维护会话，停止服务或退出工作台会关闭子进程并保留账号。请勿分享数据目录或二维码。

已在本机通过电脑管家渠道扫码登录，并验证工作台重启后再次启动账号服务仍显示在线。应用宝渠道在手机确认后的 OAuth 回调返回 HTTP 403（错误码 -105），没有建立该渠道的登录会话。工作台对网络轮询失败最多重试两次，渠道拒绝时停止请求并显示脱敏提示。服务与预览相互独立，扫码不会改变 MCP 的 `login_status`。MCP 不提供扫码入口。

## 线上联调

「线上联调」随账号组件启用。请仅用于有开发或测试授权的小程序。没有账号时仍可运行本地预览、静态分析和网络自检。

1. 在「扫码与账号」启动服务，选择电脑管家或应用宝并扫码确认，检查状态为「在线」。二维码到期后需手动重新生成。
2. 若只需验证电脑管家登录，先退出微信、关闭本地预览，在「线上联调」点击「宿主登录自检」。工作台向电脑管家申请独立票据，由 WMPF 的 `ThirdAppLogin` 和 `GetUserInfo` 依次确认登录，不传递 AppID 或启动参数，也不打开小程序。勾选网络记录会在两项确认成功后采样 5 秒。自检结束后关闭宿主。
3. 在「线上联调」填写正式 AppID，也可以点击「使用当前项目」读取项目配置。核对 AppID 和入口页，勾选授权确认。
4. 点击「线上拉包」下载主包与分包。工作台为每次下载创建独立目录，检查返回的 AppID、主包、文件路径、文件大小与包头。识别空模块名和 `__APP__` 主包，合并同一模块同类型的重试结果。主包有效时若有未恢复的失败或清单报告缺失分包，界面显示「部分下载」并保留已核对的文件。完成后可以在访达中定位文件。目录位于工作区 `data/mac-login/workspace/release-*/original_wxapkg/<appid>/wxapkg`。下载不会自动解包或执行代码。
5. 若要启动正式版，先停止本地预览并退出微信。点击「启动正式版」后，工作台先验证微信组件的签名和发布者，等待独立宿主确认 WMPF 登录与启动接口都可用，再通过账号服务申请一次性授权。凭据和启动参数通过管道传递。宿主只使用 SDK 自带的包管理，启动不依赖第 4 步。界面分别报告 SDK 登录结果、启动回调和宿主窗口可见状态。窗口可见仍需人工核对实际页面内容。
6. 若需网络记录，在启动前勾选「登录后记录宿主连接并尝试逐包抓取元数据」。只有 WMPF 登录成功才会开始采集，宿主结束时停止。
7. 点击「停止任务」结束本次宿主或停止等待下载。下载服务可能仍在完成已提交的操作，停止账号服务会一并关闭子进程。账号数据会保留。MCP 无法发起以上操作。

### 动态网络记录

点击「网络自检」即可单独检查本机能力。工作台通过独立进程从临时回环地址接收 4096 字节，约两秒后显示结果。自检不会启动账号服务或请求外部网站。每次自检或新任务会替换上一组记录。

| 视图 | 记录与限制 |
| --- | --- |
| 连接统计 | 系统 `nettop` 每秒采样本次进程组的 TCP/UDP 连接。接收和发送列是每条连接的累计字节，请勿跨时间行相加。短连接可能漏记。 |
| 逐包记录 | 系统 `tcpdump` 按宿主和子进程 PID 筛选有进程标记的包，再核对进程组。记录时间、PID、协议、方向、远端 IP、端口和载荷长度。正式启动和宿主登录自检使用系统默认的 `pktap` 接口集合，「网络自检」只使用回环接口。默认不提权；勾选「仅本次请求 macOS 管理员授权以开启逐包记录」后会通过系统原生授权弹窗为本次任务临时开启 `tcpdump`（打开接口后即以 `-Z` 降权到当前用户，不修改 `/dev/bpf*` 权限或 `sudo` 配置，最长 30 分钟，停止任务即结束采集）。未授权或取消弹窗时仅保留连接统计。 |
| 导出 JSON | 各保留最近 128 条记录。导出包含 IP 和端口、逐包总数和自检标记，不包含原始数据包、请求头、正文、AppID、登录信息或项目路径。选择新文件名保存，分享前请检查地址信息。 |

网络记录包括宿主 SDK 自身流量。不同进程组、进程归属不明、进程列表更新期间的包以及系统工具无法识别的格式可能漏记。此功能无法查看 HTTPS 明文，不会持久修改系统权限、安装证书或修改系统代理。

**本机验证**涵盖电脑管家真实扫码登录、独立 WMPF 宿主登录成功及 SDK 登录状态复核。登录后 5 秒内观察到 11 条 TCP/IPv4 连接样本，同一连接可多次出现，样本数不代表请求次数。独立回环测试验证了 4096 字节传输；通过一次性系统授权弹窗实测捕获真实本机回环逐包元数据并验证任务结束后采集进程自动退出。下载接口通过本地模拟服务检查成功与异常结果。线上拉包、正式版启动回调和页面交互仍待有测试授权的 AppID 验证。

### 在线搜索与微信搜索（`wx-search`）

「搜索与打开」页与 MCP `search_mini_programs` 支持在线检索小程序以获取 `AppID`：

- **应用宝在线搜索（`source=yyb`）**：内置于工作台，无需额外安装组件，支持 10 分钟关键词缓存。在桌面端「搜索与打开」页输入名称即可搜索，并可复制 AppID 或一键填入「线上联调」。
- **微信同源搜索（`source=wechat`，可选组件）**：遵循与 Windows / Linux 一致的可插拔机制，工作台**不内置、不自动下载** `wx-search`。查找顺序为：`WMPF_WX_SEARCH` → 应用可执行目录 / `Contents/Resources/` → `<工作目录>/data/bin/wx-search` → `<工作目录>/data/bin/versions/*/wx-search` → `PATH`（须具备可执行权限）。
  - 目前上游仓库 [wx-search-dist](https://github.com/yiyihuohuo/wx-search-dist) 仅发布 `win-x64` 与 `linux-x64` 二进制，暂未发布 macOS 原生版本且不公开源码。
  - 若上游后续提供 macOS 版 `wx-search`，直接放入 `~/Library/Application Support/WMPFWorkbench/data/bin/wx-search` 并 `chmod +x` 即可生效。
  - 若本机已安装并启动 Docker Desktop，也可手工从 [wx-search-dist](https://github.com/yiyihuohuo/wx-search-dist) 下载 `wx-search-*-linux-x64.zip`，解压后按如下方式配合本仓库提供的包装脚本 [wx-search-docker.sh](wx-search-docker.sh) 启用「微信」来源：

    ```sh
    mkdir -p "$HOME/Library/Application Support/WMPFWorkbench/data/bin"
    cp /path/to/wx-search "$HOME/Library/Application Support/WMPFWorkbench/data/bin/wx-search-linux-x64"
    chmod +x "$HOME/Library/Application Support/WMPFWorkbench/data/bin/wx-search-linux-x64"
    cp macos/wx-search-docker.sh "$HOME/Library/Application Support/WMPFWorkbench/data/bin/wx-search"
    chmod +x "$HOME/Library/Application Support/WMPFWorkbench/data/bin/wx-search"
    ```

  - 点击「刷新来源」或重启工作台，即可在「搜索与打开」看到「微信」来源。删除 `wx-search` 后来源自动消失。该接口使用本人真实登录态且有风控，请勿连续高频调用。

## 支持范围

- [项目读取](../native/internal/macpreview/project_darwin.go)支持 `app.json` 的 `pages`、`entryPagePath` 和普通 `subPackages`。一次读取主包与普通分包页面的 WXML、JS 和可选 WXSS，还会读取可选的 `app.js` 和 `app.wxss`。单文件上限 1 MiB，预览源码总上限 4 MiB。只打开可信项目。
- [编译进程](host/compiler.m)通过 macOS JavaScriptCore 运行 GlassEasel 1.3.0 和 Acorn 8.17.0，静态解析 WXML 与 JS。语法错误会报告文件名、行和列。[页面生成](compile.js)将项目脚本交给所选渲染器执行。
- [本地依赖](../native/internal/macpreview/dependencies_darwin.go)支持 WXML 的 `import` 和 `include`，以及参数为字符串常量的 CommonJS `require`。模块路径以 `./`、`../` 或项目根目录 `/` 开头。省略扩展名时依次查找 `.js`、`.json` 和 `/index.js`。同一预览内的页面和组件共享模块缓存。源码读取限定在所选小程序目录内，JS 与模板最多扫描 32 轮、4096 条引用。
- 自定义组件可在 `app.json`、页面或组件 JSON 的 `usingComponents` 中声明，组件本身需要 `"component": true`，最多加载 256 个本地组件。支持嵌套、属性、插槽、`Behavior`、自定义事件和基本类名隔离。可参考[统计页](sample/pages/stats)和[计数组件](sample/components/summary)。组件通过 `triggerEvent('back')` 通知统计页返回，统计页调用 `wx.switchTab` 保留原来的计数。
- [页面运行逻辑](page-runtime.js)支持 App 的 `onLaunch` 和 `onShow`，Page 的 `onLoad`、`onShow`、`onReady`、`onHide`、`onUnload`，以及 `getApp`、`getCurrentPages`、`setData`、事件绑定和基本样式。支持 `wx.navigateTo`、`wx.redirectTo`、`wx.navigateBack`、`wx.reLaunch`、`wx.switchTab`（最多 10 层），会话隔离的同步/异步 Storage、`showToast`/`showLoading`/`showModal`/`setNavigationBarTitle`/`pageScrollTo`、`getSystemInfo*`/`getWindowInfo`/`canIUse`/`nextTick` 与会话剪贴板，并在沙盒内安全拦截记录 `wx.request`/`uploadFile`/`downloadFile`/`connectSocket` 和 `wx.cloud.callFunction` 调用。支持普通文字标签栏和 `onTabItemTap`，切换时保留标签页的页面数据。`reLaunch` 会清空页面栈和标签缓存。暂不支持标签图标或自定义标签栏。普通分包在启动时一起编译。暂不支持独立分包、完整 WXSS 和样式隔离、动态 require、ES 模块、npm 包、插件与真实外网请求。
- [原生宿主](host/main.mm)调用 `CreateWebView2` 加载本地编译的页面。已实测 `LaunchApplet` 在未登录时的错误回调。正式启动另走[独立宿主逻辑](host/release.h)。当前 Mac 界面还提供在线搜索（应用宝内置 + 可插拔 `wx-search`）、本地项目库搜索、本地 `.wxapkg` 解包、静态接口提取与敏感信息扫描。

## 检测正式启动接口

在包含 PreviewHost 的构建中选择 WMPF，启动内置计数示例后，在工作台的「正式启动接口检测」区域点击「检测 LaunchApplet」。每次预览限一次。普通预览、选择自己的项目和 MCP 的 `launch` 都不会自动执行这个调用。

| 本机实测 | 结果 | 能确认的行为 |
| --- | --- | --- |
| `OnContextInitialized` 后查询 `IAppletManagerV3` | 非空 | 已取得小程序管理器 |
| `IILinkAuthManager::GetUserInfo` | `1`，`kIlinkRequireManualLogin` | 当前预览沙盒需要手动登录 |
| `IAppletManagerV3::LaunchApplet` | `101`，`kNotLoggedIn` | SDK 收到了请求并回调，正式小程序未启动 |
| 点击「计数加一」再查看详情 | 计数 1，页面栈深度 2，widget_id 仍为 1 | 此次检测没有中断本地页面 |

[宿主](host/main.mm)按 PC 插件 2.4.4.51 内 `wmpf_host.proto` 的 `LaunchConfig` 定义，只填写字段 1 的固定值 `touristappid`。这个请求没有本地源码路径或服务端授权参数。回调仅核对示例 AppID 并回传数值结果，不记录 SDK 错误原文。登录查询仅保留状态枚举，不读取桌面微信账号文件，也不会尝试自动登录。

返回 101 只反映本地预览沙盒的状态。「线上联调」使用独立宿主，已通过电脑管家渠道完成真实登录。要验证正式启动，还需有权限的 AppID，再分别检查启动回调、实际小程序窗口与交互。

## 导出预览诊断

在「关于」页点击「导出诊断日志（ZIP）」，选择本机保存位置。停止预览后仍可导出，下一次启动会替换上一次记录。退出工作台即清空内存中的记录。工作台只记录它自己管理的预览，独立 stdio 进程的预览不会出现在桌面诊断里。

- `environment.json` 记录系统版本、工作台版本、进程架构和运行组件文件是否齐全。
- `preview.json` 记录预览状态、引擎（`engine`）、自动切换原因（`fallback`）、启动阶段、宿主架构、XWeb 和公共库版本、沙盒登录状态、嵌入结果及视口尺寸。执行过正式启动检测时还会记录回调数值。`elapsed_ms` 是从启动请求起算的累计毫秒数。结束后 `state=stopped`，其余字段反映结束前的状态。
- `README.txt` 说明字段含义。ZIP 不含项目路径、页面源码、账号标识、登录票据、原始错误文本或界面日志。导出只保存到本机。

若 `state=failed`，先查看 `failure` 和 `stages` 最后的记录。例如 `components` 表示检查运行组件时失败，`compile` 表示本地源码编译阶段失败，`widget` 表示宿主在等待原生视图创建回调。项目编译的详细错误可在工作台查看。

## 构建

需要 Mac、支持双架构编译的 Xcode 命令行工具、Go 1.24 或更高版本、Node.js 和 npm。基础构建包含 WebKit 预览和模板编译器，使用 `npm ci` 安装锁定版本的依赖。

```sh
bash macos/build.sh
open dist/WMPFWorkbench.app
```

**可选 WMPF 支持**。从 [PC 插件 2.4.4.51 发布包](https://dldir1.qq.com/WechatWebDev/wmpf/2.4.4.51_x64_universal_V20143.zip) 解压内部的 `wmpf_interface_2.4.4.zip`。构建前将 `WMPF_SDK_HEADERS` 设为直接包含 `wmpf_host_interface.h` 和 `wmpf_interface_common_def.h` 的目录。默认查找 `out/mac-smoke/window-test/.sdk`，找不到头文件时只编译 WebKit 宿主。显式指定的目录或已有头文件校验失败会终止构建。运行 WMPF 需要 APFS 及兼容的微信，默认安装路径为 `/Applications/WeChat.app`。

**可选账号组件**。需要 Rust、Cargo 及两个 Mac 架构的标准库。[构建脚本](build-accounts.sh)下载并校验固定提交的上游源码，按 Cargo.lock 编译。若使用 rustup，可先执行 `rustup target add aarch64-apple-darwin x86_64-apple-darwin`。

```sh
bash macos/build-accounts.sh
WMPF_ACCOUNTS_DIR="$PWD/out/mac-accounts" bash macos/build.sh
```

输出为 `dist/WMPFWorkbench.app` 和 `dist/WMPFWorkbench-macOS-universal.zip`。压缩包不包含微信、开发者工具或 SDK 头文件。构建脚本使用 `lipo` 合并两个架构，并用[二进制检查脚本](check-binaries.sh)逐项核对工作台、模板编译器和预览宿主的架构、签名及最低部署版本。

## MCP 接入

在「MCP 工具」页选择连接方式。同一 Mac 用户一次只运行一个预览，所有方式均需可用的 Mac 图形会话。工具调用不能传入任意文件路径。

### 共享桌面预览

点击「开启服务」，再点击「复制 HTTP 配置」，将配置粘贴到可信的 MCP 客户端。HTTP 默认关闭，只监听 `127.0.0.1`，默认地址为 `http://127.0.0.1:18767/mcp`。桌面与客户端操作同一个窗口。客户端可直接用 `preview_status` 查看当前页面，关闭服务后桌面仍可控制已启动的预览。

配置中含 Bearer 访问令牌，请勿将它发送到聊天或提交到仓库。程序首次开启 HTTP 时使用工作目录下的 `data/desktop/config.json` 保存令牌。可通过 `-config` 指定其他文件。启动时读取 `mcp_enabled` 和 `disabled_tools`。HTTP 不接受携带浏览器 Origin 的请求。

也可以单独运行 HTTP 服务，命令行启动的进程有自己的预览。以下命令在仓库根目录执行，示例指定端口和项目。服务运行时可从同一配置文件读取 `mcp_token`，客户端应使用 `Authorization: Bearer <token>`。按 Ctrl+C 停止。

```sh
WMPF_PREVIEW_PROJECT="$PWD/macos/sample" \
  dist/WMPFWorkbench.app/Contents/MacOS/WMPFWorkbench -mcp http -mcp-port 18767
```

### 独立 stdio 预览

在工作台选择项目，点击「复制 stdio 配置」。也可手工配置。

将下面的绝对路径改为本机路径。省略 `WMPF_PREVIEW_PROJECT` 即使用内置示例。如需同时开放多个本地项目供独立进程的 `search_mini_programs` 与 `launch` 使用，可将 `WMPF_PREVIEW_PROJECTS` 设为本地绝对路径的 JSON 数组（最多 99 个）；独立进程不会继承桌面收藏列表。每个 stdio 进程管理自己的预览，无法控制桌面进程已打开的窗口。

```json
{
  "mcpServers": {
    "wmpf-mac": {
      "command": "/absolute/path/to/dist/WMPFWorkbench.app/Contents/MacOS/WMPFWorkbench",
      "args": ["-mcp", "stdio"],
      "env": {
        "WMPF_PREVIEW_PROJECT": "/absolute/path/to/macos/sample"
      }
    }
  }
}
```

### 工具与状态

Mac 版提供 23 个工具。下列 20 个沿用工作台的工具名，作用范围限于当前选定及明确共享的本地项目。启动和状态结果中的 `mode` 为 `local_preview`。可以把启动返回的 `session_id` 传给路由、窗口、自动化、侦察、日志、轨迹和关闭操作，防止误操作重启后的新会话。

| 工具 | 参数与行为 |
| --- | --- |
| `login_status` | 传 `{}` 读取当前预览沙盒初始化时的登录状态快照。使用 WebKit、未启动或未收到回调时 `state=unknown` 且 `complete=false`。本机 WMPF 示例返回 `state=none`、`sandbox_status=manual`。此工具不会登录。 |
| `search_mini_programs` | 默认（`source=offline` 或 `local`）按名称、标题或 AppID 搜索当前及明确共享的本地项目，空关键词列出全部可用项目，返回的 `project_id` 可传给 `launch` 或 `get_app_detail`。传入 `source=yyb`（或 `online`）执行应用宝在线搜索获取 AppID（10 分钟缓存）；本机安装 `wx-search` 后还可传 `source=wechat`（未安装时报错不回退）。 |
| `get_app_detail` | 查看本地项目名称、AppID、入口页和页面数。可传 `project_id` 或 `appid`；省略参数时查看运行中或当前选中的项目。 |
| `runtime_status` | 传 `{}` 查看会话列表。`engine_preference` 表示引擎选择，`sessions[].engine` 表示实际引擎。`architecture` 是工作台进程架构，`sessions[].host_architecture` 是已启动的预览宿主实际报告的架构。`runtime_available` 仅检查运行组件文件。`include_diagnostics` 附加预览状态，`include_processes` 仅列出本工作台的预览宿主。 |
| `launch` | 必填 `appid`，须匹配当前或已共享项目的配置，未配置时使用 `touristappid`。多个项目使用相同 AppID 时可传搜索结果中的 `project_id` 区分。可指定 `path` 和查询参数。无论 `wait_ready` 取值如何均等待页面就绪。`hide_window` 为 true 时就绪后隐藏。 |
| `route.list` | 返回已编译的页面、当前页标记 `current` 和标签页标记 `tab`。 |
| `route.navigate` | 必填 `path`。`method` 默认为 `reLaunch`，也支持 `navigateTo`、`redirectTo` 和 `switchTab`。标签切换不接受查询参数。隐藏窗口时需先恢复显示。 |
| `applet.recon` | 一键冷启侦察：单次返回当前运行态、路由清单、可见控件 `@eN`、静态 `page_map` 与候选 API 摘要。 |
| `applet.inspect` | 查看当前页面栈与数据摘要。指定 `depth=ui` 或 `full` 时附带可见文字、按钮引用及位置。 |
| `applet.act` | 执行一次 `tap`、`back`、`navigate` 或 `scroll`。传 `after=ui` 在操作后取回新页面。 |
| `applet.batch` | 在一个会话内顺序执行 `steps` 中的 1 至 20 个动作。默认首个失败后停止并返回已执行步骤。 |
| `applet.trace` | 查看（`list`）、导出 JSON（`export`）或清空（`clear`）当前会话的启动、跳转、显隐与自动化动作轨迹。 |
| `console.list` | 读取当前本地预览会话中页面输出的 `console.log`/`info`/`warn`/`error` 记录（最近 100 条，支持按 `level` 筛选）。 |
| `wxapi.list` | 读取当前本地预览会话中页面调用的 `wx.*` API 记录（含导航、Storage 键名、弹层及沙盒拦截的网络/云函数目标，不记录存储值）。 |
| `extract_api_surface` | 在受限项目目录内静态提取候选 URL、`wx.request` 等网络调用、云函数、关联 AppID 及可选 `page_map`（仅返回相对路径，全部为 `candidate` 级）。 |
| `scan.rules` | 管理本地敏感信息扫描规则（内置 26 条规则 + 自定义规则），支持 `list`、`add`、`update`、`remove`。 |
| `scan.run` | 按启用规则扫描当前或已共享本地项目源码，生成本地 HTML 报告并返回相对路径命中与严重度汇总（拒绝任意磁盘路径）。 |
| `scan.report` | 查询最近一次敏感信息扫描 HTML 报告的存在状态、大小与更新时间（不向 MCP 暴露宿主机路径）。 |
| `set_window_visibility` | 传 `{"hide":true}` 隐藏，传 `{"hide":false}` 恢复同一窗口。 |
| `close_runtime` | 关闭本工作台的预览并等待宿主退出。`all` 与 `session_id` 不能同时指定。 |

例如，用 `launch` 直接打开示例详情页，再用 `route.navigate` 切到统计页。两次调用的参数依次如下。

```json
{"appid":"touristappid","path":"pages/detail/detail?count=37","wait_ready":true}
```

```json
{"path":"pages/stats/stats","method":"switchTab"}
```

另有 3 个简化工具 `preview_start`、`preview_status`、`preview_stop`，都使用空参数 `{}`。状态包含 `Running`、`Ready`、`Stage`、`AppID`、`SessionID`、`HostPID`、`HostArchitecture`、`Hidden`、`AppletManagerV3`、`BuiltIn`、`SampleLaunchCode`、`WidgetID`、`Route`、`Depth`、`Width`、`Height`、`Clicks`、`Error`。停止后再查询，前两个字段都应为 false。配置 `disabled_tools` 时，启动、查询、停止各自的两种工具名成对禁用。

`Engine` 是当前引擎。WebKit 的 `WidgetID` 是原生窗口编号，WMPF 的标识来自 SDK。`Stage` 报告编译、内核启动、等待创建回调、挂载视图和加载脚本等阶段。出现错误时保留最后阶段。若显示「等待页面就绪和视口尺寸」，说明主文档已加载，宿主还在等页面脚本上报有效尺寸。若动画帧回调延迟，页面会在 500 毫秒后检查已挂载容器的布局。这个检查不会跳过页面的 `onReady`，也不保证屏幕已显示首帧。`AppletManagerV3` 只有在 `OnContextInitialized` 后查询到非空接口时才为 true。它不表示已经登录或获得正式小程序启动授权。`Ready` 只描述当前本地预览。`BuiltIn` 表示内置示例。`SampleLaunchCode` 是该示例的正式启动检测结果字符串，空字符串表示尚未收到检测结果。

### 用 MCP 操作本地预览

建议用内置示例开始测试。以下调用依次在同一连接执行。实际使用时可在各请求中加上启动返回的 `session_id`，防止项目重启后操作到新会话。

```text
preview_start {}
applet.inspect {"depth":"ui","max_elements":60}
applet.act {"action":"tap","text":"计数加一","match_mode":"exact","after":"light"}
applet.batch {"steps":[{"action":"tap","text":"查看详情"},{"action":"back"},{"action":"tap","text":"计数加一"},{"action":"tap","text":"统计"}],"after":"ui"}
applet.act {"action":"tap","text":"返回计数页","after":"ui"}
preview_stop {}
```

第三步返回的 `after_inspect.active_page.data_preview.count` 应为 1。第四步应返回 `steps_succeeded=4`，在 `after_inspect.ui.elements` 里应看到「首页计数 2」。第五步会点击自定义组件内的按钮，返回首页后应看到「点击次数 2」。若使用元素引用，把 `text` 换成上次观察结果中对应按钮的 `ref`，例如 `{"action":"tap","ref":"@e4"}`。页面切换后请重新观察，不要硬编码引用。

- 仅限当前显示的本地预览，无法操作其他窗口。模拟点击由本地页面处理，不移动系统鼠标，工作台的「页面点击」只统计真实鼠标事件。页面关闭或隐藏后操作会返回错误。
- `depth` 默认 `light`，返回页面栈和最多 6 项数字、布尔值摘要。`ui` 增加可见元素，`full` 将摘要上限提高到 60 项。`max_elements` 为 1 到 150，默认 60。结果受 32 KiB 限制，元素被裁剪时 `ui.truncated` 为 true。元素坐标以页面视口的 CSS 像素表示。
- `tap` 用 `ref` 或 `text` 选择可见按钮。文字默认精确优先，其次子串匹配。`index` 从 0 开始。`navigate` 使用与 `route.navigate` 相同的 `path` 和 `method`，`back` 默认返回一层。`scroll` 支持 `direction=up/down` 和 `distance`，默认向下滚动 420 像素。
- 单步默认 `after=none`，批量默认 `after=light`。动作返回 `ok=false` 时，检查 `code` 或各步的 `results`。例如 `stale_ref` 表示引用已失效，`not_found` 表示没有找到可见按钮。指定 `stop_on_error=false` 可在动作失败后继续。取消请求会通知预览页停止后续动作，已经生效的步骤不会回滚。
- 客户端能读取可见的页面文字和部分数值。请只向可信客户端提供配置，避免在预览里展示敏感数据。结果通过本地页面的标题回调分段传输，不进入诊断 ZIP。禁用 `applet.act` 会同时禁用批量操作，禁用 `applet.inspect` 会限制动作后的观察。这些设置在 MCP 服务启动时读取。
- 桌面端与 MCP 共开放 **25 个**本地项目工具，新增 `unpack_wxapkg`（受控拉包目录 `release-*/original_wxapkg/<appid>/wxapkg` 与共享项目 `.wxapkg` 合并解包、纯 Go 拆分 `app-service.js` 页面模块与格式化，输出只读 `project_id` 衔接 `extract_api_surface`/`scan.run`）以及 `applet.screenshot`（无需系统录屏权限的原生 PNG 窗口截图，仅截取当前本地预览窗口）。
- 正式版「线上联调」默认启用 **WMPF 热宿主常驻复用**（可用环境变量 `WMPF_MAC_WARM_HOST=0` 关闭）、持久化沙箱缓存目录 `release-profile`（界面支持查看缓存大小、一键释放热宿主与清理缓存）、连接按 `(PID, Protocol, Remote)` 原地聚合去重与实时速率显示，以及「一键解包并分析」与「导入 HAR 印证接口」。
- 当前本地预览仍不支持读取存储、表单值、任意脚本或系统坐标点击。完整参数范围以 Mac 版 MCP 工具清单为准。

## 原生窗口验证记录

本机测试组合为 macOS 27.3 arm64、微信 4.2.2、WeChatAppEx 2.6.10.26795、PC 插件头文件 2.4.4.51。ARM64 原生运行和 Rosetta 下的 x86_64 均已验证启动、页面跳转、隐藏和恢复窗口、沙盒登录状态与正式启动回调。尚未在 Intel 实机、macOS 14 或其他版本的微信上运行这个通用包。部署目标只说明二进制文件声明的最低系统版本。

1. 在主线程准备好 NSApplication 和资源目录，在进入主循环前调用 `IAppShimManager::Initialize` 和 `InitilizeBrowsingCore`。本机对照试验中，核心配置省略 `appshim-flags` 或设为字符串 `"0"` 时，页面可以加载，但收不到创建回调。设为字符串 `"1"` 并启用嵌入视图后，收到 `OnWebViewCreated`。
2. 头文件未暴露 `OnWidgetNativeContentViewCreated`，没有直接观察到该内部方法执行。实测可从 `OnWebViewCreated` 的第二个参数取得数值，在主线程用两个 AppShim 查询方法核对窗口和内容视图，再挂入自定义 NSWindow。标识只在当前视图存活期间有效，不跨启动复用。
3. [预览管理器](../native/internal/macpreview/preview_darwin.go)验证已安装运行时的签名，用 APFS 临时克隆提供资源路径，只对自建预览宿主进行临时签名，不改动微信安装。宿主使用 App Sandbox，未申请网络客户端权限。Helper 通信使用自有服务名，临时查询权限受预留 PID 范围限制。高负载或微信升级后仍可能启动失败。正常停止或退出工作台时会清理预览进程和临时目录。

## 性能与缓存复测

- **本地预览**：编译结果仅在进程内复用，最多 8 项、HTML 合计不超过 32 MiB；另保留最近 32 批依赖解析结果。每次预览仍在同一个 `os.Root` 下读取来源文件及依赖，合计受 4 MiB 限制。源文件、路由参数或编译器资源改变时重新检查对应输入。
- **空闲界面**：「搜索与打开」「静态分析」「线上联调」在页面显示时读取数据。离开联调页只暂停界面刷新，不停止任务，返回时补读。热宿主运行状态实时获取，缓存目录体积最多复用 2 秒，执行清理时重新计量并立即失效。
- **HAR 导入**：按条聚合，按主机和排序后的路径匹配，输入仍限 32 MiB。界面显示每组前 60 条和完整计数；完整结果仍可通过原 `ImportHARAndCorrelate` 获取。

在已构建通用包的仓库根目录运行以下离线测试。使用本地合成项目和 HAR，不需要登录，也不会启动预览窗口：

```sh
node --test macos/tests/mac-preview-panels.test.cjs
(
  export WMPF_TEST_RESOURCES="$PWD/dist/WMPFWorkbench.app/Contents/Resources"
  cd native
  go test -run '^$' -bench '^BenchmarkCompileLaunchWarm$' -benchtime=15x -count=4 -benchmem ./internal/macpreview
  go test -run '^$' -bench '^BenchmarkCorrelateHAR$' -cpu=4 -benchtime=500ms -count=5 -benchmem ./internal/macpreview
  go test -run '^$' -bench '^BenchmarkWarmStatusRepeated$' -benchtime=300ms -count=3 -benchmem ./internal/macpreview
  go test -run '^$' -bench '^BenchmarkHARPanelJSON$' -benchtime=300ms -count=3 -benchmem ./cmd/workbench-gui
)
```

Apple M4、Go 1.27.1、arm64 本机中位数（2026-12-27）。编译项是**相同输入预热后**的 `compileLaunch`，不含首次编译、宿主启动或窗口绘制；分配量为每次操作累计分配的字节数，不是峰值内存。

| 测试场景 | 原耗时 → 现耗时 | 原分配量 → 现分配量 |
|---|---:|---:|
| 单页项目，无依赖 | 153.52 → 0.060 ms | 1,262,724 → 12,353 B |
| 单页项目，JS 引用 JSON | 286.04 → 0.093 ms | 96,231 → 18,504 B |
| 1,024 个文件，连续查询目录体积（命中缓存） | 2.06 ms → 200 ns | 885,563 → 176 B |
| HAR：2 万条请求，16 个路径 | 14.52 → 10.52 ms | 17,765,749 → 5,515,294 B |
| HAR：1 万个不同路径，200 个同主机候选 | 56.02 → 8.83 ms | 115,448,179 → 7,093,444 B |
| HAR：1,024 条请求，每条正文 8 KiB | 8.69 → 8.38 ms | 22,513,720 → 519,739 B |

在单组 1 万行的序列化测试中，界面 JSON 从 2,000,196 B 降至 12,196 B；该数字不计 Wails 的传输封装。前端测试用离线桩统计三个隐藏面板的启动调用，由 6 次降至 0 次，不代表整个应用没有启动调用。

### 冷启动与长时间运行

将首屏和首次编译分开计时。macOS 桌面构建启用 `wmpf_mac_desktop` 标签，剥离共享后端 `core` 与 `modernc.org/sqlite` 驱动，并将静态分析正则改为按需惰性编译。首屏导航由 `AssetServer` 裁剪 Windows 专属 DOM/脚本并内联默认示例首屏快照（跳过 5 次启动 IPC，不含账号、项目库或本机路径；刷新页面或快照不完整时回退并发实时 IPC）。版本和图标在进入「关于」后再读，工具端点在进入「MCP 工具」后读取。未运行预览或窗口不可见时，不进行预览状态兜底轮询。

Apple M4、Go 1.27.1、arm64 本机对照（2026-12-27）。每次用新进程，编译测试不计宿主启动或绘制。进程冷启动不等于清空操作系统文件缓存。

| 场景 | 优化前 → 优化后（中位数） |
|---|---:|
| 通用主程序二进制（`WMPFWorkbench`） | 38.95 → 28.11 MiB（-27.8%） |
| 通用发布包（含 `wx-dump`） | 30.39 → 25.76 MiB（-15.2%） |
| 桌面启动到 `mac:desktop-ready`，临时工作区，交替各 10 次 | 255.22 → 252.94 ms（主耗时在 Wails/WKWebView 初始化） |
| 主进程 10 秒常驻 RSS（`proc_pid_rusage`），交替各 5 次 | 137.94 → 132.48 MiB（-5.46 MiB） |
| 主进程 10 秒常驻 Physical Footprint，交替各 5 次 | 65.67 → 61.64 MiB（-4.03 MiB） |
| 本地预览首次编译，无依赖，各 7 次 | 140.98 → 25.60 ms |
| 本地预览首次编译，一层 JS 依赖，各 7 次 | 418.65 → 53.62 ms |
| 本地预览首次编译，四层 JS 依赖，各 7 次 | 856.83 → 79.73 ms |
| 模板编译器子进程直接打包峰值 RSS，各 5 次 | 109.70 → 42.84 MiB |
| 写入 3,000 条不同的日志，各 3 次 | 31.35 → 7.39 ms |

只解析 JS 依赖时不再启动模板编译器的 WASM，只有模板时不加载 Acorn。内置 WASM 加载器直接解码到字节数组，旧版 JavaScriptCore 使用逐字节回退。此处没有更改项目源码、依赖解析边界或第三方文件。

- 源码快照固定 10 秒到期，命中不续期。预览 HTML、依赖批次及自定义正则各自在空闲 3 分钟后解除缓存引用，下一次访问重新生成。回收无需新请求触发，运行中的读者仍能使用已取得的结果。
- 合成测试填充 32 MiB HTML、8 MiB 源码快照后停止访问。旧版在 183 秒时仍持有 40 MiB；新版在 12 秒时持有 32 MiB，183 秒时为 0。测试进程 GC 后的 Go 堆增量从 41,947,112 B 降到 10,000 B。生产代码不强制 GC；这些数字不代表桌面总 RSS 或操作系统即时收回的页数。
- 搜索缓存跨进程合并后最多 64 项，10 分钟过期；移除本地项目同时释放对应元数据。日志保留最近 400 行，仅对仍在缓冲区的内容执行 30 秒去重。连续写入 10 万条不同日志，保留 400 行和 400 个键。

在仓库根目录复测（需要已构建的通用包）：

```sh
python3 macos/tests/desktop_perf.py dist/WMPFWorkbench.app -n 10
python3 macos/tests/desktop_perf.py dist/WMPFWorkbench.app -n 5 --resident 10
(
  export WMPF_TEST_RESOURCES="$PWD/dist/WMPFWorkbench.app/Contents/Resources"
  cd native
  go test -run '^$' -bench '^BenchmarkCompileLaunchCold$' -benchtime=1x -count=7 -benchmem ./internal/macpreview
  go test -run '^$' -bench '^BenchmarkLogBurst$' -benchtime=1x -count=3 -benchmem ./cmd/workbench-gui
  # 单独运行，实际等待 183 秒；仅在测试进程内强制 GC 以便对比。
  WMPF_TEST_IDLE_HEAP=1 go test -v -count=1 -run '^TestCacheIdleHeapProbe$' ./internal/macpreview
)
```

## 复测

关闭其他预览后，在仓库根目录运行以下命令。始终验证 WebKit。WMPF 宿主及默认微信运行时齐全、微信未运行时，再验证 WMPF。含账号组件时，用空临时目录检查服务、模拟拉包、回放合成逐包记录并采样测试子进程的本机回环流量，不申请真实二维码。WMPF 模式还会在独立宿主完成登录接口查询后退出，并用本机模拟服务验证授权拒绝后不会启动采集或再次请求。不发送真实登录凭据。脚本解压 ZIP 到临时目录，检查内容和签名，执行桌面自检、Go 测试和静态检查，再依次启动原生窗口、HTTP 和 stdio 集成测试。集成测试会打开并关闭多个窗口，验证嵌套组件的属性更新、事件传递、插槽、共享模块和卸载回调。测试还包含一次预期的页面脚本异常、一次主动延迟动画帧的测试和WMPF 模式下的一次内置示例正式启动检测。后者在本机隔离环境中预期得到 101。测试使用临时配置。若本机可运行另一架构，还会用该架构执行桌面自检、正式启动回调和 stdio 会话测试。脚本不会安装 Rosetta。

```sh
bash macos/build.sh
bash macos/verify.sh
```
