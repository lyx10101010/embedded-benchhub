# 低功耗蓝牙：把工作台电脑当手机用

[English](../ble.md)

检查一个带低功耗蓝牙的设备，通常要拿起手机：扫描、连接、读一个值、写一个值，看它回什么。benchhub 用工作台电脑自己的蓝牙适配器做同样的事。agent 可以烧录新固件，确认设备在广播，连上去收发数据，再和控制台输出对照，整个过程没人需要碰手机。

蓝牙属于整个工作台，不属于某个设备。范围内的任何设备都能连：工作台上的板子，或者你手里拿着的开发板都行。

> **只在真实硬件上试过一部分。** 扫描在一台真实的 Windows 工作台电脑上验证过。连接、读、写和通知只用模拟的适配器和模拟设备测过。Linux（BlueZ）这一侧只编译通过，没有实际运行过。

## 能做什么，不能做什么

工作台电脑是 **central**，也就是手机那一方。设备是 **peripheral**：它负责广播，等别人来连。

| 能做 | 不能做 |
|---|---|
| 扫描附近在广播的设备，显示名称、地址、信号强度、服务 UUID 和厂商数据 | 当 peripheral：广播，或提供服务让设备来连 |
| 同时连接最多四个设备，列出它们的服务和特征 | 配对或绑定：需要加密链路的特征读写都会失败 |
| 读写特征，带或不带响应，每次最多写 512 字节 | 设置连接间隔、PHY 或发射功率 |
| 接收 notification 和 indication | 抓空中包 |
| | 经典蓝牙（音频、键盘）。Windows 上显示成 COM 口的经典蓝牙串口（SPP）模块用不到这些功能，把它当作串口控制台添加即可。 |

## 需要什么

- 一个支持低功耗蓝牙（蓝牙 4.0 或更新）的适配器，内置或 USB 都可以，并且已经打开。
- **Windows 10 或更新**：不用装任何东西。
- **Linux**：BlueZ 5.48 或更新，`bluetoothd` 在运行。运行 benchhub 的用户要有权限使用它：大多数系统上是 `bluetooth` 组的成员，或者已登录桌面的用户。
- 不支持 macOS。

装好以后可以这样检查适配器：

```sh
benchhub ble scan
```

它会列出附近在广播的设备，信号最强的排在前面。`-name TEXT` 和 `-service UUID` 用来缩小范围，`-seconds N` 可以把默认 5 秒的扫描时间拉长（最多 30 秒）。如果报错里问“is Bluetooth turned on?”，说明适配器没打开或者不存在。

## 让 agent 使用蓝牙

有了蓝牙，agent 能连到范围内的所有设备，不只是你的板子，还有手机、手表和门锁。所以蓝牙工具对 agent 默认是关的，要你在 **设置 → AI 工具**（Settings → AI tools）里勾上 **低功耗蓝牙：扫描并连接附近任何设备，读、写、通知**（Bluetooth LE: scan and connect to any nearby device, read, write, notifications）才会打开。关着的时候，agent 看不到 `ble_` 开头的工具，agent 的令牌调 REST API 会得到 `403 tool_off`。

这个设置不影响人。只要用户有蓝牙权限，就能在网页上使用蓝牙。

## 谁可以使用

适配器属于电脑，不属于某块板子，所以板子上的访问级别在这里不起作用。每个用户另有一个蓝牙权限：在 **用户**（Users）标签页勾选 **可以使用这个工作台的蓝牙适配器**（May use this bench's Bluetooth adapter），或者用 `benchhub user add NAME -ble` 创建用户。这个权限默认关闭，管理员始终拥有。没有这个权限，所有蓝牙调用都会返回 `forbidden`，无论来自网页、REST、MCP 还是命令行。agent 两样都要有：它的用户有蓝牙权限，并且上面 AI 工具里的设置已打开。

蓝牙不经 hub 互联共享。从另一个 hub 过来的用户在这里永远没有蓝牙权限，这个权限只在授予它的那个 hub 上有效。

benchhub 给 agent 的说明里要求它们只连接你让它测试的设备。

## 蓝牙页面

benchhub 能在当前系统上使用蓝牙，并且你的用户有蓝牙权限时，才会显示 **蓝牙**（Bluetooth）标签页。没有权限的用户看不到这个标签页。

- **附近**（Nearby）：**扫描**（Scan）会监听五秒。可以按名称筛选，点 **连接**（Connect）以你自己的名义建立连接。
- **连接**（Connections）列出当前打开的连接：谁建立的、建立了多久、它的主人多久没用了。**详情**（Details）显示设备的服务，每个可读的特征旁边有一个 **读取**（Read）按钮，下面是最近收到的通知。**断开**（Disconnect）结束一个连接，agent 的连接也可以断开。
- **活动**（Activity）记录每一次扫描、连接、写入和订阅，以及每个连接是怎么结束的。同样的记录也写进会话日志，在 `logs/_bluetooth/` 下面。

## agent 怎么用

工具说明见 [mcp-tools.md 的低功耗蓝牙工具](mcp-tools.md#低功耗蓝牙工具)：

```
ble_scan(name: "sensor")                  → MySensor at C0:11:22:33:44:55, RSSI -52
ble_connect(address: "C0:11:22:33:44:55") → services and characteristics
ble_read(address: …, characteristic: "2a19")
                                          → {"hex": "64"}        battery 100 %
ble_subscribe(address: …, characteristic: "6e400003-b5a3-f393-e0a9-e50e24dcca9e")
ble_write(address: …, characteristic: "6e400002-b5a3-f393-e0a9-e50e24dcca9e", text: "led on")
                                          → notifications after this start at since=0
ble_notifications(address: …, since: 0, timeout_ms: 3000)
                                          → what the device answered
console_read                              → what the firmware logged meanwhile
ble_disconnect(address: …)
```

连接的规则：

- **连接属于建立它的人。** 只有它的主人能写入、订阅和断开。其他人可以读特征和通知，就像谁都可以看控制台一样。人可以断开任何连接，就像人可以收回控制台的控制权一样。
- **不需要先连接工作台上的设备。** 蓝牙不占用设备的端口。
- **最多四个连接。** 第五个会得到 `ble_too_many`。
- **闲置的连接会被关掉。** 主人 10 分钟内没有任何蓝牙调用，benchhub 就关掉这个连接，并记到活动里。主人下一次调用时会被告知连接为什么没了。删除或重命名一个用户，也会关掉这个用户的连接。
- **通知由服务器保存。** 每个设备保留最近 1000 条，每条带一个序号，连接结束后仍然可以读。`idle_ms` 用来收一阵连续的通知：收到第一条之后，调用会一直收下去，直到设备安静了这么久。
- **设备复位会断开连接。** 正在进行的调用或下一次调用会返回 `ble_not_connected`（“the device ended the connection”），活动里也有一条记录。用 `ble_connect` 重新建立连接，订阅需要重新打开。
- **设备不再应答时**（被调试器暂停、固件卡死），读、写或订阅会在 10 秒后返回 `ble_failed`（“gave no answer”）。刚复位的设备在 Windows 发现链路断开之前也可能一直不出声，benchhub 会多等一会儿，然后报 `ble_not_connected`。来自设备或适配器的其他错误，比如特征需要配对，也都是 `ble_failed`。
- **在 Windows 上，`ble_disconnect` 之后链路还会多留几秒。** 设备会认为自己还连着，持续 3 到 4 秒，这段时间里不广播。紧接着调用 `ble_connect` 仍然可以成功，只是 benchhub 找设备时可能要多花点时间。
- **设备被连上后通常会停止广播**，所以 benchhub 或手机连着它的时候，扫描里看不到它。
- **UUID** 标准的写短格式（`2a19`），其他的写完整格式。两种写法在哪里都能用。
- 在 Linux 上，特征列表不会标明哪些可读、可写或可订阅。试一下，设备会给出答复。

## 从 v0.1.0 升级

在 v0.1.0 里，可以把一个设备设成低功耗蓝牙设备，填它广播的名称或地址。这个设置已经不再使用。benchhub 第一次启动时会把它从 `benchhub.yaml` 里删掉，并记一条警告，写明是哪个设备。如果还需要那个地址，先把它记下来，或者重新扫描一次。

## 出问题时

| 看到的现象 | 可能的原因 |
|---|---|
| “Bluetooth adapter: … (is Bluetooth turned on?)” | 没有适配器，或者它关着。在 Linux 上则可能是 `bluetoothd` 没在运行。benchhub 下一次调用时会重试，不用重启。 |
| “… was not heard in a 4s scan” | 设备没开、没在广播、超出范围，或者还连着一部手机。如果设备在工作台上，看看它的控制台输出。 |
| “connecting to …: no answer within 15s” | 设备在扫描和连接之间停止了广播，或者它只接受已绑定的设备。 |
| `ble_in_use` | 这个连接是别人建立的，错误信息里有对方的名字。 |
| agent 收到 `tool_off` | 低功耗蓝牙对 agent 是关的：到 **设置 → AI 工具** 里勾上。 |
| 读写因为认证或加密错误而失败 | 这个特征需要配对，benchhub 不支持配对。 |
| 扫描结果里没有设备名称 | 名称在扫描响应里，比广播包晚一点才到。扫描时间稍微长一点。 |
