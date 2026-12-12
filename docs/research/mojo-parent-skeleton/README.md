# macOS Mojo 父端骨架

本目录是独立的互操作实验，不参与产品构建。在本机 Apple Silicon 和 Chromium 144
版 WeChatAppEx 测试副本上，已验证 **主引擎握手、两个 Helper 转介、主消息管道上的
Mojo 版本查询往返**。实验结束时父端会终止并回收自己启动的引擎。尚不能启动小程序。

## 编译与离线测试

在本目录运行以下命令。协议测试不需要微信，Mach 队列测试和父端需要 macOS SDK。

```sh
work="$(mktemp -d)"
clang -std=c11 -Wall -Wextra -Werror tests/ipcz_test.c src/ipcz.c -o "$work/ipcz_test"
"$work/ipcz_test"
clang -std=c11 -Wall -Wextra -Werror tests/broker_test.c src/broker.c src/ipcz.c -o "$work/broker_test"
"$work/broker_test"
clang -std=c11 -Wall -Wextra -Werror src/host.c src/broker.c src/ipcz.c -lbsm -o "$work/host"
```

- `src/host.c` 用父进程 PID 注册 rendezvous 服务，核对子进程 audit token，交付 Mojo 端口。
- `src/broker.c` 用 Mach port set 监听主引擎和 Helper，分配两端共享的内存和直连端口，维护每条连接的序号。
- `src/ipcz.c` 实现 M144 连接和转介消息、128 KiB 主缓冲区、内联 parcel 元数据以及版本查询。
- `tests/ipcz_test.c` 检查正常及异常帧、驱动对象布局、共享内存和版本应答匹配。
  `tests/broker_test.c` 用真实 Mach 队列模拟沉默的 Helper，预期出现一条拒绝日志。
- `src/machprobe.c` 和 `src/abortprobe.c` 是早期排查用的探针，当前骨架无需加载它们。

## 本机复现

只在空的临时目录里使用完整测试副本和独立数据目录。引擎会在当前目录创建 `log/`，
不要把标准错误重定向到名为 `log` 的文件。实验构建使用本地临时签名，主程序与两种
Helper 均不继承微信的 App Sandbox，适合本机受控测试。不要用它登录账号或加载不可信内容。
以下路径对应本机的 M144 包结构，命令只在副本中签名。

```sh
cd "$work" || exit 1
cp -R "/Applications/WeChat.app/Contents/MacOS/WeChatAppEx.app" ./WeChatAppEx.app || exit 1
cat > local.plist <<'PL'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>com.apple.security.cs.allow-jit</key><true/></dict></plist>
PL
helpers="./WeChatAppEx.app/Contents/Frameworks/WeChatAppEx Framework.framework/Versions/C/Helpers"
for app in "$helpers/WeChatAppEx Helper.app" "$helpers/WeChatAppEx Helper (GPU).app" ./WeChatAppEx.app
do
    codesign --force --sign - --entitlements local.plist "$app" || exit 1
done
mkdir profile
./host "$PWD/WeChatAppEx.app/Contents/MacOS/WeChatAppEx" "$PWD/profile" --query-version
```

省略选项时只处理连接和记录元数据。`--query-version` 在 sublink 1 上发送一次
标准 `QueryVersion`，并核对返回消息的接口、方法、响应标志和请求号。版本 0 是有效结果。
`--bind-browser` 在此基础上回复两条已确认的 `applet.mojom.HostInterface` 请求，
把返回的管道绑成 `flue.mojom.Browser`，再按名称绑定 `applet.mojom.WeChatBrowser`
并查询其版本。一次本机运行的日志节选如下，顺序和计数可能变化。

```text
[HOST] sent ConnectFromBrokerToNonBroker portals=8 memory=131072
[HOST] sent QueryVersion request=65537
[HOST] QueryVersionResult version=0 request=65537
[HOST] NonBrokerReferralAccepted referral=0 portals=3/8 sequence=1
[HOST] NonBrokerReferralAccepted referral=1 portals=4/8 sequence=2
[HOST] referral=0 direct next_sublink=174
[HOST] referral=1 direct next_sublink=73
[HOST] engine frames=53 referrals accepted=2 rejected=0
```

## 退出码和边界

| 退出码 | 含义 |
|---|---|
| 0 | 已收到后续主通道消息，已观察到的转介均已应答。版本查询和浏览器绑定还须收到对应结果 |
| 1 | 启动、收发、序号或协议校验失败，或引擎提前退出 |
| 2 | 命令行参数错误 |
| 3 | 发出 broker 回包后未收到后续主通道消息 |
| 4 | 至少一个转介失败或在观察期内未完成 |
| 5 | 指定了版本查询或浏览器绑定，未收到主接口的匹配结果 |
| 6 | 浏览器绑定未完成 HostInterface 回复或 Browser 版本结果 |
| 7 | 浏览器绑定未收到 WeChatBrowser 的版本结果 |

观察范围限于一层转介、最多 8 个 Helper 和 128 帧。首帧等待 5 秒，之后空闲 1.5 秒
或达到约 8 秒的观察时限就收尾。仅解析 `MOJO` 内联消息，暂不处理 `MOJ+` 带外消息、
共享内存中的应用载荷或完整路由转发。版本查询和接口绑定只验证控制消息与已确认的回复形状。
`ipcz_wechat_notify` 能编码 WeChatBrowser 方法 `0x44405922` 的版本 2 单向消息，
离线测试锁定了布局，宿主运行时不会发送它。`LaunchApplet` 仍未接到这条消息上。
实测细节见
[可行性记录第十一节](../2026-12-09-macos-port-feasibility.md)。
