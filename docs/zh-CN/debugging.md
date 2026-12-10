# 用自己的 GDB 调试

[English](../debugging.md)

调试探针由 benchhub 自己和 agent 使用：benchhub 运行探针的 GDB 服务器，并通过它操作芯片。想打断点、单步执行时，你不必断开设备再去开厂商的工具。你自己的 GDB 通过 benchhub 接入，接入期间 benchhub 会让出探针。

## 在工作台电脑上

带调试探针的设备连上以后，页头下面的栏里会显示 **GDB :3331**（端口可能不同）。点它复制命令，然后在 GDB 里：

```text
(gdb) file build/zephyr/zephyr.elf
(gdb) target remote localhost:3331
(gdb) break main
(gdb) monitor reset
(gdb) continue
```

用对应芯片的 GDB：Cortex-M 用 `arm-none-eabi-gdb`，或者用 `gdb-multiarch`。

端口在设备连接时选定，从 3331 往上找第一个空闲的。想固定端口，在设备的 **调试探针**（Debug probe）页的 **高级**（Advanced）里设置 **供人使用的 GDB 端口**（GDB port for people）；设为 `-1` 则关闭。它只在工作台电脑上监听（`127.0.0.1`）。

这个端口不需要登录，这一点和 benchhub 的其他部分都不同：GDB 没法登录，所以 benchhub 不知道连进来的是谁。如果主人持有整块板（例如在页面上点了 **接管整块板**（Take the whole board）），调试器就以主人的身份接入。否则它以 `local` 的身份接入，`local` 代表坐在工作台电脑前的人，对这块板有和主人一样的权限，并且受下面的控制权规则约束：只要有人持有板子的任何一部分，接入就会被拒绝，不管对方是 agent、其他 hub 来的人，还是只持有一个控制台的主人。工作台电脑上的任何账户都能这样接入探针，所以在多人共用的机器上，把端口设为 `-1`。时间线里记为 "attached a debugger on this machine's GDB port"。其他电脑访问不到这个端口，它们要走 SSH，SSH 是要登录的。

## 从另一台电脑

GDB 协议没有登录，而这个端口能控制芯片，所以 benchhub 不把它开放到网络上。改走 benchhub 的 SSH 服务器，它会让你登录，知道你是谁。先在 **设置 → 网络**（Settings → Network）里打开 SSH，然后在你的电脑上运行：

```sh
ssh -p 7322 -N -L 3331:gdb:1 <device>@<bench-pc>
```

用主人的密码或令牌登录，或者用在 **设置 → 账户**（Settings → Account）里添加的公钥。让这条命令一直运行，然后像在工作台电脑上一样接入：`target remote localhost:3331`。

`<device>` 是设备名，和用 SSH 打开控制台时的写法一样。`gdb:1` 是固定写法：SSH 服务器只转发到设备的调试器，不转发到别处，所以这条隧道不能用来进入工作台所在的网络。这样接入调试器的只能是主人；agent 用令牌登录会被拒绝。

## VS Code（Cortex-Debug）

端口在 `localhost` 上能访问时（在工作台电脑上，或者通过隧道）：

```json
{
  "name": "Attach through benchhub",
  "type": "cortex-debug",
  "request": "attach",
  "servertype": "external",
  "gdbTarget": "localhost:3331",
  "executable": "${workspaceFolder}/build/zephyr/zephyr.elf"
}
```

## 工作台上会发生什么

接入需要整块板，接入时顺带接管，但前提是没有别人持有它的任何部分：所有控制台以及探针。如果有人持有，例如 agent 正在 shell 里干活，接入会被拒绝。GDB 只会看到连接被关闭，页面的 **活动**（Activity）面板会显示 "debugger refused"，以及是哪个控制台、谁持有（只给能查看那个控制台的人看）。等他们释放后再接入。如果你是这块板的管理者，也可以先主动接管整块板：页面控制菜单里的 **接管整块板**（会先确认，并说明谁会失去什么），SSH 会话里按 Ctrl-] 再按 `w`，或者 `benchhub take <device>`。然后再接入。持有控制台的 agent 会失去它，正在等待的调用以 `revoked` 失败。只有人能接入调试器，agent 用探针工具。

接入期间探针归你。页面上的探针按钮会被禁用，探针工具和 REST 调用以 `debugger_attached` 失败；`probe_status` 和页面会显示谁接入了。控制台不受影响：大家照样能读，RTT 也照常输出。同一时刻只能接入一个调试器。

你断开后，benchhub 在一秒内收回探针。整块板的控制权仍在你手里，直到你释放或空闲时间到；接入期间不算空闲。CPU 保持你的调试器留下的状态（GDB 的 `detach` 会让它继续运行，`kill` 不一定），所以在下一次复位或暂停之前，页面显示 **已连接**（Connected）而不是 **运行中**（Running）。

时间线会记录谁接入、谁断开，以及每次被拒绝的接入和原因。断开设备，或者别人接管了板子的任何部分，调试会话就会结束。

## 多核芯片

有些芯片在一个 J-Link 后面有不止一个内核，每个内核有自己的 J-Link 设备名：nRF5340 有应用核（`nRF5340_xxAA_APP`）和网络核（`nRF5340_xxAA_NET`）。一个设备就能涵盖所有内核。探针本身的设备是主核，`cores` 列出其他内核：

```yaml
probe:
  driver: jlink
  device: nRF5340_xxAA_APP     # 主核
  cores:
    - name: net                # 工具、API 和网页用这个名字称呼它
      device: nRF5340_xxAA_NET
      # gdb_port: 3340         # 可选，含义和探针本身的一样
```

在网页上，设备的 **调试探针** 页签里有 **这个探针上的其他内核**。完整的板子示例见 [examples/targets/nrf5340dk-jlink.yaml](../../examples/targets/nrf5340dk-jlink.yaml)。

**各内核轮流使用 J-Link。** 一个 J-Link 上同时跑两个 GDB server 会话会出问题：两个同时启动时会抢探针，而且一个 J-Link 只能给一个会话提供 RTT。所以 benchhub 让主核的会话一直运行，控制台 `rtt` 就是主核的 RTT；其他内核没有 RTT。其他内核处于待命（`standby`），直到有操作用到它：暂停、读内存或寄存器、你自己的调试器。这时 benchhub 停掉主核的会话，启动这个内核的会话。在此期间主核显示 `busy`（"J-Link 在 net 上"），`rtt` 暂停。这个内核空闲 15 秒后，J-Link 回到主核，`rtt` 恢复。这期间操作主核，会立刻把 J-Link 要回来。接在某个内核上的调试器断开之前，J-Link 一直归这个内核；处于暂停状态的内核，在恢复运行之前也一直占着 J-Link，因为停掉它的会话会让它继续运行。这期间使用其他内核会以 `core_halted` 失败，请先让暂停的内核继续运行。如果其他内核的 server 自己停了（内核复位了，线被拔了），J-Link 回到主核；下一次操作这个内核时会启动新的 server。拿走 J-Link 会改变板子的行为，所以需要板子的控制权，读操作也一样：只能查看的人可以读占着 J-Link 的内核，不能读其他内核。网页上的探针栏为每个内核显示一个页签和它的状态，按钮作用于选中的内核。

**烧录和擦除不需要轮到。** nrfutil（网络核用 `--core Network`）或 J-Link Commander 在所有会话都停下时运行，完成后 J-Link 回到主核。

- 烧录主核以外的内核时，主核也会跟着重启。主核的固件要和其他内核通信，比如 nRF5340 的蓝牙主机要和网络核上的控制器通信，不重启的话它还在和那个内核旧的运行实例通信，下一条蓝牙命令就会超时。
- 在 nRF5340 上，擦除应用核也会擦除网络核。
- benchhub 擦除过的内核，在重新烧录之前不会轮到它：J-Link 会发现它没有固件而且被锁住。通过 API 时返回 `probe_not_ready`。benchhub 重启或设备设置改变后会忘掉这个状态。
- 受读保护（APPROTECT）的 Nordic 内核不能烧录。擦除它就会恢复它（`nrfutil device recover`）。恢复 nRF5340 的网络核会擦除两个内核，所以 benchhub 按 Nordic 给出的顺序，接着再恢复应用核。之后先烧网络核，再烧应用核。
- 各内核共用一块 flash 的芯片，烧录或擦除一个内核的镜像，会改变其他内核运行的内容。

**被关着的内核。** nRF5340 的应用程序决定网络核是否运行（`RESET.NETWORK.FORCEOFF`）。固件不启动它时（空片、出厂固件、不带蓝牙的应用），网络核连不上。轮到网络核之前，benchhub 先通过主核读这个寄存器，如果被关着就以 `probe_not_ready` 拒绝，并说明原因。烧录网络核照样可以。

**为什么其他内核的会话不会自己启动。** J-Link 连接一个调试端口被锁住的内核时（空的或刚复位的 nRF5340 网络核就是这样），可能会通过整片擦除来解锁：两个内核的 flash、RAM 和 UICR 全部擦掉。如果它的设置里存着以前的回答，它会不问就这么做。所以一个内核的会话只在用到这个内核时才启动，连接时和烧录后都不会自动启动。固件运行中受读保护的内核，用到它时 J-Link 仍可能这么做；遇到这样的内核，请有意地擦除（恢复）它。

**在某个内核上用自己的 GDB。** 每个内核都有自己的人用 GDB 端口；网页的 **GDB** 按钮显示选中内核的端口。通过 SSH 时，转发到 `gdb-<core>:1`，例如 `ssh -p 7322 -N -L 3332:gdb-net:1 <device>@<bench-pc>`。接上之后，在你断开之前 J-Link 都归这个内核。

**从两个设备改成一个。** 以前的版本里，同一个 J-Link 上每个内核要各建一个设备，例如 `nrf5340-dk` 和 `nrf5340-dk.net`。迁移方法：给应用核的设备加上 `cores`，连接它，确认网页或 `probe_status` 列出了两个内核，并且能读网络核的 flash（`probe_read_memory` 加 `core: "net"`），然后删除 `.net` 设备。agent 改为传 `core: "net"`，不再用另一个设备的名字。

## 连不上时

| 现象 | 原因 |
|---|---|
| 没有 **GDB** 按钮 | 设备没有调试探针、没有连接，或者 GDB 端口设成了 `-1`。另一个 hub 的板子，以及只能查看这块板的人，也看不到这个按钮。 |
| 在工作台电脑上 `Connection refused` | 设备没有连接，或者端口被别的程序占了；这时时间线里会写 "no GDB port for people"。 |
| GDB 连上后立刻被关闭 | 已经有别的调试器接入，设备刚被断开，或者有别人持有某个控制台或探针。**活动** 面板会显示 "debugger refused"，附上原因以及谁持有什么。先接管整块板，或者等它被释放。 |
| `ssh: … administratively prohibited` | 转发目标不是 `gdb:1` 或 `gdb-<core>:1`，你用的是 agent 的令牌，这个 agent 已被移除，或者你登录用的令牌已被更换。 |
| `ssh: … connect failed` | 设备名不存在、设备没有探针或没有这个内核，或者设备没有连接。 |
| "Remote 'g' packet reply is too long"，或寄存器不对 | GDB 是给别的架构用的。换成 `arm-none-eabi-gdb` 或 `gdb-multiarch`，并先加载固件的 ELF 文件。 |
