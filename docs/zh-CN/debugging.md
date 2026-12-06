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

这个端口不需要登录，这一点和 benchhub 的其他部分都不同：GDB 没法登录，所以 benchhub 不知道连进来的是谁。如果这个 hub 上有人持有整块板（例如在页面上点了 **接管整块板**（Take the whole board）），调试器就以这个人的身份接入。否则它以 `local` 的身份接入，`local` 是代表坐在工作台电脑前那个人的管理员，并且受下面的控制权规则约束：只要有人持有板子的任何一部分，接入就会被拒绝，不管对方是 agent、其他 hub 的用户，还是只持有一个控制台的人。工作台电脑上的任何账户都能这样接入探针，所以在多人共用的机器上，把端口设为 `-1`。时间线里记为 "attached a debugger on this machine's GDB port"。其他电脑访问不到这个端口，它们要走 SSH，SSH 是要登录的。

## 从另一台电脑

GDB 协议没有登录，而这个端口能控制芯片，所以 benchhub 不把它开放到网络上。改走 benchhub 的 SSH 服务器，它会让你登录，知道你是谁。先在 **设置 → 网络**（Settings → Network）里打开 SSH，然后在你的电脑上运行：

```sh
ssh -p 7322 -N -L 3331:gdb:1 <user>+<device>@<bench-pc>
```

用你的用户密码或个人令牌登录，或者用 **用户**（Users）页上登记在你名下的公钥。让这条命令一直运行，然后像在工作台电脑上一样接入：`target remote localhost:3331`。

`<user>+<device>` 是你的用户名和设备名，和用 SSH 打开控制台时的写法一样。密码是个人令牌时，只写 `<device>` 也可以。`gdb:1` 是固定写法：SSH 服务器只转发到设备的调试器，不转发到别处，所以这条隧道不能用来进入工作台所在的网络。只有人可以接入调试器，而且需要对整块板有 `operate`。只能查看的用户、agent，以及授权只覆盖部分控制台的用户都会被拒绝。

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

## 连不上时

| 现象 | 原因 |
|---|---|
| 没有 **GDB** 按钮 | 设备没有调试探针、没有连接，或者 GDB 端口设成了 `-1`。另一个 hub 的板子，以及只能查看这块板的用户，也看不到这个按钮。 |
| 在工作台电脑上 `Connection refused` | 设备没有连接，或者端口被别的程序占了；这时时间线里会写 "no GDB port for people"。 |
| GDB 连上后立刻被关闭 | 已经有别的调试器接入，设备刚被断开，或者有别人持有某个控制台或探针。**活动** 面板会显示 "debugger refused"，附上原因以及谁持有什么。先接管整块板，或者等它被释放。 |
| `ssh: … administratively prohibited` | 转发目标不是 `gdb:1`，你的用户不能操作整块板（或者是 agent），或者你的用户已被删除，或你登录用的令牌已被更换。 |
| `ssh: … connect failed` | 设备名不存在、设备没有探针，或者设备没有连接。 |
| "Remote 'g' packet reply is too long"，或寄存器不对 | GDB 是给别的架构用的。换成 `arm-none-eabi-gdb` 或 `gdb-multiarch`，并先加载固件的 ELF 文件。 |
