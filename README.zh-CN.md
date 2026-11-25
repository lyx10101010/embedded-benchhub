<p align="center">
  <img src="internal/webui/static/favicon.svg" width="72" alt="benchhub">
</p>

<h1 align="center">embedded-benchhub</h1>

<h3 align="center">工作台上的硬件，你和 AI agent 共用。</h3>

<p align="center">
  <b>同一个串口控制台：你在浏览器里，agent 走 MCP，同一时刻只有一方在敲。</b>
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="License: MIT"></a>
  <img src="https://img.shields.io/badge/go-1.25-00ADD8" alt="Go 1.25">
  <img src="https://img.shields.io/badge/platform-Windows%20%7C%20Linux%20%7C%20macOS-lightgrey" alt="Windows | Linux | macOS">
  <img src="https://img.shields.io/badge/MCP-streamable%20HTTP-8A2BE2" alt="MCP streamable HTTP">
</p>

<p align="center">
  <b><a href="docs/">文档</a></b> · <b><a href="docs/mcp-tools.md">MCP 工具</a></b> · <b><a href="docs/windows-setup.md">Windows 部署</a></b> · <a href="README.md">English</a> · <b>简体中文</b>
</p>

![benchhub 网页：AI agent 正在控制这块板子，人可以随时收回](docs/images/web-ui.png)

## 适合你吗？

板子的串口插在一台电脑上，AI agent 却跑在另一台机器上，只能走 SSH 连板子。网络一断、升级把根文件系统刷坏了，或者要进 bootloader，agent 就没办法了，只能你自己去 PuTTY 里敲。

benchhub 跑在插着串口线的那台电脑上，由它独占串口。之后：

- 你在浏览器终端里看、也能敲，本机或局域网里哪台电脑都行；
- agent 通过 MCP 工具读输出、等关键字、执行命令；
- 同一时刻只有一方持有控制权。你随时可以收回，agent 正在等的调用立即停止。

如果 agent 本来就跑在插串口的那台机器上，你也不需要在旁边看，那用本地的串口 MCP 就够了。

## 快速开始

```sh
git clone https://github.com/lyx10101010/embedded-benchhub.git
cd embedded-benchhub
make build                    # 或者 make windows → dist/benchhub-windows-amd64.exe

dist/benchhub ports           # 列出串口
dist/benchhub init -port /dev/ttyUSB0
# 编辑 benchhub.yaml：波特率、提示符；要在局域网共享就设 listen: 0.0.0.0:7300
dist/benchhub serve
```

浏览器打开 `http://localhost:7300/`，粘贴 `benchhub.yaml` 里 `human` 的 secret。agent 用 `agent` 的 secret 接入：

```sh
claude mcp add --transport http benchhub http://<工作台电脑>:7300/mcp \
  --header "Authorization: Bearer <agent secret>"
```

手边没有硬件？在 Linux 或 macOS 上运行 `go run ./cmd/fakedev`。它在伪终端上模拟一块板子：先是带倒计时的 bootloader，然后进 shell。它会打印出串口路径，填进配置即可。

Windows 上的防火墙、COM 口等问题见[部署指南](docs/windows-setup.md)。

## 整体结构

```
板子 UART ── USB 转串口 ── 工作台电脑：benchhub（独占串口）
                                 ├── 网页（xterm.js，走 WebSocket）  ← 你
                                 ├── MCP，streamable HTTP，/mcp      ← AI agent
                                 └── REST，/api/v1                   ← 脚本
```

- **一个环形缓冲，多个读者。** 板子发来的每个字节都有偏移量。网页、agent、脚本各自记游标，谁也不会抢走别人的输出。
- **人优先的控制权。** 一块板子有三种状态：空闲、人在用、agent 在用。agent 要先申请，只有空闲时才能拿到；人随时可以拿走。
- **设备 → 资源 → 驱动。** 一块板子下面挂若干资源：现在是控制台，以后有调试器和电源开关。控制权一次管住全部资源。

详见 [docs/design.md](docs/design.md)。

## 能做什么

### 控制权交接

| 你的操作 | 结果 |
|---|---|
| 在空闲的板子上打字 | 自动拿到控制权，和普通终端一样 |
| 点 **Hand to AI** | 交出控制权，agent 可以申请 |
| agent 持有时打字 | 不发送，顶部出现 **Take back** 按钮 |
| 点 **Take back** | 拿回控制权。agent 正在等的 `exec`、`expect_send` 立即以 `revoked` 失败 |

### 给 agent 的工具

| 工具 | 用途 |
|---|---|
| `console_read` | 读最新输出，或者读某个偏移之后的输出。已去掉转义序列 |
| `console_exec` | 执行一行命令，返回去掉回显和提示符的输出 |
| `console_expect` | 等输出里出现某个正则 |
| `console_expect_send` | 等到匹配就**在服务端**立即回复，赶得上只有 2 秒的 "Hit any key to stop autoboot" |
| `console_write` | 发原始按键：`\r`、`\x03`（Ctrl-C）…… |
| `console_break`、`console_set_lines`、`console_config` | Break、DTR/RTS、波特率 |
| `acquire_control`、`release_control`、`list_targets`、`get_log` | 控制权和查看状态 |

完整说明见 [docs/mcp-tools.md](docs/mcp-tools.md)。每个工具都有对应的 REST 接口。

### 网页终端和时间线

网页打包在可执行文件里，不用另外安装。页面上有控制台、当前控制者，以及一条时间线：每次写入、Break、exec、控制权变化都在上面，agent 的操作会高亮。浏览器装了 Vimium 这类会拦按键的扩展时，可以用工具栏上的 **Esc**、**Ctrl-C** 按钮发送这两个键；终端一旦失去键盘焦点，页面上会出现提示。

### 会话日志

收到的内容、发出的内容（记下是谁发的）、控制权变化，都写进 `logs/<target>/<date>.jsonl`。

## 安全

串口控制台通常就是 root shell，请按这个级别对待：

- 每个请求都要带 Bearer 令牌。令牌分三种角色：`human`、`agent`，以及只读的 `viewer`；
- `benchhub init` 生成随机 secret，配置文件以 0600 权限创建；
- 默认只监听 `127.0.0.1`，要不要开放到局域网由你决定；
- 不要暴露到公网。

## 路线图

- **P0（当前）**：串口控制台、控制权交接、网页终端、MCP 和 REST、令牌鉴权。
- **P1**：一台工作台接多块板子，按 USB 序列号认口，托盘图标，命令行客户端，给 PuTTY 用的 raw TCP 口。
- **P2**：桌面窗口（Wails），USB 继电器控制上电断电，YMODEM/Kermit 传文件给 bootloader。
- **P3**：SEGGER J-Link：烧录、擦除、复位，RTT 日志作为又一个控制台。调用的是你自己安装的 J-Link 软件。之后可能加 OpenOCD / probe-rs，支持其它调试器。

## 许可证

[MIT](LICENSE)。网页里打包了 [xterm.js](https://github.com/xtermjs/xterm.js)（MIT），它的许可证在 `internal/webui/static/vendor/`。
