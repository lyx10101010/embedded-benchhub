# 设计

[English](../design.md)

benchhub 跑在硬件旁边，是唯一打开硬件的进程。人通过浏览器访问它，AI agent 通过 MCP 访问它。双方看到的是同一个字节流。谁能写入，取决于谁持有控制权，以及用户在这块板子上有什么权限。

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
- **规则。** 开关电源需要整块板（能操作这块板的人需要所有控制台的控制权；当所有资源都空闲或已归自己时，人会顺手拿到；只能查看的用户能看到状态），并且设备已连接。断电重启中途失去控制权，仍会把电源重新接通。
- **Bootloader。** MCP 工具 `power_cycle` 可以在服务器内等待一个模式并回复（`expect`、`send`），因为 autoboot 的窗口比 agent 下一次调用的间隔还短。

测试用 `fakedev.Relay`，这是伪终端上的一块模拟 LCUS 继电器板，会切断模拟板子的供电。

## 低功耗蓝牙

工作台电脑的蓝牙适配器是整个工作台的工具。benchhub 把它当作中心设备使用，agent 就能像人拿手机一样，和范围内的任何设备打交道（`internal/bluetooth`，驱动在 `internal/drivers/ble`；用法见 [ble.md](ble.md)）。

- **是工具，不是某个设备的资源。** agent 用蓝牙检查正在开发的设备：工作台上的板子，或者从没添加过的开发套件。v0.1.0 把适配器绑在一个设备上，这个设备得先设置好，而且只能连接它。这样 agent 碰不到陌生人的设备，但每个新设备都要改配置。现在连接按地址打开，地址来自扫描结果。
- **默认对 agent 关闭。** 能碰到范围内的每部手机、手表和门锁，这得由所有者决定。`ble` 工具组在 `mcpserver.DefaultOff` 里。工具组关闭时，REST API 会以 `tool_off` 拒绝 agent（`api.agentMayUse`），所以藏起来的 MCP 工具不能靠改调 REST 接口绕过去。agent 的说明里要求只连接用户问到的设备。
- **按用户授权。** 适配器属于电脑，所以蓝牙不是板子上的一个级别。每个用户有一个 `ble` 开关（默认关）；管理员始终可以用。每个蓝牙接口和工具都先检查它，没有就回答 `forbidden`（`api.ErrNoBluetooth`）。对 agent 来说，还要打开工具组。
- **连接有所有者。** 谁发起连接，连接就归谁。只有所有者能写、订阅和断开。其他人可以读，就像谁都能读控制台一样。人可以断开任何连接，就像人可以收回控制台的控制权一样。设备的控制权与此无关：蓝牙不用设备的任何端口，所以不需要连接任何设备。
- **按地址命名。** 适配器拒绝对同一个地址建第二个连接，所以地址就是连接的名字，agent 不需要记连接 ID。`ble_connections` 列出打开的连接，给忘了自己连过什么的 agent 用。
- **有上限。** 最多四个连接。所有者 10 分钟没有调用的连接会被关闭，免得忘掉的连接占着别人需要的设备。关闭原因会保留，在所有者下一次调用时返回。
- **状态在服务器里。** MCP 是无状态的，所以连接由 hub 保存。通知进入一个有上限的列表（每个设备 1000 条），带序号，像读控制台输出一样用 `since` 读；落后的读者会被告知丢了多少条。`idle` 把一阵连续的通知收进一次调用。
- **断开本身就是线索。** 设备断开连接时，hub 记下原因，并在蓝牙活动日志里加一条。和板子的控制台输出放在一起看，就能看出复位或崩溃。活动日志写进会话日志的 `_bluetooth` 下，这个名字不可能是设备名。
- **库。** `tinygo.org/x/bluetooth` 不用 cgo 就能调用 WinRT 和 BlueZ，所以 Windows 版本仍然可以交叉编译。它的调用无法取消；驱动在一个 goroutine 里等待调用结束，调用方的 context 结束时就不再等。这个库不做配对，所以 benchhub 也不做。macOS 需要 cgo，所以那里只有一个空实现，没有蓝牙页面。

测试用 `fakedev.Radio` 和 `fakedev.Peripheral`：内存里的适配器和设备，带电量，还有一个 UART 风格的服务，把写进去的内容作为通知发回来。

## 一个设备上的多个控制台

target 的控制台是一个列表：板子的串口控制台和一个 SSH shell，或者两个串口，都属于同一个设备。每个控制台单独持有，整块板就是所有控制台加起来（见“写入：人优先的控制权”）。设备页面的控制台标签（`#/devices/<name>/consoles`）用一个表单编辑这个列表：每个控制台是一个设置对象，切换控制台时先把表单存进它的对象。第一个控制台是 agent 和页面的默认控制台。控制台的环形缓冲区和保存的密码按名字跨编辑保留；控制台标签给控制台改名时，页面会发送原来的名字（`renamed_from`，不保存），这样它们会跟着控制台走。一个设备的两个串口控制台不能用同一个端口。

## 人自己的调试器

调试探针的 GDB 服务器只接受一个调试器，那就是 benchhub。`Probe.Attach` 把它交出去：benchhub 关掉自己的连接，返回一个给人的 GDB 用的连接，并在释放函数重新连上之前，以 `ErrDebugger` 拒绝其他所有探针操作。`Target.ServeDebugger` 在外面套上控制权规则（接入时顺手拿下整块板，只限人：agent，或者对这块板没有 operate 权限的人，会被拒绝；失去其中任何一部分，会话就结束）并转发字节。顺手拿取从不从别人手里拿，所以只要别人持有这块板的任何部分，接入就会被拒绝，有 manage 权限的用户也一样。要强行调试，这个用户先有意接管整块板（页面上的 **接管整块板**（Take the whole board），需要确认；SSH 里按 Ctrl-] 再按 `w`；或者 `benchhub take <device>`），然后再接入。

有两条路可以走到这一步，都不是网络上开放的端口，因为 GDB 协议没有登录，又能控制芯片：

- 每个已连接、带调试探针的设备有一个回环端口（`internal/app/debug.go`），给坐在工作台电脑前的人用。这是唯一不需要登录的地方，是所有者的决定：GDB 无法登录，所以当板子的持有者是本 hub 的人（类型 `human`，没有来源 hub）并持有整块板时，连接以这个持有者的身份接入；其他情况下都以保留的 actor `local`（`auth.LocalAdmin`）接入（`Target.ServeLocalDebugger`）。这台机器上的任何程序都能用这个端口。`local` 顺手拿取整块板，所以只要 agent、其他 hub 的用户或者只持有部分控制台的人占着这块板的任何部分，它就会被拒绝：不会有人被记成一个他没资格启动的调试器的发起人，也不会有谁的持有范围被扩大。端口只在 `127.0.0.1` 上；设备的 **供人使用的 GDB 端口**（GDB port for people）设为 `-1` 就关闭它。
- `internal/sshserver` 里的 `direct-tcpip` 通道，给其他所有人用，身份是他们登录时的 actor。SSH 服务器只转发到主机名 `gdb`，也就是 SSH 用户名所指的设备，拒绝其他所有目的地。

## 工具组

MCP 服务器是无状态的，`mcpserver.Handler` 为每个请求挑选服务器：每种工具组组合一个，第一次用到时构建。`internal/app` 根据配置算出这个组合（一个工具组需要有对应的硬件，在某个设备上，或者蓝牙在系统上；并且要开启：不在 `mcp_tools_off` 里，默认关闭的组则要在 `mcp_tools_on` 里），所以添加设备或修改设置不需要重启。说明文字由同样的工具组拼出来。没有提供的工具不会注册，所以也调用不了。

大多数工具组只是为了节省上下文，所以关掉一个组不影响 REST API。烧录相关的组（`flash`：`probe_flash`、`probe_erase`；`serial_flash`）则是一道保护：除非列在 `mcp_tools_on` 里，它们都是关闭的；关闭期间，`internal/api` 在对应路由上以 `tool_off` 拒绝 agent 的令牌。否则 agent 可以拿着令牌绕过缺失的工具。

## 自动登录

串口控制台可以带一个 `login` 部分：最多三个正则表达式，各配一个应答（`wake_prompt` → 回车，`user_prompt` → 用户名，`password_prompt` → 密码）。`target.RunLogin` 跟着已连接设备的控制台运行，追踪每个这样的控制台的环形缓冲区，当自上次输入以来的输出匹配某个模式时，就输入对应的应答。每次重启都要登录的板子就不用人来输入了，重启板子的 agent 只需等 shell 提示符出现。

- **它代表工作台，而不是控制权的持有者。** 登录是工作台所有者设置的；不管谁持有这块板，或者没人持有，它都起作用。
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

## 调试探针

J-Link 驱动（`internal/drivers/jlink`）运行用户安装的 SEGGER 程序；benchhub 不附带任何 SEGGER 文件。程序从配置的文件夹、`PATH` 或常见的安装文件夹里找（新版本优先）。

- **每个探针一个 J-Link GDB Server**，只要设备存在就一直运行，启动参数是 `-nohalt -localhostonly` 和空闲的本机端口。benchhub 用 GDB 远程协议和它通信：运行控制用 `monitor halt/go/reset`，内存用 `m`/`M` 包，寄存器用 `g`（其余用 `p`）和 `P`（名字和顺序来自服务器的目标描述）。读内存不会让 CPU 暂停。服务器和烧录程序的输出会保留（64 KiB），供 `probe_log` 使用，`probe_monitor` 透传 monitor 命令。服务器退出时（探针被拔掉、板子断电），每隔几秒重启一次；错误显示在页面上。
- **这个服务器的 RTT telnet 端口**是一个名为 `rtt` 的控制台。J-Link 每次连接都打印的横幅会被去掉。输入每次发 8 个字节，因为固件的 RTT 下行缓冲区只有 15 个字节，放不下的部分 J-Link 会丢掉。新连接一秒之后才接受输入：J-Link 在找到固件的控制块之前就接受了连接，在那之前写入的内容都会被丢掉。
- **烧录和擦除**会停掉 GDB 服务器，运行烧录程序，再启动服务器。烧录程序是 J-Link Commander（一个脚本：`r`、`h`、`loadfile`、`r`、`g`；或者 `erase`），对 Nordic 芯片，如果装了 Nordic 的 nrfutil 就用它（`device program` 加 `chip_erase_mode=ERASE_RANGES_TOUCHED_BY_FIRMWARE,reset=RESET_SYSTEM`，或者 `device erase --all`）。通过管道运行时，nrfutil 不加 `--json` 什么也不打印；benchhub 会加上这个参数，并把每个完成的任务转成一行，例如 `<probe serial number>: Programmed`（nrfutil 用探针给任务命名），失败时则是任务的错误。nrfutil 只接受 Intel HEX，所以 `internal/firmware` 会转换 `.bin`、ELF 和 S-record 文件。旧 J-Link（2021 年固件的 V9）烧录 nRF54L 时 J-Link Commander 的 flash loader 会超时，nrfutil 则可以。人收回控制权时，烧录不会被取消：中途停下会让芯片只写了一半。
- **固件文件**通过 `POST …/probe/files` 上传，或者在 `probe_flash` 里内联提供。它们按内容哈希存放在配置文件旁的 `uploads/` 下，保留最近的 30 个。

调试探针操作需要整块板：agent 必须持有整块板；当所有资源都空闲或已归自己时，人会顺手拿到；只有 `view` 权限的用户只能读内存、寄存器和状态。每次改动（烧录、擦除、暂停、写寄存器和写内存）都会进入时间线。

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

## 写入：人优先的控制权

target 的每个资源（一个控制台，或 `board`）要么空闲，要么由一个具名用户持有（`target.Actor`：类型和名字），类型是 `human` 或 `agent`；整个 target 在一个用户持有全部资源时为 `free`、`human` 或 `agent`，其他持有情况为 `partial`（`target.Control`，在 `internal/target/control.go`；设计见[按控制台控制的设计说明](../superpowers/specs/2026-12-05-console-control-design.md)）。用户能在 target 上做什么是一个级别，由板子的所有者在 `access` 里决定（`internal/target/access.go`）：

| 级别 | 允许 |
|---|---|
| `none` | 什么都不行：板子被隐藏，报告为找不到 |
| `view` | 读控制台、状态和日志 |
| `operate` | 另外可以获取空闲资源的控制权，并向被授权的控制台写入 |
| `manage` | 另外可以从任何持有者手里拿走资源的控制权 |

- **级别从哪里来。** 板子的 `access` 有一个 `default`，给本 hub 所有已登录的用户；一个 `mesh` 级别，给其他 hub 的用户（默认 `none`；见“组网”）；还有按用户的 `grants`，每条可以限定在部分控制台。没有 `access` 块时，默认是 `view`。管理员在所有地方都是 `manage`。agent 最高 `operate`，也永远不是管理员，因为从人手里拿走控制权得由人决定。限定在部分控制台的授权只让用户在那些控制台上写入：作用于整块板的操作（电源、烧录、复位、连接、断开、调试器）需要对板子**以及**每个控制台都有 `operate`，所以把某个控制台降为 `view` 的授权，也让它的用户拿不到整块板。授权可以从两边编辑：设备的 `access`（`GET`/`PUT /api/v1/admin/targets/{name}`，带 `access_revision`），或者某个用户在所有板子上的授权（`GET`/`PUT /api/v1/admin/users/{name}/grants`，请求体为 `{"grants": [...], "revision": "..."}`）。保存时要带回加载时的 revision，如果授权在这期间被改过，就以 `409 conflict` 拒绝，这样一个编辑者不会撤销另一个人的修改。带 `access` 却不带 `access_revision` 的设备保存也会以 `409 conflict` 拒绝；不带 `access` 的保存则保留设备原有的权限。保存一个不存在的设备返回 `404 not_found`。
- **策略在 `target` 里。** `Acquire`、`Session` 和各个写操作检查级别，不够就以 `ErrForbidden` 失败；`api` 和 `mcpserver` 只负责翻译成 `403 forbidden`。`Status` 用 `your_level` 带上调用方的最高级别，每个控制台带上调用方在它上面的级别；调用方不能查看的控制台只显示名字和状态，页面也不打开它的流。级别为 `none` 的板子不出现在列表里，回答为找不到，所以不会暴露它的存在。
- 读取需要对所读内容有 `view`（`MayRead`）：控制台的输出、它在会话日志里的行和它的流，需要对这个控制台有 `view`；调试探针、电源开关和板子自身的事件，需要对整块板有 `view`。因为一个控制台的授权而看得到板子，并不能看到板子的其余部分。
- 说明谁持有什么的事件（控制权变化、被拒绝的调试器）带着它们涉及的资源（`Event.Resources`，不发送；会话日志里是 `resources`），在时间线、WebSocket 和会话日志里，只给对其中每个控制台都有 `view` 的人看（`MaySee`）。关于 `board` 的事件需要对每个控制台都有 `view`，板子没有控制台时则需要对板子本身有 `view`，这和 `ControlFor` 对不能查看全部控制台的人隐藏整块板持有者的做法一致。
- 打开着的浏览器流和 SSH 会话，每收到一条消息都按用户当时的配置行事，而不是按打开时的配置：被降级或删除的用户立即失去权限，被删除用户的流会结束。
- **资源。** 控制台的资源以控制台命名；`board` 不能用作控制台名（有这种控制台的配置加载会失败）。`board` 总是和所有控制台一起被持有：它不能单独获取；持有整块板的人失去任何一个控制台，`board` 也随之失去，其余控制台仍归他。
- **获取**（`Acquire(actor, consoles)`；不给 `consoles` 表示整块板）是原子的：actor 要么得到所请求的全部资源，要么什么都不变。空闲资源给任何有权限的人。别人持有的资源，只有对这个资源有 `manage` 的人才能拿走；板子级别的 `manage` 覆盖所有资源，限定在部分控制台的授权只覆盖那些控制台。agent 从不从任何人手里拿。其他情况返回一个 `HeldError`，指出第一个被拒绝的资源及其持有者。
- **释放**（`Release(actor, consoles)`；不给 `consoles` 表示释放 actor 在这块板上持有的一切）。释放整块板持有中的一个控制台，也会交出 `board`。
- **操作需要什么。** 控制台操作（写入、`exec`、`expect_send`、break、发送文件、控制线、控制台配置）需要那个控制台。电源、每一种探针写操作、`serial_flash`、连接、断开和 GDB 接入需要整块板。
- **agent** 必须调用 `acquire_control`，带上 `consoles` 指定要用的控制台，或者不带表示整块板，而且只能拿到空闲的资源。缺少控制权的工具会在错误里说明要获取什么。
- **人**顺手获取：打字只拿那个控制台，并且要它空闲；电源、探针和烧录按钮以及 GDB 接入，在所有资源都空闲或已归自己时拿下整块板。顺手获取从不从别人手里拿。从别人手里拿，要由有 `manage` 的人明确点击：控制台用 **接管控制**（Take control），整块板用 **接管整块板**（需要确认，确认框会写明谁会失去什么）。按键永远不会意外地从别人手里拿走控制权。
- 有 `manage` 的人随时可以拿走资源，包括从 agent 手里。只有 `operate` 的人要等资源被释放。正在等待这个资源的每个 agent 调用会立即以 `revoked` 失败；持有者的其他控制台仍归他。
- 每个持有者在每个资源上有一个 context，失去这个资源时被取消。写设备的操作（`exec`、`expect_send`）在控制台的 context 下运行，整块板的操作在所有这些 context 下运行，所以持有者失去所需的任何资源，会话就结束。
- **状态**（`Control`）是 `{state, holder?, since?, consoles: [{name, state, holder?, since?}]}`，REST API、WebSocket、MCP 和页面用同一个结构。释放板子上不存在的控制台（或 `board`）在 REST 和 MCP 上返回 `not_found`，因为 `Release` 会悄悄忽略拼写错误。时间线写明变化了什么：“acquired control of shell”“acquired control of the whole board”“took control of uart from agent:x”“released control of shell”。

## 连接

设备启动时是断开的，重启后也一样：它的控制台和 J-Link 已构建但不运行，所以 benchhub 不会自己打开任何端口。`Connect` 让它们运行起来（串口或 SSH 控制台打开并不断重试；J-Link GDB Server 启动），`Disconnect` 让它们停下，GDB Server 退出。旧的输出留在环形缓冲区里，仍然可读；写入、`expect`、`exec`、break 和探针操作以 `disconnected` 失败。

- agent 必须持有整块板才能连接或断开。人在这块板上没有别人持有任何东西时就可以连接或断开，不需要拿控制权，这样就能替 agent 连上板子。只要别人持有它的任何资源，谁都不能连接或断开。用户需要对整块板有 `operate`；`view` 和限定在部分控制台的授权都不够。
- 几个设备可以用同一个串口或 J-Link（给不同板子的配置）。连接一个设备时，如果它的端口正被另一个已连接设备使用，就以 `in_use` 失败，并给出那个设备的名字。带 `take_over` 时，会先断开那些设备，除非有别人持有它们的控制权。没有序列号的 J-Link 视为任何一个 J-Link。
- 带 `usb_serial` 的串口控制台，每次打开端口时按 USB 适配器的序列号查找，因为端口名跟着适配器的插入顺序走。这时 `port` 是适配器上次用的名字：适配器换了位置时会重新保存，几个端口序列号相同时（便宜的适配器共用一个序列号；多端口适配器所有端口共用一个）用它来选端口。适配器没插上就报错；benchhub 不会改去打开 `port`，那可能是另一块板子。序列号不同的两个控制台永远不算同一个端口。
- 编辑一个已连接的设备，会用新设置重新连接它（除非新端口被占用）；编辑一个断开的设备，它仍保持断开。

## 抓住短暂的窗口

bootloader 往往只给一两秒来打断 autoboot。经过网络和语言模型的一个来回可能就错过了。`console_expect_send` 在服务器里注册模式和应答。模式一出现在流里，应答就发出去。

## 执行命令

`console_exec` 先取当前末尾偏移，发送命令和控制台的换行符，等回显的那一行结束。然后等待提示符正则，返回两者之间的干净文本。每个控制台在配置里有默认提示符，调用方可以在每次调用时覆盖。

## 时间线和会话日志

每次控制权变化、agent 写入、break、exec、`expect_send` 和端口状态变化，都是 target 内存时间线里的一个事件。浏览器会显示它，所以人能清楚看到 agent 做了什么。

同样的事件，加上收到的每一行和每次写入，都追加到一个 JSON lines 格式的会话日志：`logs/<target>/<YYYY-MM-DD>.jsonl`。每次写入都记录是谁发的。agent 可以用 `get_log` 读日志。

## 配置和设备管理

第一次启动会写出一份没有设备、没有用户的配置：可执行文件旁的 `benchhub.yaml`，如果当前目录已有 `./benchhub.yaml` 就用它。之后由网页管理设备：

- 管理 API（`/api/v1/admin/*`）添加、修改和删除设备，修改设置，管理用户、他们的令牌以及他们对板子的权限；
- 每次修改都先校验（`config.NormalizeTarget`），再以 0600 权限原子地写入文件。

设备在运行时会变。target 注册表是可变的，由 `internal/app` 处理控制台：

- **添加：**构建设备的控制台，处于断开状态。
- **编辑：**停掉旧的控制台，等它们释放端口，再构建新的；如果设备原来是连接的，就把新的连上。时间线和控制台历史（环形缓冲区）会保留，浏览器的回滚内容不丢。持有控制权的人会失去它（`removed`）。
- **删除：**停掉控制台并关闭 target。等待中的调用以 `removed` 失败，会话日志留在磁盘上。

正在看一个被修改设备的浏览器会收到 `reload` 消息并重新连接。

## 空闲释放

停下不干活的持有者，否则会无限期挡住其他人。每次写入、break 和控制线变化都会刷新持有者的活动时间，作用于他在这块板上持有的所有资源；正在进行的操作也算活动。一个循环会在人没有活动达到 `idle_release`、agent 没有活动达到 `agent_idle_release` 后（两者默认都是 10 分钟；`0` 表示关闭），一并释放持有者在这块板上的所有资源，并记一个时间线事件。agent 也会被释放，因为只有 `operate` 的人拿不走 agent 的控制权，而忘了 `release_control` 的 agent 会挡住这块板。

## 更新

发布版就是 GitHub release（`docs/releasing.md`），所以更新程序不需要自己的服务器。`internal/update` 通过 GitHub 的 REST API 查询最新的 release（不带令牌每小时允许 60 次请求；benchhub 每天查一次，管理员点击时再查），下载为本平台命名的压缩包，解包前用 release 的 `SHA256SUMS` 校验。程序靠改名替换：正在运行的文件改名为 `benchhub.old`（Windows 允许给正在运行的程序改名，但不允许删除），下次启动时删除；如果新文件移不进来，就把旧文件放回去。

`internal/app` 自己只负责查。安装由管理员决定，经过 `/api/v1/admin/update/install`；其他用户和 agent 会像对待其他管理 API 一样被拒绝。从某个 release 构建的版本，按 `git describe` 的命名（`v0.2.8-2-ga925d8a`、`v0.2.8-dirty`），算作那个 release：更晚的 release 会替换它，同一个 release 不会。其他开发版本（`dev`、单纯的 commit）会显示最新的 release，但不会安装。程序替换后，`cmd/benchhub` 像退出时一样关闭，再运行新文件：在 Linux 和 macOS 上原地 `exec`，保留进程 ID，方便服务管理器；在 Windows 上启动一个新进程。它会把原来已连接的设备传给新进程，新进程再把它们连上，因为 benchhub 平时启动时所有设备都是断开的。

## 组网

hub 可以互相连接，这样另一个 hub 的板子就以 `hub/board` 的形式使用（用法和信任模型见 [mesh.md](mesh.md)；设计见[第三阶段的设计说明](../superpowers/specs/2026-12-05-hub-mesh-design.md)）。板子所插的 hub 始终是它唯一的仲裁者：REST 和 WebSocket API 就是线上协议，板子所在的 hub 用同样的处理函数，也就是 `target` 里同样的权限和控制权检查，来处理转交来的请求，和本地请求一样。其他 hub 只负责转交。

- **身份。** hub 有一个 Ed25519 密钥，第一次启动时生成，保存为 `mesh.key`（`json:"-"`，从不出现在页面、日志或错误里）。它的 ID 是公钥 SHA-256 的前 16 字节，即 32 个十六进制数字，四个一组显示。`(*Config).EnsureMeshIdentity` 生成密钥，并用主机名生成默认名字；`LoadOrCreate` 和 CLI 会调用它，`Load` 从不调用，所以读一次配置不会凭空造出密钥。mesh 部分始终存在，所以每个 hub 都接受握手、记录请求。
- **名字。** hub 有一个名字（`^[a-z0-9][a-z0-9-]{0,31}$`，所以永远不会是用户名或板子路径），这只是它对自己的称呼；ID 才是它的身份。连接以对方 hub 的 ID 为键，并学习它的名字（`Options.OnLinkName`），`sameLink` 不比较名字，所以保存名字不会让连接重启。`api.SplitName` 拆分 target 参数：不带前缀的名字，或者以本 hub 名字为前缀的名字，是本地板子，永远不会离开本 hub；“只有一块板子时名字可省略”这条规则只数本地板子。
- **连接**（`internal/mesh/link.go`、`handshake.go`）。公共端口上的 `GET /mesh/v1/link`，升级为 WebSocket；里面是双向认证的 TLS 1.3（协议 2），双方各出示一张自己密钥的自签名 X.509 证书。接受方要求对方出示一张 Ed25519 叶证书，并从中取得发起方的 ID；发起方跳过证书链检查，改为要求叶证书的 ID 等于连接的 ID，否则在发出任何内容前就失败。然后双方各发一行 JSON（最多 1 KiB）：发起方的 `{name, web_port, proto, version}`（ID 从不出现在 JSON 里；两行里都有 `web_port`，网页只监听回环地址且对方不在本机时为 0，因为对方连不回来），以及接受方的结果：`accepted`、`pending`，或带原因的 `refused`。接受方按以下顺序判断：自己的 ID、格式不对的名字、自己的名字、不同的协议、`mesh.ignored` 里的 ID（都拒绝）；没有这个 ID 的连接（pending，这个 ID 成为一条请求）；连接已关闭（拒绝）；其他情况接受。只有 `accepted` 才继续建立 yamux 会话（每 15 秒保活，每个流 256 KiB 窗口，最多 256 个流）。发起方的第一个流是控制流（按行分隔的 JSON：带组网协议版本的 `hello`、路由、撤回）；其他每个流承载一次 HTTP/1.1 交换，可以升级为控制台 WebSocket。握手失败和新请求按远端地址限流（`auth.LinkTurn`，即登录限流）。两条自报同一名字的活动连接会在 `register` 时被拒绝，被拒的一方退避。有地址的连接会主动发起，退避从 1 秒到 60 秒；收到 pending 后，前 10 分钟每 5 秒再问一次，之后每 30 秒一次。依次尝试的地址：配置的地址、这个 ID 上次会话的源 IP 加上它报的网页端口、发现功能为这个 ID 最新听到的四个地址。双方同时发起时，保留由 ID 较小的一方发起的那条连接。修改连接的用户不会让它重启（`sameLink` 比较 ID、地址和是否关闭）。只有连接当前的活动会话才处理代表请求：输给重复连接的会话，或者被摘下的会话，在关闭期间不代表任何人。
- **请求**（`pending.go`）。完成 TLS 的未知 ID 成为一条保存在内存里的待处理请求：ID、名字、地址、第一次和最后一次尝试时间。最多 16 条，每个源 IP 最多 2 条，最后一次尝试 15 分钟后过期；新请求在限流里算作一次失败的握手。接受时用选定的用户建立连接，并立即去连请求方；忽略时把 ID 加入 `mesh.ignored`，最多 256 个：满了以后，最早被忽略的 ID 会被移出。手动添加一个被忽略的 ID（页面、REST 或 `benchhub link add`）会解除忽略。
- **发现**（`discovery.go`，套接字选项在 `discovery_unix.go` 和 `discovery_windows.go` 里）。固定使用 UDP 7300 端口，带 `SO_REUSEADDR`。hub 在启动时以及之后大约每 30 秒，向 255.255.255.255 和每个网卡的广播地址广播 `{magic, v, id, name, web_port, version}`；接收方丢弃格式不对的包，最多读 512 字节，主机地址取自包的源地址，从不取自字段。附近列表的条目 90 秒后过期，最多 64 条，每个源 IP 最多 2 条（该主机最新的），所以一台主机广播编造的 ID 或端口也填不满它。只有当一条广播带来这个 ID 之前没听到过的源 IP 时，才会唤醒等待中的连接，所以重复广播缩短不了连接的退避。只有网页服务监听非回环地址时（`Node.SetWeb`，应用在开始监听和监听地址变化时调用）并且 `mesh.discovery` 不是 false，发现功能才运行；绑定失败只记一次日志，不会让 hub 停下。它只是线索：信任来自密钥。页面添加附近的 hub 时，走的是和处理请求相同的确认流程（核对完整 ID、选用户、授权提醒），不带它被听到时的地址；附近列表里的名字如果另一个 hub 也在用，会被标出来。
- **路由**（`routes.go`，一张纯数据表）。hub 宣告的是 hub，而不是板子，所以对其他 hub 用户隐藏的板子连名字都不会出现。路由是一个路径向量（类似 BGP 的 AS path），带着起点的 ID、它的 MCP 工具组和版本。路径里包含本 hub 或长度超过 16 的路由会被丢弃，一个相邻 hub 最多发 256 条。每个名字的最佳路由是路径最短的那条，长度相同时选名字排序靠前的相邻 hub，这样每个 hub 的选择都一致。变化每 200 毫秒批量发送一次，连接建立时以及每 5 分钟发送完整的表；连接断开时撤回它宣告过的路由。只要任何地方有两个 ID 用同一个名字，这个名字就处于冲突状态，对它的请求以 `mesh_conflict` 失败，这样用户永远不会落到错误的板子上。起点自己的路由还带着它的目录（`directory.go`）：用户的名字和类型（`users`，按名字取前 256 个，由节点每秒通过 `Options.Directory` 向应用轮询）、最近 64 次用户改名（`renames`，`{seq, from, to}`）以及 `dir_version`（`mesh.directory_version`，`config.Save` 每次保存都会增大它），这些和 hub 的名字、ID 一起用 hub 的组网密钥签名（`key` 是公钥，`sig` 是签名）。路由本身仍然不签名；签名只把目录和 ID 绑在一起，而公钥的哈希必须等于这个 ID。接收方丢弃未签名、签名不成立，或者不是 `cleanUsers`/`CleanRenames` 会产生的那种形式的目录，但保留路由。`learn` 在拿路由表的锁之前检查签名；路由表在内存里按 ID 记住验证通过的最新目录（`seen`，超过 16384 个时清掉不再有路由的 ID）：与它相同的目录不再验证，更旧的目录或同一版本的另一份目录，不管来自哪个相邻 hub 都会被丢掉。起点每个版本只签一种内容：`setDirectory` 接收读取目录时用的名字，在锁内与表里的名字比较，并拒绝在已经签过的版本下签另一种内容。验证过的目录原样转发；对每个 ID，取任何相邻 hub 发来的最新版本使用并转发，所以一个相邻 hub 发来旧版本也压不住新版本。签名的字节是上下文字符串 `benchhub mesh directory v1\n` 加上 `signedDirectory` 的 JSON，接收方从路由的字段重新生成；上下文字符串就是格式的版本，改变它会让旧的 hub 丢掉新的目录。这些字段是可选的，所以旧版本的 hub 仍能解析路由，转发时则会丢掉它们。一次宣告里，目录最多占 256 KiB 控制行的四分之三，先省略最远那些 hub 的目录；它们的路由照样发送。每条路由记着检查时它的目录大小，表也会统计自己的变化次数，所以连接的写入方只在有变化时才构建宣告。`Node.Directory` 列出每个有已验证目录的 ID，每个只列一次，名字取它最新目录里的名字，用户则按它的最佳路由所经连接的 `users` 名单过滤。
- **请求转交。** 三种角色：**入口**（用户登录的 hub）、**中转** hub 和**所有者**。在认证中间件里，`api.Server.forward` 用 `httputil.ReverseProxy` 经 `Remote.Transport(principal, hub)` 发送 `/api/v1/targets/{hub/board}/…`，控制台 WebSocket 也一样；入口自己的 `agentMayUse` 先运行，所以入口的所有者给 agent 关掉了烧录，在所有地方都是关的。`/api/v1/admin/…` 永远不转发。transport 设置 `Benchhub-Mesh-To`、`-User`、`-Kind`、`-Origin` 和 `-Via`；公共端口会从每个请求里删掉这些头，所以浏览器和 agent 无法发送它们。每一跳都检查请求来自的连接能否代表这个用户（连接的 `users`），检查 `Via` 里没有自己（`mesh_loop`），并把发往别的 hub 的请求交给下一跳。在所有者那里，`auth.Remote` 构建 principal（设置 `Actor.Origin`，已知名字的类型取自所有者自己的用户列表，永远没有 `Admin` 或 `BLE`），由 `api.Server.MeshHandler` 处理：一个允许列表，包含板子的路由、控制台 WebSocket、`GET /api/v1/targets` 和 `/mcp`，没有登录、票据、管理、设置、更新、端口、继电器或蓝牙。它的回复把板子命名为 `lab-b/imx`，所以从回复里复制的名字能再次找到同一块板子。组网流的 `RemoteAddr` 永远不是回环地址，所以 `auth.IsLocal` 对它不可能为真。
- **权限。** 对设置了 `Origin` 的 actor，`target.Level` 给的是板子的 `access.mesh`（默认 `none`）而不是 `default`，agent 仍然最高 `operate`。授权指明用户所属的 hub：不带后缀的名字只匹配本 hub 的用户（`Origin` 为空）；设置了 `Origin` 的 actor 匹配 `name@<Origin>`，否则匹配 `name@*`（任何已连接的 hub）。`Origin` 是用户登录的 hub，跨多跳也不变。`config.CheckGrantUser` 检查这三种写法，`config.CheckAccess` 拒绝 `name@<本 hub>`。以前的配置（没有 `grants_by_hub`）在加载时会把给非本 hub 用户名字的授权一次性改写为 `name@*`，保持原来的含义；连接的 `users` 名单仍是不带 hub 的名字。
- **跟着改名走的授权。** `config.RenameUser` 把每次改名追加到 `mesh.renames`（seq 只增不减；保留最新的 64 条）。路由表每次变化后，节点调用 `Options.OnDirectory`，唤醒应用的 `followLoop`（它也每 2 秒看一次，所以新加的授权也会被跟随）。`followHubs` 把有已验证目录且不在冲突中的 hub，以及路由表里的每个 ID 和名字（`Node.Routed`），交给 `config.FollowHubs`。它忽略比 `mesh.seen_versions[id]` 更旧的目录；从同一个快照算出所有 hub 改名（`mesh.known_hubs` 里记的名字与签名给出的名字不同）；如果旧名字曾被另一个 ID 用过或者正以它被到达，或者新名字正被另一个 ID 使用或最终会被另一个 ID 使用，或者新名字已有授权在用而同一步里没有移动离开它，就放弃这次移动；每条授权最多移动一次；旧名字没有任何授权在用的移动只更新已知名字。然后按 seq 顺序应用比 `mesh.applied[id]` 更新的改名（最后的 seq 更小则什么都不改），但名字同时被另一个 ID 占着的 hub 除外：新 ID 绝不会在已知名字下被采用，因为任何人都能为自己的密钥签名。没有签名目录的已路由 hub 也会以它的名字记下来，但不跟随任何东西。被跳过的移动和名字每个只记一次日志。只在有授权指向时才记住 hub，不管能否到达，这限定了相邻 hub 能让本 hub 保存多少东西；第一次遇到的 hub 从它最新的 seq 开始。`config.ForgetHub`（`benchhub mesh forget`、`DELETE /api/v1/admin/mesh/known/{hub}`）忘记一个 hub，之后这个名字下的下一个 ID 就会被跟随。修改经过 `changeUsers`（检查、保存、应用权限，在应用的锁内完成），每移动一条授权就记一条组网活动。`GET /api/v1/admin/mesh/users`（`App.MeshUsers`）为权限标签列出本 hub 的用户和能到达的 hub 的用户。
- **列表。** 入口上的 `GET /api/v1/targets` 返回本 hub 的板子，再并发地向每个能到达的 hub 询问这个用户能看到的板子，每个 hub 等 3 秒，每个回答按用户缓存 2 秒，并发请求会合并（`api.Fanout`）。每个条目是一个 `api.Board`，即带 `hub` 和 `path` 的状态。没有应答或处于冲突中的 hub 在 `GET /api/v1/mesh/hubs` 里。
- **MCP。** `internal/mcpserver/mesh.go` 里有一个接收端中间件，查看 `tools/call` 的原始参数，看是不是本 hub 知道带 `target` 参数的工具。对另一个 hub 的板子，它拒绝 `ble` 组，以及在入口关闭或所有者没有宣告的组（`tool_off`，写明 hub），把 `target` 改写为不带前缀的名字，再经 transport 向所有者的 `/mcp` 发一个 `tools/call`，用 MCP `2026-07-28`，这个版本不需要握手。所有者的组网 MCP 处理器从请求 context 里取 principal，按所有者的工具组构建；结果原样返回。`list_targets` 像 REST 列表一样合并板子，最后列出没有应答的 hub。入口提供的工具组，是它自己硬件的工具组加上能到达的 hub 宣告的工具组，以它自己的所有者没有关闭的为限。
- **背压。** 除了所有者的环形缓冲区，什么都不缓冲。每一跳都用固定大小的缓冲区复制流，yamux 给每个流单独的窗口，所以慢的读者只把压力推回自己在所有者环形缓冲区里的游标，别人都不用等；落后一整圈的读者得到 `lost`，和本地一样。
- **故障。** 没有路由或者流断了，在入口是 `mesh_unreachable`（502）；在所有者那里，请求的 context 结束。节点记着每个 hub 从什么时候开始无法到达（`Node.Lost`）；`internal/app` 的宽限循环对无法到达超过 `mesh.holder_grace`（2 分钟，最多 1 小时）的 hub 的 actor 调用 `Target.ReleaseWhere`，释放他们持有的东西并记一条时间线；对于已连接 hub 上、连接的 `users` 不再允许的持有者，它会立即这样做。`target` 对连接一无所知。
- **审计。** 所有者的会话日志就是记录；actor 带着它的来源（`alice@lab-a`）。入口和中转 hub 不记录操作。每个 hub 把自己的组网活动（连接建立和断开、被拒绝的握手和代表请求、连接请求、发现功能的问题、冲突、被释放的持有者）写到 `logs/_mesh/<day>.jsonl`，显示在 **设置 → 组网**（Settings → Mesh）里。
- **管理。** `GET`/`PUT /api/v1/admin/mesh`（名字、ID、发现、持有者宽限期、连接、hub、`pending` 请求、`nearby` hub）、`POST /api/v1/admin/mesh/links` `{id, address?, users?}`、`PUT`/`DELETE /api/v1/admin/mesh/links/{id}`、`POST …/pending/{id}/accept` 和 `…/ignore`，以及 `GET /api/v1/admin/mesh/activity`，都经过 `api.MeshManager`；`{id}` 用 `config.ParseHubID` 解析。`internal/app` 校验、保存，再调用 `Node.SetConfig`，立即生效。hub 总得有名字：`PUT` 拒绝 `name: ""`。`benchhub mesh [name NAME]` 和 `benchhub link add|list|rm` 在 benchhub 停止时编辑文件（`mesh` 和 `link list` 随时可以打印）。

## 安全

| 调用方 | 如何识别 | 能做什么 |
|---|---|---|
| 没有凭据的任何人，包括工作台电脑上的浏览器 | 无：除了 `/`、静态文件、`POST /api/v1/login`、`GET`/`POST /api/v1/setup` 和组网连接（它有自己的密钥认证）之外，每个 HTTP 请求都回答 `401` | 什么都不能做；工作台电脑没有特权 |
| 管理员用户 | 用名字和密码登录得到的会话，或者用户的个人令牌，从任何机器 | 一切，包括管理 API；在每块板上都是 `manage` |
| 人 | 同上，类型为 `human` 的用户 | 板子的 `access` 给的级别：`none`、`view`、`operate` 或 `manage` |
| AI agent | 类型为 `agent` 的用户的个人令牌 | 同样的级别，永远不超过 `operate`；永远不是管理员 |
| SSH 登录（`ssh -p 7322 <user>+<device>@<bench-pc>`），在设置里打开前是关闭的 | 用户的密码或个人令牌，或者用户名下列出的公钥（`ssh_keys`）；只写 `<device>` 的登录只接受个人令牌 | 用户通过 HTTP 能做的事；本机通过 SSH 也没有特权 |
| 工作台电脑前的人，只在设备的回环 GDB 端口上 | 一个连到 `127.0.0.1` 上某个端口的 TCP 连接，端口由已连接的探针设备打开（`internal/app/debug.go`）；GDB 无法登录，所以没有凭据，这是所有者的决定 | 当本 hub 的一个人持有整块板时，以板子持有者的身份接入调试器；否则以保留的 actor `local`（`auth.LocalAdmin`）接入，它是人也是管理员，所以只在没人持有这块板任何部分时才行（agent、其他 hub 的用户或只持有部分控制台的人都会让它被拒绝）；任何 HTTP 请求都不会是这个 actor |
| 其他 hub 的用户（`alice@lab-a`） | 经过一条连接到达的请求，连接对方是本 hub 已连接的 hub，它证明自己持有连接所指 ID 的密钥（TLS），而且本 hub 的管理员添加过这个 ID；每条连接可以限定对方能代表的用户（`users`；默认所有人） | 板子的 `access` 给的级别：给 `name@hub` 或 `name@*` 的授权，否则是 `access.mesh`（默认 `none`）；永远不是管理员，永远没有蓝牙，agent 最高 `operate`；只能访问板子的路由，永远到不了管理 API（见“组网”） |

用户是 `users` 里的 `{name, kind, admin, password_hash, token, ssh_keys, ble}`（`internal/config/users.go`）。名字 `local` 保留给回环 GDB 端口上的人。密码以 bcrypt 哈希保存，只给人用：agent 只有令牌。会话（`POST /api/v1/login`，`bhs_…`，由页面和 `benchhub login` 创建）从最后一次使用起有效 7 天，重启后仍然有效：配置文件旁的 `sessions.json`（权限 0600）只保存每个密钥的 SHA-256，以及用户、创建时间和最后使用时间；创建或结束会话时保存，最后使用时间的更新最多每分钟保存一次。文件丢失或损坏就当作没有会话，记一次日志，不致命。会话指向用户，所以对用户的修改立即生效；会话永远不能当作 SSH 密码使用，否则在日志里看到的一个会话就能换来硬件上的 shell。密码登录，不论来自页面还是 SSH，最多同时进行四次 bcrypt 比较；失败之后，来自同一地址的下一次尝试，以及来自任何地址、针对同一用户名的下一次尝试，要等 250 毫秒，逐次加倍，最长 5 秒（`internal/auth/throttle.go`）。每次尝试开始前先排队，所以一起发出的尝试会一个接一个地运行；排下一个号时，还在进行的尝试算作失败，所以一阵突发尝试会被拉开，就像每次都失败了一样。成功只重置它自己的地址和名字。用户名按 SHA-256 记住，所以长名字不比短名字多占内存。排队要等 30 秒以上的尝试会立即以 `ErrTooManyAttempts` 被拒绝：REST 回答 `429 too_many_attempts` 并带 `Retry-After`，SSH 像密码错误一样认证失败，同时记一条警告，写明用户名（截到 64 字节）和地址。不存在的名字也同样计数，所以拒绝不会透露哪些用户存在。带有旧的 `tokens:` 或 `ssh_authorized_keys:` 部分的配置在加载时会被拒绝，提示信息指向 [linux-service.md](linux-service.md)。

用户可以改名（`POST /api/v1/admin/users/{name}/rename` `{"name": "new"}`、用户页面上的 **改名**（Rename）按钮，或者在 benchhub 停止时运行 `benchhub user rename OLD NEW`；`config.RenameUser`、`App.RenameUser`）。新名字要符合用户名规则，不能是保留名，也不能是别的用户的名字。不带 hub 的授权已经占用的名字也会被拒绝，因为添加那条授权的人指的是另一个人；某条连接的 `users` 名单里的名字同样会被拒绝，那是另一个 hub 的用户。给 `name@hub` 的授权是其他 hub 的用户，永远不会冲突。跟着名字走的有：用户在每块板上的授权，以及浏览器会话，`auth.SetUsersRenaming` 在修改用户的同一步里把会话移到新名字下，所以它们不会被当成已删除用户的会话而结束（同时修改了密码的话仍会结束；benchhub 停止时用 `benchhub user` 改名也会结束会话，因为下次启动时会丢掉名字已不是用户的已保存会话）。令牌、密码和 SSH 密钥留在用户身上。不跟着走的有：旧名字下持有的控制权在每块板上都会释放，用户的蓝牙连接会关闭（和删除用户时一样）；以旧名字认证的打开着的控制台流会以代码 `renamed` 和新名字结束，页面会以新名字重新打开它们并更新顶栏；SSH 会话会结束，用户用新名字重新登录。一个名字被删除或改走后，会开始一个新的纪元（`auth.Principal` 带着它），所以旧用户的 WebSocket 票据或流永远不会变成后来同名用户的；时间线、会话日志和活动条目是历史，保留旧名字；其他 hub 上 `users` 名单按名字列出这个用户的连接，要在那边修改。改名会加入 `mesh.renames`，所以其他 hub 上的 `name@hub` 授权会跟着改（见“组网”）。

管理员可以删除自己的账号，从用户页面或者 `DELETE /api/v1/admin/users/{name}`，前提是还有另一个管理员能登录页面（`setupNeededIn`，和删除在同一步里检查，所以两个管理员不能同时离开）。最后一个管理员会被拒绝，返回 `403 forbidden`，页面会禁用按钮并说明原因。删除自己时要输入自己的名字，页面随后退出登录。谁都不能去掉自己的管理员标记。

`auth.FromRequest` 只认两种凭据：带个人令牌或会话的 `Authorization: Bearer`，以及 WebSocket 票据（见下文）。`X-Benchhub-Local` 头已经没有任何意义；组网 transport 仍会从转交的请求里删掉它，免得旧版本的 hub 上当。

### 第一个管理员：设置码

如果一个 hub 上没有能以管理员身份登录页面的用户（`admin`，类型 `human`，设了密码；`internal/app/setup.go`），所有人都会被锁在外面，所以它提供初始设置。这包括新安装，以及唯一的管理员原来是无密码工作台浏览器的安装。需要初始设置期间，benchhub 每次启动时，以及每当又需要初始设置时，都会生成一个设置码：12 个字符，取自不含 `0`、`O`、`1`、`I` 和 `L` 的字母表，显示为 `ABCD-EFGH-JKMN`；输入时忽略大小写、空格和横线（`auth.NewSetupCode`、`NormalizeSetupCode`）。

- **设置码出现在哪里：**标准输出一次；配置文件旁的 `setup-code.txt`（权限 0600，设置完成后删除）；启动器打开的地址的片段部分（`http://localhost:7300/#setup=CODE`，它永远不会到达服务器或服务器的日志）；Windows 上托盘菜单的 **Show setup code**。运行日志里的设置提示不带设置码（“… enter the setup code from setup-code.txt next to the configuration …”）：`benchhub.log` 可能对其他账号可读，而日志器会复制到控制台，控制台上已经有过一次设置码了。任何响应、错误或日志行里都没有设置码。
- **`GET /api/v1/setup`** 回答 `{"needed": bool}`，从不返回设置码。**`POST /api/v1/setup`** `{code, name, password}` 在不需要初始设置时以 `409 setup_done` 拒绝。设置码用常量时间比较，错误的设置码算作该地址的一次登录失败（见上面的限流）。名字要符合用户名规则，密码要满足 `MinPasswordLength`；如果这个名字是一个没有密码的人，他就成为管理员（并获得一个新令牌，除非他原来就是管理员：持有旧令牌的人不知道设置码），其他已存在的名字返回 `400`。初始设置一次只运行一个，所以两个同时进行的设置恰好有一个成功。成功后保存配置，删除文件，在运行日志里记一行（“first administrator NAME created with the setup code”），并像登录一样回答 `{token, actor, admin}`，页面立即处于登录状态。
- 在 benchhub 停止时运行 **`benchhub user add NAME -admin`** 也能完成初始设置。
- 当 `GET /api/v1/setup` 说 `needed` 且页面没有保存的凭据时，页面显示设置对话框；`#setup=` 会预先填好设置码，随后从地址栏里去掉。

`auth.IsLocal` 不授予任何权限。只有页面监视器（`internal/app/page.go`）调用它，用来告诉启动器和托盘这台机器的浏览器里已经开着页面，这样重启时不会再开一个标签页。它的每项检查各挡住一种攻击：
- 回环对端地址挡住其他机器；
- `Host` 检查挡住 DNS 重绑定，也就是恶意网站把自己的域名指向 127.0.0.1；
- 如果有 `Origin`，它必须与 `Host` 一致，这挡住其他网站的页面。

WebSocket 用一次性、有效期 30 秒的票据认证，票据通过已认证的 API 获取。同源检查同样适用。

其他措施：
- 密钥由 `crypto/rand` 生成，用常量时间比较。更换令牌（**新令牌**（New token），或初始设置接管一个无密码的人）立即生效：旧令牌不能再登录，用它打开的流、票据和 SSH 会话也会结束（“the token this connection signed in with was replaced”）。令牌登录得到的 principal 为此保存令牌的 SHA-256，从不保存令牌本身。
- benchhub 提供的是明文 HTTP，所以密码在局域网上以明文传输。它不加 TLS：[linux-service.md](linux-service.md) 给出的办法是 SSH 隧道和 TLS 反向代理。
- benchhub 默认监听局域网（`0.0.0.0:7300`），这样远程 agent 才能连上。它绝不能暴露到互联网上：控制台通常是 root shell。
- 设置里可以把监听范围缩小到 `127.0.0.1`，或者机器上的某一个地址（有线局域网，而不是 VPN）。监听某一个非回环地址时，benchhub 还会在 `127.0.0.1` 上打开同一个端口：`http://localhost:7300/` 在本机上照样能用，启动器和托盘把你带到的就是这里，设置码也在这里填写；没有它，本机访问页面就只能用局域网地址。SSH 服务器也移到同一个地址上。
- SSH 服务器默认关闭，所以除非有人需要 SSH，工作台只开一个端口。设置可以在 benchhub 运行时修改任一端口：先打开新端口，所以端口被占用时什么都不变；然后关闭旧端口和它上面的连接。
- 网页使用严格的 Content-Security-Policy。

## 网页的语言

页面可以用英文或中文：顶栏的地球菜单（Auto 跟随浏览器），登录和初始设置对话框里也有同样的选择。浏览器把选择保存在 `localStorage` 里。页面自己的文字会变，服务器的错误信息也会变，页面在显示它们的地方进行翻译（`app.js` 里的 `tServer`）：服务器始终写英文，所以 agent、日志和 API 保持一种语言。设备名、用户名、路径、控制台输出和日志条目保持原样。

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
| `internal/bluetooth` | 工作台的低功耗蓝牙连接：所有者、上限、空闲关闭、通知、活动 |
| `internal/xfer` | Kermit 和 YMODEM 发送端（以及给模拟板子用的 bootloader 式接收端） |
| `internal/uploads` | 上传的文件：烧录用的固件、给 bootloader 的镜像 |
| `internal/sshserver` | 让人用自己的终端通过 SSH 访问控制台 |
| `internal/client` | `benchhub` 命令的客户端子命令（`list`、`exec`、`attach` 等）用的 REST 和 WebSocket 客户端；没有自己的规则 |
| `internal/auth` | 用户的令牌和密码、浏览器会话、WebSocket 票据 |
| `internal/audit` | 会话日志 |
| `internal/update` | 最新的 GitHub release：下载、校验、替换程序 |
| `internal/mesh` | 到其他 hub 的连接（发起、接受、握手、yamux 会话、连接请求、局域网发现）、路由表、把请求送到其他 hub 的 transport、带中转的入站分发器，以及组网活动事件 |
| `internal/api` | REST 和 WebSocket；其他 hub 板子的转交、列表扇出，以及处理经组网到达请求的 `MeshHandler` |
| `internal/mcpserver` | MCP 工具（官方 Go SDK，无状态的 streamable HTTP）；其他 hub 板子的工具调用转交 |
| `internal/webui` | 内嵌的浏览器界面 |
| `internal/app` | 从配置到运行中服务器的组装 |
| `internal/fakedev` | 伪终端上的模拟板子和模拟继电器板，以及模拟蓝牙适配器和外设，用于测试和演示 |
| `internal/fakessh`、`internal/fakejlink` | 模拟的 SSH 板子和 J-Link 工具，用于测试和演示 |

`internal/mesh` 只把 HTTP 当作流上的字节和几个头。它导入 `auth`（构建远程 principal）和 `config`，从不导入 `target`、`api` 或 `mcpserver`。`api` 用自己的类型定义它需要的 `Remote` 接口（`Self`、`Hubs`、`Transport`），`mcpserver` 通过它的选项使用同样的东西，由 `internal/app` 把 `*mesh.Node` 适配过去，所以两个传输层都不导入 `mesh`。`target` 只多了 `Actor.Origin`（带着另一个 hub 声称的类型）、`Access.Mesh` 和 `ReleaseWhere`，对连接和 HTTP 一无所知。
