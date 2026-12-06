# 通过控制台向 bootloader 发送文件

[English](../file-transfer.md)

板子网络断了，或者固件起不来了，它的 bootloader 和串口还在。U-Boot 可以从串口接收文件，benchhub 像终端程序那样把文件发过去。

## bootloader 需要支持什么

让板子停在 bootloader 里，输入 `help`：

| U-Boot 命令 | 协议 | 哪里有 |
|---|---|---|
| `loadb` | Kermit | 几乎所有 U-Boot，包括厂商的老版本（MediaTek / Ralink 路由器上的 U-Boot 1.1.3 只有这一个）。 |
| `loady` | YMODEM | 主线 U-Boot 和大多数现在的板子。 |

两个命令都把文件加载到内存里你指定的地址（不指定就用 `$loadaddr`），然后打印文件大小。它们不写 flash；写 flash 要你自己再执行命令（`bootm`、`cp.b`、`sf write`、`nand write`……）。

其他带 XMODEM-1K/YMODEM 接收功能的 bootloader，只要是用 `C` 请求数据块，选 YMODEM 就能用。

## 需要多久

串口每个字节要传 10 位，协议本身还有一点开销。

| 波特率 | 速度 | 1 MB | 8 MB |
|---|---|---|---|
| 57600 | 约 5 KB/s | 3.5 分钟 | 27 分钟 |
| 115200 | 约 10 KB/s | 1.7 分钟 | 14 分钟 |
| 921600 | 约 80 KB/s | 13 秒 | 1.7 分钟 |

如果 bootloader 能提高波特率（`setenv baudrate 921600`），先提高，再把控制台的波特率改成一样的（用 `console_config`，或者在设备设置里改）。benchhub 不会替你改。老版本 U-Boot 只接受短的 Kermit 包（94 字节）；新版本会用 1000 字节的长包，稍快一些。网页上的对话框会按控制台的波特率估算所选文件要传多久。

## 在网页上

点终端上方那一栏里的 **发送文件…**（Send file…），或者把文件拖到一块没有调试探针的板子的终端上。这个按钮只在串口控制台上出现。选好 **协议**（Protocol）。**先输入**（Type first）是 bootloader 的接收命令，会在传输开始前替你输入（`loadb`、`loady`，或者带地址的 `loadb 0x80100000`）；如果你已经自己输过命令，就留空。对话框里会显示进度，点 **停止**（Stop）会结束传输，并通知 bootloader 放弃接收。

## agent 怎么用

```text
acquire_control                                                           → the whole board, for power_cycle
power_cycle        expect: "Hit any key to stop autoboot"  send: "4"     → or reboot + console_expect_send
console_exec       cmd: "help"                                           → loadb or loady?
console_send_file  protocol: "kermit"  command: "loadb 0x80100000"  file_id: "3f2a…"
console_exec       cmd: "crc32 0x80100000 0x4e20"                        → if the bootloader has crc32
```

固件镜像塞不进一次工具调用，所以文件要先通过 HTTP 上传：

```sh
curl -H "Authorization: Bearer $TOKEN" --data-binary @uImage.bin \
  "http://bench-pc:7300/api/v1/targets/router-01/files?name=uImage.bin"
# → {"id": "3f2a…", "name": "uImage.bin", "size": …}
```

上传需要对这块板子至少一个控制台有 `operate` 权限。小文件也可以改用 `content_base64` 加 `file_name` 直接传。`console_send_file` 的返回里有文件大小、用时，以及传输之后设备输出从哪里开始（`since=N`）。

## 在脚本里

```sh
benchhub take router-01
benchhub send -command "loadb" router-01 uImage.bin              # Kermit
benchhub send -protocol ymodem -command "loady" router-01 uImage.bin
```

`-protocol` 默认是 `kermit`。命令把进度打印到标准错误，把结果打印到标准输出。

## 规则

发送文件和打字一样，需要持有文件所经过的那个控制台的控制权；板子的其他控制台可以由别人持有。那个控制台空闲时，人会顺手接管控制。对 agent 来说，调用 `acquire_control` 时带上 `consoles: ["uart"]` 就够了，除非同一个会话里还要断电重启板子。

传输进行时，那个控制台上不能再输入任何东西，发起传输的人也不行（`transfer_running`）。有人收回那个控制台时，agent 的传输会立即停止（`revoked`），并通知 bootloader 放弃接收。

时间线会记录发送了哪个文件、谁发的、多大、多快。文件内容本身不进会话日志。文件最大 64 MiB。

## 失败时

| 错误信息 | 原因 |
|---|---|
| `no_receiver`：“the device does not answer; start its receive command first (U-Boot: loadb for Kermit, loady for YMODEM)” | 板子没停在 bootloader 里，命令名写错了（是 `loadb` 还是 `loady`？），或者波特率不一致。 |
| `transfer_failed`：“the transfer failed after repeated retries” | 线路干扰大，或者板子中途掉线了。降低波特率再试。 |
| `transfer_failed`：“the device stopped the transfer” | bootloader 取消了接收，比如文件放不进内存。 |
| 传输没能开始，之后出现几行 `Unknown command` | 最开始的几个数据包被当成命令输进了 bootloader 的提示符。在那里不会造成影响。 |
