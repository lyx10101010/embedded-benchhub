# 通过控制台向 bootloader 发送文件

[English](../file-transfer.md)

板子网络断了，或者固件起不来了，它的 bootloader 和串口还在。U-Boot 可以从串口接收文件，benchhub 像终端程序那样把文件发过去。

已经跑起来、带 SSH 控制台的 Linux 板子，走 SSH 传文件要快得多，还能把文件取回来：见 [Linux 板子上的文件](#linux-板子上的文件)。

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

点终端上方那一栏里的 **发送文件…**（Send file…），或者把文件拖到一块没有调试探针的板子的终端上。这个按钮在串口控制台上出现；在 SSH 控制台上它是 **复制文件…**（Copy file…），改为把文件复制到板子上（见下文）。选好 **协议**（Protocol）。**先输入**（Type first）是 bootloader 的接收命令，会在传输开始前替你输入（`loadb`、`loady`，或者带地址的 `loadb 0x80100000`）；如果你已经自己输过命令，就留空。对话框里会显示进度，点 **停止**（Stop）会结束传输，并通知 bootloader 放弃接收。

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

## Linux 板子上的文件

跑 Linux、带 SSH 控制台的板子，可以通过这个控制台的 SSH 连接收发文件：不用在电脑上起 web 服务，不用在板子上 `wget`，也不用往 shell 里粘贴 base64。benchhub 在 shell 旁边另开一个通道，在那里运行 `cat`，所以 shell 里什么都不会被敲进去，它的输出里也看不到。板子上只需要 BusyBox 就有的命令：`sh`、`cat`、`cp`、`mv`、`chmod`、`wc` 和 `rm`，有 `md5sum` 时用它校验。板子的 SSH 服务要能执行命令（`ssh board ls` 能用），OpenSSH 和 Dropbear 都可以。

### 把文件复制到板子上

- **复制完整后才替换文件。** 文件先写在目标旁边，名字是 `.<名字>.benchhub`，核对大小（板子有 `md5sum` 时还核对 md5）以后，再改名覆盖目标。所以复制失败或被停止时，旧文件保持原样；正在运行的程序（`/usr/bin/app`）也能替换：它继续用旧文件运行，直到被重启，不会遇到 "Text file busy"。
- **被替换的文件保留原来的权限和属主。** 给出权限（`755`）就按它设置；新文件在通常的 umask 下是 `0644`。
- 目录必须已经存在；以 `/` 结尾或者指向目录的路径会被拒绝。

### 从板子上取文件

文件必须是普通文件（不能是大小未知的 `/dev/…`、`/proc/…` 文件）。先读出它的大小，超过上限的文件在发送前就被拒绝。返回时附带收到内容的 md5；这个 md5 不在板子上校验，因为还在写的日志在这期间会变。

### 在网页上

当前显示的是 SSH 控制台时，点终端上方那一栏里的 **复制文件…**（Copy file…），或者把文件拖到终端上，会打开复制到板子的对话框。路径默认是 `/tmp/<名字>`；勾选 **设为可执行**（Make it executable）会设成 755 权限。终端菜单（设备设置旁边的按钮）里有 **下载文件…**（Download a file…），填好路径就会下载板子上的这个文件。

### agent 怎么用

```text
acquire_control   consoles: ["shell"]
console_put_file  path: "/etc/app.conf"  content: "level=debug\n"
console_put_file  path: "/usr/bin/app"  file_id: "3f2a…"  mode: "755"
console_exec      cmd: "systemctl restart app"
console_get_file  path: "/var/log/app.log"  max_bytes: 262144
```

`content` 原样接收文本，`content_base64` 接收小的二进制文件，`file_id` 是先用 `POST /api/v1/targets/<target>/files?name=…` 上传得到的文件，和 `console_send_file` 一样。`console_get_file` 对文本返回文本，其他内容返回 base64，最多 64 KiB，`max_bytes` 可以调大（最多 1 MiB）。更大的文件走 HTTP：

```sh
curl -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"path": "/var/log/app.log"}' -o app.log \
  "http://bench-pc:7300/api/v1/targets/router-01/consoles/shell/get"
```

返回的就是文件本身，md5 在 `Benchhub-Md5` 头里。

### 在脚本里

```sh
benchhub take router-01 shell
benchhub put -mode 755 router-01 build/app /usr/bin/app
benchhub get router-01 /var/log/app.log                      # 存到 ./app.log
benchhub get router-01 /etc/os-release -                     # 输出到标准输出
```

板子有多个 SSH 控制台时用 `-console` 选；不给就用第一个。

### 规则和限制

- 两个方向都需要这个 SSH 控制台的控制权，和打字一样（`not_holder`、`held`），还需要它的 `operate` 权限；控制台空闲时，人会顺手拿到控制权。人把控制台拿回来时，agent 的复制会停止（`revoked`），板子上的文件保持原样。
- 文件最大 64 MiB。时间线记录谁复制了哪个文件、大小和 md5；文件内容不进会话日志。
- 在串口控制台上，这两个工具回答 `unsupported`：那里请用 `console_send_file` 发给 bootloader。
- 板子上的命令失败时（`No such file or directory`、`Permission denied`、`No space left on device`，或者大小、md5 对不上），板子的原话会以错误码 `file_failed` 返回。
