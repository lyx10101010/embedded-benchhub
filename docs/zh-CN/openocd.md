# 通过 OpenOCD 使用其他调试探针

[English](../openocd.md)

SEGGER J-Link 由 SEGGER 自己的软件驱动。其他探针都通过 [OpenOCD](https://openocd.org/)：ST-Link、CMSIS-DAP 和 DAPLink、较新 ESP32 芯片内置的 JTAG，以及 OpenOCD 有接口脚本的其他探针。benchhub 会启动你安装的 OpenOCD，就像启动 J-Link GDB Server 一样，页面上的按钮和给 agent 的工具也都一样。

> **状态。** 这个驱动还很新。在真实硬件上，它通过 CMSIS-DAP 探针烧录、复位、暂停并读取过 RP2350（Raspberry Pi Pico 2 W）；通过板载 ST-Link 操作过 STM32F401（NUCLEO-F401RE），包括观察点、故障和写寄存器；还配合 Espressif 的 OpenOCD，通过 ESP32-S3 自己的 USB JTAG 操作过它。其他探针和芯片只在模拟的 OpenOCD 上跑过。遇到问题请反馈，并附上 `probe_log` 的输出。

## 需要安装什么

benchhub 不自带 OpenOCD，请在工作台电脑上安装：

| 用于 | 安装 | 说明 |
|---|---|---|
| STM32、RP2040 等 Arm 芯片 | 较新的 OpenOCD，例如 [xPack OpenOCD](https://xpack-dev-tools.github.io/openocd-xpack/) | 发行版自带的旧版本缺少较新的芯片。 |
| RP2350（Raspberry Pi Pico 2、Pico 2 W） | Raspberry Pi 的版本：[pico-sdk-tools releases](https://github.com/raspberrypi/pico-sdk-tools/releases) 里的 `openocd-…-x64-win.zip`（或 Linux、macOS 的压缩包）。VS Code 的 Raspberry Pi Pico 扩展装的也是这个版本。 | OpenOCD 0.12.0 没有 `target/rp2350.cfg`。 |
| ESP32 | Espressif 的版本 [openocd-esp32](https://github.com/espressif/openocd-esp32)（ESP-IDF 会安装它） | 主线 OpenOCD 不能烧录 ESP32 芯片。 |

`openocd` 必须能在新开的命令提示符里运行。不能的话，在设备的 **调试探针**（Debug probe）页的 **高级**（Advanced）里，把 **OpenOCD 程序**（OpenOCD program）设成程序本身或它所在的文件夹。

在 Windows 上，有些探针还需要驱动：

- **ST-Link**：ST 的 ST-Link 驱动。
- **CMSIS-DAP**：大多数探针不需要。
- **ESP32 内置 JTAG**：Espressif 的 USB JTAG 驱动（ESP-IDF 安装程序会提供），或者用 Zadig 给 “USB JTAG/serial debug unit” 接口装 WinUSB。

## 配置设备

在设备设置里打开 **调试探针** 页，勾选 **这块板有调试探针**（This board has a debug probe），在 **调试探针**（Probe）下拉框里选 **OpenOCD：ST-Link、CMSIS-DAP、ESP32 内置 JTAG 等**（OpenOCD: ST-Link, CMSIS-DAP, ESP32 built-in JTAG and others）。

| 设置 | 填什么 |
|---|---|
| **适配器**（Adapter） | 探针类型：**ST-Link**、**CMSIS-DAP / DAPLink**，或者 **由板级脚本指定（ESP32 内置 JTAG）**（Named by the board script (ESP32 built-in JTAG)）。**其他脚本…**（Other script…）可以填你的 OpenOCD 里的任意接口脚本。 |
| **芯片或板级脚本**（Chip or board script） | 芯片的脚本，就是命令行里 `-f` 后面的那部分：`target/stm32f4x.cfg`、`target/rp2040.cfg`、`board/esp32c3-builtin.cfg` 等。 |
| **调试探针序列号**（Probe serial number） | 只在接了多个同类探针时需要。 |
| **速度 (kHz)**（Speed (kHz)） | 留空就用脚本的默认值。有些脚本没设速度，`target/rp2350.cfg` 就是其中之一，这时 OpenOCD 以 100 kHz 运行，烧录很慢：可以填 4000。线长或接线质量差时调低。 |
| **额外的 OpenOCD 命令**（Extra OpenOCD commands，在“高级”里） | 每行一条，在 `init` 之前按顺序执行，例如 `transport select swd`。 |
| **连接后复位芯片**（Reset the chip after connecting，在“高级”里） | benchhub 连接时 OpenOCD 会暂停 CPU，benchhub 随后让它继续运行。勾选后，benchhub 在每次 OpenOCD 启动后改为复位芯片。RP2350 要勾上，见下文。 |

示例：

| 板子 | 适配器 | 脚本 |
|---|---|---|
| ST Nucleo（板载 ST-Link） | ST-Link | `target/stm32f4x.cfg`，或芯片所属系列的脚本 |
| 接在 CMSIS-DAP 探针上的板子 | CMSIS-DAP / DAPLink | 芯片的脚本，例如 `target/rp2040.cfg` |
| 接在 CMSIS-DAP 探针上的 Raspberry Pi Pico 2 或 Pico 2 W | CMSIS-DAP / DAPLink | `target/rp2350.cfg`（固件是为 RISC-V 内核编译的则用 `target/rp2350-riscv.cfg`） |
| 通过自身 USB 口连接的 ESP32-C3 或 -S3 | 由板级脚本指定 | `board/esp32c3-builtin.cfg`、`board/esp32s3-builtin.cfg` |

很多探针的引脚按 JTAG 标注。用 SWD 时，把 **TCK**（或 CK）接到板子的 SWCLK，**TMS**（或 IO）接到 SWDIO，GND 接 GND；TDI 和 TDO 不接。

在 `benchhub.yaml` 里：

```yaml
targets:
  - name: nucleo-01
    consoles:
      - {name: uart0, driver: serial, port: COM9, baud: 115200}
    probe:
      driver: openocd
      adapter: interface/stlink.cfg
      target: target/stm32f4x.cfg
      # speed: 4000                     # kHz；留空用脚本的默认值
      # openocd: C:\tools\openocd      # 程序本身或它所在的文件夹
      # serial: 066DFF…                 # 接了多个探针时
      # commands: ["transport select swd"]
      # reset_on_connect: true          # RP2350 需要
```

### Raspberry Pi Pico 2（RP2350）

勾选 **连接后复位芯片**。OpenOCD 连接 RP2350 时，会在芯片上执行几条指令来读取 flash 芯片的 ID，而这几条指令会关掉正在运行的固件已经配置好的协处理器（GPIO 协处理器和 FPU）。固件下次用到它们时就会 HardFault，通常不到一秒。不勾这个选项的话，连接后要手动点 **复位**（Reset）。每次 OpenOCD 启动只发生一次，之后的烧录和复位都没问题。

**速度 (kHz)** 也要设，例如 4000：`target/rp2350.cfg` 没有设置速度。

## 各项功能怎么工作

- **复位、暂停、运行、内存、寄存器**：和 J-Link 一样。benchhub 连接 OpenOCD 时 OpenOCD 会暂停 CPU；benchhub 立即让它继续运行，勾选了 **连接后复位芯片** 时则复位它。
- **烧录**：对 `.hex`、`.elf` 或 `.bin` 依次编程、校验并启动（`program … verify reset`）。`.bin` 需要给出地址。烧录期间 RTT 会停止，OpenOCD 也不再保存烧录算法借用的那段 RAM（`-work-area-backup 0`）：烧录结束时的复位反正会丢掉这段 RAM，而把它写回去又慢，还在 DAPLink 的 HID 传输上失败过。
- **CPU 状态**：benchhub 每秒问一次 OpenOCD CPU 是否在运行，所以芯片自己停下时（停在故障处理函数的断点指令上，或者用 `probe_monitor "wp …"` 设的观察点上）会显示为已暂停。
- **ESP32 烧录**：一次一个 `.bin`，带上地址，地址按编译输出里给的来（例如 bootloader 在 `0x0` 或 `0x1000`，分区表在 `0x8000`，应用在 `0x10000`）。`.elf` 或 `.hex` 会被拒绝，因为 OpenOCD 会按文件里的地址写入，而在 ESP32 上那些地址不是 flash 偏移。芯片的 USB 口同时也是它的串口控制台：在同一个设备里为这个口加一个串口控制台。不用探针的话，同样的芯片可以用 esptool 通过这个串口烧录，见 [esp32.md](esp32.md)。
- **ESP32 内存**：Espressif 的 OpenOCD 通过暂停的 CPU 读 ESP32 的内存，所以先 `probe_halt`，读完再 `probe_go`。
- **ESP32 寄存器**：对 Xtensa 内核（ESP32、-S2、-S3），Espressif 的 OpenOCD 不向 GDB 提供寄存器名，所以 benchhub 用 OpenOCD 的 `reg` 命令读取：`pc`、`a0`…`a15`（当前寄存器窗口）、`ar0`…`ar63`、`ps`、`sar`、`exccause`、`excvaddr`、`epc1` 等。128 位向量寄存器不包括在内。
- **擦除**：擦除第一个 flash bank，CPU 保持暂停。
- **写内存**（`probe_write_memory`）：可以写 RAM 和外设。按 OpenOCD 的内存映射落在 flash 上的写入会被拒绝：OpenOCD 会回答 OK，而芯片会忽略它（STM32 只会在 flash 控制器里置错误标志）。flash 要用 **烧录…**（Flash…）写。
- **错误**：只要 OpenOCD 给了原话，错误里就带着它，例如 `Failed to read memory at 0x60000000`。
- **连接丢失**：遇到某些协议错误后，OpenOCD 会关闭 benchhub 的 GDB 连接。benchhub 在下一次操作时发现，显示 **未连接**（Not connected）和原因，然后重启 OpenOCD，需要几秒钟。之后 CPU 继续运行；勾选了 **连接后复位芯片** 时则被复位。
- **RTT**：固件使用 SEGGER RTT 时，和 J-Link 一样有一个 `rtt` 控制台。benchhub 在连接后、烧录后和复位后寻找固件的控制块，所以没有 RTT 固件的芯片（比如新板子）照样能烧录。控制台一直没有输出时，在 **高级** 里设置控制块地址（`arm-none-eabi-nm app.elf | grep _SEGGER_RTT` 能查到）。ESP32 芯片不提供 RTT。
- **monitor 命令**（`probe_monitor`）就是 OpenOCD 命令：`reset init`、`flash info 0`、`mdw 0x20000000 4`、`wp 0x20000aba 1 w`（固件写这个字节时停下）、`rwp 0x20000aba`。
- **你自己的 GDB**：接入方法见 [debugging.md](debugging.md)。

OpenOCD 的端口只在工作台电脑上：benchhub 启动它时绑定 `127.0.0.1`，并关闭它的 telnet 和 Tcl 端口。

### 查找崩溃原因

下面的做法在 Raspberry Pi Pico 2 上验证过，适用于任何 Cortex-M；ESP32 的情况在列表后面。

1. 控制台没了输出，`probe_status` 显示 `halted`：固件进了故障处理函数。`probe_registers` 显示那里的 PC，LR 是 `EXC_RETURN` 值，例如 `0xffffffe9`。
2. 用 `probe_read_memory` 读 SP 处的异常栈帧（r0–r3、r12、LR、PC、xPSR，共 32 字节），以及 `0xe000ed28` 处的故障寄存器（CFSR、HFSR、DFSR、MMFAR、BFAR，共 20 字节）。把栈里保存的 PC 和 LR 交给 `arm-none-eabi-addr2line -e app.elf`，就能得到源代码行。
3. 卡死时，暂停、读 PC、继续运行，重复几次。每次 PC 都一样，那里就是死循环。
4. 双核芯片要两个核都看。`probe_monitor "targets <chip>.cpu1"` 之后，`probe_monitor "reg pc"` 读的是第二个核（在 ESP32 上 `probe_registers` 也是）；`targets <chip>.cpu0` 切回去。
5. 内存被悄悄改掉时，在它上面设一个写观察点，CPU 会停在写它的那条指令上。OpenOCD 只在 CPU 暂停时设置观察点：`probe_halt`，`probe_monitor "wp <address> <length> w"`，`probe_go`。命中后 `probe_status` 显示 `halted`。用 `rwp <address>` 删除。设备暂停太久会断开蓝牙连接。
6. 在 Cortex-M33 上，栈溢出可能悄无声息地破坏内存。用 `probe_write_register` 设置栈下限（CPU 暂停时把 `msplim_s` 设为栈底）。下次溢出会立即触发故障，CFSR 为 `0x00100000`（STKOF），停在移动 SP 的那条指令上。

在 ESP32 上（在 ESP32-S3 上通过它自己的 USB JTAG 试过），ESP-IDF 的 panic 处理程序会发现调试器在场。它不再打印 backtrace 并重启，而是把 CPU 停在出错的指令上（“Setting breakpoint at 0x… and returning”），`probe_status` 显示 `halted`。这时 `probe_registers` 显示 `exccause`（28 LoadProhibited、29 StoreProhibited、20 InstrFetchProhibited 等）、`excvaddr`（它试图访问的地址）和 `pc`；`xtensa-esp32s3-elf-addr2line -e app.elf <pc>` 给出源代码行。`a0` 是返回地址，最高两位存的是寄存器窗口，把它们换成 `0x4`（`0x8200e01a` 变成 `0x4200e01a`）。ROM 里的地址（S3 上是 `0x4000_0000`–`0x4006_0000`）要用 ESP-IDF 的 ROM ELF 文件解析（`$ESP_ROM_ELF_DIR`）。继续运行会再次出错；`probe_reset` 重新启动。观察点命中时 `debugcause` 为 `0x4`。

## 连不上时

探针栏显示 **未连接** 和 OpenOCD 给出的原因，`probe_log` 里有完整输出。

| 显示的原因 | 原因 |
|---|---|
| "OpenOCD not found" | 安装 OpenOCD，或者设置 **OpenOCD 程序**。 |
| "Can't find target/…cfg" | 这个 OpenOCD 里没有这个脚本。检查名字，或者换用更新的版本（ESP32 用 Espressif 的）。 |
| "open failed"、"unable to find a matching CMSIS-DAP device"、"No J-Link device found" | 探针没插、被别的程序占用，或者缺少 Windows 驱动。 |
| "init mode failed"、"Error connecting DP"、"Examination failed" | 探针正常，但芯片没有响应：板子没通电、接线或脚本不对，或者速度太高。 |
| "error writing data"、"CMSIS-DAP command mismatch"，然后 OpenOCD 退出（`probe_log`） | 探针通过 USB HID 使用 CMSIS-DAP v1（日志里会写明），大块传输时不时失败。benchhub 会重启 OpenOCD；重新烧录，如果同一个探针上的串口控制台没了输出，就重新连接设备。根本的办法是把探针固件升级到支持 CMSIS-DAP v2（USB bulk）的版本，速度也快得多。 |
| 擦除或烧录时报 "Target not halted" | 先试试 **复位**。有些芯片需要 `reset init`（用 `probe_monitor` 发送）。 |
