<p align="center">
  <img src="internal/webui/static/favicon.svg" width="72" alt="benchhub">
</p>

<h1 align="center">embedded-benchhub</h1>

<h3 align="center">工作台上的硬件，你和 AI agent 共用。</h3>

<p align="center">
  <b>串口和 SSH 控制台、调试器、烧录、电源开关、低功耗蓝牙：你在浏览器里，agent 走 MCP，每个控制台同一时刻只有一方在操作。</b>
</p>

<p align="center">
  <a href="https://github.com/lyx10101010/embedded-benchhub/releases/latest"><img src="https://img.shields.io/github/v/release/lyx10101010/embedded-benchhub" alt="最新版本"></a>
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
- 控制权按控制台分别持有，所以 agent 可以在板子的 Linux shell 里干活，你同时在串口控制台上盯着 U-Boot。只有电源、烧录和调试器需要整块板子。你随时可以收回一个控制台，agent 正在等的调用立即停止。

如果 agent 本来就跑在插串口的那台机器上，你也不需要在旁边看，那用本地的串口 MCP 就够了。

## 快速开始

1. 在插着串口线的那台电脑上，从 [Releases](https://github.com/lyx10101010/embedded-benchhub/releases/latest) 下载对应的包：Windows、Linux 或 macOS，x86-64 或 ARM64。解压到一个单独的文件夹，benchhub 的设置和日志都放在程序旁边。也可以自己编译（需要 Go 1.25 或更新）：

   ```sh
   git clone https://github.com/lyx10101010/embedded-benchhub.git
   cd embedded-benchhub
   make windows      # dist/benchhub-windows-amd64.exe（或 make build、make linux）
   ```

2. 运行它。Windows 上双击 `benchhub.exe`，Linux、macOS 上直接运行 `benchhub`。第一次启动会在程序旁边生成 `benchhub.yaml`，并自动打开浏览器，网页会请你创建第一个管理员（见第 3 步）。以后再启动时，只有页面还没打开才会去打开：之前留着的标签页会继续工作，更新版本后会自己重新加载。Windows 会弹出防火墙提示，允许专用网络即可；之后 benchhub 收在通知区域的图标后面，菜单里的 **Quit benchhub** 用来停止它。
3. 在网页里先创建第一个管理员：起一个名字，设一个密码。网页打开时一次性的**设置码**已经填好，不用你输入。然后打开 **Add device** 标签页，点你的串口那张卡片，设好波特率，点 **Add device**，再点 **Connect**，控制台就出来了。一个设备可以有多个控制台：在 **Devices** 下打开这个设备自己的页面（终端上方的铅笔图标也能打开），进 **Consoles** 标签页，点 **+ SSH**，就能在串口之外再加一个走网络的 shell（填地址、用户，以及密码或密钥文件，板子不要密码的话两个都可以不填）；点 **+ Serial** 可以再加一个串口。它们是同一个设备，控制权按控制台分别持有，每个控制台一个标签页，也可以同时并排显示最多四个。板子接了 SEGGER J-Link 的，打开该设备页面的 **Debug probe** 标签页，勾上 **This board has a debug probe**，填芯片名，比如 `nRF54L10_M33`（先装好 [J-Link 软件](https://www.segger.com/downloads/jlink/)）。

   benchhub 不会自己打开任何端口：设备默认是断开的，点 **Connect** / **Disconnect** 打开或关闭这个设备的全部端口（串口或 SSH 控制台、J-Link）。所以你可以给共用同一个 COM 口或 J-Link 的不同板子各建一个设备配置，用哪个连哪个；端口被占用时 benchhub 会问你要不要切换过去。
4. 打开 **Connect** 标签页，选一个 agent（或新建一个，并勾选它可以操作的板子），复制 `claude mcp add …` 命令，到 agent 所在的机器上运行。同事则在 **Users** 标签页里给他添加一个用户：他打开 `http://<工作台电脑>:7300/`，用用户名和密码登录。

benchhub 里的一切都要先登录，工作台电脑上的网页也不例外：不用改 YAML，也不用粘贴令牌，但要登录。只要还没有能登录网页的管理员，benchhub 每次启动都会生成一个设置码：打印在终端里（“Setup: open … and enter the setup code ABCD-EFGH-JKMN …”；`logs/benchhub.log` 里只指向那个文件），写在 `benchhub.yaml` 旁边的 `setup-code.txt` 里（在 Linux 和 macOS 上只有你自己能读，在 Windows 上由文件夹的权限决定；设置完成后删除），放在启动器打开的网址的 `#` 后面（`#` 后面的部分不会发到服务器，也不会进日志），在 Windows 上还可以在托盘菜单的 **Show setup code** 里找到。想在另一台电脑上创建管理员，就在那台电脑上打开 `http://<工作台电脑>:7300/`，把设置码输进去。要在没有浏览器的 Linux 机器上运行 benchhub，见[在 Linux 上作为服务运行](#在-linux-上作为服务运行)。

手边没有硬件？在 Linux 或 macOS 上运行 `go run ./cmd/fakedev`。它会在伪终端上模拟一块板子：先是 bootloader 倒计时，然后进 shell，并打印出伪终端的路径。添加设备时把这个路径填作串口，再点连接即可。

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
- **人优先的、按控制台的控制权。** 板子的每个控制台有三种状态：空闲、人在用、agent 在用。agent 要先申请它要用的，只有空闲时才能拿到，所以 agent 可以在 shell 里干活，同时有人在串口控制台上敲键。电源、调试器、串口烧录、连接和断开需要整块板子：每个控制台加上板子自己的操作。对某个控制台有 `manage` 权限的人（比如管理员）随时可以拿走它。
- **设备 → 资源 → 驱动。** 一块板子下面挂若干资源：现在有控制台（串口、走 SSH 的 shell、固件的 J-Link RTT 通道）、调试器（SEGGER J-Link）、电源开关（USB 继电器）。控制权按控制台分别持有，整块板子就是每个控制台加上板子自己的操作（电源、调试器、烧录、连接）。bench 电脑的蓝牙属于整个 bench，不属于某块板子：谁建立连接，连接就归谁。

详见 [docs/design.md](docs/design.md)。

## 能做什么

### 控制权交接

| 你的操作 | 结果 |
|---|---|
| 在没人持有的控制台里打字 | 自动拿到这个控制台的控制权，和普通终端一样；板子的其它控制台不受影响 |
| 点 **Hand to AI** | 交出你在这块板子上持有的全部，agent 可以申请 |
| 在 agent 持有的控制台里打字 | 不发送，顶部出现 **Take control** 按钮 |
| 点 **Take control**（横幅里的，或顶部栏里的，顶部栏作用于你点过的那个窗格） | 拿到那个控制台，前提是你对它有 `manage` 权限（管理员都有）。agent 正在等的 `exec`、`expect_send` 立即以 `revoked` 失败，agent 的其它控制台不受影响。只有 `operate` 权限时要等对方释放 |
| 打开顶部栏的 **▾** 菜单，点 **Take the whole board** | 拿到每个控制台和板子自己的操作，前提是你对它们都有 `manage` 权限 |
| 打开 **▾** 菜单，点 **Release everything** | 交出你在这块板子上持有的全部 |
| 点电源、调试器或烧录按钮 | 每个控制台都空闲或已经是你的时，它会替你拿下整块板子。别人持有某个控制台时，按钮变灰，提示文字说明谁持有哪个；你对这块板子有 `manage` 权限时，旁边会出现 **Take the whole board**，点了要先确认 |

每个窗格的标题栏显示它的控制台由谁持有（**Free**、**You**，或持有者的名字，agent 显示为 **AI: 名字**）；设备列表显示 **Free**、持有者的名字，或者几个人或 agent 分别持有不同控制台时的 **Shared**。

### 给 agent 的工具

| 工具 | 用途 |
|---|---|
| `console_read` | 读最新输出，或者读某个偏移之后的输出。已去掉转义序列 |
| `console_exec` | 执行一行命令，返回去掉回显和提示符的输出 |
| `console_expect` | 等输出里出现某个正则 |
| `console_expect_send` | 等到匹配就**在服务端**立即回复，赶得上只有 2 秒的 "Hit any key to stop autoboot" |
| `console_write` | 发原始按键：`\r`、`\x03`（Ctrl-C）…… |
| `console_break`、`console_set_lines`、`console_config` | Break、DTR/RTS、波特率 |
| `console_send_file` | 通过串口把文件发给 bootloader：Kermit（U-Boot 的 `loadb`）或 YMODEM（`loady`） |
| `acquire_control`、`release_control`、`list_targets`、`get_log` | 控制权和查看状态。`acquire_control` 带 `consoles: ["shell"]` 只拿那个控制台，不带 `consoles` 就是整块板子；`connect`、`disconnect`、电源、调试器和 `serial_flash` 需要整块板子。`list_targets` 显示每个控制台由谁持有 |
| `connect`、`disconnect` | 打开或关闭板子的端口（默认断开）；`take_over` 把共用的端口从另一块板子切过来 |
| `probe_flash`、`probe_erase` | 烧录 `.hex`、`.elf`、`.bin`、`.srec`，烧完复位运行；整片擦除。默认关闭，在 **Settings → AI tools** 里打开 |
| `serial_flash` | 通过串口控制台用 esptool 烧录芯片（ESP32），烧完复位。默认关闭，在 **Settings → AI tools** 里打开 |
| `probe_reset`、`probe_halt`、`probe_go`、`probe_status` | 复位、暂停、继续、看状态 |
| `probe_read_memory`、`probe_write_memory`、`probe_registers`、`probe_write_register` | 读写内存和寄存器。读内存时 benchhub 不会让 CPU 停下 |
| `probe_monitor`、`probe_log` | 执行 J-Link 的 monitor 命令；出错时看 J-Link GDB Server 和烧录工具的输出 |
| `power_cycle`、`power_off`、`power_on`、`power_status` | 通过 USB 继电器开关板子的电源。`power_cycle` 还能顺手抓住 bootloader 的倒计时 |
| `ble_scan`、`ble_connect`、`ble_disconnect`、`ble_connections`、`ble_read`、`ble_write`、`ble_subscribe`、`ble_notifications` | 像用手机那样使用 bench 电脑的蓝牙，可以连附近任何设备：看它有没有在广播，连接，读写特征值，接收通知 |

完整说明见 [docs/mcp-tools.md](docs/mcp-tools.md)。每个工具都有对应的 REST 接口。

agent 只会看到用得上的工具：有设备带调试器或电源开关时，对应的工具才出现；**Settings → AI tools** 里还可以按组关掉，因为每个工具都要占 agent 的上下文。烧录、擦除和蓝牙默认不给 agent，要在那里打开。

### 调试器（J-Link，或 OpenOCD）

benchhub 调用你自己安装的 SEGGER J-Link 软件：为调试器常驻一个 J-Link GDB Server，烧录和擦除走 J-Link Commander。Nordic 的 nRF 芯片，装了 Nordic 的 [nrfutil](https://www.nordicsemi.com/Products/Development-tools/nRF-Util) 就用它来烧，老一些、自己烧不了 nRF54L 的 J-Link 也能用。固件的 RTT 输出变成一个叫 `rtt` 的控制台，人和 agent 都能像串口一样读写。agent 用 `probe_flash` 发固件（小文件直接放在调用里，大文件先经 HTTP 上传）；网页上也能直接烧，把文件拖到终端上就行，也能在网页上读内存。烧录、擦除、暂停、写寄存器和敲键一样，都要先拿到控制权。

其它调试器走 [OpenOCD](https://openocd.org/)（同样需要你自己安装）：ST-Link、CMSIS-DAP / DAPLink、ESP32-C3 和 -S3 内置的 JTAG（要用乐鑫的 OpenOCD），以及 OpenOCD 有脚本的其它调试器。在设备的 **Debug probe** 标签页里选 **OpenOCD**，填适配器和芯片的脚本，例如 `target/stm32f4x.cfg`。工具、按钮和 RTT 都和 J-Link 一样。这个驱动是新写的，目前只对着模拟的 OpenOCD 跑过；详见 [docs/openocd.md](docs/openocd.md)。

### 串口自动登录

有些板子每次重启后都要在串口上输入用户名和密码。在设备设置里勾上 **Log in on this console automatically**，填好"串口出现什么文字、就输入什么"（例如 `login: $` → `root`，`Password: $` → 密码，或者只按回车）。提示一出现 benchhub 就自动回答，agent 重启板子之后只需要等 shell 提示符，不用面对一个它不知道密码的登录界面。密码只保存在 bench 电脑上，agent 和同事都看不到。

### 用自己的调试器

想打断点、单步的时候，不用断开设备，直接把自己的 GDB 或 VS Code 连到 **GDB** 按钮上的端口（`target remote localhost:3331`）。你接入期间 benchhub 让出调试器，你断开后它再接回去；这段时间 agent 的调试器工具会得到 `debugger_attached`。接入需要整块板子，且只在没有别人持有板子的任何一部分时才拿得到。别人持有某个控制台时要调试，先在网页上拿下整块板子：本 hub 的某个人持有整块板子时，本机端口就以这个人的身份接入。从别的电脑调试要走 benchhub 的 SSH 服务，所以网络上不会多出一个没有认证的端口。详见 [docs/debugging.md](docs/debugging.md)。

### 电源控制（USB 继电器）

板子死机了，或者网络不通了，就得拔一下电源。把一块便宜的 USB 继电器（串口型的 LCUS-1，或者免驱的 USB HID 继电器）串进板子的直流供电线，再在设备设置里勾上 **This board's power goes through a USB relay**。终端上方会出现 **Power cycle**、**Off**、**On**；agent 则多了 `power_cycle`，它还能等到 "Hit any key to stop autoboot" 并在服务端内部立刻回应，所以 agent 自己就能进 bootloader。开关电源需要整块板子：每个控制台都得空闲或已经是你的。买什么、怎么接线见 [docs/power.md](docs/power.md)。

### 没有网络时给 bootloader 传文件

板子的网络不通了，bootloader 还能从串口收新固件。点顶栏的 **Send file…**（或把文件拖到终端上），就会用 Kermit（对应 U-Boot 的 `loadb`）或 YMODEM（对应 `loady`）发过去；agent 用 `console_send_file`，脚本用 `benchhub send`。串口很慢，57600 波特率下大约每秒 5 KB，而且文件只是载入板子的内存，不会写 flash。详见 [docs/file-transfer.md](docs/file-transfer.md)。

### 没有调试器的 ESP32 板

大多数 ESP32 板是通过 USB 串口烧录的。给板子的串口控制台配上烧录工具（设备设置里的 **Flashing over this port**；[esptool](https://github.com/espressif/esptool) 需要你自己安装），终端上方就会出现 **Flash…**：benchhub 关闭控制台、运行 esptool、重新打开控制台并复位芯片，所以启动日志从第一行起都在。agent 用 `serial_flash`（要先在 **Settings → AI tools** 里允许），脚本用 `benchhub flash`。还没有在真实硬件上验证。详见 [docs/esp32.md](docs/esp32.md)。

### 低功耗蓝牙

带低功耗蓝牙（BLE）的设备，通常要拿手机来验证。benchhub 改用 bench 电脑自带的蓝牙，作为整个 bench 的工具：agent 扫描后，按地址连接范围内的任何设备，读写特征值、接收通知（`ble_*` 工具），再和固件在控制台上打印的内容对照。不需要给每个设备单独设置。

因为这样也能碰到屋里所有的手机和门锁，要在 **Settings → AI tools** 里勾上 **Bluetooth LE**，agent 才能用这些工具。每个用户还要有蓝牙权限（在 **Users** 标签页里设置，默认关闭，管理员始终有）。连接归建立它的人或 agent。**Bluetooth** 标签页列出当前的连接、每个连接属于谁，以及每一次扫描、写入和断开。你也可以在那里自己连接，或者断开 agent 的连接。

支持 Windows 10 及以上和 Linux；不支持配对。扫描已经在真实的 Windows bench 上验证过；连接、读写目前只对着模拟设备跑过。详见 [docs/ble.md](docs/ble.md)。

### 网页终端和时间线

网页打包在可执行文件里，不用另外安装。顶部是一排标签页：**Console**（终端）、**Devices**（每个设备一个页面：控制台、调试器、电源继电器，以及谁可以使用它）、**Add device**（电脑上找到的每个串口一张卡片，另有 SSH 控制台和空设备）、**Users**、**Connect**、**Settings**，电脑上有你可以使用的蓝牙适配器时还有 **Bluetooth**。不是管理员的人只看到 **Console**（允许时还有 **Bluetooth**）。每个页面都有自己的地址，所以后退、前进和书签都管用。改动保存到 `benchhub.yaml`。USB 转串口带序列号的，benchhub 按序列号找它，所以它换成别的 `COM` 口或 `/dev/ttyUSB` 编号后，设备照样能连上。在 **Console** 标签页里，左侧的设备列表可以隐藏，也可以拖动边缘调整宽度；点终端上方的设备名可以切换设备。布局菜单可以同时显示一个设备的最多四个控制台（一个、左右两个或上下两个、三个、四个）：每个窗格有自己的控制台选择器，按键送到你点过的那个窗格，浏览器会为每个设备记住布局。页面上有控制台、每个控制台由谁持有，以及一条时间线：每次写入、Break、exec、控制权变化都在上面，agent 的操作会高亮。工具栏上的 **Keys** 菜单可以发送会被浏览器或扩展拦走的按键（装了 Vimium 时的 Esc、Ctrl-C、Ctrl-W）以及串口 Break；浏览器把 Ctrl+W 留作关闭标签页，所以在终端里按 Ctrl+Backspace 也会发送 Ctrl-W；终端一旦失去键盘焦点，页面上会出现提示。顶部栏的地球图标可以把页面切换成英文或中文（Auto 跟随浏览器）；登录和初始设置对话框里也有同样的选择。

### 用自己的终端走 SSH

习惯用 PuTTY 或 `ssh`？先在 **Settings → Network** 里打开 SSH（默认关闭），然后执行 `ssh -p 7322 <用户名>+<设备名>@<工作台电脑>`，比如 `alice+router-01`，就直接进入该设备的控制台。密码是该用户自己的密码或个人令牌；填在 **Users** 标签页里该用户名下的公钥可以免密码登录。密码是个人令牌时，也可以只写 `<设备名>@<工作台电脑>`，因为令牌本身就说明了是谁。网页的会话令牌不能当 SSH 密码用。用户能看、能敲的范围由设备的访问权限决定，控制权规则和网页一样：打字时只拿它的那个控制台，且要它空闲。<kbd>Ctrl</kbd>+<kbd>]</kbd> 弹出菜单：`t` 拿这个控制台，`w` 拿整块板子，`r` 交出你持有的全部（交给 AI），`b` 发 Break，`c` 连接，`d` 断开，`q` 退出。具体命令在 **Connect** 标签页里。

### 命令行

同一个程序也是客户端，可以连到正在运行的 benchhub，方便写脚本，也方便习惯待在终端里的人：

```sh
export BENCHHUB_URL=http://<工作台电脑>:7300   # 默认是 http://localhost:7300
benchhub login                        # 问你用户名和密码，只需一次

benchhub list                         # 设备列表，每个控制台谁在控制
benchhub connect router-01            # 打开它的端口
benchhub take router-01               # 拿整块板子
benchhub take router-01 shell         # 只拿控制台 "shell"
benchhub exec router-01 uname -a      # 执行一条命令，打印输出
benchhub read router-01               # 控制台最新的输出
benchhub attach router-01             # 在当前终端里打开控制台；Ctrl+] 再按 t 拿它、w 拿整块板子、r 交出、q 退出
benchhub send -command loadb router-01 uImage.bin   # 通过串口把文件发给 bootloader
benchhub power router-01 cycle        # 断电再上电（需要 USB 继电器）
benchhub ble scan                     # bench 附近正在广播的低功耗蓝牙设备
benchhub release router-01
```

`benchhub login [-url 地址] [-name 用户名]` 会问你的用户名和密码（输入时不回显，也不保存密码），把拿到的会话只针对这个地址（`localhost` 和 `127.0.0.1` 算两个地址）保存在你的用户配置目录下 `benchhub` 文件夹里的 `credentials.json` 中（例如 Linux 上的 `~/.config/benchhub/`，Windows 上的 `%AppData%\benchhub\`），在 Linux 和 macOS 上只有你自己能读（在 Windows 上由文件夹的权限决定）。`benchhub logout` 结束会话并忘掉它。命令用的凭据依次是 `-token`、`$BENCHHUB_TOKEN`（个人令牌，给脚本和 agent 用）、保存下来的登录；都没有时会提示 “run benchhub login (or set BENCHHUB_TOKEN)”。会话在 benchhub 重启后仍然有效，7 天不用才失效。

规则以服务端为准：只能在你的权限允许的地方敲键，`exec` 要先有它那个控制台的控制权。退出码告诉脚本失败的原因：被拒绝是 `3`（别人持有这个控制台、你只有查看权限、控制台正忙），命令没有按时返回是 `124`，此时已经打印出来的内容照样写到标准输出。`-json` 输出服务端的原始应答，`-console 名字` 选第一个以外的控制台。

### 多个 hub 组网

板子分散在好几台电脑上、每台各跑一个 benchhub 时，可以把这些 hub 连起来。在其中一个 hub 上打开 **Settings → Mesh → Add a hub**，在 **Nearby hubs** 里选中另一个 hub，或粘贴它的 ID（在它自己的 **Settings → Mesh** 里能看到，`benchhub mesh` 也会打印）。添加之前，先把对话框里显示的完整 ID 和对方 hub 的 **Settings → Mesh** 里的 ID 核对一遍：同一网络里谁都可以用任意名字广播一个 hub。对方 hub 会显示一条请求：在那边也核对 ID 后点 **Add**，几秒内连接就建好了。不需要在任何地方复制密钥（命令行用 `benchhub link add <ID>`）。之后，所有连上的 hub 的板子都会以 `hub/board` 的形式出现在网页、`benchhub list` 和 `list_targets` 里，比如 `lab-b/imx`；连到任何一个 hub 的 agent 都能用它们，登录到这个 hub 的人也一样。连接可以串起来：隔着两个 hub 的板子也能用。

板子插在哪个 hub 上，就由哪个 hub 说了算：谁能看、能做什么，谁持有控制权，会话日志也记在那里。连上之后，谁的板子都不会自动露出来，要等板子的主人放开：设备的 **Access** 标签页里设置 **Users of other hubs** 的级别（默认 none）；授权要写明用户属于哪个 hub：`yancy` 是本 hub 的 yancy，`yancy@lab-b` 是 lab-b 的 yancy，两个 hub 上的同名用户是两个不同的用户。Access 标签页会列出所有已连接 hub 的用户供选择；用户或 hub 改名后，授权会跟着改过去。管理员权限永远不会跨过连接，每条连接还可以限定对方 hub 能代表哪些用户（默认是所有用户）。hub 靠密钥对应的 ID 互相识别，连接经过加密和认证，没有对方管理员点头，谁也连不上你的 hub；只在局域网或 VPN 里使用。同一局域网里的 hub 会通过 UDP 广播（端口 7300）互相发现，可以在 **Settings → Mesh** 里关掉。蓝牙、GDB、SSH 登录和管理功能都只在各自的 hub 上用。详见 [docs/mesh.md](docs/mesh.md)。

### 在线更新

管理员点右上角自己的名字（**Signed in as alice**，鼠标停在上面能看到版本号），会打开 **Settings → About & updates**，再点 **Check for updates**；其他用户点它只会弹出一个显示版本号的小窗口。GitHub 上有新版本时，点 **Update to …**：benchhub 下载适合这台电脑的包，用 Release 里的校验和核对，替换程序后自动重启。之前连着的设备会重新连上，打开着的页面也会自己刷新。benchhub 每天还会自动查一次，有新版本时在版本号旁边显示一个点，但不会自己安装。只有管理员能更新；没有外网的 bench 可以在 **Settings → General** 里关掉每天的检查。不需要自己搭服务器，新版本直接从 GitHub 下载。

### 会话日志

收到的内容、发出的内容（记下是谁发的）、控制权变化，都写进 `logs/<target>/<date>.jsonl`。benchhub 自己的运行日志在 `logs/benchhub.log`，包括它为什么停止，万一崩溃还有调用栈。

## 安全

串口控制台通常就是 root shell，benchhub 按这个级别保护它：

- **所有请求都要先登录，不管从哪台机器来，工作台电脑也一样。** 网页、REST、MCP、命令行和 SSH 都知道是谁在访问，没有凭据的请求得到 `401`。工作台电脑上的浏览器没有任何特权。
- **第一个管理员用设置码创建**，不用改配置文件，见[快速开始](#快速开始)。只有在没人能以管理员身份登录网页（即没有设了密码、标为 **Admin** 的人）时才需要设置码：全新安装，或者已有的安装里没有这样的用户。设置码用恒定时间比较，输错一次按一次登录失败计算（见下文），已经有管理员后再设置会被拒绝。停掉 benchhub 后用 `benchhub user add 名字 -admin` 也能做同一件事。
- **所有人都是用户**（在 **Users** 标签页里添加，或用 `benchhub user add`）：可以是人，也可以是 AI agent，每个用户有自己的名字和个人令牌。
  - 人在 `http://<工作台电脑>:7300/` 用用户名和密码登录，也可以用令牌登录。网页会话从最后一次使用起 7 天有效，重启后仍然有效：`benchhub.yaml` 旁边的 `sessions.json` 只保存会话密钥的哈希，别人拿到这个文件也登录不了。删除用户或修改密码会让他的会话失效。还可以走 SSH，用密码、令牌或公钥。标为 **Admin** 的用户在任何一台机器上都能进 Settings，并且对每块板子都拥有全部权限；agent 永远不是管理员。
  - agent 用自己的令牌访问 MCP、REST 和命令行，所以 bench 分得清是哪个 agent，时间线和会话日志里也看得出来。令牌泄露了，在 **Users** 标签页里点一下就能换新，旧的立刻失效。
- **每块板子自己规定谁能做什么**（设备的 **Access** 标签页，或 **Users** 标签页里某个用户的 **Boards**）。一个用户在一块板子上有一个级别：

  | 级别 | 用户可以 |
  |---|---|
  | `none` | 完全看不到这块板子 |
  | `view` | 读它的控制台、状态和日志 |
  | `operate` | 另外：拿空闲的控制权、敲键、使用它的调试器和电源开关（这些需要整块板子） |
  | `manage` | 另外：从任何持有者手里拿走控制权 |

  没有设置访问权限的板子，每个登录用户都能查看，管理员能操作。授权可以只针对某几个控制台：这样的用户只能在那里敲键，不能断电、烧录、复位、连接或断开整块板子，也不能拿整块板子。读也按同样的规则：用户只能看到自己有查看权限的控制台的输出和会话日志；调试器、电源开关和整块板子的事件，要对整块板子有 `view` 才看得到。agent 最高只有 `operate`。看不到某块板子的用户会被告知它不存在；能看到却不能做某件事，会得到 `forbidden`。蓝牙属于这台电脑，不属于某块板子：每个用户有一个蓝牙权限（默认关闭，管理员始终有）。
- 密码登录失败后，同一地址的下一次尝试、以及从任何地址对同一用户名的下一次尝试都要等一会儿：从 250 毫秒起每次翻倍，最多 5 秒。同时发来的尝试要排队轮流进行，登录自己的账号也不会清掉别的账号的等待，所以没法快速猜密码。失败次数多到下一次机会要等 30 秒以上时，登录会被立即拒绝，提示“too many failed logins”（HTTP 429），benchhub 还会在日志里记一条警告，写明用户名和来源地址，方便你发现有人在猜密码。
- **本机的 GDB 端口是唯一的例外。** GDB 没法登录，所以带调试器的设备连上后在 `127.0.0.1` 上打开的端口（**GDB :3331**，见 [docs/debugging.md](docs/debugging.md)）会把本机上任何账户运行的任何程序都当作“坐在工作台前的那个人”（`local`）：没有人持有这块板子的任何一部分时，它可以把调试器接到调试探头上；本 hub 的某个人持有整块板子时，它以这个人的名义接入。agent、其它 hub 的用户或只持有某个控制台的人持有板子的任何一部分时，接入会被拒绝。其它机器连不到它，要走会登录的 SSH。想关掉，把设备的 **GDB port for people** 设为 `-1`。在多人共用的服务器上，请用一个专门的账户运行 benchhub；`benchhub.yaml` 旁边的文件和你的用户配置目录里的文件，能读你文件的人也读得到。详见 [docs/linux-service.md](docs/linux-service.md)。
- **从没有登录的旧版本升级。** 如果原来唯一的管理员就是工作台电脑上的浏览器，更新后网页会显示设置对话框：用启动时打印的设置码。用户、令牌和板子都保留。mesh 里某个连接的 `users` 列表中如果有 `local@<hub>` 这一项，必须在启动 benchhub 之前改掉，否则它拒绝加载，提示 “local@<hub> is gone: users sign in by name now”：这一项原来代表对方 hub 的工作台浏览器，现在没有这种东西了，请按名字列出具体的人。
- benchhub 走的是明文 HTTP，在局域网里输入的密码可能被旁人看到。要共享给别人用的 bench，请让 benchhub 只监听 `127.0.0.1` 并用 SSH 隧道访问，或者在前面放一个带 TLS 的反向代理，详见 [docs/linux-service.md](docs/linux-service.md)。
- 默认监听局域网（`0.0.0.0:7300`），这样其它机器上的 agent 才连得上。只想这一次本机用，加参数 `-listen 127.0.0.1:7300`。监听地址（所有网络、仅本机，或本机的某一个地址；本机浏览器始终可以从 `127.0.0.1` 访问）、网页端口、SSH 服务（端口 7322）的开关和端口都在 **Settings → Network** 里改，保存后立即生效。SSH 默认关闭，要用时再打开。
- **不要暴露到公网。**
- 人连续 10 分钟没有敲键，他在这块板子上持有的全部会自动交出来，agent 不会被一直挡在外面；agent 连续 10 分钟没有操作，也会自动交出来。两个时间都可以在 **Settings → General** 里改，从 1 分钟到 1 小时，也可以设成从不。

## 在 Linux 上作为服务运行

benchhub 可以跑在没有屏幕的 Linux 机器上，随开机启动，再从另一台电脑的浏览器里管理：先用 `benchhub user add 名字 -admin` 创建第一个管理员（或者用 benchhub 打印的设置码），装一个 systemd 用户服务，然后打开 `http://<服务器>:7300/` 登录。服务文件、串口权限、lingering，以及怎样在局域网里保护密码，都在 [docs/linux-service.md](docs/linux-service.md)。

## 路线图

- **已完成**：串口和 SSH 控制台，按 USB 序列号认串口，串口自动登录，命令行客户端，Windows 托盘图标，给自己的终端用的 SSH 服务，USB 继电器电源控制，给 bootloader 传文件（Kermit、YMODEM），给人用的 GDB 接入，通过 OpenOCD 支持其它调试器（实验性），用 esptool 通过串口烧录 ESP32（实验性），用电脑自带蓝牙访问附近任何低功耗蓝牙设备（实验性），SEGGER J-Link（烧录、擦除、复位、暂停、读写内存和寄存器、RTT 控制台），按控制台的控制权和交接，网页终端，MCP 和 REST，带每块板子访问级别的具名用户，多个 hub 组网（以 `hub/board` 使用其它 hub 的板子），systemd 服务部署。
- **P3**：OpenOCD 在真实硬件上验证：ST-Link、CMSIS-DAP、ESP32。esptool 烧录在真实硬件上验证。低功耗蓝牙连接在真实硬件上验证。

## 许可证

[MIT](LICENSE)。网页里打包了 [xterm.js](https://github.com/xtermjs/xterm.js)（MIT），它的许可证在 `internal/webui/static/vendor/`。程序里编译进了一些第三方 Go 模块，许可证有 MIT、BSD、ISC、Apache-2.0 和 MPL-2.0（[yamux](https://github.com/hashicorp/yamux)，未作修改）；[THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md) 列出了每一个及其许可证全文。
