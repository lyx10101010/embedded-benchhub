<p align="center">
  <img src="internal/webui/static/favicon.svg" width="72" alt="benchhub">
</p>

<h1 align="center">embedded-benchhub</h1>

<h3 align="center">工作台上的硬件，你和 AI agent 共用。</h3>

<p align="center">
  <b>串口和 SSH 控制台、调试探针、烧录、电源开关、低功耗蓝牙。你在浏览器里，agent 走 MCP，每个控制台同一时刻只有一方在操作。</b>
</p>

<p align="center">
  <a href="https://github.com/lyx10101010/embedded-benchhub/releases/latest"><img src="https://img.shields.io/github/v/release/lyx10101010/embedded-benchhub" alt="最新版本"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="License: MIT"></a>
  <img src="https://img.shields.io/badge/go-1.25-00ADD8" alt="Go 1.25">
  <img src="https://img.shields.io/badge/platform-Windows%20%7C%20Linux%20%7C%20macOS-lightgrey" alt="Windows | Linux | macOS">
  <img src="https://img.shields.io/badge/MCP-streamable%20HTTP-8A2BE2" alt="MCP streamable HTTP">
</p>

<p align="center">
  <b><a href="docs/zh-CN/">文档</a></b> · <b><a href="docs/zh-CN/mcp-tools.md">MCP 工具</a></b> · <b><a href="docs/zh-CN/windows-setup.md">Windows 部署</a></b> · <a href="README.md">English</a> · <b>简体中文</b>
</p>

![benchhub 网页：AI agent 正在控制这块板子，人可以随时收回](docs/images/web-ui.png)

## 适合谁用

板子的串口插在一台电脑上，AI 编程 agent 却跑在另一台机器上，只能走 SSH 连板子。网络一断、升级把根文件系统刷坏了，或者要进 bootloader，agent 就没办法了，只能你自己去 PuTTY 里敲。

benchhub 跑在插着串口线的那台电脑上，由它独占串口。之后：

- 你在浏览器终端里看、也能敲，本机或局域网里哪台电脑都行；
- agent 通过 MCP 工具读输出、等关键字、执行命令；
- ESP-IDF、Zephyr 或 Linux 崩溃时会认出来：网页给板子标红，正在盯着它的 agent 马上得到通知；
- 控制权按控制台分别持有，所以 agent 可以在板子的 Linux shell 里干活，你同时在串口控制台上盯着 U-Boot。只有电源、烧录和调试探针需要整块板子。你随时可以收回一个控制台，agent 正在等的调用立即停止。

如果 agent 本来就跑在插串口的那台机器上，你也从不需要在旁边看，那就用不着 benchhub，用本地的串口 MCP 就够了。

## 快速开始

1. 在插着串口线的那台电脑上，从 [Releases](https://github.com/lyx10101010/embedded-benchhub/releases/latest) 下载对应的包：Windows、Linux 或 macOS，x86-64 或 ARM64。解压到一个单独的文件夹：benchhub 的设置和日志都放在程序旁边。也可以自己编译（需要 Go 1.25 或更新）：

   ```sh
   git clone https://github.com/lyx10101010/embedded-benchhub.git
   cd embedded-benchhub
   make windows      # dist/benchhub-windows-amd64.exe（或 make build、make linux）
   ```

2. 运行它。Windows 上双击 `benchhub.exe`，Linux、macOS 上运行 `benchhub`。第一次启动会在程序旁边生成 `benchhub.yaml`，并打开浏览器，网页会请你作为这个 hub 的主人设一个密码（见第 3 步）。以后再启动时，只有页面还没打开才会去打开：之前开着的标签页会继续工作，更新版本后会自己重新加载。Windows 会弹出防火墙提示，允许专用网络即可。之后 benchhub 收在通知区域的图标后面，菜单里的 **Quit benchhub** 用来停止它。
3. 在网页里选一个密码，输入两遍。一次性的**设置码**已经填好。然后打开 **添加设备**（Add device）标签页，点你的串口那张卡片，设好波特率，点 **添加设备**，再点 **连接**（Connect），控制台就出来了。

   一个设备可以有多个控制台。在 **设备**（Devices）下打开这个设备的页面（终端上方的铅笔图标），进 **控制台**（Consoles）标签页，点 **+ SSH** 在串口之外再加一个走网络的 shell（填地址、用户，以及密码或密钥文件；板子不要密码的话两个都不填；benchhub 也会像 `ssh` 一样试工作台电脑自己的密钥和 SSH agent 里的密钥），或者点 **+ 串口**（+ Serial）再加一个串口。控制权按控制台分别持有；页面上每个控制台一个标签页，也可以并排显示最多四个。板子接了 SEGGER J-Link 的，打开 **调试探针**（Debug probe）标签页，勾上 **这块板有调试探针**（This board has a debug probe），填芯片名，比如 `nRF54L10_M33`（先装好 [J-Link 软件](https://www.segger.com/downloads/jlink/)）。

   设备默认是断开的，**连接** 和 **断开**（Disconnect）打开或关闭这个设备的全部端口（串口或 SSH 控制台、调试探针）。所以你可以给共用同一个 COM 口或 J-Link 的几块板子各建一个设备配置，用哪个连哪个；端口被占用时 benchhub 会问你要不要切换过去。想让某个设备每次 benchhub 启动后都自动连上，就在它的 **常规**（General）标签页里勾上 **benchhub 启动时连接**（Connect when benchhub starts）。
4. 打开 **设置 → AI 工具**（Settings → AI tools），在 **新 AI 代理**（New agent）里填一个名字，点 **添加 AI 代理**（Add agent）。页面会显示这个 agent 的令牌和用它的 `claude mcp add …` 命令，只显示这一次：复制命令，到 agent 所在的机器上运行。同事想用你的板子，就让他跑一个自己的 hub，把两个 hub 连起来，再把设备共享给他的 hub（见 [hub 组网](#多个-hub-组网)）。

benchhub 里的一切都要先登录，工作台电脑上的网页也不例外。不用改 YAML，也不用粘贴令牌，但要登录。只要主人还没有密码，benchhub 每次启动都会生成一个新的设置码：打印在终端里（“Setup: open … and enter the setup code ABCD-EFGH-JKMN …”；`logs/benchhub.log` 里只指向那个文件），写在 `benchhub.yaml` 旁边的 `setup-code.txt` 里（在 Linux 和 macOS 上只有你自己能读，在 Windows 上由文件夹的权限决定；设置完成后删除），放在启动器打开的网址的 `#` 后面（`#` 后面的部分不会发到服务器，也不会进日志），在 Windows 上还可以在托盘菜单的 **Show setup code** 里找到。想在另一台电脑上设密码，就在那台电脑上打开 `http://<工作台电脑>:7300/`，把设置码输进去。要在没有浏览器的 Linux 机器上运行 benchhub，见[在 Linux 上作为服务运行](#在-linux-上作为服务运行)。

手边没有硬件时，在 Linux 或 macOS 上运行 `go run ./cmd/fakedev`。它在伪终端上模拟一块板子（先是 bootloader 倒计时，然后进 shell），并打印伪终端的路径。添加设备时把这个路径填作串口，再连接即可。

## 整体结构

```
板子 ── UART、SSH、J-Link / OpenOCD、USB 继电器、低功耗蓝牙
  │
工作台电脑：benchhub（只有它打开这些端口）
  ├── 网页（xterm.js，走 WebSocket）  ← 你
  ├── MCP，streamable HTTP，/mcp      ← AI agent
  └── REST，/api/v1                   ← 脚本
```

- **一个环形缓冲，多个读者。** 板子发来的每个字节都有偏移量。网页、agent、脚本各自记游标，谁也不会抢走别人的输出。
- **人优先，按控制台持有控制权。** 板子的每个控制台有三种状态：空闲、人在用、agent 在用。agent 要先申请它要用的，只有空闲时才能拿到，所以 agent 可以在 shell 里干活，同时有人在串口控制台上敲键。电源、调试探针、串口烧录、连接和断开需要整块板子：每个控制台加上板子自己的操作。对这块板子有 `manage` 权限的人（比如它的主人）随时可以拿走它。
- **设备 → 资源 → 驱动。** 一块板子下面挂若干资源：控制台（串口、走 SSH 的 shell，或固件的 RTT 通道）、调试探针（SEGGER J-Link，或通过 OpenOCD 驱动的其它探针）、电源开关（USB 继电器）。工作台电脑的蓝牙适配器属于整个工作台，不属于某块板子：谁建立连接，连接就归谁。

详见 [docs/zh-CN/design.md](docs/zh-CN/design.md)。

## 能做什么

### 控制权交接

| 你的操作 | 结果 |
|---|---|
| 在没人持有的控制台里打字 | 拿到这个控制台的控制权，和普通终端一样。板子的其它控制台不受影响。 |
| 点 **释放控制**（Release control） | 交出你在这块板子上持有的全部，其他人或 agent 都可以申请。 |
| 在 agent 持有的控制台里打字 | 不发送。横幅里出现 **接管控制**（Take control）。 |
| 点 **接管控制**（横幅里的，或你点过的那个窗格的标题栏里的） | 拿到那个控制台，前提是你对这块板子有 `manage` 权限（它的主人有）。agent 在它上面正在等的 `exec` 或 `expect_send` 以 `revoked` 失败；agent 的其它控制台不受影响。只有 `operate` 权限时，要等对方释放。 |
| 打开标题栏的 **▾** 菜单，点 **接管整块板**（Take the whole board） | 拿到每个控制台和板子自己的操作，前提是你对这块板子有 `manage` 权限。 |
| 打开 **▾** 菜单，点 **全部释放**（Release everything） | 交出你在这块板子上持有的全部。 |
| 点电源、调试探针或烧录按钮 | 每个控制台都空闲或已经是你的时，它会替你拿下整块板子。别人持有某个控制台时，按钮变灰，提示文字说明谁持有哪个；你对这块板子有 `manage` 权限时，旁边会出现 **接管整块板**，点了要先确认。 |

每个窗格的标题栏显示它的控制台由谁持有（**空闲**（Free）、**你**（You），或持有者的名字，agent 显示为 **AI：名字**（AI: name））；设备列表显示 **空闲**、持有者的名字，或者几个人或 agent 分别持有不同控制台时的 **共享**（Shared）。

### 给 agent 的工具

| 工具 | 用途 |
|---|---|
| `console_read` | 读最新输出，或者读某个偏移之后的输出。已去掉转义序列。 |
| `console_exec` | 执行一行命令，返回去掉回显和提示符的输出。 |
| `console_expect` | 等输出里出现某个正则。 |
| `console_expect_send` | 等到匹配就**在服务端**立即回复，赶得上只有 2 秒的 "Hit any key to stop autoboot"。 |
| `console_write` | 发原始按键：`\r`、`\x03`（Ctrl-C）…… |
| `console_break`、`console_set_lines`、`console_config` | Break、DTR/RTS、波特率。 |
| `console_address` | 板子重启或升级后[换了地址](docs/zh-CN/mcp-tools.md#板子换了地址)时，更改控制台的 SSH 地址或串口，删除已保存的 SSH 主机密钥。 |
| `console_send_file` | 通过串口把文件发给 bootloader：Kermit（U-Boot 的 `loadb`）或 YMODEM（`loady`）。 |
| `console_put_file`、`console_get_file` | 通过 Linux 板子的 SSH 控制台复制文件过去或取回来，走 shell 旁边的通道。复制完整并核对过以后才替换文件，所以正在运行的程序也能替换。 |
| `acquire_control`、`release_control`、`list_targets`、`status`、`get_log` | 控制权和查看状态。`acquire_control` 带 `consoles: ["shell"]` 只拿那个控制台，不带 `consoles` 就拿整块板子；`connect`、`disconnect`、电源、调试探针、`serial_flash` 和 `esptool` 需要整块板子。`list_targets` 显示每个控制台由谁持有；`brief: true` 每块板子一行，`match`、`hub`、`local`、`connected` 可以缩小范围。`get_log` 还能[搜索](docs/zh-CN/mcp-tools.md#搜索日志)：把几块板子好几天的日志按时间合并，或者只统计各有多少条。`acquire_control` 还会返回主人写的[操作说明](docs/zh-CN/mcp-tools.md#板子的操作说明)，比如哪些操作不能对这块板子做。 |
| `watch` | 在 benchhub 里等上几个小时，直到出现某行输出或者板子[崩溃](docs/zh-CN/mcp-tools.md#崩溃)，可以同时盯几块板子，agent 这期间可以干别的。 |
| `connect`、`disconnect` | 打开或关闭板子的端口（默认断开，除非主人设了启动时连接）；`take_over` 把共用的端口从另一块板子切过来。 |
| `probe_flash`、`probe_erase` | 烧录 `.hex`、`.elf`、`.bin` 或 `.srec`，烧完复位运行；整片擦除。默认关闭，在 **设置 → AI 工具**（Settings → AI tools）里打开。 |
| `serial_flash` | 通过串口控制台用 esptool 烧录芯片（ESP32），烧完复位。默认关闭，在 **设置 → AI 工具** 里打开。 |
| `esptool` | 在这个串口上用 agent 自己的参数运行 esptool 或 espefuse：读写 eFuse、加密写入、读 flash。串口由 benchhub 给出；文件只写名字，放在这次运行自己的目录里。和 `serial_flash` 在同一组。 |
| `probe_reset`、`probe_halt`、`probe_go`、`probe_status` | 复位、暂停、继续、看状态。 |
| `probe_read_memory`、`probe_write_memory`、`probe_registers`、`probe_write_register` | 读写内存和寄存器。读内存不会让 CPU 停下。 |
| `probe_monitor`、`probe_log` | 执行 J-Link GDB Server 的 monitor 命令或 OpenOCD 命令；出错时看探针软件和烧录工具的输出。 |
| `power_cycle`、`power_off`、`power_on`、`power_status` | 通过 USB 继电器开关板子的电源。`power_cycle` 还能顺带抓住 bootloader 的倒计时。 |
| `ble_scan`、`ble_connect`、`ble_disconnect`、`ble_connections`、`ble_read`、`ble_write`、`ble_subscribe`、`ble_notifications` | 像用手机那样使用工作台电脑的蓝牙适配器，可以连范围内的任何设备：看它有没有在广播，连接，读写特征值，接收通知。 |

完整说明见 [docs/zh-CN/mcp-tools.md](docs/zh-CN/mcp-tools.md)。几乎每个工具都有对应的 REST 接口。

agent 只会看到它用得上的工具：有设备带调试探针或电源开关时，对应的工具才出现。**设置 → AI 工具** 里可以按组关掉工具，因为每个工具都要占 agent 的上下文。烧录、擦除和蓝牙默认不给 agent，要在那里打开。

### 调试探针（J-Link，或 OpenOCD）

benchhub 调用你自己安装的 SEGGER J-Link 软件：为探针常驻一个 J-Link GDB Server，烧录和擦除走 J-Link Commander。Nordic 的 nRF 芯片，装了 Nordic 的 [nrfutil](https://www.nordicsemi.com/Products/Development-tools/nRF-Util) 就用它来烧，老一些、自己烧不了 nRF54L 的 J-Link 也能用。一个 J-Link 上有多个内核的芯片，比如 nRF5340 的应用核和网络核，只要一个设备：在 `cores` 下列出其他内核，探针工具接受 `core`（各内核轮流使用 J-Link，见 [docs/zh-CN/debugging.md](docs/zh-CN/debugging.md#多核芯片)）。固件的 RTT 输出变成一个叫 `rtt` 的控制台，你和 agent 都能像串口一样读。agent 用 `probe_flash` 发固件（小文件直接放在调用里，大文件先经 HTTP 上传）。在网页上，把文件拖到终端上就能烧录，也能在网页上读内存。烧录、擦除、暂停、写寄存器和敲键一样，都要先拿到控制权。

其它探针走 [OpenOCD](https://openocd.org/)，同样需要你自己安装：ST-Link、CMSIS-DAP / DAPLink、ESP32-C3 和 -S3 内置的 JTAG（要用乐鑫的 OpenOCD），以及 OpenOCD 有脚本的其它探针。在设备的 **调试探针** 标签页里选 **OpenOCD**，填适配器和芯片的脚本，例如 `target/stm32f4x.cfg`。工具、按钮和 RTT 都和 J-Link 一样。这个驱动是新写的：在真实硬件上，它已经通过 CMSIS-DAP 探针跑过 RP2350，通过板载 ST-Link 跑过 STM32F401，通过 ESP32-S3 自带的 USB JTAG 跑过 ESP32-S3；其它探针和芯片目前只对着模拟的 OpenOCD 跑过。详见 [docs/zh-CN/openocd.md](docs/zh-CN/openocd.md)。

### 控制台自动登录

有些板子每次重启后都要在串口控制台上输入用户名和密码。在设备设置里勾上 **在这个控制台上自动登录**（Log in on this console automatically），写明控制台出现什么、就输入什么（例如 `login: $` → `root`，`Password: $` → 密码，或者只按回车）。提示一出现 benchhub 就回答，所以 agent 重启板子之后只需要等 shell 提示符，不用面对一个它一无所知的登录界面。密码只保存在工作台电脑上，agent 和同事都看不到。

### 用自己的调试器

想打断点、单步的时候，不用断开设备，把自己的 GDB 或 VS Code 连到 **GDB :3331** 按钮上的端口（`target remote localhost:3331`）。你接入期间 benchhub 让出探针，你离开后再接回去；这段时间 agent 会得到 `debugger_attached`。接入需要整块板子，且只在没有别人持有板子的任何一部分时才能拿到。别人持有某个控制台时要调试，先在网页上拿下整块板子：主人持有整块板子时，本机端口就以主人的身份接入。从别的电脑调试要走 benchhub 的 SSH 服务，所以网络上不会有没有认证的端口在监听。详见 [docs/zh-CN/debugging.md](docs/zh-CN/debugging.md)。

### 电源控制（USB 继电器）

板子死机了，或者网络不通了，就得拔一下电源。把一块便宜的 USB 继电器（串口型的 LCUS-1，或者 USB HID 继电器）串进板子的直流供电线，再在设备设置里勾上 **这块板的电源经过 USB 继电器**（This board's power goes through a USB relay）。终端上方会出现 **断电重启…**（Power cycle…）、**断电…**（Off…）和 **上电**（On）；agent 则多了 `power_cycle`，它还能等到 "Hit any key to stop autoboot" 并在服务端内部回应，所以 agent 自己就能进 bootloader。开关电源需要整块板子：每个控制台都得空闲或已经是你的。买什么、怎么接线见 [docs/zh-CN/power.md](docs/zh-CN/power.md)。

### 没有网络时给 bootloader 传文件

板子的网络不通了，bootloader 还能从串口收新镜像。点标题栏的 **发送文件…**（Send file…）或把文件拖到终端上，就会用 Kermit（对应 U-Boot 的 `loadb`）或 YMODEM（对应 `loady`）发过去；agent 用 `console_send_file`，脚本用 `benchhub send`。这很慢，57600 波特率下大约每秒 5 KB，而且文件只是载入板子的内存。详见 [docs/zh-CN/file-transfer.md](docs/zh-CN/file-transfer.md)。

### Linux 板子上的文件

跑 Linux、带 SSH 控制台的板子，可以通过这条 SSH 连接收发文件，走 shell 旁边的通道：不往 shell 里敲任何东西，它的输出里也看不到。在 SSH 控制台上，标题栏的按钮是 **复制文件…**（Copy file…，也可以把文件拖到终端上），终端菜单里有 **下载文件…**（Download a file…）；agent 用 `console_put_file` 和 `console_get_file`，脚本用 `benchhub put` 和 `benchhub get`。文件先写在目标旁边，核对过大小和 md5 以后再改名覆盖，所以复制失败时旧文件不受影响，正在运行的程序也能替换。详见 [docs/zh-CN/file-transfer.md](docs/zh-CN/file-transfer.md#linux-板子上的文件)。

### 没有调试探针的 ESP32 板

大多数 ESP32 板通过 USB 串口烧录。给板子的串口控制台配上烧录工具（设备设置里的 **通过此串口烧录**（Flashing over this port）；[esptool](https://github.com/espressif/esptool) 需要你自己安装），终端上方就会出现 **烧录…**（Flash…）。benchhub 关闭控制台、运行 esptool、重新打开控制台并复位芯片，所以启动日志从第一行起都在。烧录一旦开始就会跑完，即使期间有人接管了控制权。agent 用 `serial_flash`（要先在 **设置 → AI 工具** 里允许），用 `esptool` 以自己的参数运行 esptool 和 espefuse（读写 eFuse、加密写入）；脚本用 `benchhub flash`。已经在 ESP32-S3-DevKitM-1 上通过它的两个 USB 口试过。详见 [docs/zh-CN/esp32.md](docs/zh-CN/esp32.md)。

### 低功耗蓝牙

带低功耗蓝牙的设备，通常要拿手机来验证。benchhub 改用工作台电脑自带的蓝牙适配器，作为整个工作台的工具：agent 扫描后，按地址连接范围内的任何设备，读写特征值、接收通知（`ble_*` 工具），再和固件在控制台上打印的内容对照。不需要给每个设备单独设置。

因为这样也能碰到屋里所有的手机和门锁，要在 **设置 → AI 工具** 里勾上 **低功耗蓝牙**（Bluetooth LE），agent 才能用这些工具。蓝牙适配器只给本 hub 的主人和本 hub 自己的 agent 用，从其他 hub 来的谁都用不了。连接归建立它的人。**蓝牙**（Bluetooth）标签页列出当前的连接、每个连接属于谁，以及每一次扫描、写入和断开。你也可以在那里自己连接，或者断开 agent 的连接。

支持 Windows 10 及以上和 Linux；不支持配对。扫描已经在真实的 Windows 工作台上验证过；连接、读写目前只对着模拟设备跑过。详见 [docs/zh-CN/ble.md](docs/zh-CN/ble.md)。

### 网页终端和时间线

网页打包在可执行文件里，不用另外安装。顶部是一排标签页：**控制台**（Console，终端）、**设备**（每个设备一个页面：控制台、调试探针、电源继电器，以及它共享给了哪些 hub）、**添加设备**（电脑上找到的每个串口一张卡片，另有 SSH 控制台和空白设备）、**连接**、**设置**（Settings），benchhub 能在这台电脑上用蓝牙时还有 **蓝牙**。agent 用令牌登录网页时只看到 **控制台** 和 **蓝牙**。每个页面都有自己的地址，所以后退、前进和书签都管用。改动保存到 `benchhub.yaml`。带序列号的 USB 转串口按序列号找，所以它换成别的 `COM` 口或 `/dev/ttyUSB` 编号后，设备照样能用。在 **控制台** 标签页里，设备列表可以隐藏，也可以拖宽；点终端上方的设备名可以切换设备。鼠标移到列表里的某个设备上，它右侧会出现一个按钮，点一下就复制它的名字，和 agent 用的写法一样（别的 hub 的板子是 `hub/board`）。主人可以在设备的 **常规** 标签页里给板子写操作说明，agent 接管时会收到；有说明的板子，终端上方会多一个按钮，点开就能看。布局菜单可以同时显示一个设备的最多四个控制台（一个、左右两个或上下两个、三个、四个）：每个窗格有自己的控制台选择器，按键送到你点过的那个窗格；拖动窗格之间的分隔线可以让一个窗格大一些（双击分隔线恢复等分）；浏览器会为每个设备记住布局和大小。SSH 控制台的大小跟着它所在的窗格走，tmux、vi、top 会占满整个窗格；终端里也能显示 shell 提示符用的符号（Powerline、Nerd Fonts）。在终端里，Ctrl+Shift+C 复制，Ctrl+Shift+V 粘贴；和 Windows Terminal 一样，选中文字时 Ctrl+C 复制（没选中时照旧中断），Ctrl+V 粘贴。Ctrl+Shift+F 在输出里搜索。终端上方最右边的全屏按钮隐藏其他内容，只留控制台；移动鼠标会出现退出按钮。按 Esc 也会退出，所以要在终端里使用 Esc，请先按 F11，再点这个按钮。设备设置旁边的终端按钮打开一个菜单：把输出保存成文本文件、清屏、调字号，还可以打开「选中即复制」、「粘贴多行前先确认」（shell 会逐行执行）和「串口慢速粘贴」（给全速粘贴时会丢字符的 U-Boot 这类 bootloader 用）；这些设置保存在浏览器里。页面上有各个控制台、每个控制台由谁持有，以及一条时间线：每次写入、Break、exec、控制权变化都在上面，agent 的操作会高亮。**按键**（Keys）菜单可以发送会被浏览器或扩展拦走的按键（装了 Vimium 时的 Esc、Ctrl-C、Ctrl-W）以及串口 Break；浏览器把 Ctrl+W 留作关闭标签页，所以 Ctrl+Backspace 也会发送 Ctrl-W；终端失去键盘焦点时会出现提示。顶部栏的地球图标把页面在英文和中文之间切换（自动（Auto）跟随浏览器），服务端的错误信息也一起翻译；登录和初始设置对话框里也有同样的选择。

### 用自己的终端走 SSH

要用 PuTTY 或 `ssh`，先在 **设置 → 网络**（Settings → Network）里打开 SSH（默认关闭）。然后 `ssh -p 7322 <设备名>@<工作台电脑>` 就进入该设备的控制台，比如 `router-01@bench-pc`；写成 `<设备名>/<控制台名>` 可以选第一个以外的控制台。主人用密码、主人的令牌，或在 **设置 → 账户**（Settings → Account）里添加的公钥登录；agent 把自己的令牌当密码。网页的会话不能当 SSH 密码用。agent 只能在设备的 **共享**（Sharing）标签页允许的地方看和敲，控制权规则和网页一样：打字时只拿它的那个控制台，且只在它空闲时。<kbd>Ctrl</kbd>+<kbd>]</kbd> 弹出菜单：`t` 拿这个控制台，`w` 拿整块板子，`r` 交出你持有的全部，`b` 发 Break，`c` 连接，`d` 断开，`q` 退出。具体命令在 **连接** 标签页里。

### 命令行

同一个程序也是正在运行的 benchhub 的客户端，方便写脚本，也方便习惯待在终端里的人：

```sh
export BENCHHUB_URL=http://<工作台电脑>:7300   # 默认是 http://localhost:7300
benchhub login                        # 问主人的密码，只需一次

benchhub list                         # 设备列表，每个控制台谁在控制（-match router、-hub lab-b、-local、-connected）
benchhub connect router-01            # 打开它的端口
benchhub take router-01               # 拿整块板子
benchhub take router-01 shell         # 只拿控制台 "shell"
benchhub exec router-01 uname -a      # 执行一条命令，打印输出
benchhub read router-01               # 控制台最新的输出
benchhub attach router-01             # 在当前终端里打开控制台；Ctrl+] 再按 t 拿它、w 拿整块板子、r 交出、q 退出
benchhub send -command loadb router-01 uImage.bin   # 通过控制台把文件发给 bootloader
benchhub put -mode 755 router-01 build/app /usr/bin/app   # 通过 SSH 控制台把文件复制到 Linux 板子上
benchhub get router-01 /var/log/messages            # 再取一个回来，存到 ./messages
benchhub power router-01 cycle        # 断电再上电（需要 USB 继电器）
benchhub ble scan                     # 工作台附近正在广播的低功耗蓝牙设备
benchhub release router-01
```

`benchhub login [-url 地址]` 会问主人的密码（输入时不回显，也不保存密码），把拿到的会话只针对这个地址保存（`localhost` 和 `127.0.0.1` 算两个地址），放在你的用户配置目录下 `benchhub` 文件夹里的 `credentials.json` 中（例如 Linux 上的 `~/.config/benchhub/`，Windows 上的 `%AppData%\benchhub\`），在 Linux 和 macOS 上只有你自己能读（在 Windows 上由文件夹的权限决定）。`benchhub logout` 结束会话并忘掉它。命令用的凭据依次是 `-token`、`$BENCHHUB_TOKEN`（主人的令牌或某个 agent 的令牌，给脚本和 agent 用）、保存下来的登录；都没有时会提示 “run benchhub login (or set BENCHHUB_TOKEN)”。会话在 benchhub 重启后仍然有效，7 天不用才失效。

规则以服务端为准：agent 只能在设备允许的地方敲键，`exec` 要先有它那个控制台的控制权。退出码告诉脚本失败的原因：被拒绝是 `3`（别人持有这个控制台、你只能查看、控制台正忙），命令没有按时返回是 `124`，这时已经打印出来的内容照样写到标准输出。`-json` 输出服务端的应答，`-console 名字` 选第一个以外的控制台。

### 多个 hub 组网

板子分散在好几台电脑上、每台各跑一个 benchhub 时，可以把这些 hub 连起来。在其中一个 hub 上打开 **设置 → 组网 → 添加 hub**（Settings → Mesh → Add a hub），在 **附近的 hub**（Nearby hubs）里选中另一个 hub，或粘贴它的 ID（在它自己的 **设置 → 组网** 里能看到，`benchhub mesh` 也会打印）。添加之前，先把显示的完整 ID 和对方 hub 的 **设置 → 组网** 里的 ID 核对一遍：同一网络里谁都可以用任意名字广播一个 hub。对方 hub 会显示一条请求：在那边也核对 ID，点 **添加**（Add），几秒内连接就建好了。不需要在任何地方复制密钥（命令行用 `benchhub link add <ID>`）。之后，连上的 hub 共享给你的板子会以 `hub/board` 的形式出现在网页、`benchhub list` 和 `list_targets` 里，比如 `lab-b/imx`；连到其中任何一个 hub 的 agent 都能用它们，那个 hub 的主人也一样。连接可以串起来：隔着两个 hub 的板子也能用。

板子插在哪个 hub 上，就由哪个 hub 说了算：谁能看、能做什么，谁持有控制权，会话日志也记在那里。连上之后，对方 hub 看不到你的任何板子，要等板子的主人共享出去。设备的 **共享**（Sharing）标签页列出现在连得上的 hub，可以给每个 hub 一个级别（none、view、operate 或 manage），也可以让它跟 **其他所有 hub**（All other hubs）一样（默认 none）。对方 hub 的主人得到这个级别，它的 agent 也一样，但最高只到 operate。共享认的是 hub 的 ID：旁边的名字只是标签，对方改名后会自动更新；现在连不上的 hub 仍然列着，显示上次看到时的名字。主人自己的权限，包括设置，永远不会跨过连接。hub 靠密钥对应的 ID 互相识别，连接经过加密和认证，没有对方主人添加，谁也连不上你的 hub；只在局域网或 VPN 里使用。同一局域网里的 hub 通过 UDP 广播（端口 7300）宣告自己，**设置 → 组网** 里的 **让局域网中的其他 hub 看到本 hub**（Show this hub to other hubs on the local network）可以关掉它。蓝牙、GDB、SSH 登录和管理功能都只在各自的 hub 上用。详见 [docs/zh-CN/mesh.md](docs/zh-CN/mesh.md)。

### 在线更新

主人点右上角自己的名字（**已登录：…**（Signed in as …），鼠标停在上面能看到版本号），会打开 **设置 → 关于与更新**（Settings → About & updates），再点 **检查更新**（Check for updates）。用令牌登录网页的 agent 点它只会弹出一个显示版本号的小窗口。GitHub 上有新版本时，**更新到 …**（Update to …）会下载适合这台电脑的包，用发布里的校验和核对，替换程序后重启 benchhub。之前连着的设备会重新连上，打开着的页面也会自己刷新。benchhub 每天还会查一次，有新版本时在版本号旁边显示一个点，但从不自己安装。只有主人能更新；没有外网的工作台可以在 **设置 → 常规**（Settings → General）里关掉每天的检查。正在烧录芯片时不能更新，正在安装更新时也不能烧录。不需要自己搭服务器，新版本直接从 GitHub 下载。

### 会话日志

收到的内容、发出的内容（记下是谁发的）、每次控制权变化，都写进 `logs/<target>/<date>.jsonl`。benchhub 自己的消息在 `logs/benchhub.log`，包括它为什么停止，万一崩溃还有调用栈。

## 安全

串口控制台通常就是 root shell，benchhub 按这个级别保护它：

- **所有请求都要先登录，不管从哪台机器来，工作台电脑也一样。** 网页、REST、MCP、命令行和 SSH 都知道是谁在访问，没有凭据的请求得到 `401`。工作台电脑上的浏览器没有任何特权。
- **主人的第一个密码用设置码来设**，不用改配置文件，见[快速开始](#快速开始)。只有主人还没有密码时才需要设置码：全新安装，或者转换过来的旧配置里没有设了密码的管理员（见下文）。设置码用恒定时间比较，输错一次按一次登录失败计算（见下文），主人有了密码以后再设置会被拒绝。停掉 benchhub 后用 `benchhub password` 也能做同一件事。
- **每个 hub 有一个主人和任意多个有名字的 agent**，别人都登录不了。别人要用你的板子，就从他自己的 hub 来（见 [hub 组网](#多个-hub-组网)）。
  - 主人在 `http://<工作台电脑>:7300/` 用密码登录，也可以用主人的令牌登录。网页会话从最后一次使用起 7 天有效，重启后仍然有效：`benchhub.yaml` 旁边的 `sessions.json` 只保存会话密钥的哈希，别人拿到这个文件也登录不了。改密码会让其他所有网页会话失效。**设置 → 账户**（Settings → Account）里是主人的名字（没设时用 hub 的名字）、密码、令牌和 SSH 公钥；停掉 benchhub 后，`benchhub password` 设密码，`benchhub token` 换新令牌。主人对本 hub 的每块板子都能做任何事，也只有主人能进 **设置**。
  - agent 在 **设置 → AI 工具** 里添加，或者停掉 benchhub 后用 `benchhub agent add 名字` 添加，每个 agent 有自己的名字和令牌。agent 用自己的令牌访问 MCP、REST、命令行和 SSH，所以工作台分得清是哪个 agent，时间线和会话日志里也看得出来。令牌泄露了，点 **新令牌**（New token）换掉：旧的立刻失效，用它打开的终端或 SSH 会话也随之结束。**移除**（Remove）同样会结束这个 agent 的连接。**改名**（Rename）不换令牌，agent 持有的控制权也保留。
- **每块板子自己规定 agent 和其他 hub 能做什么**（设备的 **共享** 标签页）。**本 hub 的 AI 代理可以**（This hub's AI agents may）取 `none`、`view` 或 `operate`（没设时是 `operate`）。共享给的每个 hub 有自己的级别，**其他所有 hub** 管其余的 hub（没设时是 `none`）：那个 hub 的主人得到这个级别，它的 agent 也一样，但最高只到 `operate`。本 hub 的主人始终有 `manage`。各级别如下：

  | 级别 | 可以 |
  |---|---|
  | `none` | 完全看不到这块板子 |
  | `view` | 读它的控制台、状态和日志 |
  | `operate` | 另外：拿空闲的控制权、敲键、使用它的调试探针和电源开关（这些需要整块板子） |
  | `manage` | 另外：从任何持有者手里拿走控制权 |

  看不到某块板子的人或 agent 会被告知它不存在；能看到却不能做某件事，会得到 `forbidden`。蓝牙属于这台电脑，不属于某块板子：主人可以用；在 **设置 → AI 工具** 里勾上 **低功耗蓝牙** 后，本 hub 的 agent 也可以用；从其他 hub 来的谁都不能用。
- 密码登录失败后，下一次尝试要等：从 250 毫秒起每次翻倍，最多 5 秒。等待既按尝试来自的地址计算，也按主人的密码计算，不管从哪个地址来。同时发来的尝试排队轮流进行，所以没法快速猜密码。失败多到下一次机会要等 30 秒以上时，登录会被立即拒绝，提示 “too many failed logins”（HTTP 429），benchhub 还会在日志里记一条警告，写明地址，你就能看出有人在猜密码。
- **本机的 GDB 端口是唯一的例外。** GDB 没法登录，所以带调试探针的设备连上后在 `127.0.0.1` 上打开的端口（**GDB :3331**，见 [docs/zh-CN/debugging.md](docs/zh-CN/debugging.md)）会把本机上任何账户运行的任何程序都当作坐在工作台前的人（`local`）：没有人持有这块板子的任何一部分时，它可以把调试器接到探针上；主人持有整块板子时，以主人的名义接入。agent、其他 hub 来的人或只持有某个控制台的人持有板子的任何一部分时，接入会被拒绝。其它机器连不到它，要走会登录的 SSH。想关掉，把设备的 **供人使用的 GDB 端口**（GDB port for people）设为 `-1`。在多人共用的服务器上，用一个专门的账户运行 benchhub：`benchhub.yaml` 旁边的文件和你的用户配置目录里的文件，能读你文件的人都读得到。详见 [docs/zh-CN/linux-service.md](docs/zh-CN/linux-service.md)。
- **从有多个用户的版本升级。** benchhub 第一次加载 `benchhub.yaml` 时会把它转换一次，每处改动在日志里记一条警告：第一个是人的管理员成为主人，密码、令牌和 SSH 公钥不变；agent 保留原来的令牌；其他人和所有授权都删掉；板子对其他 hub 用户的级别变成它对 **其他所有 hub** 的级别。本 hub 的 agent 在一块板子上能做什么，取之前任何一个 agent 在那里能做的最多的事，最高到 operate：没有 `access` 段的板子是 view，没有哪个 agent 看得到的板子是 none。`ble` 工具组现在让每个 agent 都能用蓝牙适配器，而之前每个用户有自己的设置。原来没有这样的管理员时，网页会显示设置对话框；只有令牌、没有密码的管理员，令牌留作主人的令牌，设置以后也不变。连在一起的 hub 要一起升级，然后在各设备的 **共享** 标签页里重新共享板子。比登录功能还早的配置文件（带 `tokens:` 或 `ssh_authorized_keys:`）会被拒绝加载，并提示要改什么，见 [docs/zh-CN/linux-service.md](docs/zh-CN/linux-service.md)。
- **没设密钥文件的 SSH 控制台，也会像 `ssh` 一样试工作台电脑自己的密钥**：benchhub 能连上的 SSH agent 里的密钥，以及运行它的用户的 `~/.ssh/id_ed25519`、`id_ecdsa`、`id_rsa`，需要口令的密钥不会用。所以所有者能在任何信任这些密钥的主机上开控制台，被连接的板子也会看到这些密钥的公钥。给控制台设一个密钥文件，就只用那一个密钥。
- benchhub 走的是明文 HTTP，在局域网里输入的密码可能被旁人看到。要共享给别人用的工作台，让 benchhub 只监听 `127.0.0.1` 并用 SSH 隧道访问，或者在前面放一个带 TLS 的反向代理，见 [docs/zh-CN/linux-service.md](docs/zh-CN/linux-service.md)。
- benchhub 默认监听局域网（`0.0.0.0:7300`），这样其它机器上的 agent 才连得上。只想这一次本机用，加参数 `-listen 127.0.0.1:7300`。**设置 → 网络** 里可以改监听地址（所有网络、仅本机，或本机的某一个地址；本机浏览器始终可以从 `127.0.0.1` 访问）、网页端口，以及 SSH 服务（端口 7322）的开关，改动立即生效。SSH 默认关闭，要用时再打开。
- **不要暴露到公网。**
- 人连续 10 分钟没有敲键，他在这块板子上持有的全部会自动交出来，agent 不会被一直挡在外面；agent 连续 10 分钟没有操作，也会自动交出来。两个时间都可以在 **设置 → 常规** 里改，从 1 分钟到 1 小时，也可以设成从不。

## 在 Linux 上作为服务运行

benchhub 可以跑在没有屏幕的 Linux 机器上，随开机启动，再从另一台电脑的浏览器里管理：先用 `benchhub password` 设主人的密码（或者用 benchhub 打印的设置码），装一个 systemd 用户服务，然后打开 `http://<服务器>:7300/` 登录。服务文件、串口权限、lingering，以及怎样在局域网里保护密码，都在 [docs/zh-CN/linux-service.md](docs/zh-CN/linux-service.md)。

## 路线图

- **已完成**：串口和 SSH 控制台，按 USB 序列号认串口，串口控制台自动登录，命令行客户端，Windows 托盘图标，给自己的终端用的 SSH 服务，USB 继电器电源控制，给 bootloader 传文件（Kermit、YMODEM），通过 SSH 与 Linux 板子互传文件，给人用的 GDB 接入，通过 OpenOCD 支持其它探针（新），用 esptool 通过串口烧录 ESP32，用电脑自带的蓝牙适配器访问范围内任何低功耗蓝牙设备（实验性），SEGGER J-Link（烧录、擦除、复位、暂停、读写内存和寄存器、RTT 控制台），按控制台的控制权和交接，网页终端，MCP 和 REST，每个 hub 一个主人加若干有名字的 agent、每块板子各自的级别，多个 hub 组网（以 `hub/board` 使用其它 hub 的板子），systemd 服务部署。
- **P3**：OpenOCD 在真实硬件上验证更多探针和芯片。esptool 烧录在更多板子上验证。低功耗蓝牙连接在真实硬件上验证。

## 许可证

[MIT](LICENSE)。网页里打包了 [xterm.js](https://github.com/xtermjs/xterm.js) 和 [Nerd Fonts](https://github.com/ryanoasis/nerd-fonts) 的符号字体（都是 MIT），许可证在 `internal/webui/static/vendor/`。程序里编译进了一些第三方 Go 模块，许可证有 MIT、BSD、ISC、Apache-2.0 和 MPL-2.0（[yamux](https://github.com/hashicorp/yamux)，未作修改）；[THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md) 列出了每一个以及 Go 标准库的许可证全文。
