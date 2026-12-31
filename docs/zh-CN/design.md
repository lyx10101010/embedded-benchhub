# 设计

[English](../design.md)

benchhub 跑在硬件旁边，是唯一打开硬件的进程。人通过浏览器访问它，AI agent 通过 MCP 访问它。双方看到的是同一个字节流。谁能写入，取决于谁持有控制权，以及调用方在这块板子上有什么级别：每个 hub 有一个主人，主人管理每块板子；hub 还有具名的 agent；其他 hub 能做什么，由主人共享给它们的级别决定。

```
board UART ── USB adapter ── bench PC: benchhub (owns the port)
                                 ├── web UI (xterm.js over WebSocket)   ← humans
                                 ├── MCP, streamable HTTP at /mcp       ← AI agents
                                 ├── REST at /api/v1                    ← scripts
                                 └── links at /mesh/v1/link             ← other hubs (Mesh)
```

## 目标、资源、驱动

一个 **target** 就是工作台上的一块板子。target 拥有若干**资源**：

| 类型 | 接口 | 驱动 |
|---|---|---|
| 控制台 | `stream.Port`（读、写，可选 break / DTR / RTS / 波特率） | 串口；SSH（通过网络在板子上开 shell，首次使用时固定主机密钥）；J-Link RTT 通道 0 |
| 调试探针 | `target.Probe`（烧录、擦除、复位、暂停、运行、内存、寄存器） | SEGGER J-Link；OpenOCD（ST-Link、CMSIS-DAP、ESP32 等） |
| 电源 | `target.Power`（通电、断电；断电重启由 target 补上） | USB 继电器板：LCUS 串口继电器、USB HID 继电器 |
| 低功耗蓝牙（属于工作台，不属于某个设备） | `ble.Adapter`（扫描、连接；连接上可读、写、订阅） | 电脑自带的蓝牙适配器作为中心设备：Windows 上用 WinRT，Linux 上用 BlueZ |

控制权按控制台分别持有，另外还有一个资源 `board`，用于作用于整块板子的操作：电源、调试探针、串口烧录、连接、断开和 GDB 接入。持有某个控制台的人可以向它写入，别人不行；持有整块板（每个控制台加上 `board`）的人还可以开关电源、烧录、使用调试探针。这样 agent 不会在有人往某个控制台里打字时烧录芯片或断电，同时 agent 仍然可以在 Linux shell 里工作，而人在串口控制台上打字。见[写入：人优先的控制权](#写入人优先的控制权)。

## 电源

电源开关是 USB 继电器板上的一路继电器，接在板子的供电线上（`internal/drivers/relay`；接线和设置见 [power.md](power.md)）。

- **两种继电器板。** LCUS 串口继电器以 9600 波特率接收四字节命令，无法读回状态，所以 benchhub 记住自己设置的状态，在第一条命令之前报告 `unknown`。USB HID 继电器（`16c0:05df`）用 feature report 驱动，可以读回状态；Windows 上通过 `hid.dll`，Linux 上通过 `hidraw` 访问，不需要 cgo。
- **不占着端口。** 每条命令打开继电器，发完就关。拔掉过的继电器不需要重连逻辑，一块板子的两个设备配置也可以共用它；这样的配置共用一个开关对象，所以它们看到的状态一致。
- **触点。** `contact: nc`（默认）表示供电经过常闭触点：继电器不动作时就是通电，所以 benchhub 没在运行时板子也保持供电。
- **规则。** 开关电源需要整块板（能操作这块板的人需要所有控制台的控制权；当所有资源都空闲或已归自己时，人会顺手拿到；只能查看的调用方能看到状态），并且设备已连接。断电重启中途失去控制权，仍会把电源重新接通。
- **Bootloader。** MCP 工具 `power_cycle` 可以在服务器内等待一个模式并回复（`expect`、`send`），因为 autoboot 的窗口比 agent 下一次调用的间隔还短。

测试用 `fakedev.Relay`，这是伪终端上的一块模拟 LCUS 继电器板，会切断模拟板子的供电。

## 低功耗蓝牙

工作台电脑的蓝牙适配器是整个工作台的工具。benchhub 把它当作中心设备使用，agent 就能像人拿手机一样，和范围内的任何设备打交道（`internal/bluetooth`，驱动在 `internal/drivers/ble`；用法见 [ble.md](ble.md)）。

- **是工具，不是某个设备的资源。** agent 用蓝牙检查正在开发的设备：工作台上的板子，或者从没添加过的开发套件。v0.1.0 把适配器绑在一个设备上，这个设备得先设置好，而且只能连接它。这样 agent 碰不到陌生人的设备，但每个新设备都要改配置。现在连接按地址打开，地址来自扫描结果。
- **默认对 agent 关闭。** 能碰到范围内的每部手机、手表和门锁，这得由主人决定。`ble` 工具组在 `mcpserver.DefaultOff` 里。工具组关闭时，REST API 会以 `tool_off` 拒绝 agent（`api.agentMayUse`），所以藏起来的 MCP 工具不能靠改调 REST 接口绕过去。agent 的说明里要求只连接用户问到的设备。
- **只给本 hub 自己用。** 适配器属于电脑，所以蓝牙不是板子上的一个级别。主人始终可以用；本 hub 的 agent 在 `ble` 工具组打开时可以用；其他 hub 的主人和 agent 永远不能用。每个蓝牙接口和工具都先检查这一点（`Principal.MayUseBLE`），不满足就回答 `forbidden`（`api.ErrNoBluetooth`）。
- **连接归发起者。** 谁发起连接，连接就归谁。只有发起者能写、订阅和断开。其他人可以读，就像谁都能读控制台一样。人可以断开任何连接，就像人可以收回控制台的控制权一样。设备的控制权与此无关：蓝牙不用设备的任何端口，所以不需要连接任何设备。
- **按地址命名。** 适配器拒绝对同一个地址建第二个连接，所以地址就是连接的名字，agent 不需要记连接 ID。`ble_connections` 列出打开的连接，给忘了自己连过什么的 agent 用。
- **有上限。** 最多四个连接。发起者 10 分钟没有调用的连接会被关闭，免得忘掉的连接占着别人需要的设备。关闭原因会保留，在发起者下一次调用时返回。
- **状态在服务器里。** MCP 是无状态的，所以连接由 hub 保存。通知进入一个有上限的列表（每个设备 1000 条），带序号，像读控制台输出一样用 `since` 读；落后的读者会被告知丢了多少条。`idle` 把一阵连续的通知收进一次调用。
- **断开本身就是线索。** 设备断开连接时，hub 记下原因，并在蓝牙活动日志里加一条。和板子的控制台输出放在一起看，就能看出复位或崩溃。活动日志写进会话日志的 `_bluetooth` 下，这个名字不可能是设备名。
- **库。** `tinygo.org/x/bluetooth` 不用 cgo 就能调用 WinRT 和 BlueZ，所以 Windows 版本仍然可以交叉编译。它的调用无法取消；驱动在一个 goroutine 里等待调用结束，调用方的 context 结束时就不再等。这个库不做配对，所以 benchhub 也不做。macOS 需要 cgo，所以那里只有一个空实现，没有蓝牙页面。

测试用 `fakedev.Radio` 和 `fakedev.Peripheral`：内存里的适配器和设备，带电量，还有一个 UART 风格的服务，把写进去的内容作为通知发回来。

## 一个设备上的多个控制台

target 的控制台是一个列表：板子的串口控制台和一个 SSH shell，或者两个串口，都属于同一个设备。每个控制台单独持有，整块板就是所有控制台加起来（见“写入：人优先的控制权”）。设备页面的控制台标签（`#/devices/<name>/consoles`）用一个表单编辑这个列表：每个控制台是一个设置对象，切换控制台时先把表单存进它的对象。第一个控制台是 agent 和页面的默认控制台。控制台的环形缓冲区和保存的密码按名字跨编辑保留；控制台标签给控制台改名时，页面会发送原来的名字（`renamed_from`，不保存），这样它们会跟着控制台走。一个设备的两个串口控制台不能用同一个端口。

## 人自己的调试器

调试探针的 GDB 服务器只接受一个调试器，那就是 benchhub。`Probe.Attach` 把它交出去：benchhub 关掉自己的连接，返回一个给人的 GDB 用的连接，并在释放函数重新连上之前，以 `ErrDebugger` 拒绝其他所有探针操作。`Target.ServeDebugger` 在外面套上控制权规则（接入时顺手拿下整块板，只限人：agent 会被拒绝；失去其中任何一部分，会话就结束）并转发字节。顺手拿取从不从别人手里拿，所以只要别人持有这块板的任何部分，接入就会被拒绝，主人也一样。要强行调试，主人先有意接管整块板（页面上的 **接管整块板**（Take the whole board），需要确认；SSH 里按 Ctrl-] 再按 `w`；或者 `benchhub take <device>`），然后再接入。

有两条路可以走到这一步，都不是网络上开放的端口，因为 GDB 协议没有登录，又能控制芯片：

- 每个已连接、带调试探针的设备有一个回环端口（`internal/app/debug.go`），给坐在工作台电脑前的人用。这是唯一不需要登录的地方，是主人的决定：GDB 无法登录，所以当板子的持有者是本 hub 的主人（`Actor.IsOwner`）并持有整块板时，连接以这个持有者的身份接入；其他情况下都以保留的 actor `local`（`auth.LocalAdmin`，ID 为 `local` 的人，算作主人）接入（`Target.ServeLocalDebugger`）。这台机器上的任何程序都能用这个端口。`local` 顺手拿取整块板，所以只要别人占着这块板的任何部分，它就会被拒绝，不管是 agent、其他 hub 的调用者，还是只持有部分控制台的主人：不会有人被记成一个他没资格启动的调试器的发起人，也不会有谁的持有范围被扩大。端口只在 `127.0.0.1` 上；设备的 **供人使用的 GDB 端口**（GDB port for people）设为 `-1` 就关闭它。
- `internal/sshserver` 里的 `direct-tcpip` 通道，给在别的机器上的主人用，身份是登录时的 actor（用令牌登录的 agent 和任何 agent 一样会被拒绝）。SSH 服务器只转发到主机名 `gdb`，也就是 SSH 登录名所指的设备，拒绝其他所有目的地。

## 工具组

MCP 服务器是无状态的，`mcpserver.Handler` 为每个请求挑选服务器：每种工具组组合一个，第一次用到时构建。`internal/app` 根据配置算出这个组合（一个工具组需要有对应的硬件，在某个设备上，或者蓝牙在系统上；并且要开启：不在 `mcp_tools_off` 里，默认关闭的组则要在 `mcp_tools_on` 里），所以添加设备或修改设置不需要重启。说明文字由同样的工具组拼出来。没有提供的工具不会注册，所以也调用不了。

大多数工具组只是为了节省上下文，所以关掉一个组不影响 REST API。烧录相关的组（`flash`：`probe_flash`、`probe_erase`；`serial_flash`：`serial_flash`、`esptool`）则是一道保护：除非列在 `mcp_tools_on` 里，它们都是关闭的；关闭期间，`internal/api` 在对应路由上以 `tool_off` 拒绝 agent 的令牌。否则 agent 可以拿着令牌绕过缺失的工具。`esptool` 没有可以绕过去的 REST 路由；`address`（`console_address`）也没有，它同样是一道保护，但默认开启：换了地址的板子，主人不在也得能重新连上。

`esptool` 用 agent 自己的参数运行 esptool 或 espefuse（`target.SerialTool`，运行器在 `internal/app/flash.go`，规则在 `internal/drivers/esptool/run.go`）。它像 `serial_flash` 一样借出串口，并且碰不到 bench PC：`--port` 由 benchhub 给出，agent 给的一律拒绝，因为别的串口可能是别人持有的板子；每次运行都有一个新的、自己的目录，参数里只用名字指那里的文件，所以路径、盘符、Windows 设备名、`@file` 参数、程序可能从当前目录加载或执行的文件（`.py`、`.dll` 等）都会被拒绝，会运行 Python 的 espefuse `execute_scripts` 也一样。启动 Python 时还带上 `PYTHONSAFEPATH`，让它导入模块时不看这个目录。

## 自动登录

串口控制台可以带一个 `login` 部分：最多三个正则表达式，各配一个应答（`wake_prompt` → 回车，`user_prompt` → 用户名，`password_prompt` → 密码）。`target.RunLogin` 跟着已连接设备的控制台运行，追踪每个这样的控制台的环形缓冲区，当自上次输入以来的输出匹配某个模式时，就输入对应的应答。每次重启都要登录的板子就不用人来输入了，重启板子的 agent 只需等 shell 提示符出现。

- **它代表工作台，而不是控制权的持有者。** 登录是工作台的主人设置的；不管谁持有这块板，或者没人持有，它都起作用。
- **只看新的输出。** 连接设备之前屏幕上就有的提示符可能已经过时，而输进 shell 的用户名会被当成命令执行。
- **密码只回答它自己的登录。** 配置了用户名提示时，只有在 benchhub 发出用户名后 30 秒内出现的密码提示才会被回答：`su`、`sudo` 和 `passwd` 打印的是同样的字。
- **它会放弃。** 一分钟内登录三次后，它就停下来，并在时间线里说明；否则一个错误的密码会不停冲击板子，或者把账号锁住。
- **密码留在工作台上。** 它和 SSH 控制台的密码一样存在 `benchhub.yaml` 里，从不发给网页（只发 `password_set`），也不写进时间线或会话日志记录的发送字节；板子也不会回显它。
- 文件传输进行时它不插手。

## 通过串口烧录

通过 UART 编程的芯片（乐鑫的芯片，用 esptool）没有调试探针可以挂驱动，所以烧录工具属于一个串口控制台：`target.ConsoleSpec.Flasher`。用法见 [esp32.md](esp32.md)。

- **工具要独占端口。** `stream.Console.Suspend` 关闭端口，并在工具完成前不让 `Run` 重新打开；`target.SerialFlash` 像文件传输那样把控制台标记为忙，期间不能输入，不管工具成功与否都会把端口还回来。
- **由 benchhub 复位芯片，而不是工具。** 工具被要求让芯片停在 bootloader 里。端口重新打开后，`Flasher` 拉一下 modem 控制线，所以启动日志从第一行起就在环形缓冲区里。
- **`target` 不认识 esptool。** 它只看到 `Flasher` 接口；`internal/app` 用 `internal/drivers/esptool` 构建一个，后者只负责找到程序、拼参数、收集输出。
- **控制权要求与电源相同**：调用方需要整块板。和经调试探针烧录一样，控制权被收回或调用方离开（请求断开或组网连接断开）时，工具会执行到底，因为中途停下会让芯片只写了一半；`target.SerialFlashLimit`（30 分钟）给它设了上限。工具完成后芯片会被复位，即使期间控制权已被别人接管。相关工具自成一组，默认关闭，和经调试探针烧录一样。
- **期间其他东西都不能打开端口。** 既然控制权不再能停下工具，串口烧录进行时，`Disconnect`、`Yield`（同一端口上的另一个设备配置以接管方式连接）和 `BeginClose`（编辑或删除设备）都会以 `ErrFlashing` 拒绝。反过来，正在进行的断开会阻止新的烧录开始（`not_connected`），设备的编辑或删除也一样。只要有任何烧录在进行，`internal/app` 就拒绝安装更新；从这次检查起直到重启，新的烧录都会经 `Target.SetFlashGate` 以 `ErrUpdating`（`409 updating`）被拒绝。唯一能停下工具的是 benchhub 停止：烧录的 context 随应用一起结束（`Target.SetLifetime`），所以 esptool 不会比 benchhub 活得更久，在下一次启动的控制台底下继续写芯片；时间线会说明芯片可能只写了一半。

## 向 bootloader 传文件

`internal/xfer` 用 Kermit（U-Boot `loadb`）或 YMODEM（U-Boot `loady`）通过控制台发送文件；用法和限制见 [file-transfer.md](file-transfer.md)。

- **只认 `Link`。** 这个包只看到一个写入端和一个带超时的字节读取端。`target.SendFile` 从控制台构造一个：写入发到端口，读取从环形缓冲区里传输开始的偏移处读。所以每个正在看的人都能看到传输过程，端口上也不需要第二个读者。
- **Kermit 按 U-Boot 的要求来：** 停等式，校验类型 1，控制字符用 `#` 转义，不用第 8 位前缀和重复前缀，只有接收方提出时才用长包（U-Boot 1.1.3 不提）。
- **独占输入。** 传输期间占用控制台的输入：其他写入以 `transfer_running` 失败。它在持有者的 context 下运行，所以人收回控制权就会停下传输，并告诉接收方放弃（Kermit 发 Ctrl-C，YMODEM 发 CAN）。
- **不进会话日志。** 文件的字节绕过发送日志；时间线记录文件名、大小和速度。

接收端（`ReceiveKermit`、`ReceiveYmodem`）的行为和 U-Boot 一样，为模拟板子的 `loadb` 和 `loady` 服务。

## Linux 板子上的文件

`target.PutFile` 和 `target.GetFile` 通过 SSH 控制台复制文件；用法和限制见 [file-transfer.md](file-transfer.md#linux-板子上的文件)。

- **在 shell 旁边。** `stream.Commander` 是端口的可选接口，和 `Breaker` 一样：SSH 端口在已登录的客户端上另开一个会话，在那里执行命令，命令的 stdin 和 stdout 就是文件内容。shell、环形缓冲区和会话日志里发送的字节都不受影响，所以看控制台的人和 agent 的 `console_exec` 都不会被打扰。没有这个接口的端口（串口、RTT）回答 `ErrUnsupported`。
- **板子上只用 POSIX。** 脚本只用 `sh`、`cat`、`cp`、`mv`、`chmod`、`wc`、`rm`，有 `md5sum` 时也用它，所以 BusyBox 板子也能用。路径用单引号括起来（`shellQuote`），必须是绝对路径，不能有 NUL 或换行。
- **原子替换。** 上传先在目标旁边写 `.<名字>.benchhub`：目标已存在时先用 `cp -p` 复制一份，权限和属主就带过来了；再用 `cat` 填入内容，核对大小和 md5，最后 `mv -f` 改名覆盖目标。失败或被停止的上传不会留下写了一半的目标，替换正在运行的可执行文件也不会遇到 `ETXTBSY`。
- **下载先读大小**（`[ -f ]`、`wc -c`），超过上限的文件在发送前就拒绝，然后最多读上限那么多；md5 在电脑上按收到的内容计算。
- **控制权和打字一样。** 它经过 `Target.Session`，所以需要 operate 权限和这个控制台的控制权；控制台空闲时人会顺手拿到；把控制台拿回去会以 `ErrRevoked` 取消复制。耗时长的复制算作在用，持有者不会因为空闲被释放。
- **错误。** 失败时板子打印的内容和退出码变成 `target.FileError`，错误码 `file_failed`。时间线记一条 `transfer` 事件，写明路径、大小和 md5，或者失败原因。

## 调试探针

J-Link 驱动（`internal/drivers/jlink`）运行用户安装的 SEGGER 程序；benchhub 不附带任何 SEGGER 文件。程序从配置的文件夹、`PATH` 或常见的安装文件夹里找（新版本优先）。

- **每个探针一个 J-Link GDB Server**，只要设备存在就一直运行，启动参数是 `-nohalt -localhostonly` 和空闲的本机端口。benchhub 用 GDB 远程协议和它通信：运行控制用 `monitor halt/go/reset`，内存用 `m`/`M` 包，寄存器用 `g`（其余用 `p`）和 `P`（名字和顺序来自服务器的目标描述）。读内存不会让 CPU 暂停。服务器和烧录程序的输出会保留（64 KiB），供 `probe_log` 使用，`probe_monitor` 透传 monitor 命令。服务器退出时（探针被拔掉、板子断电），每隔几秒重启一次；错误显示在页面上。
- **这个服务器的 RTT telnet 端口**是一个名为 `rtt` 的控制台。J-Link 每次连接都打印的横幅会被去掉。输入每次发 8 个字节，因为固件的 RTT 下行缓冲区只有 15 个字节，放不下的部分 J-Link 会丢掉。新连接一秒之后才接受输入：J-Link 在找到固件的控制块之前就接受了连接，在那之前写入的内容都会被丢掉。
- **烧录和擦除**会停掉 GDB 服务器，运行烧录程序，再启动服务器。烧录程序是 J-Link Commander（一个脚本：`r`、`h`、`loadfile`、`r`、`g`；或者 `erase`），对 Nordic 芯片，如果装了 Nordic 的 nrfutil 就用它（`device program` 加 `chip_erase_mode=ERASE_RANGES_TOUCHED_BY_FIRMWARE,reset=RESET_SYSTEM`，或者 `device erase --all`）。通过管道运行时，nrfutil 不加 `--json` 什么也不打印；benchhub 会加上这个参数，并把每个完成的任务转成一行，例如 `<probe serial number>: Programmed`（nrfutil 用探针给任务命名），失败时则是任务的错误。nrfutil 只接受 Intel HEX，所以 `internal/firmware` 会转换 `.bin`、ELF 和 S-record 文件。旧 J-Link（2021 年固件的 V9）烧录 nRF54L 时 J-Link Commander 的 flash loader 会超时，nrfutil 则可以。人收回控制权时，烧录不会被取消：中途停下会让芯片只写了一半。
- **多内核**（`probe.cores`，仅 J-Link）：每个 J-Link 一个 `link`（`internal/drivers/jlink/cores.go`），每个内核一个 `Probe`。在实际工作台上，一个 J-Link 同时跑两个 GDB server 会话效果很差：两个同时启动会抢探针，J-Link 只能给一个会话提供 RTT，而且会话遇到被锁住的 nRF5340 网络核时，J-Link 会通过擦除整片芯片来解锁。所以各内核轮流使用 J-Link。主核的会话一直运行，它的 RTT 就是控制台 `rtt`。其他内核在 `standby` 状态等待，直到对它的操作取得轮次（`link.use`，在 `turnMu` 下）：先通过主核读 `RESET.NETWORK.FORCEOFF`，网络核被关着就以 `ErrHeldOff` 拒绝；然后暂停主核的会话（显示为 busy），启动这个内核的会话。`giveBack` 在 `coreIdle`（15 秒）没有使用后把 J-Link 还给主核；接着调试器时轮次不交还，内核处于暂停状态时也不交还（其他内核的操作得到 `ErrCoreHalted`），因为停掉它的会话会让它继续运行。内核的 server 自己停了，轮次也结束（`endTurn`）：没有操作要求，就不会在这个内核上重启 server。benchhub 擦除过的内核（`noFirmware`；在 nRF5340 上，擦除主核之后网络核也算）在烧录之前轮不到。`pause` 等 server 退出之后才返回，还在连接中的 server 收到请求也会停。标记为 `Passive` 的读操作从不拿轮次：target 层先这样读，J-Link 在别处时，再把它当作需要整块板的操作来执行。其他内核的会话从不自己启动，连接时和烧录后都不会。烧录和擦除持有 `flashMu` 和每个内核的 `opMu`，停掉所有会话，完成后把 J-Link 还给主核。用 nrfutil 烧录其他内核之后，`nrfutil device reset` 会重启应用核，因为它的固件要和那个内核通信。nrfutil 因读保护拒绝擦除时，改为 `device recover`（网络核先恢复，再恢复应用核）。
- **固件文件**通过 `POST …/probe/files` 上传，或者在 `probe_flash` 里内联提供。它们按内容哈希存放在配置文件旁的 `uploads/` 下，保留最近的 30 个。

调试探针操作需要整块板：agent 必须持有整块板；当所有资源都空闲或已归自己时，人会顺手拿到；只有 `view` 级别的调用方只能读内存、寄存器和状态。每次改动（烧录、擦除、暂停、写寄存器和写内存）都会进入时间线。

内核的操作是路径（`…/probe/cores/{core}/…`），不是参数：不认识内核的 hub 对未知路径回答 404，而不是去操作它的主核；把内核调用转给这种 hub 的 hub 会自己回答 `no_such_core`（"hub lab-b does not support cores; update it"）。如果转发 agent 内核烧录或擦除请求的 hub 早于 0.11.0，hub 会拒绝（`tool_off`）：那个 hub 可能没有对内核路由应用它的主人的烧录设置。SSH 转发到 `gdb-<core>` 时接到那个内核。

### OpenOCD

`internal/drivers/openocd` 是第二个调试探针驱动，构造方式相同：它让一个 OpenOCD 作为 GDB 服务器一直运行，用 `internal/drivers/gdbrsp` 和它通信。不同之处在于：

- **启动。** OpenOCD 拿到适配器和芯片的脚本，每条命令一个 `-c`：`bindto 127.0.0.1`、一个空闲的 `gdb_port`、关闭 telnet 和 Tcl 端口，然后是 `init`。它的任何端口都不对本机以外开放。
- **接入时会暂停。** GDB 客户端连上时 OpenOCD 会暂停 CPU；驱动随即让它继续运行，所以连接设备不会让板子停下来。
- **一切都走同一个连接。** 复位、烧录（`program`，ESP32 芯片用 `program_esp`）和擦除都是 OpenOCD 命令，作为 GDB monitor 命令发送，所以烧录时不像 J-Link GDB Server 那样要停掉 OpenOCD。
- **RTT** 来自 OpenOCD 自己的 RTT 服务器，ESP32 芯片不提供。
- **连接断了就重启。** OpenOCD 在某些协议错误后会关闭 GDB 连接，但自己继续运行。`gdbrsp` 把断开的连接报告为 `ErrConnection`，从不当成一个回复；驱动随即停用这个客户端，显示原因，并通过与“调试器没能交还探针”相同的路径重启 OpenOCD。
- **flash 不是内存。** `gdbrsp` 像 GDB 一样读取服务器的内存映射，拒绝写入 flash 区域：OpenOCD 会接受这种写入，芯片却会忽略。

两个驱动有同样的操作；`internal/app` 把它们放在同一个小接口后面，再适配成 `target.Probe`。

测试用 `internal/fakejlink`：测试程序以 SEGGER 程序的名字启动，充当一个带 RAM、flash 和寄存器的 GDB 服务器，带一个 RTT 端口，还有一个 Commander，把烧录的镜像写进服务器提供的 flash。

## 读取：一个环形缓冲区，多个游标

每个控制台有一个环形缓冲区（默认 4 MiB）。板子发来的每个字节都有一个绝对偏移。读者从不消耗数据。每个读者有自己的游标，请求“偏移 N 之后的全部内容”：

- 浏览器从它连接时的偏移开始接收流（外加 64 KiB 历史）；
- agent 不带 `since` 调用 `console_read` 查看最新输出，然后把返回的 `next` 传回去继续跟踪；
- `console_expect` 和 `console_exec` 从某个偏移开始扫描，不打扰别人。

读者落后超过一整圈缓冲区时，读取结果会报告丢了多少字节（`lost`）。不会悄悄跳过任何内容。

agent 拿到的文本去掉了 ANSI 转义序列、回车和其他控制字符。匹配在干净的文本上进行，结果仍然指向原始偏移。

## 终端的大小

串口线没有大小，SSH 会话有：`tmux`、`vi`、`top` 按告诉它们的行列数来画。网页在回放结束后、以及大小变化时，把自己终端的大小发过来；benchhub 自己的 SSH 服务器和 `benchhub attach` 也一样。一个会话只有一个大小，算谁的由 `target.Resize` 决定：

- 谁在操作这个控制台，就算谁的：有人持有它时，别人的窗口不算；每敲一个键，大小就回到敲键的人那里。控制台空闲时，算最后看它的那个窗口。
- agent 没有窗口。它持有控制台时，旁观的人的窗口照样算，但终端至少保持 160 列，因为 `ps` 之类的程序会在边缘处截断行。

其他人看到的终端也是这个大小。hub 把终端的大小、以及是不是有程序占满屏幕告诉每个网页，并且赶在按这个大小画的输出之前（`stream.Console.Terminal`，`size` 消息）；网页报上自己的大小时，也这样回答，网页就知道算不算自己的；同一个人开着几个窗口时，程序询问终端类型，只有算数的那个窗口回答。有程序占满屏幕时，大小不算数的网页按算数的那个大小显示，放不下就缩小字号：列数少了，`tmux` 每刷新一次状态行就会折行，把整屏往上推一行。普通 shell 的输出仍在网页自己的边缘折行，这样最好读。通过 SSH 或 `benchhub attach` 看的终端没法缩放，旁观者的窗口最好不小于它。

`stream.Console` 记住这个大小，下一个会话接着用。它还跟踪程序在终端里设置的模式（`stream.screen`）：备用屏幕、鼠标、隐藏的光标。新来的观看者会先收到回放开始之前就设置好的那些模式；占满屏幕的程序会被要求重画一遍，办法是把大小临时减一行；只有查看权限的人除外。会话在这种程序运行时断开，benchhub 会在输出里撤销这些模式，否则下一次登录会画在 `tmux` 留下的画面上。

## 写入：人优先的控制权

target 的每个资源（一个控制台，或 `board`）要么空闲，要么由一个调用方持有（`target.Actor`）：本 hub 的主人（类型 `human`）、本 hub 的某个 agent（类型 `agent`，带 agent 的 ID），或者另一个 hub 的主人或 agent（`OriginID` 是那个 hub 的 ID，`Origin` 是它的名字）。`Actor.Same` 比较类型、agent 的 ID 和 hub 的 ID，从不比较名字，所以 agent 或 hub 改名后持有的东西不变，两个 hub 上同名的 agent 是两个持有者。整个 target 在一个调用方持有全部资源时为 `free`、`human` 或 `agent`，其他持有情况为 `partial`（`target.Control`，在 `internal/target/control.go`；设计见[按控制台控制的设计说明](../superpowers/specs/2026-12-05-console-control-design.md)）。调用方能在 target 上做什么是一个级别（`internal/target/access.go`）：

| 级别 | 允许 |
|---|---|
| `none` | 什么都不行：板子被隐藏，报告为找不到 |
| `view` | 读控制台、状态和日志 |
| `operate` | 另外可以获取空闲资源的控制权并写入 |
| `manage` | 另外可以从任何持有者手里拿走资源的控制权 |

- **级别从哪里来。** 本 hub 的主人（`Actor.IsOwner`：类型 `human`，没有 hub ID）对每块板子都是 `manage`。本 hub 的 agent 用板子的 `agents` 级别：`none`、`view` 或 `operate`，默认 `operate`。另一个 hub 的主人和 agent，用板子的 `share.hubs` 给那个 hub ID 的级别，没有就用 `share.others`（默认 `none`）。agent 最高 `operate`，因为从人手里拿走控制权得由人决定。一个级别对整块板和每个控制台都一样。共享和设备一起编辑（`GET`/`PUT /api/v1/admin/targets/{name}`，带 `agents`、`share` 和 `share_revision`）。保存时要带回加载时的 revision，如果共享在这期间被改过，就以 `409 conflict` 拒绝，这样一个编辑者不会撤销另一个人的修改；revision 不包括各个 hub 的标签，标签会自己变（见“组网”）。带 `agents` 或 `share` 却不带 `share_revision` 的保存也会以 `409 conflict` 拒绝；三者都不带的保存则保留设备原有的共享。只改共享的保存不会让设备停下，`Target.SetAccess` 会释放持有者不再有权操作的东西。保存一个不存在的设备返回 `404 not_found`。
- **策略在 `target` 里。** `Acquire`、`Session` 和各个写操作检查级别，不够就以 `ErrForbidden` 失败；`api` 和 `mcpserver` 只负责翻译成 `403 forbidden`。`Status` 用 `your_level` 带上调用方的级别，每个控制台也带上同样的级别。级别为 `none` 的板子不出现在列表里，回答为找不到，所以不会暴露它的存在。
- 读取需要对板子有 `view`（`MayRead`）：它的控制台输出和流、会话日志、调试探针、电源开关和事件。能查看这块板的人看得到它完整的时间线，包括谁持有什么（`MaySee`、`MaySeeHolders`）。
- 打开着的浏览器流和 SSH 会话，每收到一条消息都按调用方当时的配置行事，而不是按打开时的配置（`auth.Auth.Current`）：级别降低立即生效；被删除的 agent 的流，以及用已被替换的令牌打开的流，都会结束。主人不用令牌打开的流或 SSH 会话也一样，只要它的登录不再有效：principal 记下浏览器会话（它的哈希）、SSH 登录所给密码的印记，或者 SSH 公钥的指纹；退出登录、换密码或删除公钥都会让它结束。票据带着签发时的 principal，所以已结束会话的票据什么也打不开。
- **资源。** 控制台的资源以控制台命名；`board` 不能用作控制台名（有这种控制台的配置加载会失败）。`board` 总是和所有控制台一起被持有：它不能单独获取；持有整块板的人失去任何一个控制台，`board` 也随之失去，其余控制台仍归他。
- **获取**（`Acquire(actor, consoles)`；不给 `consoles` 表示整块板）是原子的：actor 要么得到所请求的全部资源，要么什么都不变。空闲资源给任何有权限的人。别人持有的资源，只有有 `manage` 的人才能拿走。agent 从不从任何人手里拿。其他情况返回一个 `HeldError`，指出第一个被拒绝的资源及其持有者。
- **释放**（`Release(actor, consoles)`；不给 `consoles` 表示释放 actor 在这块板上持有的一切）。释放整块板持有中的一个控制台，也会交出 `board`。
- **操作需要什么。** 控制台操作（写入、`exec`、`expect_send`、break、发送文件、控制线、控制台配置）需要那个控制台。电源、每一种探针写操作、`serial_flash`、`esptool`、连接、断开和 GDB 接入需要整块板。
- **agent** 必须调用 `acquire_control`，带上 `consoles` 指定要用的控制台，或者不带表示整块板，而且只能拿到空闲的资源。缺少控制权的工具会在错误里说明要获取什么。
- **人**顺手获取：打字只拿那个控制台，并且要它空闲；电源、探针和烧录按钮以及 GDB 接入，在所有资源都空闲或已归自己时拿下整块板。顺手获取从不从别人手里拿。从别人手里拿，要由有 `manage` 的人明确点击：控制台用 **接管控制**（Take control），整块板用 **接管整块板**（需要确认，确认框会写明谁会失去什么）。按键永远不会意外地从别人手里拿走控制权。
- 有 `manage` 的人随时可以拿走资源，包括从 agent 手里。只有 `operate` 的人要等资源被释放。正在等待这个资源的每个 agent 调用会立即以 `revoked` 失败；持有者的其他控制台仍归他。
- 每个持有者在每个资源上有一个 context，失去这个资源时被取消。写设备的操作（`exec`、`expect_send`）在控制台的 context 下运行，整块板的操作在所有这些 context 下运行，所以持有者失去所需的任何资源，会话就结束。
- **状态**（`Control`）是 `{state, holder?, since?, consoles: [{name, state, holder?, since?}]}`，REST API、WebSocket、MCP 和页面用同一个结构。释放板子上不存在的控制台（或 `board`）在 REST 和 MCP 上返回 `not_found`，因为 `Release` 会悄悄忽略拼写错误。时间线写明变化了什么：“acquired control of shell”“acquired control of the whole board”“took control of uart from agent:x”“released control of shell”。

## 连接

设备启动时是断开的，重启后也一样：它的控制台和 J-Link 已构建但不运行，所以 benchhub 不会自己打开任何端口。例外是主人勾了 **benchhub 启动时连接**（`auto_connect: true`）的设备：benchhub 启动后按配置文件里的顺序连接它们。如果前面已经连上的设备占着它的串口或探针，它就保持断开，时间线里会写明。更新后重启时，benchhub 改为连接更新前连着的那些设备，不看这个设置。改这个设置不会重新打开设备的端口。`Connect` 让它们运行起来（串口或 SSH 控制台打开并不断重试；J-Link GDB Server 启动），`Disconnect` 让它们停下，GDB Server 退出。旧的输出留在环形缓冲区里，仍然可读；写入、`expect`、`exec`、break 和探针操作以 `disconnected` 失败。

- agent 必须持有整块板才能连接或断开。人在这块板上没有别人持有任何东西时就可以连接或断开，不需要拿控制权，这样就能替 agent 连上板子。只要别人持有它的任何资源，谁都不能连接或断开。调用方需要 `operate`；`view` 永远不够。
- 几个设备可以用同一个串口或 J-Link（给不同板子的配置）。连接一个设备时，如果它的端口正被另一个已连接设备使用，就以 `in_use` 失败，并给出那个设备的名字。带 `take_over` 时，会先断开那些设备，除非有别人持有它们的控制权。没有序列号的 J-Link 视为任何一个 J-Link。
- 带 `usb_serial` 的串口控制台，每次打开端口时按 USB 适配器的序列号查找，因为端口名跟着适配器的插入顺序走。这时 `port` 是适配器上次用的名字：适配器换了位置时会重新保存，几个端口序列号相同时（便宜的适配器共用一个序列号；多端口适配器所有端口共用一个）用它来选端口。适配器没插上就报错；benchhub 不会改去打开 `port`，那可能是另一块板子。序列号不同的两个控制台永远不算同一个端口。
- 板子换了 IP 地址、SSH 主机密钥或串口后，是单独移动那一个控制台（`console_address`），而不是重新保存整个设备：`App.UpdateTarget` 会重建设备，收走所有人的控制权，连刚刚用来查新地址的串口控制台也不例外。`target.SetAddress` 只要求那个控制台的控制权，`App.setAddress` 检查并保存更改，`stream.Console.Reopen` 换掉打开方式，环形缓冲区保留。不再应答的地址会让一次尝试卡上 10 秒，所以 `Reopen` 直接放弃正在进行的尝试；它要是后来又成功了，就把那个端口关掉。被换掉的打开方式得到的密钥或端口名不会保存（`pinHostKey`、`movePort`）。
- 换 SSH 地址时，已保存的主机密钥不变。密钥在登录之前核对，所以密码和密钥签名都不会发给不是这块板子的设备。删除密钥是单独的参数，在动态里也单独记一行。
- 编辑一个已连接的设备，会用新设置重新连接它（除非新端口被占用）；编辑一个断开的设备，它仍保持断开。

## 抓住短暂的窗口

bootloader 往往只给一两秒来打断 autoboot。经过网络和语言模型的一个来回可能就错过了。`console_expect_send` 在服务器里注册模式和应答。模式一出现在流里，应答就发出去。

## 执行命令

`console_exec` 先取当前末尾偏移，发送命令和控制台的换行符，等回显的那一行结束。然后等待提示符正则，返回两者之间的干净文本。每个控制台在配置里有默认提示符，调用方可以在每次调用时覆盖。

SSH 控制台连上时，它的 shell 还没有输出欢迎语和第一个提示符。这时发出的命令会把欢迎语当成自己的输出，所以一个会话的第一条命令会先等提示符出现（`Console.AwaitLogin`），最多等到会话开始后 10 秒：提示符和正则不匹配时，不能让命令一直等下去。如果命令自己的时限先到，就返回失败，什么也没有发送。

## 时间线和会话日志

每次控制权变化、agent 写入、break、exec、`expect_send` 和端口状态变化，都是 target 内存时间线里的一个事件。浏览器会显示它，所以人能清楚看到 agent 做了什么。

同样的事件，加上收到的每一行和每次写入，都追加到一个 JSON lines 格式的会话日志：`logs/<target>/<YYYY-MM-DD>.jsonl`。每次写入都记录是谁发的。agent 可以用 `get_log` 读日志。

搜索（`audit.Search`，见 [mcp-tools.md](mcp-tools.md#搜索日志)）从第一天的文件开头读起，把各块板子按时间合并，只保留最新的若干行和统计结果，所以占用的内存不随日志变大。搜索按行匹配，而日志条目不等于行：一行输出中间停顿超过 300 毫秒会写成两条，一条里也可能有很多行。所以先把它们拼好，正则看到的总是整行。两个 hub 上的板子不能合并，因为没有办法知道它们的时钟差多少。

崩溃（`internal/crash`）在输出进来的地方识别，就在控制台自己的 goroutine 上，依据是 ESP-IDF、Zephyr 和 Linux 固定会打印的文字。认出来后变成一个 `crash` 事件，所以时间线、日志和 `Status.last_crash` 都从同一处得到它。事件本身从时间线里挤出去以后，事件日志仍然记得每个控制台最近的一次；改设置后重建的设备沿用原来的事件日志。

`watch` 是一次持续几个小时的工具调用，而不是一个要反复查询的任务。MCP SDK 没有任务功能；能在后台等的客户端自己会在后台等；调用中断也不会丢东西，因为日志里全都有。`audit.Watch` 把日志条目送进和搜索相同的统计代码，而且在写入文件之前就送，所以磁盘满了也照样工作。条目要先经过一个队列：日志交出条目时自己是锁着的，而判断谁能读要去问 target，它这时可能正在写日志。每次 `Auth.Changed` 都会重新检查权限；设备重建后，按名字找到新的那个。它必须随 HTTP 请求一起结束（`endWithRequest`）：客户端走了以后，SDK 会让调用继续跑完，这对很快结束、会改动板子的调用是对的，但不适合一次长达 12 小时、还占着调用者 8 个名额之一的盯守。

日志写不进去时，不能看起来像板子没有输出。`audit.Log` 会保留最近一次写入的错误，直到又能写入为止（`Err`）；下一条会重新打开文件再写；这期间 `get_log` 开头会有一行警告。

## 写不了的文件夹

如果 benchhub 解压在当前账户不能写的地方（Program Files、管理员的文件夹），它照样能启动和运行，直到要保存东西时才失败。所以每次启动时，`App.checkFolders` 会往配置、日志、上传这三个文件夹各写一个小文件（`folder.Check`）：只有真的写一次才知道，因为权限位看不出 Windows 的访问控制列表、只读挂载或磁盘已满。`GET /api/v1/admin/health` 返回写不了的文件夹和各自会丢什么，位于写不了的文件夹里面的算同一个问题；网页在每个页面顶部向主人显示。正常的文件夹不再重复检查。已知有问题，或者保存、上传、写日志失败过时，每次请求都会重新检查，最多 5 秒一次，所以第一次失败后提示就会出现，修好后自动消失。这类失败是 `*folder.Error`，错误码为 `folder_not_writable`，因为怎么改请求都没有用。

## 配置和设备管理

第一次启动会写出一份配置，里面没有设备、没有 agent，主人有令牌但还没有密码（见下文的设置码）：可执行文件旁的 `benchhub.yaml`，如果当前目录已有 `./benchhub.yaml` 就用它。之后由网页管理设备：

- 管理 API（`/api/v1/admin/*`，只限主人）添加、修改和删除设备及其共享，修改设置，管理主人的账户和 agent；
- 每次修改都先校验（`config.NormalizeTarget`），再以 0600 权限原子地写入文件。

设备在运行时会变。target 注册表是可变的，由 `internal/app` 处理控制台：

- **添加：**构建设备的控制台，处于断开状态。
- **编辑：**停掉旧的控制台，等它们释放端口，再构建新的；如果设备原来是连接的，就把新的连上。时间线和控制台历史（环形缓冲区）会保留，浏览器的回滚内容不丢。持有控制权的人会失去它（`removed`）。如果只改了共享、操作说明或「benchhub 启动时连接」，就不动端口：设备继续运行，谁的控制权都不受影响（`sameButSettings`）。
- **删除：**停掉控制台并关闭 target。等待中的调用以 `removed` 失败，会话日志留在磁盘上。

正在看一个被修改设备的浏览器会收到 `reload` 消息并重新连接。

设备的**操作说明**（notes）是主人写给使用这块板子的人和 agent 的话（`config.Target.Notes`，最多 2000 个字）。它随 `acquire_control` 返回，因为所有写入工具都要先调用它；单独做一个工具，每个 agent 都要多占上下文，还可能忘了调用。每次接管都会发送，不只是第一次：benchhub 分不清这是 agent 的新会话还是上一个会话，而新会话还没读过。`target.Status` 只带 `has_notes`，因为网页会反复轮询它，agent 也会用它列出每块板子。只有主人能写，这样一个 agent 的错误不会变成下一个 agent 的指示；网页把它当纯文本显示。

## 空闲释放

停下不干活的持有者，否则会无限期挡住其他人。每次写入、break 和控制线变化都会刷新持有者的活动时间，作用于他在这块板上持有的所有资源；正在进行的操作也算活动。一个循环会在人没有活动达到 `idle_release`、agent 没有活动达到 `agent_idle_release` 后（两者默认都是 10 分钟；`0` 表示关闭），一并释放持有者在这块板上的所有资源，并记一个时间线事件。agent 也会被释放，因为只有 `operate` 的人拿不走 agent 的控制权，而忘了 `release_control` 的 agent 会挡住这块板。

## 更新

发布版就是 GitHub release（`docs/releasing.md`），所以更新程序不需要自己的服务器。`internal/update` 通过 GitHub 的 REST API 查询最新的 release（不带令牌每小时允许 60 次请求；benchhub 每天查一次，主人点击时再查），下载为本平台命名的压缩包，解包前用 release 的 `SHA256SUMS` 校验。程序靠改名替换：正在运行的文件改名为 `benchhub.old`（Windows 允许给正在运行的程序改名，但不允许删除），下次启动时删除；如果新文件移不进来，就把旧文件放回去。

`internal/app` 自己只负责查。安装由主人决定，经过 `/api/v1/admin/update/install`；agent 会像对待其他管理 API 一样以 `owner_only` 被拒绝。从某个 release 构建的版本，按 `git describe` 的命名（`v0.2.8-2-ga925d8a`、`v0.2.8-dirty`），算作那个 release：更晚的 release 会替换它，同一个 release 不会。其他开发版本（`dev`、单纯的 commit）会显示最新的 release，但不会安装。程序替换后，`cmd/benchhub` 像退出时一样关闭，再运行新文件：在 Linux 和 macOS 上原地 `exec`，保留进程 ID，方便服务管理器；在 Windows 上启动一个新进程。它会把原来已连接的设备传给新进程，新进程再把它们连上，因为 benchhub 平时启动时所有设备都是断开的。

## 组网

hub 可以互相连接，这样另一个 hub 的板子就以 `hub/board` 的形式使用（用法和信任模型见 [mesh.md](mesh.md)；设计见[第三阶段的设计说明](../superpowers/specs/2026-12-05-hub-mesh-design.md)）。板子所插的 hub 始终是它唯一的仲裁者：REST 和 WebSocket API 就是线上协议，板子所在的 hub 用同样的处理函数，也就是 `target` 里同样的权限和控制权检查，来处理转交来的请求，和本地请求一样。其他 hub 只负责转交。

- **身份。** hub 有一个 Ed25519 密钥，第一次启动时生成，保存为 `mesh.key`（`json:"-"`，从不出现在页面、日志或错误里）。它的 ID 是公钥 SHA-256 的前 16 字节，即 32 个十六进制数字，四个一组显示。`(*Config).EnsureMeshIdentity` 生成密钥，并用主机名生成默认名字；`LoadOrCreate` 和 CLI 会调用它，`Load` 从不调用，所以读一次配置不会凭空造出密钥。mesh 部分始终存在，所以每个 hub 都接受握手、记录请求。
- **名字。** hub 有一个名字（`^[a-z0-9][a-z0-9-]{0,31}$`，所以永远不会是板子路径），这只是它对自己的称呼；ID 才是它的身份。连接以对方 hub 的 ID 为键，并学习它的名字（`Options.OnLinkName`），`sameLink` 不比较名字，所以保存名字不会让连接重启。`api.SplitName` 拆分 target 参数：不带前缀的名字，或者以本 hub 名字为前缀的名字，是本地板子，永远不会离开本 hub；“只有一块板子时名字可省略”这条规则只数本地板子。
- **连接**（`internal/mesh/link.go`、`handshake.go`）。公共端口上的 `GET /mesh/v1/link`，升级为 WebSocket；里面是双向认证的 TLS 1.3（组网协议 4），双方各出示一张自己密钥的自签名 X.509 证书。接受方要求对方出示一张 Ed25519 叶证书，并从中取得发起方的 ID；发起方跳过证书链检查，改为要求叶证书的 ID 等于连接的 ID，否则在发出任何内容前就失败。然后双方各发一行 JSON（最多 1 KiB）：发起方的 `{name, web_port, proto, version}`（ID 从不出现在 JSON 里；两行里都有 `web_port`，网页只监听回环地址且对方不在本机时为 0，因为对方连不回来），以及接受方的结果：`accepted`、`pending`，或带原因的 `refused`。接受方按以下顺序判断：自己的 ID、格式不对的名字、自己的名字、不同的协议、`mesh.ignored` 里的 ID（都拒绝）；没有这个 ID 的连接（pending，这个 ID 成为一条请求）；连接已关闭（拒绝）；其他情况接受。只有 `accepted` 才继续建立 yamux 会话（每 15 秒保活，每个流 256 KiB 窗口，最多 256 个流）。发起方的第一个流是控制流（按行分隔的 JSON：带组网协议版本的 `hello`、路由、撤回）；其他每个流承载一次 HTTP/1.1 交换，可以升级为控制台 WebSocket，或者承载一条隧道（见下）。握手失败和新请求按远端地址限流（`auth.LinkTurn`，即登录限流）。两条自报同一名字的活动连接会在 `register` 时被拒绝，被拒的一方退避。有地址的连接会主动发起，退避从 1 秒到 60 秒；收到 pending 后，前 10 分钟每 5 秒再问一次，之后每 30 秒一次。依次尝试的地址：配置的地址、这个 ID 上次会话的源 IP 加上它报的网页端口、发现功能为这个 ID 最新听到的四个地址。双方同时发起时，保留由 ID 较小的一方发起的那条连接。只有连接当前的活动会话才处理代表请求：输给重复连接的会话，或者被摘下的会话，在关闭期间不代表任何人。
- **请求**（`pending.go`）。完成 TLS 的未知 ID 成为一条保存在内存里的待处理请求：ID、名字、地址、第一次和最后一次尝试时间。最多 16 条，每个源 IP 最多 2 条，最后一次尝试 15 分钟后过期；新请求在限流里算作一次失败的握手。接受时建立连接，并立即去连请求方；忽略时把 ID 加入 `mesh.ignored`，最多 256 个：满了以后，最早被忽略的 ID 会被移出。手动添加一个被忽略的 ID（页面、REST 或 `benchhub link add`）会解除忽略。
- **发现**（`discovery.go`，套接字选项在 `discovery_unix.go` 和 `discovery_windows.go` 里）。固定使用 UDP 7300 端口，带 `SO_REUSEADDR`。hub 在启动时以及之后大约每 30 秒，向 255.255.255.255 和每个网卡的广播地址广播 `{magic, v, id, name, web_port, version}`；接收方丢弃格式不对的包，最多读 512 字节，主机地址取自包的源地址，从不取自字段。附近列表的条目 90 秒后过期，最多 64 条，每个源 IP 最多 2 条（该主机最新的），所以一台主机广播编造的 ID 或端口也填不满它。只有当一条广播带来这个 ID 之前没听到过的源 IP 时，才会唤醒等待中的连接，所以重复广播缩短不了连接的退避。只有网页服务监听非回环地址时（`Node.SetWeb`，应用在开始监听和监听地址变化时调用）并且 `mesh.discovery` 不是 false，发现功能才运行；绑定失败只记一次日志，不会让 hub 停下。它只是线索：信任来自密钥。页面添加附近的 hub 时，走的是和处理请求相同的确认流程（核对完整 ID），不带它被听到时的地址；附近列表里的名字如果另一个 hub 也在用，会被标出来。
- **路由**（`routes.go`，一张纯数据表）。hub 宣告的是 hub，而不是板子，所以没有共享给任何人的板子连名字都不会出现。路由是一个路径向量（类似 BGP 的 AS path），带着起点的 ID、它的 MCP 工具组和版本。路径里包含本 hub 或长度超过 16 的路由会被丢弃，一个相邻 hub 最多发 256 条。每个名字的最佳路由是路径最短的那条，长度相同时选名字排序靠前的相邻 hub，这样每个 hub 的选择都一致。变化每 200 毫秒批量发送一次，连接建立时以及每 5 分钟发送完整的表；连接断开时撤回它宣告过的路由。只要任何地方有两个 ID 用同一个名字，这个名字就处于冲突状态，对它的请求以 `mesh_conflict` 失败，这样调用方永远不会落到错误的板子上。
- **请求转交。** 三种角色：**入口**（调用方登录的 hub）、**中继** hub 和**板子所在的 hub**。在认证中间件里，`api.Server.forward` 用 `httputil.ReverseProxy` 经 `Remote.Transport(principal, hub)` 发送 `/api/v1/targets/{hub/board}/…`，控制台 WebSocket 也一样；入口自己的 `agentMayUse` 先运行，所以入口的主人给 agent 关掉了烧录，在所有地方都是关的。`/api/v1/admin/…` 永远不转发。transport 拒绝 benchhub 自己、回环 GDB 端口上的人，以及从别的 hub 来的调用方，并设置 `Benchhub-Mesh-Kind`（入口的主人为 `human`，否则为 `agent`）、`-Agent`（agent 的 ID）、`-Name`，以及（对仍保留着被删除通知的 agent）`-Gone`（见“被删除的 agent”）；没有哪个头说明请求来自哪个 hub。公共端口会从每个请求里删掉所有 `Benchhub-Mesh-` 开头的头，所以浏览器和 agent 无法发送它们。发给相邻 hub 的请求走它那条连接上的一个流。发给其他 hub 的请求走通往它的**隧道**（`tunnel.go`）上的一个流，没有隧道时先打开一条：入口按通往那个 hub ID 的路由（`table.lookupID`），在通往下一跳的连接上打开一个流，发送 `CONNECT <id>.tunnel`，带 `Benchhub-Mesh-Hops: 1`。中继（`Node.relay`）只接受来自连接当前活动会话、且连接没有关闭的 CONNECT；它拒绝没有路由的目标（`mesh_unreachable`），拒绝下一跳就是发来它的相邻 hub、或者会超过 `MaxPath` 个 hub 的隧道（`mesh_loop`），然后在通往下一跳的连接上打开一个流（计入那条连接的 256 个，超过就是 `mesh_busy`；同一个发来请求的相邻 hub 的隧道在一条下游连接上最多占 128 个，即 `maxRelayed`），把计了跳数的 CONNECT 发过去，再不看内容地双向转发字节。板子所在的 hub 回答 `200`，在这个流上运行 `acceptHandshake`；入口运行 `dialHandshake`，以那个 hub 的 ID 作为 `wantID`，所以自己冒充终点作答的中继过不了 TLS，而板子所在的 hub 从入口的密钥得到它的 ID。终点拒绝自己的 ID、隧道来自的那个相邻 hub、格式错误的名字或自己的名字、别的协议、被忽略的 ID，以及它没有路由的 ID，并用入口的路由名字（`lookupID`）而不是它 hello 里的名字来称呼它。每个 hub ID 只保留一条隧道（新的替换旧的），总共最多 256 条（`maxTunnelsIn`），每个带来隧道的相邻 hub 最多 64 条（`maxTunnelsPerLink`）；超过上限时，`admitLocked` 关闭那组里没有流最久的一条，只有每条都有流时才拒绝。`decide` 里检查一次，插入隧道时再检查一次。之后隧道里跑 yamux，和连接上一样，只是没有控制流：每个流一次 HTTP 交换，同时最多 256 个。入口给每个 hub 只保留一条隧道，由一个请求负责打开，其他请求等它；一分钟没有它自己的流就关闭（先从表里拿掉，恰好在关闭时拿到它的请求会再开一条）；终点打开的流一律被重置。终点关闭两分钟没有流的隧道。隧道里的 CONNECT 会被拒绝。经连接或隧道到达的每个请求（`Node.dispatch`）都来自另一端的 hub：连接或隧道必须仍是当前活动的那个，`auth.Remote` 用那个 hub 的 ID 和名字构建 principal（设置 `OriginID` 和 `Origin`，类型是 `human` 或带 agent ID 的 `agent`，名字按主人和 agent 的规则检查；永远不是本 hub 的主人，永远不能用蓝牙），由 `api.Server.MeshHandler` 处理：一个允许列表，包含板子的路由、控制台 WebSocket、`GET /api/v1/targets` 和 `/mcp`，没有登录、票据、管理、设置、更新、端口、继电器或蓝牙。它的回复把板子命名为 `lab-b/imx`，所以从回复里复制的名字能再次找到同一块板子。组网流的 `RemoteAddr` 永远不是回环地址，所以 `auth.IsLocal` 对它不可能为真。被拒绝的隧道记进活动日志，同一个相邻 hub 和原因 10 分钟内一条。
- **权限。** 对设置了 `OriginID` 的 actor，`target.Level` 给的是 `Access.Hubs`（板子的 `share.hubs`）里这个 ID 的级别，没有就给 `Access.Others`（`share.others`，默认 `none`），agent 仍然最高 `operate`。`OriginID` 是入口，由请求所经连接或隧道的密钥证明。`config.CheckShare` 拒绝共享给本 hub 自己的 ID。
- **共享的标签。** 共享里的 `name` 只是标签，权限只认 ID。应用的 `labelLoop` 每 2 秒取一次节点能到达的 hub 的名字（`Node.Hubs`，不含冲突中的名字）和连接学到的名字，连接学到新名字时也会取一次；`config.RelabelShares` 写入这些名字，只有标签确实变了才保存文件。`Target.Revision` 不包括标签，所以改标签不会让正在打开的编辑器保存时冲突。
- **列表。** 入口上的 `GET /api/v1/targets` 返回本 hub 的板子，再并发地向每个能到达的 hub 询问这个调用方能看到的板子，每个 hub 等 3 秒，每个回答按调用方缓存 2 秒，并发请求会合并（`api.Fanout`）。每个条目是一个 `api.Board`，即带 `hub` 和 `path` 的状态。没有应答或处于冲突中的 hub 在 `GET /api/v1/mesh/hubs` 里，hub 的 ID 只给主人看。
- **MCP。** `internal/mcpserver/mesh.go` 里有一个接收端中间件，查看 `tools/call` 的原始参数，看是不是本 hub 知道带 `target` 参数的工具。对另一个 hub 的板子，它拒绝 `ble` 组，以及在入口关闭或板子所在的 hub 没有宣告的组（`tool_off`，写明 hub），把 `target` 改写为不带前缀的名字，再经 transport 向板子所在 hub 的 `/mcp` 发一个 `tools/call`，用 MCP `2026-07-28`，这个版本不需要握手。那个 hub 的组网 MCP 处理器从请求 context 里取 principal，按它自己的工具组构建；结果原样返回。`list_targets` 像 REST 列表一样合并板子，最后列出没有应答的 hub；过滤条件（`api.BoardFilter`）用不到某个 hub 的板子时，不去问那个 hub。入口提供的工具组，是它自己硬件的工具组加上能到达的 hub 宣告的工具组，以它自己的主人没有关闭的为限。
- **背压。** 除了板子所在 hub 上的环形缓冲区，什么都不缓冲。每一跳都用固定大小的缓冲区复制流，yamux 给每个流单独的窗口，所以慢的读者只把压力推回自己在那个环形缓冲区里的游标，别人都不用等；落后一整圈的读者得到 `lost`，和本地一样。
- **故障。** 没有路由或者流断了，在入口是 `mesh_unreachable`（502）；在板子所在的 hub 上，请求的 context 结束。节点按 ID 记着每个 hub 从什么时候开始无法到达（`Node.Lost`）；`internal/app` 的宽限循环对 `OriginID` 是无法到达超过 `mesh.holder_grace`（2 分钟，最多 1 小时）的 hub 的 actor 调用 `Target.ReleaseWhere`，释放他们持有的东西并记一条时间线。`target` 对连接一无所知。
- **被删除的 agent。** agent 被删除或换了令牌时，`App.RemoveAgent` 和 `App.NewAgentToken` 调用 `Node.AgentGone`（`gone.go`），它记下这个 agent 的 ID 和这条通知的编号（最多 64 个，每个保留本 hub 的 `agent_idle_release` 那么久，关闭时为 10 分钟），并按 ID（`<id>.id.mesh`）经连接或隧道向路由表里的每个 hub 发送 `POST /mesh/v1/agent-gone`，内容为 `{"agents":[{"id","seq"}]}`，同时最多发给八个 hub。编号是以 Unix 纳秒计的时间，但总比本 hub 上一个编号大，所以时钟往回调时它也照样增大。还没收到的 hub 在再次能到达时，以及每 5 秒，会再试一次。通知保留期间，这个 agent 的每个请求都在 `Benchhub-Mesh-Gone` 里带上这个编号，接收方的分发器把它放进 principal（`Actor.GoneSeq`，只限 agent，必须是正数）。接收方的分发器把通知当作来自连接或隧道另一端的 hub，从不听信内容里的说法，并调用 `Options.OnAgentGone`：`auth.RemoteAgentGone` 记下 `(hub ID, agent ID)`、编号和一个本地计数（每个 hub 最多 64 条，总共最多 1024 条，最早记下的先忘掉），于是这个 agent 在此之前构建、且在通知之前发出（`GoneSeq` 小于编号）的每个 principal 都不再 `Current`，它的控制台流在下一次 `Auth.Changed` 时结束；之后构建的，或者在通知之后用新令牌发出的（即使通知后到），都不受影响。编号已记过或更小的通知会被忽略。然后 `internal/app` 用 `Target.ReleaseWhere` 释放这个 agent 持有的东西，只释放用通知之前发出的请求取得的控制权，并记一条时间线和一条组网活动。
- **审计。** 板子所在 hub 的会话日志就是记录；actor 带着它所属 hub 的 ID 和名字（`claude@lab-a`）。入口和中继 hub 不记录操作。每个 hub 把自己的组网活动（连接建立和断开、被拒绝的握手和隧道、连接请求、发现功能的问题、冲突、被释放的持有者）写到 `logs/_mesh/<day>.jsonl`，显示在 **设置 → 组网**（Settings → Mesh）里。
- **管理。** `GET`/`PUT /api/v1/admin/mesh`（名字、ID、发现、持有者宽限期、连接、hub、`pending` 请求、`nearby` hub）、`POST /api/v1/admin/mesh/links` `{id, address?, off?}`、`PUT`/`DELETE /api/v1/admin/mesh/links/{id}`、`POST …/pending/{id}/accept` 和 `…/ignore`，以及 `GET /api/v1/admin/mesh/activity`，都经过 `api.MeshManager`；`{id}` 用 `config.ParseHubID` 解析。`internal/app` 校验、保存，再调用 `Node.SetConfig`，立即生效。hub 总得有名字：`PUT` 拒绝 `name: ""`。`benchhub mesh [name NAME]` 和 `benchhub link add|list|rm` 在 benchhub 停止时编辑文件（`mesh` 和 `link list` 随时可以打印）。

## 安全

| 调用方 | 如何识别 | 能做什么 |
|---|---|---|
| 没有凭据的任何人，包括工作台电脑上的浏览器 | 无：除了 `/`、静态文件、`POST /api/v1/login`、`GET`/`POST /api/v1/setup` 和组网连接（它有自己的密钥认证）之外，每个 HTTP 请求都回答 `401` | 什么都不能做；工作台电脑没有特殊权限 |
| hub 的主人 | 用密码登录得到的会话，或者主人的令牌，从任何机器 | 一切，包括管理 API；在每块板上都是 `manage`；蓝牙；调试器 |
| 本 hub 的 AI agent | 它自己的令牌 | 板子的 `agents` 级别（`none`、`view` 或 `operate`，默认 `operate`）；主人打开 `ble` 工具组时可以用蓝牙；永远不能用管理 API（`403 owner_only`） |
| SSH 登录（`ssh -p 7322 <device>@<bench-pc>`，或 `<device>/<console>`），在设置里打开前是关闭的 | 主人的密码、主人或某个 agent 的令牌，或者 `owner.ssh_keys` 里的公钥 | 这个主人或 agent 通过 HTTP 能做的事；本机通过 SSH 也没有特殊权限 |
| 工作台电脑前的人，只在设备的回环 GDB 端口上 | 一个连到 `127.0.0.1` 上某个端口的 TCP 连接，端口由已连接的探针设备打开（`internal/app/debug.go`）；GDB 无法登录，所以没有凭据，这是主人的决定 | 主人持有整块板时，以板子持有者的身份接入调试器；否则以保留的 actor `local`（`auth.LocalAdmin`）接入，它算作主人，所以只在没有任何人持有这块板任何部分时才行（agent、其他 hub 的调用者，或只持有部分控制台的主人，都会让它被拒绝）；任何 HTTP 请求都不会是这个 actor |
| 另一个 hub 的主人或 agent（`claude@lab-a`） | 经过一条连接到达的请求，连接对方是本 hub 已连接的 hub，它证明自己持有连接所指 ID 的密钥（TLS），而且本 hub 的主人添加过这个 ID；或者经过已连接 hub 之间的隧道到达，隧道自己的 TLS 证明另一端 hub 的密钥（见“组网”） | 板子的 `share` 给那个 hub ID 的级别，没有就用 `share.others`（默认 `none`）；agent 最高 `operate`；在这里永远不是主人，永远不能用蓝牙；只能用板子的路由，永远到不了管理 API |

主人是配置里的 `owner: {name, password_hash, token, ssh_keys}`，每个 agent 是 `agents` 里的 `{id, name, token}`（`internal/config/owner.go`）。主人的名字只用于显示，出现在本 hub 和其他 hub 的时间线里；为空时用 hub 的名字。agent 的 ID 是 32 个随机十六进制数字，添加时生成，永不改变；它的名字（1 到 32 个小写字母、数字、`.`、`_` 或 `-`）在 hub 内唯一，可以改。名字 `local` 和 `benchhub` 保留给回环 GDB 端口上的人和 benchhub 自己，它们还带着 actor ID `local` 和 `system`，所以永远不会被当成主人。只有主人有密码，以 bcrypt 哈希保存。主人的账户在 **设置 → 账户**（Settings → Account）、`PATCH /api/v1/admin/owner`、`POST /api/v1/admin/owner/token`、`benchhub password` 和 `benchhub token` 里修改；agent 在 **设置 → AI 工具**（Settings → AI tools）、`/api/v1/admin/agents` 和 `benchhub agent add|list|token|rename|rm` 里管理。这些命令直接改文件，benchhub 运行时会拒绝执行，`agent list` 除外。删除一个 agent 或给它换令牌，它打开着的东西会立即结束：流、票据和 SSH 会话。删除还会释放它在本 hub 板子上持有的控制权，并关闭它的蓝牙连接。被删除的 agent ID 会开始一个新的纪元（`auth.Principal` 带着它），所以旧 agent 的票据或流永远不会变成之后同一 ID 的 agent，而同一 ID 只有手改文件才会再出现。

每个 hub 有多个用户的那些版本留下的文件，会在加载时转换一次（`config.convertLegacy`）：第一个身为人的管理员成为主人，保留原来的密码、令牌和 SSH 公钥；agent 保留名字和令牌，并得到 ID；其他人和所有授权都被丢弃；板子的 `access.mesh` 变成 `share.others`，它的 `agents` 取任何一个转换过来的 agent 在它上面能做的最多的事（它原来的默认级别，没有 `access` 段时是 view，再按那个 agent 的授权提高），最高到 operate；没有密码的管理员经过设置后保留令牌（`owner.keep_token_at_setup`）；名字里的 `@` 和 `/` 换成 `-`；连接的 `users` 和组网里跟随改名用的条目被删掉。之后文件按新格式保存。带旧的 `tokens:` 或 `ssh_authorized_keys:` 部分的配置在加载时会被拒绝，提示信息指向 [linux-service.md](linux-service.md)。

会话（`POST /api/v1/login`，请求体 `{password}`，`bhs_…`，由页面和 `benchhub login` 创建）从最后一次使用起持续 7 天，重启后仍然有效：配置文件旁的 `sessions.json`（权限 0600）只保存每个密钥的 SHA-256、会话开始时所用密码的一个标记，以及创建和最后使用时间；创建或结束会话时保存，最后使用时间最多每分钟保存一次；文件缺失或损坏就当作没有会话，记一次日志，不算致命错误。设置新密码会结束所有会话；设置密码的那个页面会在回答里拿到一个新会话。在 benchhub 停止时改了密码，下次启动时会话也会结束。会话永远不能当 SSH 密码用，否则日志里看到的一个会话就能换来硬件上的 shell。密码登录，不管来自页面还是 SSH，同时最多进行四次 bcrypt 比较；失败后，来自那个地址的下一次尝试要等 250 毫秒，每次加倍，最长 5 秒（`internal/auth/throttle.go`）。这里的地址指一个 IPv4 地址（写成 IPv4 映射的 IPv6 形式也算同一个），或一个 IPv6 /64，所以一台主机在自己的地址块里换 IPv6 地址也不能冒充很多地址。在达到全 hub 上限之前，一个地址的失败不会拖慢别的地址。全 hub 上限是最多 30 次未完成的尝试，每 2 秒释放一次，用来挡住分散在很多地址上的猜测。单个地址自己达不到这个上限（前 7 次之后它每 5 秒只能试一次）；三个地址全速猜一段时间，或者五个新地址一起猛发一批，就能达到。达到上限期间，整个 hub 每 2 秒只有一次尝试，主人的也包括在内：这时主人不管从哪个地址登录，都要排队等最多 30 秒，或者像猜密码的人一样被拒绝，直到猜测停止。每次尝试在开始前先排队，所以一起发来的尝试会一个接一个地进行；排下一个队时，还在进行中的尝试按失败计算，所以一批尝试的间隔就像每次都失败了一样。成功会清除它自己地址的失败记录，并归还它占用的全 hub 名额。排队要等 30 秒以上的尝试会立即以 `ErrTooManyAttempts` 拒绝：REST 回答 `429 too_many_attempts` 并带 `Retry-After`，SSH 像密码错误一样认证失败，并记一条写明地址的警告日志。

`auth.FromRequest` 只认两种凭据：带主人或 agent 令牌、或者带会话的 `Authorization: Bearer`，以及 WebSocket 票据（见下文）。`X-Benchhub-Local` 头已经没有任何意义；组网 transport 仍会从转交的请求里删掉它，免得旧版本的 hub 上当。

### 主人的密码：设置码

如果一个 hub 的主人没有密码（`internal/app/setup.go`），就没法从页面登录，所以它提供初始设置。初始设置需要时，benchhub 在每次启动时、以及每次重新需要初始设置时生成一个设置码：12 个字符，取自不含 `0`、`O`、`1`、`I` 和 `L` 的字母表，显示为 `ABCD-EFGH-JKMN`；输入时不区分大小写，忽略空格和横线（`auth.NewSetupCode`、`NormalizeSetupCode`）。

- **设置码出现在哪里：**标准输出一次；配置文件旁的 `setup-code.txt`（权限 0600，设置完成后删除）；启动器打开的地址的片段部分（`http://localhost:7300/#setup=CODE`，它永远不会到达服务器或服务器的日志）；Windows 上托盘菜单的 **Show setup code**。运行日志里的设置提示不带设置码（“… enter the setup code from setup-code.txt next to the configuration to set the owner's password”）：`benchhub.log` 可能对其他账号可读，而日志器会复制到控制台，控制台上已经有过一次设置码了。任何响应、错误或日志行里都没有设置码。
- **`GET /api/v1/setup`** 回答 `{"needed": bool}`，从不返回设置码。**`POST /api/v1/setup`** `{code, password}` 在不需要初始设置时以 `409 setup_done` 拒绝。设置码用常量时间比较，错误的设置码算作该地址的一次登录失败（见上面的限流）。密码至少要有 `MinPasswordLength`（8）个字符。初始设置一次只运行一个，所以两个同时进行的设置恰好有一个成功。成功后设定密码，并给主人换一个新令牌，因为持有旧令牌的人并不知道设置码；然后保存配置，删除文件，在运行日志里记一行（“the owner's password was set with the setup code”），并像登录一样回答 `{token, actor, owner}`，页面立即处于登录状态。
- 在 benchhub 停止时运行 **`benchhub password`** 也能完成初始设置。
- 当 `GET /api/v1/setup` 说 `needed` 且页面没有保存的凭据时，页面显示设置对话框；`#setup=` 会预先填好设置码，随后从地址栏里去掉。

`auth.IsLocal` 不授予任何权限。只有页面监视器（`internal/app/page.go`）调用它，用来告诉启动器和托盘这台机器的浏览器里已经开着页面，这样重启时不会再开一个标签页。它的每项检查各挡住一种攻击：
- 回环对端地址挡住其他机器；
- `Host` 检查挡住 DNS 重绑定，也就是恶意网站把自己的域名指向 127.0.0.1；
- 如果有 `Origin`，它必须与 `Host` 一致，这挡住其他网站的页面。

WebSocket 用一次性、有效期 30 秒的票据认证，票据通过已认证的 API 获取。同源检查同样适用。

其他措施：
- 密钥由 `crypto/rand` 生成，用常量时间比较。更换令牌（**新令牌**（New token）、`benchhub token` 或 `benchhub agent token`，或者初始设置）立即生效：旧令牌不能再登录，用它打开的流、票据和 SSH 会话也会结束（“the token this connection signed in with was replaced”）。令牌登录得到的 principal 为此保存令牌的 SHA-256，从不保存令牌本身。
- benchhub 提供的是明文 HTTP，所以密码在局域网上以明文传输。它不加 TLS：[linux-service.md](linux-service.md) 给出的办法是 SSH 隧道和 TLS 反向代理。
- benchhub 默认监听局域网（`0.0.0.0:7300`），这样远程 agent 才能连上。它绝不能暴露到互联网上：控制台通常是 root shell。
- 设置里可以把监听范围缩小到 `127.0.0.1`，或者机器上的某一个地址（有线局域网，而不是 VPN）。监听某一个非回环地址时，benchhub 还会在 `127.0.0.1` 上打开同一个端口：`http://localhost:7300/` 在本机上照样能用，启动器和托盘把你带到的就是这里，设置码也在这里填写；没有它，本机访问页面就只能用局域网地址。SSH 服务器也移到同一个地址上。
- SSH 服务器默认关闭，所以除非有人需要 SSH，工作台只开一个端口。设置可以在 benchhub 运行时修改任一端口：先打开新端口，所以端口被占用时什么都不变；然后关闭旧端口和它上面的连接。
- 网页使用严格的 Content-Security-Policy。

## 网页的语言

页面可以用英文或中文：顶栏的地球菜单（Auto 跟随浏览器），登录和初始设置对话框里也有同样的选择。浏览器把选择保存在 `localStorage` 里。页面自己的文字会变，服务器的错误信息也会变，页面在显示它们的地方进行翻译（`app.js` 里的 `tServer`）：服务器始终写英文，所以 agent、日志和 API 保持一种语言。设备名、主人和 agent 的名字、路径、控制台输出和日志条目保持原样。

添加一种语言：

- `internal/webui/static/i18n.js` 为每种语言放一张表，以英文原文为键，`{name}` 占位符原样保留。
- `app.js` 把显示的每段文字都包在 `t("…")` 里，带值时写成 `t("… {name} …", { name })`；放在表里的英文用 `tKey("…")` 标记。`registerPage` 和 `translatePage` 只用于 `index.html` 的静态文字。
- `internal/webui/static/server-i18n.js` 翻译服务器的错误：`messages` 以错误的 Go 格式字符串原文（`errors.New`、`fmt.Errorf`）为键，其中的 `%s`、`%q`、`%d`、`%v`、`%w` 依次变成 `{1}`、`{2}`……；`%w` 和 `%v` 的内容会再翻译，包装成 `outer: inner` 的错误会逐段翻译。没有模板覆盖的消息保持英文，前面加一行说明它的 `code` 是什么意思（`codes`）。如果某个键在服务器代码里已经不存在，测试会失败，这样改过的消息会重新翻译。
- `internal/webui` 里的 Go 测试会读这两个文件：`app.js` 显示的每段文字都经过 `t`，每个键都有翻译。添加一张表，再把这种语言加到 `index.html` 的菜单里。

## 包

| 包 | 职责 |
|---|---|
| `internal/stream` | 环形缓冲区、控制台端口循环、去除 ANSI、expect / expect-send / exec |
| `internal/target` | target、控制权仲裁、时间线、设备操作 |
| `internal/drivers/serial` | 通过 go.bug.st/serial 访问串口 |
| `internal/drivers/sshconsole` | 通过 SSH 在板子上开 shell |
| `internal/drivers/gdbrsp`、`internal/drivers/proc` | GDB 远程协议客户端，以及把 GDB 服务器作为子进程运行的辅助代码；两个探针驱动共用 |
| `internal/drivers/jlink` | SEGGER J-Link：GDB Server 监管、GDB 远程协议客户端、Commander 脚本、RTT 控制台 |
| `internal/drivers/openocd` | 把 OpenOCD 作为 GDB 服务器，用于 ST-Link、CMSIS-DAP、ESP32 等探针 |
| `internal/drivers/esptool` | 乐鑫的 esptool：找到程序、拼参数、收集输出 |
| `internal/firmware` | 把固件镜像（Intel HEX、二进制、ELF、S-record）读成内存段，再写成 Intel HEX |
| `internal/drivers/relay` | 作为电源开关的 USB 继电器板：LCUS 串口继电器、USB HID 继电器 |
| `internal/drivers/ble` | 电脑的蓝牙适配器作为低功耗蓝牙中心设备：扫描、连接、GATT 读写、通知 |
| `internal/bluetooth` | 工作台的低功耗蓝牙连接：发起者、上限、空闲关闭、通知、活动 |
| `internal/xfer` | Kermit 和 YMODEM 发送端（以及给模拟板子用的 bootloader 式接收端） |
| `internal/uploads` | 上传的文件：烧录用的固件、给 bootloader 的镜像 |
| `internal/sshserver` | 让人用自己的终端通过 SSH 访问控制台 |
| `internal/client` | `benchhub` 命令的客户端子命令（`list`、`exec`、`attach` 等）用的 REST 和 WebSocket 客户端；没有自己的规则 |
| `internal/auth` | 主人的密码和令牌、agent 的令牌、浏览器会话、WebSocket 票据，以及其他 hub 调用者的 principal |
| `internal/audit` | 会话日志：写入、搜索和盯守 |
| `internal/crash` | 从控制台输出里识别崩溃 |
| `internal/folder` | benchhub 能不能写自己的文件夹，以及写不了时的错误 |
| `internal/update` | 最新的 GitHub release：下载、校验、替换程序 |
| `internal/mesh` | 到其他 hub 的连接（发起、接受、握手、yamux 会话、连接请求、局域网发现）、路由表、把请求送到其他 hub 的 transport、通往非相邻 hub 的隧道和承载它们的中继、入站分发器，以及组网活动事件 |
| `internal/api` | REST 和 WebSocket；其他 hub 板子的转交、列表扇出，以及处理经组网到达请求的 `MeshHandler` |
| `internal/mcpserver` | MCP 工具（官方 Go SDK，无状态的 streamable HTTP）；其他 hub 板子的工具调用转交 |
| `internal/webui` | 内嵌的浏览器界面 |
| `internal/app` | 从配置到运行中服务器的组装 |
| `internal/fakedev` | 伪终端上的模拟板子和模拟继电器板，以及模拟蓝牙适配器和外设，用于测试和演示 |
| `internal/fakessh`、`internal/fakejlink` | 模拟的 SSH 板子和 J-Link 工具，用于测试和演示 |

`internal/mesh` 只把 HTTP 当作流上的字节和几个头。它导入 `auth`（构建远程 principal）和 `config`，从不导入 `target`、`api` 或 `mcpserver`。`api` 用自己的类型定义它需要的 `Remote` 接口（`Self`、`Hubs`、`Transport`），`mcpserver` 通过它的选项使用同样的东西，由 `internal/app` 把 `*mesh.Node` 适配过去，所以两个传输层都不导入 `mesh`。`target` 只通过 ID（`Actor.OriginID`、`Access.Hubs`）和名字（`Actor.Origin`）知道其他 hub，另外有 `ReleaseWhere`；对连接和 HTTP 一无所知。
