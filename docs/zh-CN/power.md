# 用 USB 继电器控制电源

[English](../power.md)

在工作台电脑的 USB 口上插一块继电器板，把它接进板子的供电线，benchhub 就能替你拔插电源。板子卡死时 agent 可以给它断电重启，板子网络断了也能进它的 bootloader，没人需要走到工作台前。

## 买什么

下面两种继电器板都可以，价钱都差不多是一杯咖啡。

| 继电器板 | 在电脑上显示为 | 能否读回状态 | 说明 |
|---|---|---|---|
| **LCUS-1**（还有 LCUS-2、-4、-8）：带 CH340 芯片的串口继电器 | 一个串口（`COM7`、`/dev/ttyUSB1`） | 否 | benchhub 记住自己最后设置的状态。benchhub 重启后，在第一次操作之前状态是“unknown”。 |
| **USB HID 继电器**（“USB relay module”，1 到 8 路，USB ID `16c0:05df`） | 没有串口，不需要驱动 | 是 | 每块板有一个五个字符的名字，插多块也能区分。只支持 Windows 和 Linux。 |

很多继电器板长得一模一样，下单前先核对商品描述：

| 买什么 | 搜索关键词 | 商品描述里应该有 |
|---|---|---|
| 串口继电器 | `LCUS-1 USB relay module`，或 `USB serial relay CH340 1 channel` | **CH340** 芯片，型号 **LCUS-1**，一路 5 V 继电器，命令 `A0 01 01 A2`（吸合）和 `A0 01 00 A1`（释放）。 |
| HID 继电器 | `USB HID relay module 1 channel 5V driverless` | **HID** 或**免驱**，没有 COM 口，USB ID **16C0:05DF**；设备一般自称 `USBRelay1`（或按路数叫 `USBRelay2`……）。 |
| 接进供电线的转接头 | `DC barrel jack adapter screw terminal male female pair` | 一公一母、带接线端子的 DC 转接头，尺寸和板子的电源接口一致。 |

用蓝牙、Wi-Fi 或按键控制的继电器板是另一类产品，用不了。

DC 接口的尺寸取决于你的板子。最常见的是外径 5.5 mm、内径 2.1 mm；5.5 × 2.5 mm 看起来一样，插上去却是松的。看电源适配器上的标签或者量一下插头，拿不准就两种各买一对。有了一公一母这对转接头，就不用剪断原来的电源线。

## 接线

只切换**低压直流这一侧**，也就是板子电源适配器的输出（5 V、12 V）。这些小继电器板不能用来切市电。

把电源的正极线断开，从继电器的触点走一遍；负极线直接连通。

```
                          relay board (its USB cable goes to the bench PC)
                         ┌───────────────────────┐
                         │   NO     COM     NC   │   screw terminals
                         └──────────┬───────┬────┘
                                    │       │
 power adapter                      │       │                      the board
 ┌────────┐   socket adapter        │       │      plug adapter    ┌──────────┐
 │        │   ┌─────────┐           │       │      ┌─────────┐     │          │
 │        ├───┤ +  ─────┼───────────┘       └──────┼─────  + ├─────┤ DC input │
 │        │   │         │       positive           │         │     │          │
 │        ├───┤ −  ─────┼──────────────────────────┼─────  − ├─────┤          │
 └────────┘   └─────────┘   negative, straight     └─────────┘     └──────────┘
```

1. 电源适配器插到**母头**转接头上，**公头**转接头插到板子上。
2. 用一根线把两个 **−** 端子连起来。
3. 母头转接头的 **+** 接继电器的 **COM**。
4. 继电器的 **NC** 接公头转接头的 **+**。
5. **NO** 空着不接。
6. 继电器的 USB 线插到工作台电脑上。

**为什么接 NC。** NC 是常闭触点：继电器不动作时，COM 和 NC 是通的，板子有电。所以 benchhub 没运行、工作台电脑重启、继电器 USB 线被拔掉时，板子都保持通电。只有“断电”才让继电器吸合，切断电源。除非你另外设置，benchhub 都按这种接法处理。只有想要反过来，也就是板子平时不通电、由 benchhub 打开时，才接 **NO**（常开），并在设备设置里把 **接线方式**（Wired through）设成 NO。

通电之前：

- **检查极性。** 大多数适配器是内芯为正，但不是全部。用万用表量一下母头转接头的两个端子；电源接反可能烧坏板子。
- **检查电流。** 这类继电器一般额定 10 A，板子通常只用 1 到 2 A，余量很大。不要超过继电器的额定电流。
- **手动试一遍。** 不插继电器的 USB 线时，板子必须能正常启动。插上以后，网页上的 **断电…**（Off…）必须能切断电源，**上电**（On）必须能恢复。如果点 **上电** 反而把板子关了，说明线接在 NO 上：改接到 NC，或者修改 **接线方式**。

用 USB 供电的板子要切的是它的 5 V 线：用一根能把线引出来的 USB 线，或者一块 USB 电源开关板。

## 设置

1. 插上继电器板。关掉其他正在用它的程序。
2. 在网页上打开设备的设置（终端上方的铅笔按钮，**设备设置**（Device settings）），进入 **电源**（Power）标签页，勾选 **这块板的电源经过 USB 继电器**（This board's power goes through a USB relay）。
   - **继电器板**（Relay board）：串口继电器或 USB HID 继电器。
   - **继电器的串口**（Relay's serial port，串口继电器）：继电器自己的串口，不是控制台的。`benchhub ports` 会列出所有串口；LCUS 板显示为 CH340。
   - **继电器板的名称**（Relay board's name，HID 继电器）：只有插了多块时才需要填。页面会列出找到的名称。
   - **继电器编号**（Relay number）：电源经过的是哪一路继电器，按继电器板上的编号（K1 就是 1）；单路板填 1。这不是继电器板的路数。2、4、8 路板的每一路都可以控制另一个设备，给每个设备填它自己的编号。
   - **接线方式**：NC 或 NO，和你的实际接线一致。
   - **重启时的断电时长**（Cycle off time）：断电重启时断电多久，0.5 到 30 秒。大多数板子 2 秒就够；电容大的板子要长一些。
3. 保存，然后 **连接**（Connect）设备。终端上方会出现 **电源**（Power）一栏，显示当前状态（上电、断电或未知），以及当前能用的按钮：通电时是 **断电重启…**（Power cycle…）和 **断电…**，断电时是 **上电**，状态未知时三个都有。

同一块板子的两个设备配置，比如一个用串口控制台、一个用 SSH shell，可以指向同一个继电器。两者显示的状态相同。

在 `benchhub.yaml` 里是这样的：

```yaml
targets:
  - name: router-01
    consoles:
      - {name: uart0, driver: serial, port: COM5, baud: 57600}
    power:
      driver: lcus        # or hid
      port: COM7          # lcus: the relay's serial port
      # serial: AB12C     # hid: the board's name, with several plugged in
      channel: 1
      contact: nc         # or no
      cycle_ms: 2000      # 100 to 60000
```

`channel` 默认是 1，`contact` 默认是 `nc`，`cycle_ms` 默认是 2000。LCUS 继电器不能和设备的某个控制台用同一个串口。

### Linux：HID 继电器的权限

没有 udev 规则时，HID 继电器只有 root 能用。创建 `/etc/udev/rules.d/60-usb-relay.rules`：

```
SUBSYSTEM=="hidraw", ATTRS{idVendor}=="16c0", ATTRS{idProduct}=="05df", TAG+="uaccess", MODE="0660", GROUP="plugdev"
```

然后运行 `sudo udevadm control --reload`，再把继电器重新插一次。没有这条规则时，benchhub 会报“no permission to use the USB HID relay at …”。串口继电器和其他串口一样，需要用户在 `dialout` 组里。

## 谁可以控制电源

切换电源需要整块板子：所有控制台，以及板子本身的操作。agent 必须持有整块板子（调用 `acquire_control` 时不带 `consoles`）。人在所有控制台都空闲或已经归自己时，会顺手接管控制。

只要有别人持有任何一个控制台，谁都不能切换电源，所以 agent 在 shell 里干活时，别人没法在它底下断电。这时网页上的电源按钮是灰的，鼠标悬停会提示谁持有哪个控制台。能管理这块板子的人还会看到 **接管整块板…**（Take the whole board…），它会先确认，再从其他人手里接管控制权。

切换电源需要对整块板子有 `operate` 权限。只能查看的用户，或者授权只覆盖部分控制台的用户，都不能切换；能看到这块板子的人都能看到电源状态。设备必须已连接。每次切换都会记进时间线和会话日志，写明是谁做的。

在网页上，**断电…** 和 **断电重启…** 会先确认再执行。

如果 agent 断电重启到一半时，有人收回了任何一个控制台，电源仍然会立即恢复。

## agent

| 工具 | 作用 |
|---|---|
| `power_status` | 上电、断电或未知（on、off、unknown） |
| `power_cycle` | 断电、等待、上电。带上 `expect` 和 `send` 时，接着等待启动输出里出现指定模式，然后在服务器内部立即回复。 |
| `power_off`、`power_on` | 切换后保持该状态 |

`power_cycle` 和 `power_on` 会返回之后的控制台输出从哪里开始（`since=N`）。这些工具属于 **设置 → AI 工具**（Settings → AI tools）里的 **电源开关（USB 继电器）**（Power switch (USB relay)）这一组，默认打开。

bootloader 的自动启动倒计时通常比 agent 两次调用之间的间隔还短，所以回复要跟着断电重启一起发出：

```text
acquire_control
power_cycle     expect: "Hit any key to stop autoboot"  send: "4"  timeout_ms: 30000
console_expect  pattern: "MT7628 # $"  since: <next from the reply>
```

在脚本里：`benchhub power router-01 cycle`（还有 `on`、`off` 和默认的 `status`）。`benchhub power -off 5s router-01 cycle` 为这一次断电重启指定断电时长。

## 没有硬件时试一试

在 Linux 或 macOS 上，`go run ./cmd/fakedev -relay` 会打印两个路径：一块模拟板子，以及接在它供电线上的一个模拟 LCUS 继电器。添加设备时，把第一个路径填作串口，第二个填作继电器的串口。

## 排查问题

| 现象 | 原因 |
|---|---|
| 状态显示 **未知**（Unknown） | 串口继电器无法读回状态，而 benchhub 启动以来还没切换过它。板子多半是通电的。 |
| “relay on COM7: … Access is denied” | 另一个程序占着继电器的串口，或者填的是控制台的串口。 |
| 继电器响了，板子却一直有电 | 电源没有经过继电器触点，或者切的是地线而不是正极线。 |
| 点 **上电** 反而关掉了板子 | 触点设置反了：修改 **接线方式**。 |
| “no USB HID relay is plugged in” | 这块板不是 `16c0:05df` 的 HID 继电器，或者在 Linux 上缺少 udev 规则。 |
| “no permission to use the USB HID relay at …” | Linux：缺少 udev 规则，或者加了规则后没有重新插拔继电器。 |
| “several USB HID relays are plugged in” | 在 **继电器板的名称** 里填要用的那一块；错误信息里列出了所有名称。 |
| “USB HID relays are not supported on …” | macOS：改用 LCUS 串口继电器。 |
