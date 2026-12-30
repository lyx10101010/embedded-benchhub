<p align="center">
  <img src="internal/webui/static/favicon.svg" width="72" alt="benchhub">
</p>

<h1 align="center">embedded-benchhub</h1>

<h3 align="center">Share the hardware on your bench between you and your AI agent.</h3>

<p align="center">
  <b>Serial and SSH consoles, debug probes, flashing, power switches and Bluetooth LE. You in the browser, the agent over MCP, and only one of you at the controls of each console at a time.</b>
</p>

<p align="center">
  <a href="https://github.com/lyx10101010/embedded-benchhub/releases/latest"><img src="https://img.shields.io/github/v/release/lyx10101010/embedded-benchhub" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="License: MIT"></a>
  <img src="https://img.shields.io/badge/go-1.25-00ADD8" alt="Go 1.25">
  <img src="https://img.shields.io/badge/platform-Windows%20%7C%20Linux%20%7C%20macOS-lightgrey" alt="Windows | Linux | macOS">
  <img src="https://img.shields.io/badge/MCP-streamable%20HTTP-8A2BE2" alt="MCP streamable HTTP">
</p>

<p align="center">
  <b><a href="docs/">Docs</a></b> · <b><a href="docs/mcp-tools.md">MCP tools</a></b> · <b><a href="docs/windows-setup.md">Windows setup</a></b> · <b>English</b> · <a href="README.zh-CN.md">简体中文</a>
</p>

![benchhub web UI: an AI agent holds the board, the human can take it back](docs/images/web-ui.png)

## Who it is for

Your board's UART is plugged into one PC. Your AI coding agent runs somewhere else and reaches the board only over SSH. Then the network goes down, an upgrade bricks the rootfs, or you need the bootloader, and the agent is stuck while you type into PuTTY.

benchhub runs on the PC with the serial adapter and is the only program that opens the port. Then:

- you watch and type in a browser terminal, from that PC or anywhere on the LAN;
- your agent reads, waits for patterns and runs commands through MCP tools;
- a crash of ESP-IDF, Zephyr or Linux is noticed: the page marks the board, and an agent that watches it is told at once;
- control is held per console, so the agent can work in the board's Linux shell while you watch U-Boot on the serial console. Only power, flashing and the probe need the whole board. You can take a console back at any time, and the agent's pending call stops at once.

If the agent already runs on the machine with the serial port and you never need to watch, you don't need benchhub: use a local serial MCP server.

## Quick start

1. Download the package for the PC your board's serial adapter is plugged into from [Releases](https://github.com/lyx10101010/embedded-benchhub/releases/latest): Windows, Linux or macOS, x86-64 or ARM64. Unpack it into a folder of its own: benchhub keeps its settings and logs next to the program. To build it yourself (Go 1.25 or newer):

   ```sh
   git clone https://github.com/lyx10101010/embedded-benchhub.git
   cd embedded-benchhub
   make windows      # dist/benchhub-windows-amd64.exe   (or: make build, make linux)
   ```

2. Run it. Double-click `benchhub.exe` on Windows, or run `benchhub` on Linux or macOS. On first start it writes `benchhub.yaml` next to the program and opens your browser, which asks you to set your password as the owner of this hub (step 3). Later starts open the page only when it is not open already: a tab left open carries on, and reloads itself after an update. On Windows, allow the firewall prompt for private networks. benchhub then sits behind an icon in the notification area, where **Quit benchhub** stops it.
3. In the browser, choose a password and type it twice. The one-time **setup code** is already filled in. Then open the **Add device** tab, click the card of your serial port, set the baud rate, click **Add device**, then **Connect**. The console appears.

   A device can have several consoles. Open its page under **Devices** (the pencil above the terminal), go to the **Consoles** tab and click **+ SSH** to add a shell over the network next to the serial console (address, user, and a password or key file, or neither for a board without a password; like `ssh`, benchhub also offers the bench PC's own keys and those of its SSH agent), or **+ Serial** for a second serial port. Control is held per console; the page shows a tab per console, or up to four side by side. For a board with a SEGGER J-Link, open the **Debug probe** tab, tick **This board has a debug probe** and enter the chip, for example `nRF54L10_M33` (install the [J-Link software](https://www.segger.com/downloads/jlink/) first).

   Devices start disconnected, and **Connect** and **Disconnect** open and close all of a device's ports (serial or SSH consoles, the probe). So you can keep several device profiles that share one COM port or J-Link and connect the one you need; benchhub offers to switch when the port is taken. To have a device connect every time benchhub starts, tick **Connect when benchhub starts** in its **General** tab.
4. Open **Settings → AI tools**, type a name under **New agent** and click **Add agent**. The agent's token and the `claude mcp add …` command that uses it are shown once: copy the command and run it where your agent runs. A colleague who wants your boards runs a hub of their own; link the two hubs and share the device with theirs (see [A mesh of hubs](#a-mesh-of-hubs)).

Everything in benchhub needs a sign-in, the page on the bench PC included. There is no YAML to edit and no token to paste, but you do sign in. While the owner has no password, benchhub makes a new setup code at every start. It is printed in the terminal ("Setup: open … and enter the setup code ABCD-EFGH-JKMN …"; `logs/benchhub.log` only points to the file), written to `setup-code.txt` next to `benchhub.yaml` (readable by you only on Linux and macOS; on Windows the folder's permissions decide; deleted when setup is done), put after the `#` of the address the launcher opens (a fragment never reaches a server or a log) and, on Windows, behind **Show setup code** in the tray menu. To set the password from another PC instead, open `http://<bench-pc>:7300/` there and type the code in. To run benchhub on a Linux machine without a browser, see [Run as a service on Linux](#run-as-a-service-on-linux).

Without hardware, on Linux or macOS, `go run ./cmd/fakedev` simulates a board (a bootloader countdown, then a shell) on a pseudo terminal and prints its path. Add a device with that path as the port and connect it.

## How it fits together

```
board ── UART, SSH, J-Link / OpenOCD, USB relay, Bluetooth LE
  │
bench PC: benchhub (the only program that opens them)
  ├── web UI (xterm.js over WebSocket)   ← you
  ├── MCP, streamable HTTP at /mcp       ← AI agents
  └── REST at /api/v1                    ← scripts
```

- **One ring buffer, many readers.** Every byte from the board gets an offset. The browser, the agent and scripts each read from their own cursor, so nobody steals output from anyone else.
- **Human-first control, per console.** Each console of a board is free, held by a human, or held by an agent. Agents must acquire what they use, and get it only when it is free, so one can work in the shell while a person types on the serial console. Power, the probe, flashing over serial, connecting and disconnecting need the whole board: every console and the board's own operations. Whoever has `manage` on the board, such as its owner, can take it at any time.
- **Target → resources → drivers.** A board owns resources: consoles (a serial port, a shell over SSH, or the firmware's RTT channel), a debug probe (SEGGER J-Link, or another probe through OpenOCD) and a power switch (a USB relay). The bench PC's Bluetooth adapter belongs to the bench, not to a board: whoever opens a connection owns it.

More in [docs/design.md](docs/design.md).

## What it does

### Control handover

| You do | What happens |
|---|---|
| Type in a console nobody holds | You get control of that console, like a normal terminal. The board's other consoles stay as they were. |
| Click **Release control** | You release everything you hold on the board, so someone else or the agent can acquire it. |
| Type in a console the agent holds | Nothing is sent. A banner offers **Take control**. |
| Click **Take control** (in the banner, or in the header for the pane you clicked) | You get that console, if you have `manage` on the board (its owner does). The agent's pending `exec` or `expect_send` on it fails with `revoked`; the agent keeps its other consoles. With `operate` you wait until it is released. |
| Open the header's **▾** menu and click **Take the whole board** | You get every console and the board's own operations, if you have `manage` on the board. |
| Open the **▾** menu and click **Release everything** | You release everything you hold on the board. |
| Click a power, probe or flash button | It takes the whole board for you when every console is free or yours. When someone else holds a console, the button is disabled and its tooltip says who holds which one; with `manage` on the board, **Take the whole board** appears next to it, behind a confirmation. |

Each pane's header shows who holds its console (**Free**, **You**, or the holder's name, for an agent **AI: name**), and the device list shows **Free**, the holder's name, or **Shared** when several people or agents hold different consoles.

### Tools for agents

| Tool | What it is for |
|---|---|
| `console_read` | Latest output, or everything after an offset. Escape sequences are removed. |
| `console_exec` | Run a command line and get its output without the echo and the prompt. |
| `console_expect` | Wait for a regular expression in the output. |
| `console_expect_send` | Wait for a pattern and reply **from inside the server** the moment it appears. This catches a 2-second "Hit any key to stop autoboot". |
| `console_write` | Send raw keys: `\r`, `\x03` (Ctrl-C), … |
| `console_break`, `console_set_lines`, `console_config` | Line break, DTR/RTS, baud rate. |
| `console_address` | Change a console's SSH address or serial port and forget its SSH host key, when a board [comes back elsewhere](docs/mcp-tools.md#a-board-that-comes-back-elsewhere) after a reboot or an upgrade. |
| `console_send_file` | Send a file to a bootloader over the serial line: Kermit (U-Boot `loadb`) or YMODEM (`loady`). |
| `console_put_file`, `console_get_file` | Copy a file to or from a Linux board over its SSH console, beside the shell. A file is replaced only once the copy is complete and checked, so a running program can be replaced too. |
| `acquire_control`, `release_control`, `list_targets`, `status`, `get_log` | Control and inspection. `acquire_control` with `consoles: ["shell"]` takes only that console; without `consoles` it takes the whole board, which `connect`, `disconnect`, power, probe, `serial_flash` and `esptool` need. `list_targets` shows who holds each console; `brief: true` gives one line per board, and `match`, `hub`, `local` and `connected` narrow the list. `get_log` also [searches](docs/mcp-tools.md#searching-the-log): lines of several boards over days merged by time, or how many of each. `acquire_control` also returns the owner's [notes on the board](docs/mcp-tools.md#notes-on-a-board), such as what must not be done to it. |
| `watch` | Wait for hours inside benchhub until a line appears or a board [crashes](docs/mcp-tools.md#crashes), on several boards at once, while the agent does something else. |
| `connect`, `disconnect` | Open or close a board's ports (it starts disconnected unless its owner set it to connect at start); `take_over` switches a shared port from another board. |
| `probe_flash`, `probe_erase` | Program a `.hex`, `.elf`, `.bin` or `.srec`, then reset and run it; erase the chip. Off until you turn them on in **Settings → AI tools**. |
| `serial_flash` | Program a chip over its serial console with esptool (ESP32), then reset it. Off until you turn it on in **Settings → AI tools**. |
| `esptool` | Run esptool or espefuse with the agent's own arguments on that port: eFuses, encrypted writes, reading the flash. benchhub gives the port; files go by name in a folder of the run's own. In the same group as `serial_flash`. |
| `probe_reset`, `probe_halt`, `probe_go`, `probe_status` | Run control. |
| `probe_read_memory`, `probe_write_memory`, `probe_registers`, `probe_write_register` | Look inside the chip. Memory reads do not halt the CPU. |
| `probe_monitor`, `probe_log` | Run a J-Link GDB Server monitor command or an OpenOCD command; read the output of the probe software and the flasher when something fails. |
| `power_cycle`, `power_off`, `power_on`, `power_status` | Switch the board's power through a USB relay. `power_cycle` can also catch the bootloader's autoboot line. |
| `ble_scan`, `ble_connect`, `ble_disconnect`, `ble_connections`, `ble_read`, `ble_write`, `ble_subscribe`, `ble_notifications` | Use the bench PC's Bluetooth adapter as a phone would, with any device in range: see whether it advertises, connect, read and write characteristics, receive notifications. |

Full reference: [docs/mcp-tools.md](docs/mcp-tools.md). Nearly every tool also has a REST endpoint.

An agent is offered only the tools it can use: those for a debug probe or a power switch appear when a device has one. **Settings → AI tools** turns groups off, because every tool takes room in the agent's context. Flashing, erasing and Bluetooth are off for agents until you turn them on there.

### Debug probe (J-Link, or OpenOCD)

benchhub drives the SEGGER J-Link software you install: it keeps a J-Link GDB Server running for the probe and uses J-Link Commander to flash and erase. Nordic nRF chips are flashed with Nordic's [nrfutil](https://www.nordicsemi.com/Products/Development-tools/nRF-Util) when it is installed, which also works with older J-Links that cannot program the nRF54L themselves. One device covers a chip with several cores on one J-Link, such as the nRF5340's application and network cores: list the others under `cores`, and the probe tools take `core` (the cores take turns on the J-Link; see [docs/debugging.md](docs/debugging.md#chips-with-several-cores)). The firmware's RTT output becomes a console named `rtt` that you and the agent read like a serial port. The agent sends firmware with `probe_flash` (small files inline, larger ones uploaded over HTTP first). In the browser you flash by dropping the file on the terminal, and you can read memory there. Flashing, erasing, halting and register writes need control, as typing does.

Other probes go through [OpenOCD](https://openocd.org/), which you install as well: ST-Link, CMSIS-DAP / DAPLink, the JTAG built into ESP32-C3 and -S3 chips (with Espressif's OpenOCD), and whatever else OpenOCD has a script for. Choose **OpenOCD** in the device's **Debug probe** tab and name the adapter and the chip's script, for example `target/stm32f4x.cfg`. The tools, the buttons and RTT are the same. The driver is new: on real hardware it has run an RP2350 through a CMSIS-DAP probe, an STM32F401 through its on-board ST-Link and an ESP32-S3 through its own USB JTAG; other probes and chips have run against a simulated OpenOCD only. See [docs/openocd.md](docs/openocd.md).

### Automatic login on the console

Some boards ask for a user name and password on the serial console after every reboot. Tick **Log in on this console automatically** in the device's settings and say what the console shows and what to type (for example `login: $` → `root`, `Password: $` → the password, or only Enter). benchhub answers the moment the prompt appears, so an agent that reboots the board waits for its shell prompt instead of a login it knows nothing about. The password stays on the bench PC; agents and colleagues never see it.

### Your own debugger

For breakpoints and single steps, attach your own GDB or VS Code to the port on the **GDB :3331** button (`target remote localhost:3331`) without disconnecting the device. benchhub steps aside while you are attached and takes the probe back when you leave; agents get `debugger_attached` meanwhile. Attaching needs the whole board and takes it only when nobody else holds any part of it. To debug while someone holds a console, take the whole board in the page first: while the owner holds the whole board, the loopback port attaches as the owner. From another computer the debugger comes through benchhub's SSH server, so nothing unauthenticated listens on the network. See [docs/debugging.md](docs/debugging.md).

### Power control (USB relay)

A board that hangs, or whose network is gone, needs its plug pulled. Wire a cheap USB relay board (an LCUS-1 serial relay, or a USB HID relay) into the board's DC supply and tick **This board's power goes through a USB relay** in the device's settings. You get **Power cycle…**, **Off…** and **On** above the terminal; the agent gets `power_cycle`, which can also wait for "Hit any key to stop autoboot" and answer it inside the server, so it reaches the bootloader on its own. Switching needs the whole board: every console must be free or yours. What to buy and how to wire it: [docs/power.md](docs/power.md).

### Files for a bootloader without network

When a board's network is gone, its bootloader can still take a new image over the serial line. **Send file…** in the header (or dropping a file on the terminal) sends it with Kermit for U-Boot's `loadb` or YMODEM for `loady`; agents use `console_send_file`, scripts `benchhub send`. It is slow, about 5 KB/s at 57600 baud, and it only loads the file into the board's memory. Details: [docs/file-transfer.md](docs/file-transfer.md).

### Files on a Linux board

A board that runs Linux and has an SSH console takes files over that SSH connection, beside its shell: nothing is typed and nothing shows in its output. On an SSH console the header button is **Copy file…** (or drop the file on the terminal), and the terminal menu has **Download a file…**; agents use `console_put_file` and `console_get_file`, scripts `benchhub put` and `benchhub get`. A file is written next to its target and renamed over it once its size and md5 are checked, so a failed copy leaves the old file alone and a running program can be replaced. Details: [docs/file-transfer.md](docs/file-transfer.md#files-on-a-linux-board).

### ESP32 boards without a debug probe

Most ESP32 boards are programmed through their USB serial port. Give the board's serial console a flashing tool (**Flashing over this port** in the device's settings; you install [esptool](https://github.com/espressif/esptool)) and **Flash…** appears above the terminal. benchhub closes the console, runs esptool, opens the console again and resets the chip, so the boot log is there from its first line. A flash that has started runs to completion, even when someone takes control meanwhile. Agents use `serial_flash` once you allow it in **Settings → AI tools**, and `esptool` to run esptool and espefuse with arguments of their own (eFuses, encrypted writes); scripts use `benchhub flash`. Tried on an ESP32-S3-DevKitM-1 through both of its USB ports. Details: [docs/esp32.md](docs/esp32.md).

### Bluetooth LE

A device with a Bluetooth LE radio is usually checked with a phone. benchhub uses the bench PC's own Bluetooth adapter instead, as a tool of the whole bench: the agent scans, connects to any device in range by its address, reads and writes characteristics and receives notifications (the `ble_*` tools), and compares with what the firmware prints on the console. Nothing has to be set up per device.

Because that reaches every phone and lock in the room too, agents get the tools only after you tick **Bluetooth LE** under **Settings → AI tools**. The adapter is for this hub's owner and its own agents: nobody who comes from another hub uses it. A connection belongs to whoever opened it. The **Bluetooth** tab shows the open connections, who owns each, and every scan, write and disconnect. You can connect from there yourself, or end an agent's connection.

Supported on Windows 10 or later and Linux. Pairing is not supported. Scanning works on a real Windows bench; connecting, reading and writing have so far run against a simulated device only. Details: [docs/ble.md](docs/ble.md).

### Browser terminal and timeline

The web UI is embedded in the binary, so there is nothing to install. Tabs run along the top: **Console** (the terminals), **Devices** (a page for each device: its consoles, debug probe, power relay and which hubs it is shared with), **Add device** (a card for every serial port found on the PC, plus an SSH console or an empty device), **Connect**, **Settings** and, when benchhub can use Bluetooth on this PC, **Bluetooth**. An agent that signs in to the page with its token sees only **Console** and **Bluetooth**. Every page has its own address, so Back, Forward and bookmarks work. Changes are saved to `benchhub.yaml`. A USB-serial adapter that has a serial number is found by it, so the device keeps working when the adapter turns up as another `COM` port or `/dev/ttyUSB` number. On the **Console** tab the device list can be hidden or dragged wider, and the device's name above the terminal switches devices. Hovering over a device in the list shows a button at its right that copies its name, as agents use it (`hub/board` for a board of another hub). A board with notes, which its owner writes in the device's **General** tab and agents get when they take control, has a button above the terminal that shows them. The layout menu shows up to four of a device's consoles at once (one, two side by side or stacked, three or four): each pane has its own console picker, keys go to the pane you clicked, the line between panes can be dragged to give one more room (double-click it to make them equal), and the browser remembers the layout and the sizes for each device. An SSH console is as large as the pane it is shown in, so tmux, vi and top fill it, and the terminal has the symbols that shell prompts use (Powerline, Nerd Fonts). In the terminal, Ctrl+Shift+C copies and Ctrl+Shift+V pastes; like Windows Terminal, Ctrl+C copies while text is selected (and interrupts otherwise) and Ctrl+V pastes. Ctrl+Shift+F searches the output. The full-screen button at the right end above the terminal hides everything but the consoles; move the mouse to see the button that leaves it. Esc leaves it too, so to use Esc in the terminal, press F11 first and then the button. The terminal button next to the device settings opens a menu that saves the output as a text file, clears the screen, sets the font size, and turns on copying as soon as text is selected, a question before pasting several lines (a shell runs each one), and a slow paste into serial consoles for boot loaders such as U-Boot that lose characters at full speed; the browser keeps these settings. The page shows the consoles, who holds each of them, and a timeline of every write, break, exec and control change, with agent actions highlighted. The **Keys** menu sends what the browser or an extension would take (Esc with Vimium, Ctrl-C, Ctrl-W) and a serial break; Ctrl+Backspace also sends Ctrl-W, since the browser keeps Ctrl+W for closing the tab, and a hint appears whenever the terminal loses keyboard focus. The globe in the top bar switches the page between English and Chinese (Auto follows the browser), error messages from the server included; the sign-in and setup dialogs have the same choice.

### Your own terminal over SSH

To use PuTTY or `ssh`, turn on SSH in **Settings → Network** first (it is off until you do). Then `ssh -p 7322 <device>@<bench-pc>` attaches to a device's console, for example `router-01@bench-pc`; `<device>/<console>` picks a console other than the first. The owner logs in with the password, the owner's token, or a public key added under **Settings → Account**; an agent uses its token as the password. A browser's session is not an SSH password. An agent sees and types only where the device's **Sharing** tab allows, and the control rules are the browser's: typing takes only that console, and only when it is free. <kbd>Ctrl</kbd>+<kbd>]</kbd> opens a menu: `t` takes this console, `w` the whole board, `r` releases everything you hold, `b` sends a break, `c` connects, `d` disconnects, `q` quits. The exact command is on the **Connect** tab.

### From the command line

The same program is also a client for a running benchhub, for scripts and for people who live in a terminal:

```sh
export BENCHHUB_URL=http://<bench-pc>:7300   # default: http://localhost:7300
benchhub login                        # asks for the owner's password, once

benchhub list                         # devices, who holds each console (-match router, -hub lab-b, -local, -connected)
benchhub connect router-01            # open its ports
benchhub take router-01               # take the whole board
benchhub take router-01 shell         # take only the console "shell"
benchhub exec router-01 uname -a      # run a command, print its output
benchhub read router-01               # the newest console output
benchhub attach router-01             # the console in this terminal; Ctrl+] then t takes it, w the whole board, r releases, q quits
benchhub send -command loadb router-01 uImage.bin   # a file to the bootloader, over the console
benchhub put -mode 755 router-01 build/app /usr/bin/app   # a file to a Linux board, over its SSH console
benchhub get router-01 /var/log/messages            # and one back, into ./messages
benchhub power router-01 cycle        # pull the plug and put it back (with a USB relay)
benchhub ble scan                     # Bluetooth LE devices advertising near the bench
benchhub release router-01
```

`benchhub login [-url URL]` asks for the owner's password (it is not shown, and not kept) and saves the session it gets, for that address only (`localhost` and `127.0.0.1` are two addresses), in `credentials.json` in the `benchhub` folder of your user configuration directory (for example `~/.config/benchhub/` on Linux, `%AppData%\benchhub\` on Windows), readable by you only on Linux and macOS (on Windows the folder's permissions decide). `benchhub logout` ends the session and forgets it. A command takes its credential from `-token`, then `$BENCHHUB_TOKEN` (the owner's token or an agent's, for scripts and agents), then the saved sign-in, and a command that finds none answers "run benchhub login (or set BENCHHUB_TOKEN)". Sessions are kept across benchhub restarts and end after 7 days unused.

The rules are the server's: an agent may type only where the device lets it, and `exec` needs control of its console. Exit codes tell scripts why a command failed: `3` when it was refused (someone else holds the console, you may only watch, a busy console) and `124` when a command did not return in time, with what it printed so far on standard output. `-json` prints the server's reply, `-console NAME` picks another console than the first.

### A mesh of hubs

When boards hang off several PCs, each with its own benchhub, link the hubs. On one hub, open **Settings → Mesh → Add a hub** and pick the other hub under **Nearby hubs**, or paste its ID (shown in its own **Settings → Mesh**; `benchhub mesh` prints it). Before you add it, compare the full ID shown with the one in the other hub's **Settings → Mesh**: anyone on the network can announce a hub of any name. The other hub shows a request: compare the ID there too, click **Add**, and the link comes up within seconds. No secret is copied anywhere (the command line has `benchhub link add <ID>`). The boards a linked hub shares with yours then show in the page, in `benchhub list` and in `list_targets` as `hub/board`, for example `lab-b/imx`, and an agent connected to any one hub can use them, as can that hub's owner. Links chain: a board two hubs away works too.

The hub a board is plugged into still decides everything about it: who may see and do what, who holds control, and its session log. Linking shows no board to the other hub until its owner shares it. The device's **Sharing** tab lists the hubs reached now, and gives each a level (none, view, operate or manage) or leaves it at the level of **All other hubs** (none by default). The other hub's owner gets that level, and so do its agents, up to operate. A share is by the hub's ID: the name next to it is only a label, kept up to date when that hub is renamed, and a hub not reached now stays listed under the name it had when last seen. The owner's own rights, Settings included, never cross a link. Hubs are known by the ID of their key, links are encrypted and authenticated, and nobody can link to a hub without its owner adding them; keep links on a LAN or a VPN. Hubs on a local network announce themselves by UDP broadcast on port 7300 (**Show this hub to other hubs on the local network** in **Settings → Mesh** turns it off). Bluetooth, GDB, SSH logins and administration stay with each hub. Details: [docs/mesh.md](docs/mesh.md).

### Updating

As the owner, click your name at the top right (**Signed in as …**; hovering shows the version), which opens **Settings → About & updates**, and **Check for updates**. An agent signed in to the page gets a small popover with the version there. When GitHub has a newer release, **Update to …** downloads the package for this PC, checks it against the release's checksums, replaces the program and restarts benchhub. The devices that were connected are connected again, and the open page reloads by itself. benchhub also looks once a day and shows a dot next to the version when there is a new release; it never installs one on its own. Only the owner can update, and **Settings → General** turns the daily check off for a bench without internet access. An update is refused while a chip is being flashed, and a flash is refused while an update installs. No server of your own is needed: releases come from GitHub.

### Session log

Everything received, everything sent (with who sent it) and every control change goes to `logs/<target>/<date>.jsonl`. benchhub's own messages go to `logs/benchhub.log`, including why it stopped and the stack trace if it ever crashes.

## Security

A serial console is usually a root shell. benchhub protects it like one:

- **Everything needs a sign-in, from every machine, the bench PC included.** The page, REST, MCP, the command line and SSH all know who is asking, and a request without a credential is answered `401`. The bench PC's own browser has no special rights.
- **The owner's first password is set with a setup code**, not with a config file: see [Quick start](#quick-start). The code is needed only while the owner has no password: on a new install, or after converting a file that had no administrator with a password (below). It is compared in constant time, a wrong code counts as a failed login (below), and once the owner has a password, setting up again is refused. `benchhub password`, with benchhub stopped, does the same job from a shell.
- **Each hub has one owner and any number of named agents**, and nobody else signs in to it. Someone else who uses your boards does it from a hub of their own (see [A mesh of hubs](#a-mesh-of-hubs)).
  - The owner signs in at `http://<bench-pc>:7300/` with the password, or with the owner's token. A browser session lasts 7 days from its last use and survives restarts: `sessions.json` next to `benchhub.yaml` keeps only hashes of the session secrets, so a copy of the file signs nobody in. Changing the password ends every other browser session. **Settings → Account** holds the owner's name (the hub's name until you set one), the password, the token and the SSH public keys; with benchhub stopped, `benchhub password` and `benchhub token` set the password and make a new token. The owner may do everything on every board of this hub, and is the only one with Settings.
  - Agents are added under **Settings → AI tools**, or with `benchhub agent add NAME` while benchhub is stopped, each with a name and a token of its own. An agent uses its token for MCP, REST, the command line and SSH, so the bench can tell one agent from another, and so can the timeline and the session log. **New token** replaces a token that leaked: the old one stops working at once, and a terminal or SSH session opened with it ends. **Remove** ends the agent's connections the same way. **Rename** keeps the token and whatever control the agent holds.
- **Each board says what agents and other hubs may do on it** (the device's **Sharing** tab). **This hub's AI agents may** is `none`, `view` or `operate` (`operate` when nothing is set). Each hub the board is shared with has a level of its own, and **All other hubs** covers the rest (`none` when nothing is set): that hub's owner gets the level, and its agents get it too, up to `operate`. The owner of this hub always has `manage`. The levels:

  | Level | Who has it may |
  |---|---|
  | `none` | not see the board at all |
  | `view` | read its consoles, status and logs |
  | `operate` | also take control of what is free, type, and use its probe and power switch (which need the whole board) |
  | `manage` | also take control from whoever holds it |

  Someone who may not see a board is told it does not exist; someone who may see it but not do something gets `forbidden`. Bluetooth belongs to the PC, not to a board: the owner may use it, this hub's agents may when **Bluetooth LE** is ticked under **Settings → AI tools**, and nobody from another hub may.
- After a failed password login, the next attempt waits, from 250 ms, doubling up to 5 s. The wait is counted for the address the attempt came from, and for the owner's password from any address. Attempts sent at the same time take turns, so the password cannot be guessed quickly. When failures have pushed the next turn more than 30 s away, a login is refused at once with "too many failed logins" (HTTP 429), and benchhub logs a warning with the address, so you can see that someone is guessing.
- **The loopback GDB port is the one exception.** GDB cannot sign in, so the port a connected device with a probe opens on `127.0.0.1` (**GDB :3331**, see [docs/debugging.md](docs/debugging.md)) takes any program on the bench PC, from any account, as the person at the bench (`local`): it can attach a debugger to the probe when nobody holds any part of the board, and, while the owner holds the whole board, in the owner's name. It is refused while an agent, someone of another hub or someone holding only a console has any of the board. Other machines cannot reach it; they come through SSH, which signs in. Set **GDB port for people** to `-1` on a device to close it. On a shared server, run benchhub under an account of its own: files next to `benchhub.yaml` and in your user configuration directory are readable by anyone who can read your files. See [docs/linux-service.md](docs/linux-service.md).
- **Upgrading from a version with several users.** benchhub converts `benchhub.yaml` once, when it loads it, and logs a warning for each change: the first administrator who is a person becomes the owner, with the same password, token and SSH keys; agents keep their tokens; other people and all grants are dropped; a board's level for users of other hubs becomes its level for **All other hubs**. What this hub's agents may do on a board becomes the most any agent could do there before, at most operate: view on a board without an `access` block, none on one no agent could see. The `ble` tool group now lets every agent use the Bluetooth adapter, where each user had a setting of its own. When the file had no such administrator, the page shows the setup dialog; an administrator who had a token but no password keeps the token as the owner's, also after setup. Upgrade linked hubs together, then share the boards again on each device's **Sharing** tab. A file from before sign-in existed (`tokens:` or `ssh_authorized_keys:`) is refused with what to change: see [docs/linux-service.md](docs/linux-service.md).
- **An SSH console without a key file also offers the bench PC's own keys**, as `ssh` does: those of the SSH agent benchhub can reach and `~/.ssh/id_ed25519`, `id_ecdsa` and `id_rsa` of the user running it, never one that needs a passphrase. So the owner can open a console on any host that trusts those keys, and each board asked learns their public halves. Set a key file on a console to offer that key only.
- benchhub serves plain HTTP, so a password typed on the LAN can be read by someone watching it. For a bench you share, keep benchhub on `127.0.0.1` and use an SSH tunnel, or put a TLS reverse proxy in front: see [docs/linux-service.md](docs/linux-service.md).
- benchhub listens on your LAN (`0.0.0.0:7300`) so agents on other machines can reach it. Use `-listen 127.0.0.1:7300` to keep it on one machine for a run. **Settings → Network** changes where it listens (every network, this computer only, or one of its addresses; this computer's browser always keeps `127.0.0.1`), the web port, and turns the SSH server (port 7322) on or off; changes apply at once. SSH is off until you turn it on.
- **Never expose it to the internet.**
- A person who stops typing for 10 minutes gives back everything they hold on the board automatically, so an agent is not locked out forever, and an agent that goes quiet for 10 minutes gives it back too. Change both in **Settings → General**, from 1 minute to 1 hour, or never.

## Run as a service on Linux

benchhub can run on a Linux machine without a screen, start with it, and be administered from another PC's browser: set the owner's password with `benchhub password` (or with the setup code that benchhub prints), install a systemd user unit, and sign in at `http://<server>:7300/`. The unit file, serial port permissions, lingering and how to protect passwords on the LAN are in [docs/linux-service.md](docs/linux-service.md).

## Roadmap

- **Done**: serial and SSH consoles, serial ports found by USB serial number, automatic login on serial consoles, a command-line client, a tray icon on Windows, an SSH server for your own terminal, power control with USB relays, Kermit and YMODEM file transfer to bootloaders, copying files to and from Linux boards over SSH, GDB access for people, other probes through OpenOCD (new), flashing ESP32 boards over the serial port with esptool, Bluetooth LE through the PC's adapter, for any device in range (experimental), SEGGER J-Link (flash, erase, reset, halt, memory, registers, RTT console), control per console and handover, web terminal, MCP and REST, one owner and named agents per hub with per-board levels, a mesh of linked hubs whose boards are used as `hub/board`, a systemd service setup.
- **P3**: OpenOCD with more probes and chips on real hardware. esptool flashing on more boards. Bluetooth LE connections on real hardware.

## License

[MIT](LICENSE). The web UI bundles [xterm.js](https://github.com/xtermjs/xterm.js) and the symbols of [Nerd Fonts](https://github.com/ryanoasis/nerd-fonts) (both MIT); their licenses are in `internal/webui/static/vendor/`. The program includes third-party Go modules under MIT, BSD, ISC, Apache-2.0 and MPL-2.0 ([yamux](https://github.com/hashicorp/yamux), unmodified) licenses; [THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md) lists each, and the Go standard library, with its license text.
