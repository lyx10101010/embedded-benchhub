# MCP 工具

[English](../mcp-tools.md)

benchhub 在 `/mcp` 上以 streamable HTTP 提供 MCP。agent 用 `Authorization: Bearer <token>` 登录，令牌是这个 hub 上某个 agent 的令牌。在 **设置 → AI 工具**（Settings → AI tools）里添加 agent，页面会显示它的令牌和要粘贴的命令，只显示这一次；也可以停掉 benchhub 后用 `benchhub agent add 名字` 添加。每个 agent 单独添加一项，这样工作台、时间线和会话日志才分得清是哪个 agent。

```sh
claude mcp add --transport http benchhub http://<bench-pc>:7300/mcp \
  --header "Authorization: Bearer <agent token>"
```

在 **设置 → AI 工具** 里点这个 agent 旁边的 **新令牌**（New token）（或者用 `benchhub agent token 名字`）会换掉令牌：旧令牌立即失效，用它打开的连接也都断开。**移除**（Remove）也一样，并且删掉这个 agent。

服务端在请求之间不保留会话。它支持 MCP `2026-07-28`，这个版本的客户端不握手（先 `server/discover`，再发 `tools/list` 和 `tools/call`，每个请求自带版本号）；也支持更早的各个版本，最早到 `2024-11-05`，这些版本的客户端先发 `initialize`。

hub 的主人在每块板子的 **共享**（Sharing）标签页上决定本 hub 的 agent 在这块板上能做什么：`none`、`view` 或 `operate`（没设时是 `operate`）。agent 最多只能到 `operate`。`list_targets` 和 `status` 只列出 agent 能看到的板子，每块带 `your_level`。agent 看不到的板子一律报“找不到”，就像它不存在一样。

接管控制和写入需要 `operate`；读取（`console_read`、`console_expect`、`get_log`、调试探针的读操作和 `power_status`）需要 `view`。同一块板子的每个控制台级别都一样。权限不够的调用以 `[forbidden]` 失败。

每个工具都接受 `target` 和 `console`。这个 hub 只有一块板时两者都可以省略，`console` 默认取板子的第一个控制台。`target` 是板子名，或者是 `hub/board`，表示另一个已连接 hub 上的板子（见 [其他 hub 的板子](#其他-hub-的板子)）。不带 hub 的名字总是指这个 hub 的板子；判断能否省略 `target` 时，也只算这个 hub 的板子。错误信息以方括号里的固定代码开头，例如 `[held]`。

## agent 能拿到哪些工具

agent 拿到的每个工具都占它的上下文，用不用都一样。46 个工具全开大约 8300 个 token，说明文字另占约 3000。所以 benchhub 只提供工作台用得上的工具：

| 分组 | 工具 | 何时提供 |
|---|---|---|
| 基础 | `list_targets`、`status`、`acquire_control`、`release_control`、`connect`、`disconnect`、`console_read`、`console_write`、`console_expect`、`console_expect_send`、`console_exec` | 总是 |
| 串口线路 | `console_break`、`console_set_lines`、`console_config` | 有设备带串口控制台 |
| 新地址 | `console_address` | 有设备带串口或 SSH 控制台 |
| 文件传输 | `console_send_file` | 有设备带串口控制台 |
| 文件 | `console_put_file`、`console_get_file` | 有设备带 SSH 控制台 |
| 串口烧录 | `serial_flash`、`esptool` | 有串口控制台配置了烧录工具，并且主人打开了这一组 |
| 调试探针 | 不改写 flash 的 10 个 `probe_*` 工具 | 有设备带调试探针 |
| 烧录 | `probe_flash`、`probe_erase` | 有设备带调试探针，并且主人打开了这一组 |
| 电源 | 4 个 `power_*` 工具 | 有设备带电源开关 |
| 低功耗蓝牙 | 8 个 `ble_*` 工具 | benchhub 在这个系统上支持蓝牙（Windows、Linux），并且主人打开了这一组 |
| 日志 | `get_log`、`watch` | 总是 |

除了基础组，工作台的主人可以在 **设置 → AI 工具**（Settings → AI tools）里关掉任何一组，用来给 agent 省上下文，或者不让 agent 碰电源开关之类的东西。关掉的组既不会列出，也调用不了，说明文字里也不再提。一个只有串口控制台的工作台，关掉串口线路和日志两组后，只剩 13 个工具，大约 4200 个 token。改动在 agent 下次列工具时生效，大多数客户端在连接时列一次。

烧录、串口烧录和低功耗蓝牙三组默认关闭，要主人手动打开：烧录工具写进芯片的东西复位也撤销不了，蓝牙能碰到范围内的所有设备，不只是工作台上的板子。这几组关着的时候，REST API 也会拒绝 agent 令牌的相应请求，返回 `tool_off`，否则只藏起工具还留着一条绕过去的路。除此之外，这些开关不影响 REST API 和网页；人随时可以在网页上或用自己的令牌烧录。

在 `benchhub.yaml` 里，这两个设置是分组名的列表，例如 `mcp_tools_off: [probe, log]` 和 `mcp_tools_on: [flash, serial_flash]`。分组名有 `line`、`address`、`transfer`、`files`、`serial_flash`、`probe`、`flash`、`power`、`ble` 和 `log`。

## 工具

控制权按控制台持有。写某个控制台的工具需要那个控制台。作用于整块板的工具（`connect`、`disconnect`、电源、所有改变调试探针状态的操作、`serial_flash`、`esptool`）需要整块板，也就是所有控制台加上板子本身的操作。`acquire_control` 带 `consoles` 时接管这些控制台，不带时接管整块板。

| 工具 | 是否需要控制权 | 作用 |
|---|---|---|
| `list_targets` | 否 | agent 能看到的板子，每块带 `your_level`、控制台和控制状态。每个控制台显示是否已连接、偏移量和字节数、它自己的 `your_level` 和持有者。板子的控制状态汇总为 `free`、`human`、`agent`，不同用户各持有一部分时为 `partial`。agent 不能查看的控制台只显示名字、状态和权限。控制台的 `state`：正在打开端口时是 `connecting`，打开后是 `open`，端口丢失后是 `reconnecting`，10 秒内没打开是 `failed`（benchhub 会继续重试，`last_error` 说明原因），烧录工具占用端口时是 `paused`，板子断开时是 `closed`。`brief: true` 每块板子只输出一行文字，不输出 JSON，例如 `router-01: connected, operate; consoles uart (serial, free, auto_login), shell (ssh, held by you) — test router`。`match` 只留名字或描述里含某段文字的板子，`hub` 只留某个相连 hub 的板子，`local` 只留本 hub 自己的，`connected` 只留端口已打开的；用不到其板子的 hub 不会被询问。过滤后一块板子都不剩时，结果里会说明；`hub` 给的名字没有对应的 hub 时，会列出现有 hub 的名字。主人写了操作说明的板子会标出 `has_notes`，不带说明的内容。benchhub 启动后固件崩溃过的板子会带 `last_crash`，简洁模式的那一行里写着是多久以前（见[崩溃](#崩溃)）。 |
| `status` | 否 | 同上，只看一块板，后面附上主人写的操作说明。 |
| `acquire_control` | — | 接管 `consoles` 里的控制台（例如 `["shell"]`），不带 `consoles` 时接管整块板。要么全部拿到，要么什么都不拿。板子有主人写的操作说明时，附在返回内容的最后（见[板子的操作说明](#板子的操作说明)）。有人或别的 agent 持有其中任何一部分时以 `[held]` 失败，错误里写明是哪个控制台、谁持有。agent 没有操作权限时以 `[forbidden]` 失败，比如只能查看这块板，或者只有部分控制台的 `operate` 却要接管整块板。agent 永远不会从别人手里抢控制权。agent 在一块板上持有的控制权，如果 `agent_idle_release`（默认 10 分钟）内没有写入，就会被释放。 |
| `release_control` | — | 交还 `consoles` 里的控制台，不带 `consoles` 时交还 agent 在这块板上持有的全部。整块板接管后只释放其中一个控制台，也就放弃了板子本身的操作，其他控制台仍然保留。 |
| `connect` | 整块板 | 打开板子的端口：串口或 SSH 控制台，以及调试探针。板子启动时都是断开的（`"connected": false`），除非主人设了 benchhub 启动时连接。如果另一块板正在用同一个串口或探针，以 `[in_use]` 失败并给出那块板的名字；`take_over: true` 会先断开那块板，除非有别人持有它的控制权。 |
| `disconnect` | 整块板 | 关闭板子的端口，让另一个板子配置或别的程序使用。旧的输出仍然可读。 |
| `console_read` | 否 | 不带 `since` 时返回最新输出。带 `since` 时返回这个偏移之后的输出，没有新输出就最多等 `wait_ms`。返回 `next`。 |
| `console_write` | 该控制台 | 发送按键，支持 C 转义：`\r` 回车、`\x03` Ctrl-C、`\x04` Ctrl-D、`\e` Esc。`literal` 让文本原样发送。 |
| `console_expect` | 否 | 在清理过的输出里等一个正则表达式。不带 `since` 时只看新输出。 |
| `console_expect_send` | 该控制台 | 等一个正则表达式，一匹配就在服务端内部立即发出回复。 |
| `console_exec` | 该控制台 | 发一行命令，跳过回显，等提示符，返回输出。shell 对一行的长度有限制（busybox 约 510 个字符），只执行收下的部分；设备只回显了部分命令时，结果里带 `warning`。长命令请拆开。一条命令可以跨多行，比如用 here-document 写脚本：每一行的回显都会跳过，`output` 是所有行的输出。上一条命令还没回到提示符（`console_busy`），或者 shell 停在 `>` 续行提示符（`continuation_prompt`）时，什么都不写；`interrupt: true` 先发 Ctrl-C。命令让 shell 停在 `>` 时，输出一稳定就立即失败，不会等到超时。 |
| `console_break` | 该控制台 | 发送 `ms` 毫秒的 break 信号（默认 250，最多 5000）。 |
| `console_set_lines` | 该控制台 | 设置 DTR 和/或 RTS。 |
| `console_config` | 该控制台 | 修改波特率。 |
| `console_address` | 该控制台（要更改时） | 查看或更改控制台的位置：`address`（SSH）、`forget_host_key`（SSH）或 `port`（串口）。见[板子换了地址](#板子换了地址)。 |
| `console_send_file` | 该控制台 | 通过串口把文件发给 bootloader。`protocol` 是 `kermit`（U-Boot `loadb`）或 `ymodem`（U-Boot `loady`）；先输入 `command` 启动接收端。文件用上传到 `POST /api/v1/targets/<target>/files?name=…` 得到的 `file_id`，或者用 `content_base64` 加 `file_name`。传输多久，调用就持续多久。见 [file-transfer.md](file-transfer.md)。 |
| `console_put_file` | 该控制台 | 通过 SSH 控制台把文件复制到 Linux 板子的 `path`（`console` 默认是板子的第一个 SSH 控制台），走 shell 旁边的通道，不往 shell 里敲任何东西。文件用 `content`（文本）、`content_base64`，或上传得到的 `file_id`。复制完整、核对过大小（板子有 `md5sum` 时还有 md5）以后才替换文件，所以正在运行的程序也能替换；被替换的文件保留原来的权限，除非给了 `mode`（`755`）。见 [file-transfer.md](file-transfer.md#linux-板子上的文件)。 |
| `console_get_file` | 该控制台 | 通过 SSH 控制台读 Linux 板子上 `path` 处的文件：文本按文本返回，其他按 base64 返回，附带大小和 md5。最多 `max_bytes`（默认 64 KiB，最多 1 MiB）；更大的文件走 REST。 |
| `serial_flash`（串口烧录组） | 整块板 | 用控制台配置的烧录工具（ESP32 用 esptool）通过串口烧录芯片，然后复位。`files` 最多 16 个文件，每个带 `file_id`（或 `content_base64` 和 `file_name`）和 flash 偏移 `address`；`erase_all` 先擦除整个 flash，不给文件时只擦除。工具运行期间控制台关闭。结果里给出新固件输出的起始位置。见 [esp32.md](esp32.md)。 |
| `esptool`（串口烧录组） | 整块板 | 在烧录工具是 esptool 的控制台上，用 agent 自己的参数 `args` 运行 esptool 或 espefuse（`program`）：读写 eFuse、加密写入、读 flash 或芯片的安全状态。benchhub 在最前面加上 `--port`，`args` 没给时再加上设备设置里的 `--chip` 和（只对 esptool）`--baud`。参数里的文件只写文件名：`files` 把上传的文件（`file_id`，或 `content_base64` 加 `file_name`；`name` 可以改名）放进这次运行自己的目录，程序在那里写出的文件带着 `file_id` 返回，小文件直接附上内容。`--port`、路径、盘符、Windows 设备名、`@file` 和 espefuse 的 `execute_scripts` 都会被拒绝。带 `--after no_reset` 时，`reset: true` 会在控制台重新打开后复位芯片。和 `serial_flash` 一样，开始后会跑完。见 [esp32.md](esp32.md#自己运行-esptool-和-espefuse)。 |
| `get_log` | 否 | 某一天的会话日志：输出、谁发了哪些按键、控制权变化。回复最多 `max_bytes` 字节（默认 16384），保留最新的，并说明前面省略了多少条：一条输出记录可能包含好几分钟的输出。`skip_output` 不要输出，只看按键、控制权变化和串口事件。还能跨天搜索多块板子，见[搜索日志](#搜索日志)。 |
| `watch` | 否 | 最长等 12 小时，直到某行输出匹配 `pattern` 或者板子崩溃，见[长时间等待](#长时间等待)。 |

等待默认 10 秒，每次调用最多 120 秒，只有 `watch` 可以更久。一次读取最多返回 256 KiB，默认 16 KiB。

调用在等待时，benchhub 每 15 秒发一次进度通知。没有通知的话，等待中的调用在结束前什么都不发，而 Claude Code 对一分钟左右没有任何数据的 HTTP 请求会放弃（“The operation timed out.”）。客户端自己的单次调用时限仍然有效，在 Claude Code 里是 `MCP_TOOL_TIMEOUT`，或服务器 MCP 设置里的 `timeout`。

### 同时发出的调用

agent 同时发出几个调用，客户端也可能一个接一个地执行。Claude Code 只并行执行只读的 MCP 工具（`list_targets`、`console_read`、`console_expect` 等）；改变设备的工具要等前面的调用都结束。所以，把 `console_expect_send` 和触发它的动作一起发出，它会先等到超时，动作在它之后才执行。正确的做法是：

- 先做动作，再从动作返回的偏移开始等。`console_write` 会告诉你它引起的输出从哪里开始；把这个值作为 `since` 传给 `console_expect`，中间打印的内容一点不会漏。
- 回复必须立即发出时（这正是 `console_expect_send` 的用途），让动作延迟执行，好让 expect 先等上。例如先用 `console_exec` 执行 `cmd: "(sleep 3; reboot) &"`（或在另一块会发出你要等的那帧数据的板子上这样做），再调用 `console_expect_send`。

### 板子的操作说明

主人可以给板子写一份操作说明：在设备页面的 **常规**（General）标签页里写，或者写在 `benchhub.yaml` 的 `notes` 里。内容可以是怎么进 bootloader、哪些操作不能做、提示符是什么样子。agent 每次调用 `acquire_control`，返回内容的最后都会带上它。改动板子的工具都要先拿到控制权，所以 agent 不会没看说明就动手，也不用多记一个工具、多占上下文。`status` 不用拿控制权也能看到说明，`list_targets` 只标出 `has_notes`。

- 能看到这块板子的人都能读，包括别的 hub 的主人和 agent，所以不要写密码。只有板子的主人能改；agent 发现值得记下来的事，应该告诉它的使用者。
- 最多 2000 个字，因为 agent 每次接管都要读一遍。
- 它只是提醒，不是锁：违反说明的调用，benchhub 不会拦。
- 别的 hub 的板子，要那个 hub 的版本支持操作说明才能看到。

### 搜索日志

会话日志里有每块板子的每一行输出和时间，所以长时间测试里发生了什么，可以事后再查，不用一直盯着。只要带上 `pattern`、`since`、`until`、`with`、`count` 中的任何一个，`get_log` 就会搜索日志：

| 参数 | 含义 |
|---|---|
| `pattern` | 正则表达式，去掉颜色等控制符后逐行匹配，只返回匹配的输出行。不写就返回这段时间里的全部内容：输出、按键、控制权变化。 |
| `since`、`until` | 多久以前（`90m`、`8h`、`2d`），最近 24 小时内的某个时间（`14:05`），或日期加时间（`2026-01-02 14:05`），都按板子所在 hub 的时钟。`since` 默认是当天零点，`until` 默认是现在；最多相隔 31 天。 |
| `with` | 一起看的其他板子，写成 `板子` 或 `板子:控制台`，和 `target` 按时间合并。它们必须在同一个 hub 上，因为两台电脑的时钟对不齐。 |
| `count` | 只统计，不列出匹配的行：按控制台和正则第一个括号匹配到的内容分组，给出次数、第一次和最后一次的时间。 |

例如，两小时里节点发了多少包、网关收到多少包：

```
get_log  target: "node"  with: ["gateway:shell"]  since: "2h"  pattern: "\"ev\":\"(tx|rx)\""  count: true

node, gateway:shell, 2026-01-02 14:03:10 to 2026-01-02 16:03:10 (hub time, UTC+08:00)
ports, connections, power and flashing:
  15:12:45.002 node:uart0 port closed: read /dev/ttyUSB0: input/output error
  15:12:47.310 node:uart0 port opened
1439 matching lines:
node:uart0     tx  721  first 14:03:12.120  last 16:03:02.881
gateway:shell  rx  718  first 14:03:14.034  last 16:03:04.790
```

- 这段时间里让板子输出中断的事情总会列出来，完全没有输出的板子也会点名，这样不会把“没找到”当成“没发生”。
- 每行的时间是工作台电脑收到行尾的时间，精确到毫秒。
- 行数超过 `limit`（200）或 `max_bytes` 时保留最新的；`count` 总是统计全部。

### 长时间等待

长时间测试需要有人盯着。agent 如果用 sleep 等，或者每两分钟读一次控制台，上下文就都花在等待上，中间的崩溃还是会漏掉。`watch` 在 benchhub 里面等：

```
watch  target: "node"  with: ["gateway"]  pattern: "join.*false"  minutes: 480

node:uart0 crashed, after 2h13m5s
node, gateway, 2026-01-02 14:03:10 to 2026-01-02 16:16:15 (hub time, UTC+08:00)
1 crash:
  16:16:13.402 node:uart0 Guru Meditation Error: Core  0 panic'ed (LoadProhibited). Exception was unhandled.
no matching lines
output around the crash:
16:16:12.911 node:uart0 I (7983123) app: tx 1439
16:16:13.402 node:uart0 Guru Meditation Error: Core  0 panic'ed (LoadProhibited). Exception was unhandled.
…
```

| 参数 | 含义 |
|---|---|
| `target`、`console`、`with` | 盯哪些板子，写法同 [`get_log`](#搜索日志)。它们都要已连接，并且在同一个 hub 上。 |
| `pattern` | 要等的输出行，正则表达式。不写就只等崩溃。 |
| `minutes` | 最长多少分钟：默认 60，最多 720。 |
| `keep_going` | 遇到第一次匹配或崩溃时不停，到时间才返回，并像 `get_log` 的 `count` 一样给出统计。 |

- 它只读：不需要控制权，也不妨碍别人。板子的动态里会写明有 agent 在盯着、最长盯多久。
- 只算调用之后的输出。所以先开始盯，再触发；之前的内容用 `get_log` 查。
- 端口断开又重连、有人保存板子的设置，都不影响它，回复里会列出这些中断。板子被删除或改名，或者 agent 不能再看这块板子时，它会提前结束。
- 一个 agent 最多同时有 8 个，一个可以盯多块板子。
- 在交互会话里，Claude Code 会把超过两分钟的工具调用转到后台，所以 agent 可以继续干别的，盯守结束时会得到通知；用 `claude -p` 时则一直等到返回。别的客户端可能会放弃这次调用，但内容不会丢；benchhub 重启时也一样：用 `get_log` 加 `since` 都能查回来。

### 崩溃

板子的固件崩溃时，benchhub 能认出来，依据是 ESP-IDF（`Guru Meditation Error`、`abort() was called`、`assert failed`、栈溢出、堆损坏、欠压）、Zephyr（`ZEPHYR FATAL ERROR`、`ASSERTION FAIL`）和 Linux 内核（`Kernel panic`、`Oops`、`Unable to handle kernel`、软死锁）打印的文字。3 秒内打印的都算同一次崩溃。只看串口和 RTT 控制台，不看 SSH 控制台，因为那里出现这种文字，多半是有人在看旧日志；在串口控制台上翻旧日志也会算成一次崩溃。

崩溃会写进板子的动态和会话日志。网页会给这块板子标一个红色的 **!**，打开它的控制台后消失。agent 在 `list_targets` 和 `status` 里能看到，`get_log` 每次搜索也会列出来。如果固件崩溃时打印的是别的文字，把它写成 `watch` 或 `get_log` 的 `pattern`。

### 板子换了地址

板子重启、升级或重装后，IP 地址、SSH 主机密钥或 COM 号都可能变，控制台就打不开了。有了 `console_address`，agent 可以自己改好，不用有人到工作台前处理。控制台打不开时，`status` 会提示用它。

不带更改项调用时，只显示控制台现在的位置。串口控制台还会列出工作台电脑现有的串口，以及谁在用（agent 看不到的板子显示为 `another board`）：

```
board-01/uart0: COM26 (not there now)
serial ports of the PC:
  COM47  USB-SERIAL CH340 (1A86:7523)  free
  COM19  USB-SERIAL CH340 (1A86:7523)  in use by board-02
```

标着 `not working` 的串口插着，但 Windows 没能启动它的驱动，打不开。

更改会保存下来，调用会等第一次连接的结果，最多 15 秒。返回里带着旧值，改错了可以改回去：

```
board-01/shell: root@192.0.2.71:22 (was root@192.0.2.27:22), host key unchanged
connected; new output starts at since=71891
```

| 参数 | 作用 |
|---|---|
| `address` | SSH 控制台的新地址，写 `host` 或 `host:port`。不写端口就沿用原来的端口。 |
| `forget_host_key` | 删除已保存的主机密钥，下次连接时保存遇到的那个。 |
| `port` | 新的串口，必须是电脑上现有的。原来按 USB 序列号跟踪适配器的控制台，之后跟踪新的适配器。 |

- **只改这一个控制台。** agent 只需要它的控制权。板子的其他控制台不断开，也还在原来的人手里，所以 agent 可以先在串口控制台上查到新 IP（`ip addr`），再改 SSH 控制台。之前的输出保留，偏移接着往下走。
- **换地址时主机密钥保留。** 新地址上必须是同一个密钥，benchhub 才会登录，所以密码不会发给拿到了板子新旧地址的别的设备。因此主机密钥不匹配有两种可能：这个地址现在是另一台设备，或者板子重装过。只有后一种才该用 `forget_host_key`。拿不准时，在板子的串口控制台上看它自己的密钥，对一下。
- 用户名、密码和密钥文件既不能改，也看不到。
- 别的已连接板子正在用的串口返回 `in_use`，不会抢过来。正在烧录或传文件时什么都不改（`flash_running`、`transfer_running`）。
- 板子没连接时也能改，之后 `connect` 会在新位置打开控制台。
- 动态和会话日志会记下谁改了什么，包括旧值和被删除的指纹。

**这意味着什么。** agent 如果同时更改地址并删除主机密钥，benchhub 就会用保存的密码或工作台电脑自己的 SSH 密钥，登录 agent 指定的地址。这一组默认开启，主人可以在 **设置 → AI 工具** 里关掉；没有可以绕过开关的 REST 接口，通过 REST 只有主人能改这些设置。其他 hub 的 agent 要对这块板子有 `operate` 级别，并且两边的 hub 都开着这一组。

### 调试探针工具

用于带调试探针的板子，J-Link 或通过 OpenOCD 驱动的探针都可以（`list_targets` 里显示 `probe`）。这些工具接受 `target`；J-Link 能连到一块芯片的多个内核时（`list_targets` 显示 `cores`，例如 `main` 和 `net`），还接受 `core`，主核不用传 `core`。各内核轮流使用 J-Link：对其他内核调用工具，会从主核借走 J-Link，直到这个内核空闲 15 秒，内核处于暂停状态时会更久（见 [debugging.md](debugging.md#多核芯片)）。拿走 J-Link 需要控制权，所以读一个没占着 J-Link 的内核也需要控制权。地址和数值是字符串，例如 `"0x20000000"`。

| 工具 | 是否需要控制权 | 作用 |
|---|---|---|
| `probe_status` | 否 | 探针状态（`starting`、`ready`、`busy`、`error`；等待轮到的内核是 `standby`）、CPU 状态（`running`、`halted`、`unknown`）、最近一次错误、正在使用的探针软件和烧录工具。用 OpenOCD 时，芯片自己停下（停在故障处理函数的断点或观察点上）后，CPU 状态大约一秒内也会跟着变。 |
| `probe_flash`（烧录组） | 整块板 | 烧录固件（`.hex`、`.elf`、`.srec` 或 `.bin`），然后复位并运行。传 HTTP 上传得到的 `file_id`，或者 `content_base64` 加 `file_name`。`.bin` 需要 `address`。用 J-Link 时，装了 nrfutil 的话 Nordic 芯片走 nrfutil（文件会先转成 Intel HEX），其他芯片走 J-Link Commander；J-Link 设备名以 `_NET` 结尾（nRF5340 的网络核）时，nrfutil 烧的是这个核（`--core Network`），`probe_erase` 也只擦这个核；用 OpenOCD 时走 OpenOCD 的 `program`。回复的最后是烧录工具的报告：nrfutil 每个任务一行，或者 J-Link Commander、OpenOCD 输出的结尾。nrfutil 识别不出芯片（`Unknown device family`）时，benchhub 两秒后再试一次，回复里会列出两次尝试。烧录主核以外的内核时，主核也会跟着重启，因为它的固件要和其他内核通信。受读保护的内核会被拒绝，消息会说明用 `probe_erase` 可以恢复它。 |
| `probe_erase`（烧录组） | 整块板 | 擦除整个芯片；带 `core` 时擦除那个内核。在 nRF5340 上，擦除主核（应用核）也会擦除网络核。受读保护的 Nordic 内核会改为恢复（`nrfutil device recover`），回复里会说明；恢复 nRF5340 的网络核会擦除两个内核，之后会接着恢复应用核。 |
| `probe_reset` | 整块板 | 复位。除非 `halt` 为 true，CPU 会重新运行。 |
| `probe_halt`、`probe_go` | 整块板 | 暂停或继续运行 CPU。 |
| `probe_read_memory` | 否 | `address` 和 `length`（最多 64 KiB），返回十六进制转储。benchhub 不会为此暂停 CPU：Arm 芯片在运行时就能读，ESP32 只能在暂停时读。探针读不了的内存会报错，不会返回零；用 OpenOCD 时错误里带有 OpenOCD 给的原因（`Failed to read memory at 0x60000000`），其余内容在 `probe_log` 里。 |
| `probe_write_memory` | 整块板 | `address`，以及按内存顺序排列的十六进制字节 `data`（`"efbeadde"` 写入 0xdeadbeef）。只能写 RAM 和外设。按探针软件的内存映射落在 flash 上的写入会被拒绝（`this is flash`），因为芯片会忽略它；flash 要用 `probe_flash` 写。 |
| `probe_registers` | 否 | 内核寄存器，用内核自己的名字：Arm 上是 `r0`…`xpsr`（用 OpenOCD 时还有 `msp`、`psp`、`primask`、`basepri`、`faultmask`、`control` 和 FPU 寄存器），ESP32 的 Xtensa 内核上是 `pc`、`a0`…`a15`、`ps`、`exccause` 等。CPU 必须处于暂停状态。 |
| `probe_write_register` | 整块板 | `name` 用 `probe_registers` 显示的名字，加上 `value`。CPU 必须处于暂停状态。 |
| `probe_monitor` | 整块板 | `command`：J-Link GDB Server 的 monitor 命令（`regs`、`memU32 0x20000000`、`reset 0` 等），用 OpenOCD 时是 OpenOCD 命令（`reset init`、`mdw 0x20000000 4`、`wp 0x20000100 4 w` 等）。返回命令输出。 |
| `probe_log` | 否 | J-Link GDB Server 以及每次烧录或擦除（nrfutil 或 J-Link Commander）的近期输出和命令行，或者 OpenOCD 的输出；`lines` 设定行数（默认 60）。服务端会记录每个请求以及失败原因。 |

板子固件用 SEGGER RTT 时，它的通道 0 是一个名为 `rtt` 的控制台。像用串口一样对它调用 `console_read`、`console_write` 和 `console_exec`。探针有多个内核时，只有主核有 RTT，其他内核占用 J-Link 期间 `rtt` 会暂停。

大的镜像先上传，这样它不会占用 agent 的上下文：

```sh
curl -H "Authorization: Bearer <agent token>" --data-binary @build/zephyr/zephyr.hex \
  "http://<bench-pc>:7300/api/v1/targets/<target>/probe/files?name=zephyr.hex"
# → {"id": "3f2a…", "name": "zephyr.hex", "size": …, "sha256": …}
```

然后用这个 `file_id` 调用 `probe_flash`。`serial_flash`、`esptool` 和 `console_send_file` 用的文件要上传到 `…/targets/<target>/files`；`esptool` 写出的文件从 `GET …/targets/<target>/files/<file_id>` 取回。其他 hub 的板子在路径里是一整段，斜杠要转义：`/api/v1/targets/lab-b%2Fesp32-box/files?name=app.bin`。文件上传到 agent 所连的 hub，由它转给板子所在的 hub。

### 电源工具

用于供电经过 USB 继电器的板子（`list_targets` 里显示 `power`），见 [power.md](power.md)。这些工具接受 `target`。

| 工具 | 是否需要控制权 | 作用 |
|---|---|---|
| `power_status` | 否 | `on`、`off` 或 `unknown`。`unknown` 表示继电器读不回状态，并且 benchhub 启动后还没切换过它，板子多半是通电的。 |
| `power_cycle` | 整块板 | 断电，等 `off_ms`（默认取设备的设置，通常 2000），再通电。带 `expect` 时，接着在断电之前开始的控制台输出里等这个模式；带 `send` 时，一匹配就在服务端内部发出回复。`console` 和 `timeout_ms` 与 `console_expect_send` 相同。bootloader 的自动启动窗口比你下一次调用来得快时，用它停在 bootloader 里。 |
| `power_off` | 整块板 | 断电，直到 `power_on`。用完不要让板子一直断着电。 |
| `power_on` | 整块板 | 通电。 |

`power_on` 和 `power_cycle` 会告诉你之后的控制台输出从哪里开始（`since=N`），把它传给 `console_expect` 或 `console_read`。

### 低功耗蓝牙工具

工作台电脑的蓝牙适配器可以像手机一样连接范围内的任何设备，见 [ble.md](ble.md)。适配器属于电脑而不属于某块板，所以板子的级别在这里不起作用：这一组打开后（见上文），本 hub 的 agent 可以用所有蓝牙工具。这些工具不接受 `target`，而是接受扫描得到的设备 `address`（`C0:11:22:33:44:55`，小写和 `-` 也可以）。特征值用 `characteristic` 指定，即它的 UUID（标准特征值可以用 `2a19` 这样的短 UUID，其他的写完整 UUID）；两个服务有同一个特征值时，再加上 `service`。

连接属于打开它的人。下表中“仅打开者”表示别的 agent 调用会得到 `ble_in_use`，但人仍然可以断开它。

| 工具 | 谁能用 | 作用 |
|---|---|---|
| `ble_scan` | 任何人 | 监听 `seconds` 秒（默认 5，最多 30），列出附近正在广播的设备，信号最强的在前：地址、名字、RSSI、服务 UUID、厂商数据和服务数据。`name`（名字的一部分）和 `service`（广播的服务 UUID）用来缩小范围。 |
| `ble_connect` | 任何人 | 连接 `address`，返回这个连接，包括设备的服务和特征值，以及每个特征值支持什么（`read`、`write`、`write_without_response`、`notify`、`indicate`）。已经连上时再返回一次同样的内容。 |
| `ble_disconnect` | 仅打开者 | 关闭连接。 |
| `ble_connections` | 任何人 | 当前打开的连接：地址、名字、打开者、连接时间、最近使用时间、已订阅的特征值，以及 `next`。 |
| `ble_read` | 任何人 | 读一个特征值：`{"length", "hex", "text"}`，值可打印时才有 `text`。 |
| `ble_write` | 仅打开者 | 写入 `hex`（例如 `01ff`）或 `text`（可以用 C 转义）；`no_response` 表示无响应写入。会告诉你之后的通知从哪里开始（`since=N`）。 |
| `ble_subscribe` | 仅打开者 | 打开某个特征值的通知（或指示），带 `off` 时关闭。 |
| `ble_notifications` | 任何人 | 返回从序号 `since` 开始收到的通知：`{"items": [{"seq", "time", "characteristic", "hex", "text"}], "next", "lost"}`。带 `timeout_ms` 时，如果还没收到任何通知，就等第一条；带 `idle_ms` 时，之后继续收集，直到设备安静了这么久（最多两分钟）。服务端每个设备保留最近 1000 条；`lost` 是请求了但已经丢掉的旧通知数。 |

最多同时连接四个设备。连接的打开者 10 分钟没有任何蓝牙调用，连接就会关闭。设备复位会断开连接：对它的下一次调用会说明这一点，用 `ble_connect` 重新连接即可。订阅不会保留。

## 其他 hub 的板子

工作台的 hub 和其他 hub 连接起来后（[mesh.md](mesh.md)），agent 通过它所连的 hub 使用那些 hub 的板子，MCP 配置不用改。

- `list_targets` 先列出这个 hub 的板子，再列出每个可达 hub 上 agent 能看到的板子，名字是 `hub/board`，每块带 `hub` 和 `path`（请求经过的 hub，最后一个是板子所在的 hub）。某个 hub 没有及时应答，或者两个 hub 用了同一个名字时，文本最后会有一行，例如 `unreachable hubs: lab-d (no_answer)`。`local: true` 只列本 hub 的板子，不询问其他 hub；`hub` 只询问那一个 hub。
- 名字照 `list_targets` 显示的原样用，例如 `target: "lab-b/imx"`。接受 `target` 的工具会被转交给板子所在的 hub，回复按那个 hub 给出的原样返回：它的文字、它的 `[code]` 错误、它的部分输出。回复里的名字带着 hub，所以从回复里复制的名字仍然指向同一块板。
- 由那个 hub 决定 agent 能做什么。它按 agent 所在 hub 的 ID 认人：用它的主人在这块板的 **共享** 标签页上给那个 hub 设的级别，没有的话用 **其他所有 hub**（All other hubs）的级别，主人没改过就是 `none`（找不到）。agent 在任何地方都最多只有 `operate`。在那里 agent 显示为 `name@hub`，例如 `claude@lab-a`。
- 等待、`console_expect_send` 以及带 `expect` 的 `power_cycle` 都在板子所在的 hub 上执行，所以隔着两跳也能抓住很短的自动启动窗口。调用等待期间，进度通知照常发送。
- 两个 hub 的开关都有效。agent 所在 hub 关掉的组，或者板子所在 hub 不对 agent 提供的组，以 `[tool_off]` 失败，并说明是哪个 hub（`the flash tools are turned off for agents on this hub`、`lab-b does not offer the flash tools to agents: they are turned off there, or its benchhub is too old and needs an update`）。agent 所在的 hub 提供本机硬件对应的组，再加上可达 hub 提供的组，前提是它自己的主人没有关掉：一个没有探针的工作台，只要相邻 hub 有探针，也会提供探针工具。
- 蓝牙总是 agent 所连 hub 的适配器：对另一个 hub 的板子调用 `ble_*` 工具，以 `[bad_request]` 失败。GDB 和管理 API 也不会转交。
- 连接断了，调用以 `[mesh_unreachable]` 失败。等一会儿再试，不要去别处找这块板。板子所在的 hub 失去连接后，agent 在那里持有的控制权还会保留一段时间（默认 2 分钟），连接恢复后可以接着干。

## 错误代码

| 代码 | 含义 | 怎么办 |
|---|---|---|
| `not_holder` | 你没有持有这次调用需要的东西。消息会说明需要什么：控制台工具是 `call acquire_control with consoles ["shell"] (or for the whole board)`，`connect`、`disconnect`、电源、探针和 `serial_flash` 是 `this needs the whole board: call acquire_control without consoles`。 | 先接管，再重试。 |
| `held` | 别人持有你需要的控制台或板子的一部分。消息里写明是哪个控制台、谁持有。 | 不要抢，去问人。别的控制台可能还空着。 |
| `revoked` | 你的调用在等待时，人接管了这个控制台（或整块板）。没被接管的控制台你仍然持有。烧录或擦除不会因此中止：它会跑完并返回结果，串口烧录结束后芯片会复位。 | 停下，读控制台，再次接管前先问人。 |
| `forbidden` | 你的权限不允许这个操作：例如你只能查看这块板。HTTP 403。 | 不要重试。找板子所在 hub 的主人要权限。 |
| `timeout` | 模式或提示符没有按时出现。消息里带着目前看到的最后 40 行输出（`console_expect` 匹配成功时，同样只给匹配前的最后 40 行）；其余的用 `console_read` 看。 | 读一下，调整模式或超时。`exec` 超时后命令可能还在运行：发 `\x03`，再从 `console_write` 返回的偏移开始等提示符。 |
| `disconnected` | 板子已断开，端口是关着的。 | 先 `acquire_control`，再 `connect`。 |
| `in_use` | 另一块已连接的板子在用同一个串口或探针。消息里有它的名字。 | 问人；`connect` 带 `take_over` 可以切换过来。`console_address` 返回时：换一个串口。 |
| `console_busy` | 之前的 `console_exec` 超时了，控制台还没回到提示符，命令可能还在运行。这次什么都没写。消息里带着最近的输出。 | 等一会儿再调用，或者停掉命令：发 `\x03`，或者传 `interrupt: true`。 |
| `continuation_prompt` | shell 显示 `>`：它有一行没输完（引号没闭合，或者一行超过约 500 个字符被截断），会把新的输入当作这一行的剩余部分。 | 发 `\x03`，或者传 `interrupt: true`；缩短或改正命令。如果设备自己的提示符就是 `>`，把控制台的提示符设成与之匹配，或者传 `prompt`。 |
| `not_connected` | 板子已连接，但这个控制台的端口是关着的（被拔掉，或者被别的程序占用）。板子正在断开时开始的烧录或擦除，也会以这个代码被拒绝。 | 在 `list_targets` 里看控制台的 `state` 和 `last_error`；`connecting` 和 `reconnecting` 几秒内就会有结果。如果板子换了地址或串口，见[板子换了地址](#板子换了地址)。 |
| `not_taking_input` | 设备几秒内什么都没收，写入被放弃。典型情况是固件只往这个 USB 串口输出、从不读取，例如 ESP-IDF 在 ESP32 的 USB-Serial-JTAG 口上的副控制台。HTTP 504。 | 在固件读取的那个控制台上输入（通常是 UART），或者改固件让它读这个口。 |
| `unsupported` | 端口不支持这个功能：例如在 SSH 控制台上发 break，在串口控制台上复制文件（文件只能通过 SSH 控制台传），或者板子的 SSH 服务不执行命令。对方 hub 版本太旧、还没有这个功能时也返回它（"lab-b has no watch yet; update it"）。 | — |
| `not_found` | 板子或控制台不存在，板子对你不可见（权限 `none`），或者上传 id 不存在。 | 查看 `list_targets`；重新上传文件。 |
| `removed` | 调用进行期间，设备被删除或重新配置了。 | 查看 `list_targets`，重新开始。 |
| `bad_request` | 调用本身有误：缺少参数或参数格式不对，或者对另一个 hub 的板子调用了蓝牙工具。 | 改正调用。 |
| `no_probe` | 板子没有调试探针。 | — |
| `no_such_core` | 板子的探针没有这个名字的内核；消息里列出了它有哪些内核。对方 hub 版本太旧、不认识内核时也返回这个代码（"hub lab-b does not support cores; update it"），调用不会落到那块板的主核上。HTTP 404。 | 查看 `list_targets` 里的 `cores`；主核不用传 `core`。 |
| `tool_off` | REST：主人没有对 agent 打开烧录或低功耗蓝牙（通过 MCP 时这些工具根本不会提供）。对另一个 hub 的板子，MCP 也会返回这个代码：这个组在本 hub 上关着，或者板子所在的 hub 不对 agent 提供它；消息里写明是哪个 hub。 | 请那个 hub 的主人在 **设置 → AI 工具** 里打开；如果那个 hub 版本太旧、没有这个工具，请主人升级。 |
| `no_flasher` | `serial_flash`、`esptool`：这个控制台没有配置烧录工具。 | 用 `list_targets` 里带 `flasher` 的控制台，或者请人配置一个。 |
| `tool_missing` | `serial_flash`、`esptool`：板子所在的 hub 上运行不了烧录工具（esptool 或 espefuse），比如没有安装。串口和芯片都没有动。HTTP 503。 | 请人在那个 hub 上安装它，或在设备设置里填它的路径，然后再调用。 |
| `tool_failed` | `esptool`：程序运行了，但失败了。结果里有它的全部输出和写出的文件；串口已经还回来。HTTP 502。 | 先看它的输出，再决定是否重新运行。 |
| `flash_running` | 芯片正在烧录。另一次烧录进行时调用 `serial_flash`、`esptool`、`probe_flash`、`probe_erase`，esptool 占着芯片时调用其他探针工具，或者 esptool 占着端口时 `disconnect`，或对共用该端口的设备 `connect` 并带 `take_over`，都会返回它。一块芯片同一时刻只能有一次烧录，不管经过哪个端口或探针。 | 等另一次烧录结束。 |
| `updating` | benchhub 正在安装更新，马上要重启，所以 `serial_flash`、`esptool`、`probe_flash` 或 `probe_erase` 被拒绝。HTTP 409。 | 等重启之后再烧录。 |
| `transfer_running` | 这个控制台正在传文件，传完之前不能输入别的。 | 等它结束。 |
| `no_receiver` | `console_send_file`：设备一直没有应答。 | 先停在 bootloader，把它的接收命令作为 `command` 传入。 |
| `transfer_failed` | `console_send_file`：重试次数太多，或者设备取消了传输。 | 读控制台；试试更低的波特率。 |
| `folder_not_writable` | benchhub 不能写入工作台电脑上自己的文件夹：上传的文件存不下来，或者设置保存不了。HTTP 500。 | 改调用参数没有用。告诉人：主人在网页上能看到是哪个文件夹、该怎么办。 |
| `file_failed` | `console_put_file`、`console_get_file`：板子上的命令失败了。消息里是板子的原话，例如 `No such file or directory`、`Permission denied`、`No space left on device`，或者说明大小、md5 对不上。HTTP 409。 | 改正路径或者腾出空间；确认目录存在。 |
| `ble_not_connected` | 没有到这个设备的蓝牙连接：从来没连过、设备复位了、有人断开了它，或者 10 分钟没用。消息会说明是哪种。 | `ble_connect` 后重试。 |
| `ble_in_use` | 这个蓝牙连接是别人打开的，`holder` 给出是谁。 | 只读，或者去问人。 |
| `ble_too_many` | 已经连了四个蓝牙设备。 | 断开一个你自己的（看 `ble_connections`）。 |
| `ble_failed` | 请求到达了设备，但设备或适配器让它失败了：例如特征值需要配对，或者设备走出了范围。消息里有适配器的原话。 | 重试；在设备的控制台上看它是否还在运行。 |
| `ble_unsupported` | benchhub 在这个系统上不支持蓝牙（macOS）。 | — |
| `no_power` | 板子没有电源开关。 | 换别的办法重启（`reboot`、`probe_reset`），或者问人。 |
| `probe_not_ready` | 探针还没连上。消息里有原因，例如没装 J-Link 软件或 OpenOCD、板子没通电、benchhub 和 OpenOCD 的连接断了正在重启 OpenOCD，或者 nRF5340 的应用程序把网络核关着（`RESET.NETWORK.FORCEOFF`），或者 benchhub 擦除过这个内核、之后还没有烧录。 | 查看 `probe_status`；问人。 |
| `debugger_attached` | 有人用自己的调试器（GDB）占着探针，或者占着它的另一个内核（消息里会写明是哪个内核）。 | 等那个人用完；`probe_status` 显示是谁。控制台照常可用。 |
| `target_running` | 读写寄存器需要 CPU 处于暂停状态。 | 先 `probe_halt`。 |
| `core_halted` | 芯片的另一个内核处于暂停状态，在它恢复运行之前一直占着 J-Link。消息里写明是哪个内核。HTTP 409。 | 对那个内核调用 `probe_go`，然后重试。 |
| `mesh_unreachable` | 另一个 hub 的板子：到那个 hub 没有路由，或者调用期间连接断了。HTTP 502。 | 等一会儿重试，不要去别处找这块板。你在那里持有的控制权会保留一段时间。 |
| `mesh_conflict` | 两个 hub 用了同一个名字，benchhub 两个都不用。HTTP 409。 | 请人给其中一个 hub 改名。 |
| `mesh_busy` | 到那个 hub 的连接上同时有太多请求。HTTP 503。 | 稍后重试。 |
| `mesh_loop` | 连接正在变化，请求绕回了它已经经过的 hub。HTTP 508。 | 稍后重试。 |

## 需要登录的控制台

有的板子每次重启后都在串口控制台上要用户名和密码。工作台的主人给这个控制台设置了自动登录时，`list_targets` 里它会显示 `"auto_login": true`，benchhub 会在登录提示一出现时自己作答。不要自己输入登录信息，等 shell 提示符就行：

```text
console_write   data: "reboot\r"                     → 记下 "since"
console_expect  pattern: "root@\\S+:~# $"  since: <since>  timeout_ms: 120000
```

没有自动登录时，你得自己用 `console_expect_send` 回答登录提示，密码要找人要。

## 典型会话

```text
list_targets
acquire_control                                → 整块板；consoles: ["shell"] 只接管 shell
connect                                        → 板子显示 "connected": false 时（需要整块板）
console_read                                   → 看屏幕上现在是什么，记下 next
console_exec        cmd: "uname -a"
console_write       data: "reboot\r"
console_expect_send pattern: "Hit any key to stop autoboot"  send: "4"  timeout_ms: 90000
console_expect      pattern: "MT7628 # $"
console_exec        cmd: "printenv"
release_control
```

## 对应的 REST 接口

除了 `console_address`、`esptool` 和 `watch`，每个工具在 `/api/v1/targets/{target}` 下都有一个 REST 接口。对另一个 hub 的板子，`{target}` 写成 `hub%2Fboard`（斜杠要转义），请求会像工具调用一样转交给那个 hub。`GET /api/v1/mesh/hubs` 列出其他 hub 及其 `path` 和 `state`（`ok`、`no_answer`、`conflict`）。

| 方法和路径 | 请求体 |
|---|---|
| `GET /api/v1/targets?match=&hub=&local=1&connected=1` | → 你能看到的板子，每块带 `your_level`，每个控制台带它自己的 `your_level`；查询参数都可以省略，用法和 `list_targets` 的过滤一样 |
| `GET /api/v1/targets/{target}` | → 一块板，内容同 `status`，但只带 `has_notes`，不带操作说明 |
| `GET /api/v1/targets/{target}/notes` | → `{"notes": "…"}`，没有说明时为空 |
| `POST …/control/acquire`、`POST …/control/release` | `{"consoles": ["shell"]}`（可选；请求体为空或缺省表示整块板）→ 新的 `control`：`{"state": "free"\|"human"\|"agent"\|"partial", "holder", "since", "consoles": [{"name", "state", "holder", "since"}]}` |
| `POST …/connect`、`POST …/disconnect` | `{"take_over": true}`（connect 可选）→ 板子的状态 |
| `GET …/consoles/{console}/read?since=&max_bytes=&wait_ms=&raw=` | |
| `POST …/consoles/{console}/write` | `{"data": "ls\\r"}` → `{"written", "since"}`；把 `since` 传给 `expect` |
| `POST …/consoles/{console}/expect` | `{"pattern": "...", "since": 0, "timeout_ms": 5000}` |
| `POST …/consoles/{console}/expect_send` | `{"pattern": "...", "send": "4", "timeout_ms": 90000}` |
| `POST …/consoles/{console}/exec` | `{"cmd": "uname -a", "prompt": "...", "timeout_ms": 10000, "interrupt": false}` |
| `POST …/consoles/{console}/break` | `{"ms": 250}` |
| `POST …/consoles/{console}/lines` | `{"dtr": false, "rts": true}` |
| `POST …/consoles/{console}/config` | `{"baud": 115200}` |
| `POST …/files?name=uImage.bin`（请求体是文件本身）、`POST …/consoles/{console}/send` | `{"protocol": "kermit", "file_id": "…", "command": "loadb"}` → `{"bytes", "seconds", "next"}` |
| `POST …/consoles/{console}/put` | `{"file_id": "…", "path": "/usr/bin/app", "mode": "755"}` → `{"path", "bytes", "md5", "checked", "seconds"}`；文件先用 `POST …/files` 上传。`checked` 是 `md5`，板子没有 `md5sum` 时是 `size` |
| `POST …/consoles/{console}/get` | `{"path": "/var/log/app.log", "max_bytes": 0}` → 文件本身（`application/octet-stream`），md5 在 `Benchhub-Md5` 头里；`max_bytes` 为 0 表示 64 MiB |
| `POST …/consoles/{console}/flash` | `{"files": [{"file_id": "…", "address": "0x10000"}], "erase_all": false}` → `{"log", "reset", "reset_note", "next"}`；文件用 `POST …/files` 上传 |
| `GET …/power`、`POST …/power/on`、`POST …/power/off`、`POST …/power/cycle` | `{"off_ms": 2000}`（cycle 可选）→ 开关的状态 |
| `GET /api/v1/ble/scan?seconds=5&name=&service=` | → 正在广播的设备。蓝牙接口属于工作台，不在某个 target 下。 |
| `GET /api/v1/ble/connections` | → 当前打开的连接 |
| `GET /api/v1/ble/events?since=0&timeout_ms=25000` | → `since` 之后的蓝牙活动 |
| `POST /api/v1/ble/connect` | `{"address": "C0:11:22:33:44:55"}` → 这个连接及其 `services` |
| `GET /api/v1/ble/devices/{address}`、`POST …/disconnect` | → 这个连接，或者它结束的原因 |
| `GET /api/v1/ble/devices/{address}/read?characteristic=2a19&service=` | → `{"length", "hex", "text"}` |
| `POST /api/v1/ble/devices/{address}/write` | `{"characteristic": "…", "hex": "01ff"}` 或 `"text"`、`"no_response"` → `{"ok", "written", "next"}` |
| `POST /api/v1/ble/devices/{address}/subscribe` | `{"characteristic": "…", "off": false}` |
| `GET /api/v1/ble/devices/{address}/notifications?since=0&timeout_ms=3000&idle_ms=` | → `{"items", "next", "lost"}` |
| `GET …/events?since=`、`GET …/log?day=&console=&limit=` | |
| `GET …/log?pattern=&since=&until=&with=&console=&limit=&skip_output=` | 带上 `pattern`、`since`、`until`、`with`（多块板子就重复写）中任何一个就是搜索 → `{"from", "to", "total", "lines", "groups", "ungrouped", "events", "event_total", "silent", "warnings"}`；`groups` 是统计结果 |
| `GET …/probe` | |
| `POST …/probe/files?name=app.hex` | 文件本身 → `{"id", "name", "size", "sha256"}` |
| `POST …/probe/flash` | `{"file_id": "…", "address": "0x0"}` → `{"ok", "file", "log"}` |
| `POST …/probe/erase`、`POST …/probe/halt`、`POST …/probe/go` | |
| `POST …/probe/reset` | `{"halt": false}` |
| `GET …/probe/memory?address=0x20000000&length=64` | → `{"address", "length", "hex", "dump"}` |
| `POST …/probe/memory` | `{"address": "0x20000000", "data": "efbeadde"}` |
| `GET …/probe/registers`、`POST …/probe/registers` | `{"name": "r0", "value": "0x1"}` |
| `POST …/probe/monitor` | `{"command": "regs"}` → `{"output"}` |
| `GET …/probe/log` | → `{"log"}` |

出错时返回 HTTP 状态码（400 `bad_request`、401、403、404、408 `timeout`、409 用于控制权和大多数冲突、501、502、503、504 `not_taking_input`、508 `mesh_loop`），以及 JSON 响应体 `{"error", "code", "holder"?, "resource"?, "partial"?, "device"?}`。控制权请求被拒时，`resource`（一个控制台，或 `board`）和 `holder` 说明谁占着什么；`in_use` 时 `device` 给出占用端口的设备；`partial` 是超时前看到的输出。
