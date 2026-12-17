# 通过串口烧录 ESP32 板子

[English](../esp32.md)

大多数 Espressif 的板子没有调试探针，只有一个 USB 串口，用 Espressif 的 [esptool](https://github.com/espressif/esptool) 通过它烧录。benchhub 可以替你在某个串口控制台的端口上运行 esptool。这样一根线既当控制台又能烧录，agent 也可以自己编译、烧录、读启动日志，中间不需要人插手。

> **状态。** 在 ESP32-S3-DevKitM-1 上试过它的两个口：USB 转 UART 桥接口，以及芯片自带的 USB 口（USB-Serial-JTAG）。分开的多个文件和合并后的单个镜像都烧录成功，两种方式下启动日志都从 ROM 的第一行开始完整无缺。其他板子可能在 [你的板子可能不同的地方](#你的板子可能不同的地方) 列出的几点上有差别。

想通过调试探针烧录（ESP32-C3 和 -S3 的 USB 口上有 JTAG），见 [openocd.md](openocd.md)。串口方式只需要一根线，所有 ESP32 和 ESP8266 板子都能用。

## 需要安装什么

在工作台电脑上安装 esptool，benchhub 不自带它。

```sh
pip install esptool        # 然后：esptool version
```

ESP-IDF 也会安装它。benchhub 先在 `PATH` 上找 `esptool` 和 `esptool.py`，再试 `python3 -m esptool` 和 `python -m esptool`。esptool 装在别处的话，在设备设置里填它的完整路径。

## 配置

在设备设置里，打开板子 USB 口对应的串口控制台，展开 **通过此串口烧录**（Flashing over this port）：

| 字段 | 填什么 |
|---|---|
| **工具**（Tool） | esptool |
| **芯片**（Chip） | esptool 对芯片的叫法（`esp32`、`esp32c3`、`esp32s3` 等），留空让 esptool 自己识别 |
| **烧录时的波特率**（Speed while flashing） | 留空为 460800。它和控制台自己的波特率无关。 |
| **程序**（Program） | esptool 在 `PATH` 上时留空，否则填完整路径 |

在 `benchhub.yaml` 里：

```yaml
consoles:
  - name: uart
    driver: serial
    port: COM7
    baud: 115200
    flash:
      tool: esptool
      chip: esp32c3
      # baud: 460800       # 烧录时的波特率
      # program: C:\tools\esptool.exe
```

## 烧录

终端上方的 **烧录…**（Flash…）最多接受三个文件，每个带一个 flash 偏移。ESP-IDF 编译后会在 `build/flasher_args.json` 里列出文件和偏移，一般是：

| 文件 | 偏移 |
|---|---|
| `bootloader.bin` | `0x0`（ESP32-C3、-S3、-C6）或 `0x1000`（ESP32、ESP32-S2） |
| `partition-table.bin` | `0x8000` |
| 应用程序 | `0x10000` |

合并后的单个镜像写到 `0x0`。**先擦除整个 flash（芯片上保存的设置会丢失）**（Erase the whole flash first）会把固件存在芯片上的东西也清掉，例如 Wi-Fi 设置。

过程如下：

1. benchhub 关闭控制台的串口，因为 esptool 要独占这个口。控制台显示 "the port is with esptool"，不接受按键。
2. esptool 让芯片进入 bootloader，写入并校验文件，然后让芯片停在 bootloader 里。
3. benchhub 重新打开串口，自己在 RTS 上发一个脉冲复位芯片。复位发生在串口打开之后，所以控制台里的启动日志从第一行开始。

工具失败时，页面会显示它的输出，串口照样会恢复。

一块芯片同一时刻只能有一次烧录。esptool 运行期间，通过调试探针或板子的另一个串口烧录或擦除都会被拒绝（`flash_running`），探针的其他操作也一样：esptool 已经把芯片复位进了它的加载程序，这时暂停或复位会把烧录搞坏。反过来，探针烧录期间也是如此。

板子正在断开时开始烧录会被拒绝（`not_connected`）；benchhub 正在安装更新时也会被拒绝（`updating`），因为随后的重启会把烧录停在半路。

烧录一旦开始就会跑完，即使有人接管了控制权，或者 agent 的连接断了，因为中途停掉 esptool 会让芯片只写了一半。30 分钟后仍未结束则放弃。烧录结束时芯片会被复位，即使期间有人接管了控制权也一样。

esptool 结束之前，别的东西都不能用它的串口。断开板子、带 take over 连接同一个串口上的另一个设备、编辑或删除这个设备，都会被拒绝（`flash_running`）；安装更新也会被拒绝（`cannot_update`），因为更新会重启 benchhub。停止 benchhub（Ctrl+C、托盘菜单的 **Quit benchhub**，或者服务停止）会停掉 esptool，时间线会提示芯片可能只写了一半：重启后再烧一次。

在脚本里：

```sh
benchhub flash esp-board 0x0 bootloader.bin 0x8000 partition-table.bin 0x10000 app.bin
benchhub flash -erase-all esp-board          # 只擦除
```

## agent

只有在 **设置 → AI 工具**（Settings → AI tools）里勾选 **通过串口烧录，并可用任意参数运行 esptool 和 espefuse**（Flash over the serial port, and run esptool and espefuse with any arguments）后，agent 才能拿到 `serial_flash` 和 `esptool` 工具。和通过调试探针烧录一样，它默认关闭，要工作台主人打开；关着的时候，REST API 也会拒绝 agent 的令牌（`tool_off`）。

烧录需要整块板（它还会复位芯片），所以调用 `acquire_control` 时不带 `consoles`。只要有别人持有任何一个控制台，就会被拒绝。一次典型的过程：

```text
acquire_control                                → 整块板
serial_flash   files: [{file_id: "…", address: "0x0"}, {file_id: "…", address: "0x8000"}, {file_id: "…", address: "0x10000"}]
               → "the chip was reset; its output starts at since=18234"
console_expect pattern: "app_main|Guru Meditation" since: 18234
release_control
```

文件先用 `POST /api/v1/targets/<device>/files?name=app.bin` 上传；小文件也可以用 `content_base64` 直接传。一次调用最多 16 个文件。

## 自己运行 esptool 和 espefuse

`serial_flash` 只会写文件。开了 Secure Boot 和 Flash 加密的芯片要做的更多：先读 eFuse（有时还要烧一个），镜像要加密写入，bootloader 可能要加 `--force`。为此 agent 有一个 `esptool` 工具。它在控制台的串口上用 agent 自己的参数运行 esptool 或 espefuse，就像人在命令行里敲的一样，规矩和烧录相同：需要整块板，运行期间控制台关闭，一旦开始就会跑完，一块芯片同一时刻只跑一个工具。

espefuse 和 esptool 装在一起。benchhub 先在设备设置里填的 esptool 旁边找（`esptool.exe` 旁边的 `espefuse.exe`），再到 `PATH` 里找，最后试 `python -m espefuse`。

benchhub 会加上什么、拒绝什么：

- **串口就是这个控制台的串口。** benchhub 在最前面加上 `--port`，参数里的端口（`--port`、`-p`，以及 Python 认的缩写）一律拒绝，因为别的串口可能是别人正在用的板子。参数里没给时，还会加上设备设置里的芯片（`--chip`），以及对 esptool 加上烧录速度（`--baud`，默认 460800）。
- **文件只写名字，放在这次运行自己的目录里。** 每次运行都从一个新的空目录开始；`files` 把上传的文件按名字放进去，参数里只写这些名字。路径、盘符（`C:x`）、Windows 设备名（`COM3`、`NUL`）、程序可能会加载或执行的文件（`.py`、`.dll`、`.exe` 等）和从文件读参数（`@flash_args`）都会被拒绝，所以一次运行碰不到 bench PC 上目录以外的任何东西。程序在目录里写出的文件（`read_flash`、`merge_bin`、espefuse 的 `dump`）会带着 `file_id` 返回：小文件直接附上内容（文本不超过 64 KiB，二进制不超过 4 KiB，用 base64）；所有文件都可以从 `GET /api/v1/targets/<device>/files/<file_id>` 取回，也可以放进后面某次运行的 `files`。运行结束后目录会被删掉。
- **不运行脚本。** espefuse 的 `execute_scripts` 会在 bench PC 上运行 Python，会被拒绝；请把命令直接写成参数。

被拒绝的参数在动串口之前就返回 `bad_request`。程序运行了但失败时，返回 `tool_failed` 和它的全部输出。

esptool 结束时会复位芯片，那时控制台还关着，启动日志的头几行就丢了。传 `--after no_reset`（esptool 5 写作 `no-reset`）和 `reset: true`：benchhub 会在控制台重新打开后再复位芯片，和 `serial_flash` 之后一样。espefuse 结束后芯片停在 bootloader 里。

烧写 eFuse 不可撤销。espefuse 会先要求输入 `BURN`，这里没有人回答它：除非在命令前面加 `--do-not-confirm`，否则烧写会失败。

给已经开启 Flash 加密（开发模式）的芯片重烧一个签过名的应用：

```text
acquire_control
esptool  args: ["--no-stub", "get_security_info"]
esptool  program: "espefuse", args: ["summary", "--format", "json", "SPI_BOOT_CRYPT_CNT", "DIS_DOWNLOAD_MANUAL_ENCRYPT"]
esptool  args: ["--no-stub", "read_flash", "0x9000", "0x6000", "nvs.bin"]     → 一份备份，带 file_id
esptool  args: ["--no-stub", "--after", "no_reset", "write_flash",
                "--flash_mode", "keep", "--flash_freq", "keep", "--flash_size", "keep",
                "--encrypt-files", "0x20000", "app.bin"]
         files: [{file_id: "…"}], reset: true
         → "esptool succeeded … the chip was reset; its output starts at since=31337"
console_expect pattern: "flash encryption" since: 31337
release_control
```

开了 Secure Boot 的芯片可能不让 esptool 的 stub 运行（"Failed to start stub"）：每条 esptool 命令都加 `--no-stub`。`read_flash` 读出的是 flash 里存的原样，也就是密文，所以这样的备份要用普通的 `write_flash` 写回，不加 `--encrypt-files`。

> **状态。** 在一块开了 Secure Boot v2 和 Flash 加密（开发模式）的 ESP32-S3 上，经它的 USB 转 UART 桥接口试过：读安全状态和 eFuse，读出加密分区的备份再写回，把一个签过名的合并镜像加密重烧，只烧应用和从 bootloader 起全部重烧（`--force`）各做了两遍。每次启动日志都完整；没有烧任何 eFuse。

## 你的板子可能不同的地方

- **烧录后的复位**：需要常见的自动复位电路（RTS 接芯片的使能脚），或者芯片自带的 USB 口。串口没有 modem 控制线时，benchhub 会说芯片没有复位：按一下板子上的复位键。
- **进入 bootloader**：esptool 同样通过 DTR 和 RTS 来做。板子没有这个电路的话，按住 BOOT 键再复位，然后烧录。
- **打开串口**：配了 esptool 的控制台，串口打开期间 DTR 和 RTS 一直保持低。这两根线拉高就会碰到芯片的复位和启动引脚：Windows 打开串口时把两根线都拉高，关闭时又一根一根放下，结果 ESP32-S3-BOX-3 每次连接都被复位，有时还停在 bootloader 里不出声。Linux 和 macOS 打开串口时系统仍会短暂拉高这两根线，benchhub 随后先放 RTS，再放 DTR。
- **通过芯片自带 USB 口烧录的板子**（ESP32-C3、-S3）：芯片复位时串口可能会短暂消失。benchhub 大约一秒内重新打开它，所以启动日志的头几行可能会丢；在 ESP32-S3-DevKitM-1 上一行都没丢。给控制台填适配器的 USB 序列号而不是端口名，这样端口名变了也能找回来。
- **在芯片自带的 USB 口上输入**：ESP-IDF 默认的控制台在 UART 上。它复制到 USB-Serial-JTAG 口的只是输出，固件从不读这个口。在这里输入的内容不会被接收：USB 口拒收，几秒后 benchhub 放弃写入并报 `not_taking_input`。请在 UART 上输入，或者把固件的主控制台改成 USB-Serial-JTAG 口（`CONFIG_ESP_CONSOLE_USB_SERIAL_JTAG`）。
- **esptool 版本**：esptool 5 改了命令和选项值的名字（`write_flash` 改成 `write-flash`，`no_reset` 改成 `no-reset`）。旧名字仍然能用，但每次运行都会逐个警告。benchhub 先问一次 esptool 的版本（`esptool version`），5 及以上用新名字，更早的版本或读不出版本时用旧名字。已在 ESP32-S3 上用 esptool 5.7.0 验证过。
