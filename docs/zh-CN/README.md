# 文档

[English](../README.md)

| 文档 | 内容 |
|---|---|
| [design.md](design.md) | 架构：目标和资源、环形缓冲区和游标、人优先的控制权、hub 互联、安全 |
| [mcp-tools.md](mcp-tools.md) | MCP 工具、错误码、一次典型的 agent 会话、对应的 REST 接口 |
| [file-transfer.md](file-transfer.md) | 通过控制台给 bootloader 传文件：Kermit 和 YMODEM、速度、agent 和脚本的用法 |
| [power.md](power.md) | 用 USB 继电器控制电源：买什么、怎么接线、怎么设置、agent 工具 |
| [ble.md](ble.md) | 用工作台电脑的蓝牙适配器连接范围内的任何低功耗蓝牙设备：扫描、连接、读、写、通知，以及蓝牙页面 |
| [esp32.md](esp32.md) | 用 esptool 通过串口烧录 ESP32 板子，手动或由 agent 完成 |
| [openocd.md](openocd.md) | 通过 OpenOCD 使用其它调试探针：ST-Link、CMSIS-DAP、ESP32；要装什么、怎么设置 |
| [debugging.md](debugging.md) | 把你自己的 GDB 或 VS Code 接到板子的调试探针上，也可以从另一台电脑接 |
| [mesh.md](mesh.md) | 把多个 hub 连起来，以 `hub/board` 使用其它 hub 的板子：设置、把板子共享给其他 hub、信任模型、哪些不转发、出错时怎么办 |
| [windows-setup.md](windows-setup.md) | 在 Windows 工作台电脑上运行 benchhub：端口、防火墙、接入 agent |
| [linux-service.md](linux-service.md) | 在 Linux 服务器上把 benchhub 作为 systemd 服务运行，设置主人的密码并从另一台电脑登录 |
| [releasing.md](releasing.md) | 用版本标签发布：工作流编译什么、用 git-cliff 生成发布说明 |
| [../../examples/targets/](../../examples/targets/) | 板子配置示例 |
