# Documentation

[简体中文](zh-CN/README.md)

| Document | Contents |
|---|---|
| [design.md](design.md) | Architecture: targets and resources, ring buffer and cursors, human-first control, the mesh, security |
| [mcp-tools.md](mcp-tools.md) | MCP tools, error codes, a typical agent session, REST equivalents |
| [file-transfer.md](file-transfer.md) | Sending a file to a bootloader over the console: Kermit and YMODEM, speeds, agent and script use |
| [power.md](power.md) | Power control with a USB relay: what to buy, wiring, setup, agent tools |
| [ble.md](ble.md) | Bluetooth LE through the bench PC's adapter, for any device in range: scan, connect, read, write, notifications, and the Bluetooth page |
| [esp32.md](esp32.md) | Flashing ESP32 boards over their serial port with esptool, by hand and by agents |
| [openocd.md](openocd.md) | Other debug probes through OpenOCD: ST-Link, CMSIS-DAP, ESP32; what to install and how to set it up |
| [debugging.md](debugging.md) | Attaching your own GDB or VS Code to a board's debug probe, also from another computer |
| [mesh.md](mesh.md) | Linking hubs so the boards of other hubs are used as `hub/board`: setup, sharing boards with other hubs, the trust model, what is not forwarded, failures |
| [windows-setup.md](windows-setup.md) | Running benchhub on a Windows bench PC: ports, firewall, connecting an agent |
| [linux-service.md](linux-service.md) | Running benchhub as a systemd service on a Linux server, with the owner's password and sign-in from another machine |
| [releasing.md](releasing.md) | Publishing a release from a version tag: what the workflow builds, release notes with git-cliff |
| [../examples/targets/](../examples/targets/) | Example board configurations |
