# 在 Windows 工作台电脑上运行 benchhub

[English](../windows-setup.md)

最常见的用法：板子的 USB 转串口插在一台 Windows 电脑上，AI agent 跑在同一网络里的另一台机器上。

## 1. 获取程序

从 [Releases](https://github.com/lyx10101010/embedded-benchhub/releases/latest) 下载 `benchhub-vX.Y.Z-windows-amd64.zip`（ARM 电脑用 `windows-arm64`），解压到一个单独的文件夹，比如 `C:\benchhub\`。benchhub 把配置（`benchhub.yaml`）、会话日志（`logs\`）和上传的文件（`uploads\`）放在 `benchhub.exe` 旁边，所以你的账户必须能写这个文件夹：`C:\Program Files` 就不行。

也可以在任何装了 Go 1.25 或更新版本的机器上自己编译，再把 `.exe` 复制到那个文件夹：

```sh
make windows        # → dist/benchhub-windows-amd64.exe
```

## 2. 启动

先关掉占着板子 COM 口的终端程序（PuTTY、SecureCRT、MobaXterm）。一个 COM 口同一时间只能被一个程序打开。

双击 `benchhub.exe`。浏览器会打开 `http://localhost:7300/`，benchhub 在通知区域放一个图标（看不到的话点时钟旁边的 `^`）。单击图标可以再次打开网页，右键是菜单。托盘菜单只有英文：

- **Show setup code** 只在主人还没有密码时出现，比如第一次启动。它打开网页，并把一次性设置码填好。设置码也在 `benchhub.exe` 旁边的 `setup-code.txt` 里（`logs\benchhub.log` 只写这个文件名）。每次启动都会换一个新的设置码，密码设好后这个文件会被删除。
- **Open log file** 打开 `logs\benchhub.log`，benchhub 的消息都写在这里。图标出现后，黑色的控制台窗口会自己关掉，免得被人误关。
- **Quit benchhub** 关闭所有端口并退出程序。正在进行的串口烧录也会被停掉，芯片可能只写了一半。

从命令提示符启动时，benchhub 不会动那个窗口。加 `-no-tray` 启动则不放图标，保留控制台窗口。

网页会请你作为这个 hub 的主人设一个密码。设置码已经填在表单里（它放在网址 `#` 后面，不会发到任何服务器），你只要把密码输两遍。之后每个页面都要输入密码，在这台电脑上和在别的电脑上一样。网页登录从最后一次使用起保持 7 天，重启后也有效。要在这台电脑上用命令行，先用 `benchhub login` 登录一次。

第一次运行时，Windows Defender 防火墙会问 benchhub 能否在网络上通信。勾选**专用网络**，其它机器上的 agent 才连得进来。这一项同时放行网页和 MCP 用的 7300 端口、打开 SSH 后用的 7322 端口，以及 benchhub 用来发现网络里其它 hub 的 UDP 7300 端口（见 [mesh.md 的“组网始终开启与局域网发现”](mesh.md#组网始终开启与局域网发现)）。不要把这些端口转发到公网。

## 3. 添加板子

打开 **添加设备**（Add device）标签页。电脑上每个串口都有一张卡片，上面写着 USB 产品名，比如 `COM8 — CP2102 USB to UART Bridge Controller`。**SSH 控制台**（SSH console）和**空白设备**（Empty device）两张卡片用来建一个不带串口的设备。点你那个串口的卡片，设好波特率，点 **添加设备**，再点 **连接**（Connect）。

每个设备启动时都是断开的，重启后也一样，除非你在它的 **常规**（General）标签页里勾了 **benchhub 启动时连接**（Connect when benchhub starts），这时 benchhub 一启动就连接它。页头的 **连接** 打开这个设备的全部端口（串口或 SSH 控制台、J-Link），**断开**（Disconnect）把它们关掉。几块板子共用一个 COM 口或一个 J-Link 时，也是一块板子一个设备，用哪块就连哪块。端口被另一个设备占着时，benchhub 会说出是哪个设备，并提出替你断开它。J-Link 设备断开期间，nRF Connect、J-Flash 等程序可以使用这个调试探针。AI agent 拿到控制权后也能连接和断开设备。

设备的设置：

- **Shell 提示符**（Shell prompt）预设告诉 agent 的 `console_exec` 命令什么时候结束。“Linux shell、U-Boot、Zephyr”适用于 OpenWrt、大多数 U-Boot 和 Zephyr shell（`uart:~$ `）。旧版本保存的设备会保留原来的模式，直到你打开它点一次 **保存**（Save）。
- 适配器有 USB 序列号时，**按 USB 序列号查找这个适配器**（Find this adapter by its USB serial number）会被勾上。FTDI 的适配器有序列号；CH340 没有；很多 CP2102 都报 `0001`。勾上后 benchhub 每次连接都按序列号找适配器，COM 号变了设备照样能用。两个端口序列号相同时，以 COM 号为准。
- **自动登录**（Automatic login）在串口控制台标签页的底部，用于每次重启后都要在串口上登录的板子。展开它，勾选**在这个控制台上自动登录**（Log in on this console automatically），填写控制台显示什么、要输入什么：默认是 `login: $` → `root`，`Password: $` → 密码（只按回车就能登录的，勾选**没有密码：只按回车**）。板子先打印“Please press Enter to activate this console”的，把这句话填进最后一栏：在空的输入框里按 <kbd>→</kbd> 就能填入灰色的示例文字，另外三个输入框也一样。benchhub 一看到这些文字就输入对应的回答，所以 agent 重启板子后能自己回到 shell。它只回应设备连接期间出现的提示：连接时板子已经停在登录提示上，就手动按一次回车。一分钟内登录失败三次后它会停下，并在活动面板里说明。
- 数据位、校验位、停止位和回车键发送的内容在控制台标签页的右侧一栏。
- 每个设备在 **设备**（Devices）下都有自己的页面（终端上方的铅笔图标也能打开），有五个标签页：**常规**（General，名称、描述，以及 agent 接管板子时会收到的操作说明）、**控制台**（Consoles）、**调试探针**（Debug probe）、**电源**（Power）和**共享**（Sharing）。每个标签页底部都有 **保存** 和 **删除**（Delete）。以后要修改或删除设备，也在这里。
- **控制台**：一个设备可以有多个控制台，每个一个标签页。**+ SSH** 在串口控制台旁边加一个走网络的 shell，**+ 串口**（+ Serial）再加一个串口。第一个控制台（标着 `1`）是 agent 不指定时默认用的，**设为第一个控制台**（Make it the first console）可以改。终端上方每个控制台一个标签，也可以选一种布局，最多并排看四个控制台。每个窗格有自己的控制台选择框，按键发往你点过的那个窗格，控制权按控制台分别持有。控制台可以改名，历史记录和保存的密码跟着它走。
- 如果一块板子有两个设备（比如 `router-uart` 和 `router-ssh`），把它们合成一个：在 **设备** 下打开串口那个设备的页面，进 **控制台**，点 **+ SSH**，填上另一个设备的地址、用户和密码，保存，再删掉另一个设备。
- SSH 控制台需要板子的地址、用户，以及密码或工作台电脑上的私钥文件。板子不要密码就能登录的，两项都留空，benchhub 会请你确认。没设私钥文件时，benchhub 会像 `ssh` 一样，也试工作台电脑自己的密钥（设了密码的话，先试密码）：Windows OpenSSH agent（`ssh-agent`）里的密钥，以及 `%USERPROFILE%\.ssh\id_ed25519`、`id_ecdsa`、`id_rsa`（有口令保护的会跳过）。老 SSH 服务器用的密钥交换和加密算法（CBC、3DES、SHA-1）它也都支持，但优先用安全的。第一次连接时会保存板子的主机密钥。板子重装后，打开设备的 **控制台** 标签页，点密钥旁边的 **忘记**（Forget）；agent 可以用 `console_address` 删除密钥，也能改地址。

### 接了 J-Link 的板子

1. 从 SEGGER 安装最新的 [J-Link Software and Documentation Pack](https://www.segger.com/downloads/jlink/)。旧版本不认识新芯片；nRF54L10 和 nRF54L05，Nordic 建议用 V8.58 或更新版本。装在哪个本地磁盘都行：benchhub 会在 C:、D:、E: 等盘的 `Program Files\SEGGER`、`Program Files (x86)\SEGGER`、`SEGGER` 和根目录里找，也会看安装程序登记的文件夹，然后用找到的最新版本。鼠标停在页头下方状态栏的 J-Link 标签上，可以看到用的是哪一个。装在别处的，在 **调试探针** 标签页的 **高级**（Advanced）里设置 **J-Link 软件文件夹**（J-Link software folder）。不需要设环境变量。
2. Nordic nRF 芯片还要装 [nRF Util](https://www.nordicsemi.com/Products/Development-tools/nRF-Util)（先装 `nrfutil`，再运行 `nrfutil install device`），并确认新开的命令提示符里能运行 `nrfutil`。之后 benchhub 用它烧录和擦除 nRF 芯片。较老的 J-Link（比如 J-Link V9）用 J-Link Commander 烧 nRF54L 会超时，用 nrfutil 就没问题。`nrfutil` 不在 `PATH` 里的，在 **调试探针** 标签页的 **高级** 里设置 **nrfutil 程序**（nrfutil program）。**烧录和擦除使用**（Flash and erase with）可以强制指定一个工具。
3. 关掉 J-Flash、Ozone、nRF Connect 等用 J-Link 的程序。一个调试探针同一时间只能给一个程序用。
4. 添加设备（或编辑已有设备），打开 **调试探针** 标签页，勾选**这块板有调试探针**（This board has a debug probe）。类型默认就是 **SEGGER J-Link**。
   - **目标芯片**（Target chip）填芯片在 J-Link 里的名字，比如 `nRF54L10_M33`。不确定准确名字的，运行 `JLink.exe`，输入 `ExpDevList devices.txt`，再输入 `q`，然后在这个文件里搜。
   - **调试探针序列号**（Probe serial number）印在探针上。只有插了多个 J-Link 时才需要填。
   - 板子没有自己的串口控制台时，**连接方式**（Connection）选 **无**（None）。
5. 页头下方的状态栏显示调试探针的状态：**运行中**（Running）、**已暂停**（Halted），或 **未连接**（Not connected）加原因。**烧录…**（Flash…）写入 `.hex`、`.elf` 或 `.bin` 并重启板子，把文件拖到终端上也一样。**擦除…**（Erase…）清空芯片。**内存…**（Memory…）不暂停 CPU 就能看任意地址的十六进制内容，只有查看权限的用户也能用。
6. 固件用了 SEGGER RTT 的，串口控制台旁边会出现一个 `rtt` 标签。如果它一直没有输出，在 **调试探针** 标签页的 **高级** 里填 RTT 控制块地址（固件 map 文件里 `_SEGGER_RTT` 的地址）。
7. 想用自己的 GDB 或 VS Code 调试，连到同一栏里 **GDB :3331** 按钮上显示的端口，见 [debugging.md](debugging.md)。你断开后，benchhub 和 agent 会重新拿回调试探针。

### 接了其它调试探针的板子（OpenOCD）

ST-Link、CMSIS-DAP 探针或 ESP32 内置的 JTAG，装好 OpenOCD，在设备的 **调试探针** 标签页里选 **OpenOCD**。要装什么、Windows 需要什么驱动、每种探针怎么设置，见 [openocd.md](openocd.md)。

### 接了电源继电器的板子

在板子的供电线上串一个 USB 继电器，板子卡死时你和 agent 都能给它断电重启。打开设备设置的 **电源** 标签页，勾选**这块板的电源经过 USB 继电器**（This board's power goes through a USB relay），再选继电器板。LCUS-1 这类串口继电器有自己的 COM 口（显示为 `USB-SERIAL CH340`）；USB HID 继电器不需要端口。之后终端上方会出现 **断电重启…**（Power cycle…）、**断电…**（Off…）和 **上电**（On）。买什么、怎么接线，见 [power.md](power.md)。

### 低功耗蓝牙

电脑自带的蓝牙适配器可以代替你平时用来检查设备的手机。在 Windows 里打开蓝牙，再打开 **蓝牙**（Bluetooth）标签页就能扫描和连接。要让 agent 也能用，在 **设置 → AI 工具**（Settings → AI tools）里勾选**低功耗蓝牙**（Bluetooth LE），之后 agent 能连到范围内的任何设备。不用装任何东西，设备也不会在 Windows 里配对。见 [ble.md](ble.md)。

## 4. 接入 AI agent 和同事

**连接**（Connect）标签页上有 MCP 地址和一个 **添加或管理 AI 代理**（Add or manage agents）按钮，点它会打开 **设置 → AI 工具**（Settings → AI tools）。

- 在 **新 AI 代理**（New agent）里填一个名字，点 **添加 AI 代理**（Add agent）。页面会显示这个 agent 的令牌，只显示这一次，同时给出要在运行 Claude Code 的电脑上执行的 `claude mcp add …` 命令，以及给其它 MCP 客户端用的 JSON 片段。每个 agent 有自己的令牌，所以两个 agent 共用一个工作台也不会被认成同一个。
- 设备 **共享**（Sharing）标签页上的 **本 hub 的 AI 代理可以**（This hub's AI agents may）决定 agent 在这台设备上能做什么：没改过就是 `operate`，改成 `view` 就只能看。
- 某个 agent 的令牌泄露了，点它旁边的 **新令牌**（New token）。旧令牌立刻失效，用它打开的连接也都断开。
- 同事不登录你的 hub。他在自己的电脑上跑 benchhub，在 **设置 → 组网**（Settings → Mesh）里和你的 hub 连起来；然后你在设备的 **共享** 标签页上给他的 hub 一个级别。见 [mesh.md](mesh.md)。
- 习惯用 PuTTY 或 `ssh`：SSH 默认关闭，要先在 **设置 → 网络**（Settings → Network）里勾选**允许大家从自己的终端（SSH、PuTTY）登录控制台**。之后用 **连接** 标签页上 **你自己的终端 (SSH)**（Your own terminal (SSH)）下面给出的命令，比如 `ssh -p 7322 router-01@192.168.1.20`，用你的密码或令牌登录；agent 用它的令牌登录。要改用密钥登录，把你的公钥（`id_ed25519.pub` 的内容）粘贴到 **设置 → 账户**（Settings → Account）里的 **SSH 公钥**（SSH public keys）。<kbd>Ctrl</kbd>+<kbd>]</kbd> 打开菜单：`t` 接管这个控制台，`w` 接管整块板子，`r` 全部释放，`b` 发送 break，`c` 连接，`d` 断开，`q` 退出。关掉 SSH 会结束所有打开的 SSH 会话。

**设置 → AI 工具** 决定给 agent 提供哪几组工具。每个工具都占 agent 的上下文，用不到的就取消勾选；没有设备用到的硬件（调试探针、电源继电器）对应的工具本来就不会提供。两组烧录工具（通过调试探针烧录、通过串口烧录）和低功耗蓝牙默认不勾选，要让 agent 用时再勾上。已经连着的 agent 重新连接后才看到变化。

**设置 → 网络** 里还可以改网页端口和 SSH 端口。新端口立即生效，旧端口随即关闭：网页会在新端口上重新加载，agent 和其他人要用新地址重新设置。

同一个标签页里的 **监听地址**（Listen on）决定其它电脑从哪里访问 benchhub：所有网络（`0.0.0.0`，默认）、仅本机（`127.0.0.1`），或这台电脑自己的某个地址，比如有线网卡的地址，而不是 Wi-Fi 或 VPN 的。只监听一个地址时，benchhub 也会监听 `127.0.0.1`，所以在工作台电脑上 `http://localhost:7300/` 照样能用。SSH 服务器跟着一起变。设置在不再监听的地址上的 agent 和人，要重新设置。电脑有多块网卡时，选其它机器能访问到的那个地址。

## 5. 一起使用

控制权按控制台分别持有。每个控制台窗格的标题栏显示谁持有它：**空闲**（Free）、**你**（You）、某个同事，或者 agent 的 **AI：名字**。页头的控制权标签显示你最后点过的那个控制台。

在没人持有的控制台里打字就会拿到它，其它控制台不受影响。**释放控制**（Release control）释放你在这块板子上持有的全部，让其他人或 agent 能拿到。**接管控制**（Take control）随时把你点过的那个控制台拿回来，前提是你对这块板子有管理权限；agent 在那里等待的调用会以 `revoked` 失败。旁边的 **▾** 菜单里有 **接管整块板**（Take the whole board）和 **全部释放**（Release everything）。

电源、调试探针和烧录都需要整块板子。每个控制台都空闲或都在你手里时，这些按钮才能用；别人持有任何一个时它们是灰的，鼠标提示会说谁持有哪个。别人持有某个控制台时，你在那里按的键不会发出去，横幅会说是谁在用。

你 10 分钟没有敲键，你在这块板子上持有的全部会自动释放。这个时间（1 分钟到 1 小时）或者关闭这个功能，在 **设置 → 常规**（Settings → General）里改，那里也有给 agent 的同样设置。

右侧的活动面板列出每一个操作，agent 的操作会高亮显示。

## 更新

以主人身份点页面右上角你的名字（**已登录：…**，Signed in as …），会打开 **设置 → 关于与更新**（Settings → About & updates）；点 **检查更新**（Check for updates），再点 **更新到 …**（Update to …）。benchhub 从 GitHub 下载新版本，校验后替换 `benchhub.exe`（旧的保留为 `benchhub.exe.old`，直到下次启动），然后不带控制台窗口重新启动，还是同一个托盘图标。原来连着的设备会重新连接，网页会重新加载。有板子正在通过串口烧录时，更新会被拒绝，等烧录完成再装。

下载来自 github.com，所以在代理后面的工作台电脑需要给 benchhub 设置 `HTTPS_PROXY`。要手动更新，从托盘图标退出 benchhub，把新的包解压覆盖旧文件，再启动。

## 不开窗口运行

benchhub 启动时会在浏览器里打开网页，除非之前的标签页还开着：那个标签页几秒内就会找到新的 benchhub。benchhub 的每个应答都带着版本号，所以开着的网页（包括其它电脑上的）在更新后会自己重新加载。有对话框开着或者页面有未保存的修改时，它会等你弄完。浏览器为省内存而休眠的标签页不会应答，所以会再开一个。

`benchhub.exe -no-browser` 永远不打开浏览器。其它选项：

- `-listen 127.0.0.1:7300` 让 benchhub 只在这台电脑上可用，仅本次运行有效（不会保存）；
- `-config D:\bench\benchhub.yaml` 使用另一个配置文件。

## 常见问题

| 现象 | 原因和办法 |
|---|---|
| 每个页面顶部都有红色提示“benchhub 不能写入 …”；保存设备或上传固件时报 `Access is denied` | 你的账户不能写 benchhub 所在的文件夹，比如它在 `C:\Program Files` 下面，或者是管理员解压的。退出 benchhub，把整个文件夹移到你自己的位置，例如 `C:\benchhub\`；或者右键点这个文件夹，选**属性 → 安全 → 编辑**，给你的账户加上**修改**权限。提示会在半分钟内自己消失。在这之前，你改的内容都存不下来，会话日志也会缺一段。 |
| 页头显示“端口已关闭”（Port closed），日志文件里有 `Access is denied` | 另一个程序占着这个 COM 口。 |
| 重新插拔后 COM 号变了 | 没有唯一 USB 序列号的适配器（所有 CH340、很多 CP210x），Windows 按它所在的 USB 插口命名，换个插口就换个 COM 号。插回原来的插口，或者编辑设备重新选端口（agent 可以用 `console_address` 改）；如果有 **按 USB 序列号查找这个适配器**，保持勾选。控制台和继电器的报错会说同类适配器现在在哪里（“The same kind of adapter (…, 10C4:EA60) is at COM19 now”）。要固定 COM 号，在设备管理器里设置：端口的 **属性 → 端口设置 → 高级 → COM 端口号**。 |
| 显示 benchhub 消息的窗口不见了 | 图标出现在通知区域后，它是故意关掉的。右键图标选 **Open log file**，或者打开 `logs\benchhub.log`。 |
| 出现乱码 | 波特率不对。 |
| SSH 控制台显示 **未连接**，提示里说“板子只接受密钥登录”“板子要求输入密码”或“板子拒绝了密码” | 提示里写明了板子接受什么。只接受密钥的板子，把工作台电脑上某个密钥的公钥加进板子的 `~/.ssh/authorized_keys`（OpenWrt 的 root 用 `/etc/dropbear/authorized_keys`），或者把 **本机上的私钥文件**（Private key file on this machine）设成板子认的那个私钥。否则填对用户名和密码；用户设了密码的板子，不接受空密码。 |
| 活动面板显示“automatic login stopped” | 板子一直在要求登录：设备设置里的用户名或密码不对，或者提示文字匹配到了别的内容。改好后保存，会重新尝试登录。 |
| 按 Esc 后按键到不了板子（比如退不出 vi），并出现“按键没有发送到终端”的提示 | 带 Vim 风格快捷键的浏览器扩展（Vimium、Vimium C、Surfingkeys 等）截走了 Esc，把焦点移出了终端。在扩展里排除 benchhub 的地址，或者用页头的 **按键 → Esc**（Keys → Esc）。 |
| <kbd>Ctrl</kbd>+<kbd>C</kbd> 发了中断而不是复制，或者 <kbd>Ctrl</kbd>+<kbd>Shift</kbd>+<kbd>C</kbd> 打开了浏览器的开发者工具 | 先选中文字：选中文字时 <kbd>Ctrl</kbd>+<kbd>C</kbd> 复制，没选中时才中断；<kbd>Ctrl</kbd>+<kbd>Shift</kbd>+<kbd>C</kbd> 在终端里永远是复制。粘贴用 <kbd>Ctrl</kbd>+<kbd>V</kbd> 或 <kbd>Ctrl</kbd>+<kbd>Shift</kbd>+<kbd>V</kbd>。设备设置旁边的终端按钮可以关掉 <kbd>Ctrl</kbd>+<kbd>C</kbd> / <kbd>Ctrl</kbd>+<kbd>V</kbd> 的这种用法，或者打开「选中即复制」。 |
| 往 U-Boot 等 bootloader 里粘贴时丢字符 | 它跟不上全速粘贴。在终端菜单的 **串口慢速粘贴** 里选一档速度。 |
| <kbd>Ctrl</kbd>+<kbd>W</kbd> 关掉了浏览器标签页，而不是在 shell 里删一个词 | 浏览器保留这个快捷键，不会交给网页。在终端里按 <kbd>Ctrl</kbd>+<kbd>Backspace</kbd>，或者用 **按键 → Ctrl-W**，两者都发送 Ctrl-W。在终端里按住 <kbd>Ctrl</kbd> 打字时，浏览器关标签页前会先问一下。 |
| agent 连不上 | 检查：防火墙提示是否对 agent 所在的网络放行了；**连接** 标签页上的地址从 agent 的机器能不能访问；agent 用的是不是它当前的令牌；它能不能看到这块板子：设备的 **共享** 标签页给本 hub 的 agent 设成 `none` 时，这块板子会报告为不存在。 |
| benchhub 自己停了（图标没了） | 打开 `benchhub.yaml` 旁边的 `logs\benchhub.log`。最后几行会写原因：`stopping reason=…`（Ctrl+C、窗口被关、Windows 注销）、`benchhub stopped error=…`，或者崩溃时的堆栈（窗口里看不到）。提交 bug 时请附上这个文件。 |
| `cannot listen on 0.0.0.0:7300` | benchhub 已经在运行，或者别的程序占了 7300 端口。用 `-listen 0.0.0.0:7400` 启动，再到 **设置 → 网络** 里把端口设成它，以后就一直用这个。 |
| **设置** 或 **连接** 显示“SSH 服务器未运行：无法在 … 上监听”（The SSH server is not running: cannot listen on …） | 别的程序占了那个端口。在 **设置 → 网络** 里换一个 SSH 端口。SSH 服务器没运行时，标签页上有一个红点。 |
| J-Link **未连接**：“未找到 SEGGER J-Link 软件”（SEGGER J-Link software not found in …） | 安装 J-Link 软件，或者在 **调试探针** 标签页的 **高级** 里设置 **J-Link 软件文件夹**（`JLink_V…` 文件夹，或者它上一级的 `SEGGER` 文件夹）。 |
| J-Link **未连接**：“J-Link V… 不认识设备”（J-Link V… does not know the device） | 这个 J-Link 软件比芯片老，或者芯片名写错了。安装最新的 J-Link 软件，benchhub 会自己换用装好的最新版本。 |
| J-Link **未连接**：“Could not connect to target” | 板子没上电、SWD 线松了，或者芯片名写错了。开了访问端口保护的 nRF 芯片，用 `nrfutil device recover` 恢复一次（会擦除芯片）。 |
| 烧录失败：“Timeout while programming sector … RAMCode did not respond in time” | J-Link 的固件太老，烧不了这颗芯片（J-Link V9 烧 nRF54L10 时遇到过）。nRF 芯片就装 nrfutil（第 2 步），其它芯片换一个新一点的 J-Link。 |
| 烧录 nRF 芯片时报告“worked on the second attempt only” | nrfutil 第一次没认出芯片（`Unknown device family`），benchhub 又跑了一次。偶尔出现没关系；经常出现的话，检查 SWD 线和板子的供电。两次运行都记在 `probe_log` 里。 |
| 读内存失败，报 `gdb server error E01` | 让 agent 调用 `probe_log`，J-Link GDB Server 会说明原因。 |
| 刚用过别的工具后 J-Link **未连接** | 那个工具还占着调试探针，把它关掉。benchhub 几秒内会重新连上。 |
