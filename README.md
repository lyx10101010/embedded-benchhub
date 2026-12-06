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
- control is held per console, so the agent can work in the board's Linux shell while you watch U-Boot on the serial console. Only power, flashing and the probe need the whole board. You can take a console back at any time, and the agent's pending call stops at once.

If the agent already runs on the machine with the serial port and you never need to watch, you don't need benchhub: use a local serial MCP server.

## Quick start

1. Download the package for the PC your board's serial adapter is plugged into from [Releases](https://github.com/lyx10101010/embedded-benchhub/releases/latest): Windows, Linux or macOS, x86-64 or ARM64. Unpack it into a folder of its own: benchhub keeps its settings and logs next to the program. To build it yourself (Go 1.25 or newer):

   ```sh
   git clone https://github.com/lyx10101010/embedded-benchhub.git
   cd embedded-benchhub
   make windows      # dist/benchhub-windows-amd64.exe   (or: make build, make linux)
   ```

2. Run it. Double-click `benchhub.exe` on Windows, or run `benchhub` on Linux or macOS. On first start it writes `benchhub.yaml` next to the program and opens your browser, which asks you to create the first administrator (step 3). Later starts open the page only when it is not open already: a tab left open carries on, and reloads itself after an update. On Windows, allow the firewall prompt for private networks. benchhub then sits behind an icon in the notification area, where **Quit benchhub** stops it.
3. In the browser, create the first administrator: choose a name and a password. The page opens with the one-time **setup code** already filled in. Then open the **Add device** tab, click the card of your serial port, set the baud rate, click **Add device**, then **Connect**. The console appears.

   A device can have several consoles. Open its page under **Devices** (the pencil above the terminal), go to the **Consoles** tab and click **+ SSH** to add a shell over the network next to the serial console (address, user, and a password or key file, or neither for a board without a password), or **+ Serial** for a second serial port. Control is held per console; the page shows a tab per console, or up to four side by side. For a board with a SEGGER J-Link, open the **Debug probe** tab, tick **This board has a debug probe** and enter the chip, for example `nRF54L10_M33` (install the [J-Link software](https://www.segger.com/downloads/jlink/) first).

   benchhub never opens a port on its own. Devices start disconnected, and **Connect** and **Disconnect** open and close all of a device's ports (serial or SSH consoles, the probe). So you can keep several device profiles that share one COM port or J-Link and connect the one you need; benchhub offers to switch when the port is taken.
4. Open the **Connect** tab, pick an agent (or create one and tick the boards it may operate), copy the `claude mcp add …` command and run it where your agent runs. For a colleague, add a user on the **Users** tab: they open `http://<bench-pc>:7300/` and sign in with their name and password.

Everything in benchhub needs a sign-in, the page on the bench PC included. There is no YAML to edit and no token to paste, but you do sign in. While no administrator can sign in to the page, benchhub makes a new setup code at every start. It is printed in the terminal ("Setup: open … and enter the setup code ABCD-EFGH-JKMN …"; `logs/benchhub.log` only points to the file), written to `setup-code.txt` next to `benchhub.yaml` (readable by you only on Linux and macOS; on Windows the folder's permissions decide; deleted when setup is done), put after the `#` of the address the launcher opens (a fragment never reaches a server or a log) and, on Windows, behind **Show setup code** in the tray menu. To create the administrator from another PC instead, open `http://<bench-pc>:7300/` there and type the code in. To run benchhub on a Linux machine without a browser, see [Run as a service on Linux](#run-as-a-service-on-linux).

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
- **Human-first control, per console.** Each console of a board is free, held by a human, or held by an agent. Agents must acquire what they use, and get it only when it is free, so one can work in the shell while a person types on the serial console. Power, the probe, flashing over serial, connecting and disconnecting need the whole board: every console and the board's own operations. Whoever has `manage` on a console, such as an administrator, can take it at any time.
- **Target → resources → drivers.** A board owns resources: consoles (a serial port, a shell over SSH, or the firmware's RTT channel), a debug probe (SEGGER J-Link, or another probe through OpenOCD) and a power switch (a USB relay). The bench PC's Bluetooth adapter belongs to the bench, not to a board: whoever opens a connection owns it.

More in [docs/design.md](docs/design.md).

## What it does

### Control handover

| You do | What happens |
|---|---|
| Type in a console nobody holds | You get control of that console, like a normal terminal. The board's other consoles stay as they were. |
| Click **Hand to AI** | You release everything you hold on the board, so the agent can acquire it. |
| Type in a console the agent holds | Nothing is sent. A banner offers **Take control**. |
| Click **Take control** (in the banner, or in the header for the pane you clicked) | You get that console, if you have `manage` on it (administrators do). The agent's pending `exec` or `expect_send` on it fails with `revoked`; the agent keeps its other consoles. With `operate` you wait until it is released. |
| Open the header's **▾** menu and click **Take the whole board** | You get every console and the board's own operations, if you have `manage` on all of them. |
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
| `console_send_file` | Send a file to a bootloader over the serial line: Kermit (U-Boot `loadb`) or YMODEM (`loady`). |
| `acquire_control`, `release_control`, `list_targets`, `status`, `get_log` | Control and inspection. `acquire_control` with `consoles: ["shell"]` takes only that console; without `consoles` it takes the whole board, which `connect`, `disconnect`, power, probe and `serial_flash` need. `list_targets` shows who holds each console. |
| `connect`, `disconnect` | Open or close a board's ports (it starts disconnected); `take_over` switches a shared port from another board. |
| `probe_flash`, `probe_erase` | Program a `.hex`, `.elf`, `.bin` or `.srec`, then reset and run it; erase the chip. Off until you turn them on in **Settings → AI tools**. |
| `serial_flash` | Program a chip over its serial console with esptool (ESP32), then reset it. Off until you turn it on in **Settings → AI tools**. |
| `probe_reset`, `probe_halt`, `probe_go`, `probe_status` | Run control. |
| `probe_read_memory`, `probe_write_memory`, `probe_registers`, `probe_write_register` | Look inside the chip. Memory reads do not halt the CPU. |
| `probe_monitor`, `probe_log` | Run a J-Link GDB Server monitor command or an OpenOCD command; read the output of the probe software and the flasher when something fails. |
| `power_cycle`, `power_off`, `power_on`, `power_status` | Switch the board's power through a USB relay. `power_cycle` can also catch the bootloader's autoboot line. |
| `ble_scan`, `ble_connect`, `ble_disconnect`, `ble_connections`, `ble_read`, `ble_write`, `ble_subscribe`, `ble_notifications` | Use the bench PC's Bluetooth adapter as a phone would, with any device in range: see whether it advertises, connect, read and write characteristics, receive notifications. |

Full reference: [docs/mcp-tools.md](docs/mcp-tools.md). Every tool also has a REST endpoint.

An agent is offered only the tools it can use: those for a debug probe or a power switch appear when a device has one. **Settings → AI tools** turns groups off, because every tool takes room in the agent's context. Flashing, erasing and Bluetooth are off for agents until you turn them on there.

### Debug probe (J-Link, or OpenOCD)

benchhub drives the SEGGER J-Link software you install: it keeps a J-Link GDB Server running for the probe and uses J-Link Commander to flash and erase. Nordic nRF chips are flashed with Nordic's [nrfutil](https://www.nordicsemi.com/Products/Development-tools/nRF-Util) when it is installed, which also works with older J-Links that cannot program the nRF54L themselves. The firmware's RTT output becomes a console named `rtt` that you and the agent read like a serial port. The agent sends firmware with `probe_flash` (small files inline, larger ones uploaded over HTTP first). In the browser you flash by dropping the file on the terminal, and you can read memory there. Flashing, erasing, halting and register writes need control, as typing does.

Other probes go through [OpenOCD](https://openocd.org/), which you install as well: ST-Link, CMSIS-DAP / DAPLink, the JTAG built into ESP32-C3 and -S3 chips (with Espressif's OpenOCD), and whatever else OpenOCD has a script for. Choose **OpenOCD** in the device's **Debug probe** tab and name the adapter and the chip's script, for example `target/stm32f4x.cfg`. The tools, the buttons and RTT are the same. The driver is new: on real hardware it has run an RP2350 through a CMSIS-DAP probe, an STM32F401 through its on-board ST-Link and an ESP32-S3 through its own USB JTAG; other probes and chips have run against a simulated OpenOCD only. See [docs/openocd.md](docs/openocd.md).

### Automatic login on the console

Some boards ask for a user name and password on the serial console after every reboot. Tick **Log in on this console automatically** in the device's settings and say what the console shows and what to type (for example `login: $` → `root`, `Password: $` → the password, or only Enter). benchhub answers the moment the prompt appears, so an agent that reboots the board waits for its shell prompt instead of a login it knows nothing about. The password stays on the bench PC; agents and colleagues never see it.

### Your own debugger

For breakpoints and single steps, attach your own GDB or VS Code to the port on the **GDB :3331** button (`target remote localhost:3331`) without disconnecting the device. benchhub steps aside while you are attached and takes the probe back when you leave; agents get `debugger_attached` meanwhile. Attaching needs the whole board and takes it only when nobody else holds any part of it. To debug while someone holds a console, take the whole board in the page first: when a person of this hub holds the whole board, the loopback port attaches as that person. From another computer the debugger comes through benchhub's SSH server, so nothing unauthenticated listens on the network. See [docs/debugging.md](docs/debugging.md).

### Power control (USB relay)

A board that hangs, or whose network is gone, needs its plug pulled. Wire a cheap USB relay board (an LCUS-1 serial relay, or a USB HID relay) into the board's DC supply and tick **This board's power goes through a USB relay** in the device's settings. You get **Power cycle…**, **Off…** and **On** above the terminal; the agent gets `power_cycle`, which can also wait for "Hit any key to stop autoboot" and answer it inside the server, so it reaches the bootloader on its own. Switching needs the whole board: every console must be free or yours. What to buy and how to wire it: [docs/power.md](docs/power.md).

### Files for a bootloader without network

When a board's network is gone, its bootloader can still take a new image over the serial line. **Send file…** in the header (or dropping a file on the terminal) sends it with Kermit for U-Boot's `loadb` or YMODEM for `loady`; agents use `console_send_file`, scripts `benchhub send`. It is slow, about 5 KB/s at 57600 baud, and it only loads the file into the board's memory. Details: [docs/file-transfer.md](docs/file-transfer.md).

### ESP32 boards without a debug probe

Most ESP32 boards are programmed through their USB serial port. Give the board's serial console a flashing tool (**Flashing over this port** in the device's settings; you install [esptool](https://github.com/espressif/esptool)) and **Flash…** appears above the terminal. benchhub closes the console, runs esptool, opens the console again and resets the chip, so the boot log is there from its first line. A flash that has started runs to completion, even when someone takes control meanwhile. Agents use `serial_flash` once you allow it in **Settings → AI tools**, scripts `benchhub flash`. Tried on an ESP32-S3-DevKitM-1 through both of its USB ports. Details: [docs/esp32.md](docs/esp32.md).

### Bluetooth LE

A device with a Bluetooth LE radio is usually checked with a phone. benchhub uses the bench PC's own Bluetooth adapter instead, as a tool of the whole bench: the agent scans, connects to any device in range by its address, reads and writes characteristics and receives notifications (the `ble_*` tools), and compares with what the firmware prints on the console. Nothing has to be set up per device.

Because that reaches every phone and lock in the room too, agents get the tools only after you tick **Bluetooth LE** under **Settings → AI tools**. Each user also needs the Bluetooth permission (**May use this bench's Bluetooth adapter** on the **Users** tab; off by default, and administrators always have it). A connection belongs to whoever opened it. The **Bluetooth** tab shows the open connections, who owns each, and every scan, write and disconnect. You can connect from there yourself, or end an agent's connection.

Supported on Windows 10 or later and Linux. Pairing is not supported. Scanning works on a real Windows bench; connecting, reading and writing have so far run against a simulated device only. Details: [docs/ble.md](docs/ble.md).

### Browser terminal and timeline

The web UI is embedded in the binary, so there is nothing to install. Tabs run along the top: **Console** (the terminals), **Devices** (a page for each device: its consoles, debug probe, power relay and who may use it), **Add device** (a card for every serial port found on the PC, plus an SSH console or an empty device), **Users**, **Connect**, **Settings** and, when the PC has a Bluetooth adapter you may use, **Bluetooth**. People who are not administrators see only **Console** (and **Bluetooth** when allowed). Every page has its own address, so Back, Forward and bookmarks work. Changes are saved to `benchhub.yaml`. A USB-serial adapter that has a serial number is found by it, so the device keeps working when the adapter turns up as another `COM` port or `/dev/ttyUSB` number. On the **Console** tab the device list can be hidden or dragged wider, and the device's name above the terminal switches devices. The layout menu shows up to four of a device's consoles at once (one, two side by side or stacked, three or four): each pane has its own console picker, keys go to the pane you clicked, and the browser remembers the layout for each device. The page shows the consoles, who holds each of them, and a timeline of every write, break, exec and control change, with agent actions highlighted. The **Keys** menu sends what the browser or an extension would take (Esc with Vimium, Ctrl-C, Ctrl-W) and a serial break; Ctrl+Backspace also sends Ctrl-W, since the browser keeps Ctrl+W for closing the tab, and a hint appears whenever the terminal loses keyboard focus. The globe in the top bar switches the page between English and Chinese (Auto follows the browser), error messages from the server included; the sign-in and setup dialogs have the same choice.

### Your own terminal over SSH

To use PuTTY or `ssh`, turn on SSH in **Settings → Network** first (it is off until you do). Then `ssh -p 7322 <user>+<device>@<bench-pc>` attaches to a device's console, for example `alice+router-01`. The password is the user's own password or personal token; public keys listed under the user on the **Users** tab log in without one. A bare `<device>@<bench-pc>` works when the password is a personal token, which names its owner. A browser's session is not an SSH password. A user sees and types only where the device's access allows, and the control rules are the browser's: typing takes only that console, and only when it is free. <kbd>Ctrl</kbd>+<kbd>]</kbd> opens a menu: `t` takes this console, `w` the whole board, `r` releases everything you hold (hand to AI), `b` sends a break, `c` connects, `d` disconnects, `q` quits. The exact command is on the **Connect** tab.

### From the command line

The same program is also a client for a running benchhub, for scripts and for people who live in a terminal:

```sh
export BENCHHUB_URL=http://<bench-pc>:7300   # default: http://localhost:7300
benchhub login                        # asks for your name and password, once

benchhub list                         # devices, who holds each console
benchhub connect router-01            # open its ports
benchhub take router-01               # take the whole board
benchhub take router-01 shell         # take only the console "shell"
benchhub exec router-01 uname -a      # run a command, print its output
benchhub read router-01               # the newest console output
benchhub attach router-01             # the console in this terminal; Ctrl+] then t takes it, w the whole board, r releases, q quits
benchhub send -command loadb router-01 uImage.bin   # a file to the bootloader, over the console
benchhub power router-01 cycle        # pull the plug and put it back (with a USB relay)
benchhub ble scan                     # Bluetooth LE devices advertising near the bench
benchhub release router-01
```

`benchhub login [-url URL] [-name NAME]` asks for your name and password (the password is not shown, and not kept) and saves the session it gets, for that address only (`localhost` and `127.0.0.1` are two addresses), in `credentials.json` in the `benchhub` folder of your user configuration directory (for example `~/.config/benchhub/` on Linux, `%AppData%\benchhub\` on Windows), readable by you only on Linux and macOS (on Windows the folder's permissions decide). `benchhub logout` ends the session and forgets it. A command takes its credential from `-token`, then `$BENCHHUB_TOKEN` (a personal token, for scripts and agents), then the saved sign-in, and a command that finds none answers "run benchhub login (or set BENCHHUB_TOKEN)". Sessions are kept across benchhub restarts and end after 7 days unused.

The rules are the server's: you may type only where your access allows it, and `exec` needs control of its console. Exit codes tell scripts why a command failed: `3` when it was refused (someone else holds the console, you may only watch, a busy console) and `124` when a command did not return in time, with what it printed so far on standard output. `-json` prints the server's reply, `-console NAME` picks another console than the first.

### A mesh of hubs

When boards hang off several PCs, each with its own benchhub, link the hubs. On one hub, open **Settings → Mesh → Add a hub** and pick the other hub under **Nearby hubs**, or paste its ID (shown in its own **Settings → Mesh**; `benchhub mesh` prints it). Before you add it, compare the full ID shown with the one in the other hub's **Settings → Mesh**: anyone on the network can announce a hub of any name. The other hub shows a request: compare the ID there too, click **Add**, and the link comes up within seconds. No secret is copied anywhere (the command line has `benchhub link add <ID>`). The boards of every linked hub then show in the page, in `benchhub list` and in `list_targets` as `hub/board`, for example `lab-b/imx`, and an agent connected to any one hub can use them, as can the people signed in to it. Links chain: a board two hubs away works too.

The hub a board is plugged into still decides everything about it: who may see and do what, who holds control, and its session log. Linking shows nobody's boards until their owner opens them. The device's **Access** tab sets the level of **Users of other hubs** (none by default), and a grant names the hub of its user: `yancy` is this hub's yancy, `yancy@lab-b` is lab-b's, `yancy@*` is a yancy of any linked hub, and the same name on two hubs is two users. Each hub signs the list of its users and their renames. From those lists the Access tab suggests the users of every hub reached, and grants follow when a user or a hub is renamed, but only on that hub's own signed word. Hubs of older versions sign no list: type their users by hand. Administrator rights never cross a link, and each link can limit the users the other hub may speak for (everyone by default). Hubs are known by the ID of their key, links are encrypted and authenticated, and nobody can link to a hub without its administrator adding them; keep links on a LAN or a VPN. Hubs on a local network announce themselves by UDP broadcast on port 7300 (**Show this hub to other hubs on the local network** in **Settings → Mesh** turns it off). Bluetooth, GDB, SSH logins and administration stay with each hub. Details: [docs/mesh.md](docs/mesh.md).

### Updating

As an administrator, click your name at the top right (**Signed in as alice**; hovering shows the version), which opens **Settings → About & updates**, and **Check for updates**. Anyone else gets a small popover with the version there. When GitHub has a newer release, **Update to …** downloads the package for this PC, checks it against the release's checksums, replaces the program and restarts benchhub. The devices that were connected are connected again, and the open page reloads by itself. benchhub also looks once a day and shows a dot next to the version when there is a new release; it never installs one on its own. Only an administrator can update, and **Settings → General** turns the daily check off for a bench without internet access. An update is refused while a chip is being flashed, and a flash is refused while an update installs. No server of your own is needed: releases come from GitHub.

### Session log

Everything received, everything sent (with who sent it) and every control change goes to `logs/<target>/<date>.jsonl`. benchhub's own messages go to `logs/benchhub.log`, including why it stopped and the stack trace if it ever crashes.

## Security

A serial console is usually a root shell. benchhub protects it like one:

- **Everything needs a sign-in, from every machine, the bench PC included.** The page, REST, MCP, the command line and SSH all know who is asking, and a request without a credential is answered `401`. The bench PC's own browser has no special rights.
- **The first administrator is made with a setup code**, not with a config file: see [Quick start](#quick-start). The code is needed only while nobody can sign in as an administrator (a person marked **Administrator** with a password): on a new install, or on an existing one that has no such user. It is compared in constant time, a wrong code counts as a failed login (below), and once an administrator exists, setting up again is refused. `benchhub user add NAME -admin` with benchhub stopped does the same job from a shell.
- **Everyone is a user** (the **Users** tab, or `benchhub user add`): a person or an AI agent, each with a name and a personal token.
  - People sign in at `http://<bench-pc>:7300/` with their name and password, or with their token. A browser session lasts 7 days from its last use and survives restarts: `sessions.json` next to `benchhub.yaml` keeps only hashes of the session secrets, so a copy of the file signs nobody in. Removing a user, or changing their password, ends their sessions. **Rename** on a user's page moves their grants and browser sessions to the new name and releases what they hold. People can also use SSH, with their password, token or public key. A user marked **Administrator** has Settings from any machine and may do everything on every board; an agent is never an administrator.
  - Agents use their own token for MCP, REST and the command line, so the bench can tell one agent from another, and so can the timeline and the session log. A token that leaks is replaced with one click on the **Users** tab: the old one stops working at once, and a terminal or SSH session opened with it ends.
- **Each board says who may do what on it** (the device's **Access** tab, or a user's **Boards** on the **Users** tab). A user has one level per board:

  | Level | The user may |
  |---|---|
  | `none` | not see the board at all |
  | `view` | read its consoles, status and logs |
  | `operate` | also take control of what is free, type, and use its probe and power switch (which need the whole board) |
  | `manage` | also take control from whoever holds it |

  A board with no access settings can be viewed by every signed-in user, and operated by administrators. A grant can name some consoles only: that user may type there but not power, flash, reset, connect or disconnect the board, or take the whole board. Reading follows the same rule: a user sees the output and the session log of the consoles they may view, and the probe, power switch and the board's own events only with `view` on the whole board. Agents never get more than `operate`. A user who may not see a board is told it does not exist; one who may see it but not do something gets `forbidden`. Bluetooth belongs to the PC, not to a board: each user has a Bluetooth permission (off by default; administrators always have it).
- After a failed password login, the next attempt from the same address, and the next attempt for the same user name from any address, waits: from 250 ms, doubling up to 5 s. Attempts sent at the same time take turns, and signing in to your own account does not reset the delay for another, so passwords cannot be guessed quickly. When failures have pushed the next turn more than 30 s away, a login is refused at once with "too many failed logins" (HTTP 429), and benchhub logs a warning with the user name and the address, so you can see that someone is guessing.
- **The loopback GDB port is the one exception.** GDB cannot sign in, so the port a connected device with a probe opens on `127.0.0.1` (**GDB :3331**, see [docs/debugging.md](docs/debugging.md)) takes any program on the bench PC, from any account, as the person at the bench (`local`): it can attach a debugger to the probe when nobody holds any part of the board, and, while a person of this hub holds the whole board, in that person's name. It is refused while an agent, a user of another hub or someone holding only a console has any of the board. Other machines cannot reach it; they come through SSH, which signs in. Set **GDB port for people** to `-1` on a device to close it. On a shared server, run benchhub under an account of its own: files next to `benchhub.yaml` and in your user configuration directory are readable by anyone who can read your files. See [docs/linux-service.md](docs/linux-service.md).
- **Upgrading from a version that had no sign-in.** If the only administrator was the bench PC's browser, the page shows the setup dialog after the update: use the code printed at start. Users, tokens and boards are kept. A mesh link whose `users` list has a `local@<hub>` entry must be edited before benchhub starts: it refuses to load with "local@<hub> is gone: users sign in by name now", because that entry stood for the other hub's bench browser, which no longer exists. List the people by name.
- benchhub serves plain HTTP, so a password typed on the LAN can be read by someone watching it. For a bench you share, keep benchhub on `127.0.0.1` and use an SSH tunnel, or put a TLS reverse proxy in front: see [docs/linux-service.md](docs/linux-service.md).
- benchhub listens on your LAN (`0.0.0.0:7300`) so agents on other machines can reach it. Use `-listen 127.0.0.1:7300` to keep it on one machine for a run. **Settings → Network** changes where it listens (every network, this computer only, or one of its addresses; this computer's browser always keeps `127.0.0.1`), the web port, and turns the SSH server (port 7322) on or off; changes apply at once. SSH is off until you turn it on.
- **Never expose it to the internet.**
- A person who stops typing for 10 minutes gives back everything they hold on the board automatically, so an agent is not locked out forever, and an agent that goes quiet for 10 minutes gives it back too. Change both in **Settings → General**, from 1 minute to 1 hour, or never.

## Run as a service on Linux

benchhub can run on a Linux machine without a screen, start with it, and be administered from another PC's browser: create the first administrator with `benchhub user add NAME -admin` (or with the setup code that benchhub prints), install a systemd user unit, and sign in at `http://<server>:7300/`. The unit file, serial port permissions, lingering and how to protect passwords on the LAN are in [docs/linux-service.md](docs/linux-service.md).

## Roadmap

- **Done**: serial and SSH consoles, serial ports found by USB serial number, automatic login on serial consoles, a command-line client, a tray icon on Windows, an SSH server for your own terminal, power control with USB relays, Kermit and YMODEM file transfer to bootloaders, GDB access for people, other probes through OpenOCD (new), flashing ESP32 boards over the serial port with esptool, Bluetooth LE through the PC's adapter, for any device in range (experimental), SEGGER J-Link (flash, erase, reset, halt, memory, registers, RTT console), control per console and handover, web terminal, MCP and REST, named users with per-board access levels, a mesh of linked hubs whose boards are used as `hub/board`, a systemd service setup.
- **P3**: OpenOCD with more probes and chips on real hardware. esptool flashing on more boards. Bluetooth LE connections on real hardware.

## License

[MIT](LICENSE). The web UI bundles [xterm.js](https://github.com/xtermjs/xterm.js) (MIT); its license is in `internal/webui/static/vendor/`. The program includes third-party Go modules under MIT, BSD, ISC, Apache-2.0 and MPL-2.0 ([yamux](https://github.com/hashicorp/yamux), unmodified) licenses; [THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md) lists each, and the Go standard library, with its license text.
