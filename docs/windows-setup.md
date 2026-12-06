# Running benchhub on a Windows bench PC

The common setup: the board's USB-serial adapter is plugged into a Windows PC, and the AI agent runs on another machine on the same network.

## 1. Get the binary

Download `benchhub-vX.Y.Z-windows-amd64.zip` from [Releases](https://github.com/lyx10101010/embedded-benchhub/releases/latest) (`windows-arm64` for an ARM PC) and unpack it into a folder of its own, for example `C:\benchhub\`. benchhub keeps its configuration (`benchhub.yaml`) and session logs (`logs\`) next to `benchhub.exe`.

Or build it on any machine with Go 1.25 or newer, and copy the `.exe` into that folder:

```sh
make windows        # → dist/benchhub-windows-amd64.exe
```

## 2. Start it

Close any terminal program (PuTTY, SecureCRT, MobaXterm) that has the board's COM port open: a COM port can be opened by only one program.

Double-click `benchhub.exe`. The browser opens `http://localhost:7300/`, and benchhub puts an icon in the notification area (click the `^` next to the clock if it is not shown). Click the icon to open the web page again. Right-click it for the menu:

- **Show setup code** appears only while nobody can sign in to the page as an administrator, as on the first start. It opens the page with the one-time setup code already filled in. The code is also in `setup-code.txt` next to `benchhub.exe` (`logs\benchhub.log` only points to that file); it is new at every start and the file is deleted once the administrator exists.

- **Open log file** opens `logs\benchhub.log` with benchhub's messages. The black console window closes by itself once the icon is there, so nothing is left to close by accident.
- **Quit benchhub** closes every port and stops the program.

Started from a command prompt, benchhub leaves that window alone. `-no-tray` starts it without the icon and keeps the console window.

The page asks you to create the first administrator: the setup code is already in the form (it travels in the address after a `#`, which no server sees), so choose a name and a password. From then on every page, from this PC as from any other, asks for a name and a password; the page remembers a sign-in for 7 days of use, also across restarts. To use the command line on this PC, sign in once with `benchhub login`.

The first time, Windows Defender Firewall asks whether benchhub may communicate on networks. Allow **private networks** so agents on other machines can connect. This covers port 7300 for the web UI and MCP, and port 7322 for SSH once you turn it on. The same prompt covers UDP port 7300, which benchhub uses to find other hubs on the network ([mesh.md](mesh.md#mesh-always-on-and-discovery)). Never forward them to the internet.

## 3. Add the board

Open the **Add device** tab. It shows a card for every serial port on the PC, with its USB product name, for example `COM8 — CP2102 USB to UART Bridge Controller`; the **SSH console** and **Empty device** cards start a device without one. Click your port's card, set the baud rate and click **Add device**, then **Connect**.

benchhub never opens a port by itself, also not after a restart: every device starts disconnected. **Connect** in the header opens all of the device's ports (serial or SSH console, J-Link) and **Disconnect** closes them. Keep one device per board even when several boards share a COM port or a J-Link: connect the one in front of you. If another device has the port, benchhub names it and offers to disconnect it. While a J-Link device is disconnected, nRF Connect, J-Flash and other programs can use the probe. AI agents can connect and disconnect too, after taking control.

- The **Shell prompt** preset tells agents' `console_exec` when a command has finished. "Linux shell, U-Boot, Zephyr" covers OpenWrt, most U-Boot builds and Zephyr shells (`uart:~$ `). A device saved with an older version keeps its old pattern until you open it and click **Save**.
- **Find this adapter by its USB serial number** is ticked when the adapter has one (FTDI adapters do; CH340 adapters do not, and many CP2102 adapters all say `0001`). benchhub then looks the adapter up each time it connects, so the device still works when the adapter gets another COM number. When two ports have the same serial number, the COM number decides between them.
- **Automatic login**, a section at the bottom of a serial console's tab, is for a board that asks for a login on its serial console after every reboot. Open it, tick **Log in on this console automatically** and say what the console shows and what to type: by default `login: $` → `root` and `Password: $` → the password (tick **No password** if Enter is enough). If the board first prints "Please press Enter to activate this console", put that text in the last field. benchhub then types the answers as soon as the texts appear, so an AI agent that reboots the board gets its shell back by itself. It answers only prompts that appear while the device is connected; if the board already sits at its login prompt when you connect, press Enter once. After three failed logins within a minute it stops and says so in the activity panel.
- Data bits, parity, stop bits and the key sent for Enter are in the right-hand column of the console's tab.
- A device has a page of its own under **Devices** (the pencil above the terminal opens it) with five tabs: **General** (name and description), **Consoles**, **Debug probe**, **Power** and **Access**. **Save** and **Delete** stay at the bottom of every tab.
- **Consoles**: a device can have several, each with a tab of its own. **+ SSH** adds a shell over the network next to the serial console, **+ Serial** a second serial port. The first one (marked `1`) is what agents use unless they name another; **Make it the first console** changes that. Above the terminal there is a tab per console, or choose a layout to see up to four consoles side by side (each pane has its own console picker; keys go to the pane you clicked), and control is held per console. A console can be renamed; its history and its saved password stay with it.
- If you have two devices for one board (say `router-uart` and `router-ssh`), make them one: open the serial one's page under **Devices**, **Consoles** tab, click **+ SSH**, enter the address, user and password of the other, save, then delete the other device.
- An SSH console needs the board's address, the user, and a password or a private key file on the bench PC. Leave both empty for a board that lets the user in without a password; benchhub asks you to confirm. The board's host key is saved on the first connection; if the board is reinstalled, open the device's **Consoles** tab and click **Forget** next to the key.
- Change or delete a device later on its page under **Devices**; the pencil button in the header opens it.

### Boards with a J-Link

1. Install the latest [J-Link Software and Documentation Pack](https://www.segger.com/downloads/jlink/) from SEGGER. Older versions do not know newer chips; for the nRF54L10 and nRF54L05, Nordic suggests V8.58 or later. It may be installed on any local disk: benchhub looks in `Program Files\SEGGER`, `Program Files (x86)\SEGGER`, `SEGGER` and the top folder of C:, D:, E: and so on, and in the folder the installer registered, and uses the newest version it finds. Hover the J-Link label in the bar under the header to see which one. Elsewhere, set **J-Link software folder** under **Advanced** in the Debug probe tab; no environment variable is needed.
2. For Nordic nRF chips, also install [nRF Util](https://www.nordicsemi.com/Products/Development-tools/nRF-Util) (`nrfutil`, then `nrfutil install device`) and make sure `nrfutil` runs from a new command prompt. benchhub then flashes and erases nRF chips with it; it works with older J-Links (for example a J-Link V9) that time out programming the nRF54L with J-Link Commander. If `nrfutil` is not on `PATH`, set **nrfutil program** under **Advanced** in the Debug probe tab; **Flash and erase with** forces one tool.
3. Close J-Flash, Ozone, nRF Connect and other programs that use the J-Link: a probe serves one program at a time.
4. Add the device (or edit an existing one), open the **Debug probe** tab and tick **This board has a debug probe**; **SEGGER J-Link** is the kind chosen.
   - **Target chip** is the chip's J-Link name, for example `nRF54L10_M33`. Unsure of the exact name? Run `JLink.exe`, type `ExpDevList devices.txt`, then `q`, and search the file.
   - **Probe serial number** is printed on the probe; it is needed only when several J-Links are plugged in.
   - Choose **None** under **Connection** when the board has no serial console of its own.
5. The bar under the header shows the probe: **Running**, **Halted**, or **Not connected** with the reason. **Flash…** programs a `.hex`, `.elf` or `.bin` and restarts the board; dropping the file on the terminal does the same. **Erase…** clears the chip. **Memory…** shows a hex dump of any address without halting the CPU; users who may only view can use it too.
6. If the firmware uses SEGGER RTT, an `rtt` tab appears next to the serial console. If it stays silent, set the RTT control block address under **Advanced** in the Debug probe tab (the address of `_SEGGER_RTT` in the firmware's map file).
7. To debug with your own GDB or VS Code, attach to the port on the **GDB :3331** button in the same bar; see [debugging.md](debugging.md). benchhub and agents get the probe back when you disconnect.

### Boards with another debug probe (OpenOCD)

For an ST-Link, a CMSIS-DAP probe or an ESP32's built-in JTAG, install OpenOCD and choose **OpenOCD** in the device's **Debug probe** tab. What to install, the drivers Windows needs and the settings for each probe are in [openocd.md](openocd.md).

### Boards with a power relay

A USB relay in the board's supply line lets you and the agent restart a board that hangs. Open the **Power** tab of the device's settings, tick **This board's power goes through a USB relay** and choose the relay board: a serial relay such as the LCUS-1 has a COM port of its own (it shows as `USB-SERIAL CH340`), a USB HID relay needs no port. **Power cycle…**, **Off…** and **On** then appear above the terminal. What to buy and how to wire it: [power.md](power.md).

### Bluetooth LE

The PC's own Bluetooth adapter can stand in for the phone you would check a device with. Turn Bluetooth on in Windows and open the **Bluetooth** tab to scan and connect. To let agents use it, tick **Bluetooth LE** under **Settings → AI tools**: they can then reach any device in range. Other users, and each agent, also need the Bluetooth permission on the **Users** tab. Nothing has to be installed, and devices are not paired in Windows. See [ble.md](ble.md).

## 4. Connect the AI agent and colleagues

Open the **Connect** tab.

- Pick an agent on that page, or create one and tick the boards it may operate. Copy the `claude mcp add …` command and run it on the computer where Claude Code runs. Other MCP clients can use the JSON snippet. Each agent is a user with its own token, so two agents can share a bench without being mistaken for one another.
- For a colleague, add a user on the **Users** tab (name, password, and under **Boards** what they may do on each device: `view` to only watch, `operate` to type). They open the page address shown on the **Connect** tab and sign in.
- If a user's token leaks, make a new one on the user's page under **Users** or with **New token** on the **Connect** tab. The old one stops working at once.

- People who prefer PuTTY or `ssh`: SSH is off until you tick **Let people log in to consoles from their own terminal (SSH, PuTTY)** in **Settings → Network**. Then they use the command under **Your own terminal (SSH)**, for example `ssh -p 7322 alice+router-01@192.168.1.20`, with their own password or personal token. To log in with a key instead, paste their public keys (the content of `id_ed25519.pub`) into the user's **SSH keys** on the **Users** tab. <kbd>Ctrl</kbd>+<kbd>]</kbd> opens the menu (`t` takes this console, `w` the whole board, `r` releases everything, `b` break, `c` connect, `d` disconnect, `q` quit). Turning SSH off ends the open SSH sessions.
- **Settings → AI tools** decides which groups of tools agents are offered. Each tool takes room in an agent's context, so untick what your agents do not need; tools for hardware no device has (a debug probe, a power relay) are left out by themselves. The two flash groups (programming and erasing a chip, through a debug probe or over the serial port) start unticked: tick them when your agents should flash firmware. An agent that is already connected sees the change when it reconnects.
- **Settings → Network** also changes the web page port and the SSH port. A new port works at once and the old one closes: the page reloads on the new port, and agents and people have to be set up again with the new address.
- **Listen on** (same tab) decides where other computers reach benchhub: every network (`0.0.0.0`, the default), this computer only (`127.0.0.1`), or one of the PC's own addresses, such as its wired LAN and not its Wi-Fi or VPN. On one address benchhub also listens on `127.0.0.1`, so `http://localhost:7300/` keeps working on the bench PC. The SSH server moves along. Agents and people on an address that is no longer served have to be set up again.

If the PC has several network adapters, choose the address the other machines can reach.

## 5. Working together

- Control is held per console. Each console pane shows who holds it in its header: **Free**, **You**, a colleague, or **AI: name** for an agent. The control pill in the page header shows the console you last clicked.
- Typing in a console nobody holds takes it; the others stay as they were. **Hand to AI** releases everything you hold on the board so the agent can acquire it. **Take control** takes the console you clicked back at any time (if you manage it); any call the agent is waiting on there fails with `revoked`. The **▾** menu next to it has **Take the whole board** and **Release everything**.
- Power, the debug probe and flashing need the whole board. Their buttons work when every console is free or yours; while someone else holds one they are disabled, and the tooltip says who holds which.
- While someone else holds a console, your keys to it are not sent and a banner says who has it.
- If you stop typing for 10 minutes, everything you hold on the board is released automatically. Change it (1 minute to 1 hour) or turn it off in **Settings → General**.
- The activity panel on the right lists every action, with agent actions highlighted.

## Updating

As an administrator, click your name at the top right of the page (**Signed in as …**), which opens **Settings → About & updates**, then **Check for updates** and **Update to …**. benchhub downloads the new release from GitHub, checks it, replaces `benchhub.exe` (the old one stays as `benchhub.exe.old` until the next start), and restarts without a console window, behind the same tray icon. Devices that were connected are connected again and the page reloads. The download comes from github.com: a bench PC behind a proxy needs `HTTPS_PROXY` set for benchhub. To update by hand, quit benchhub from the tray icon, unpack the new package over the old one and start it again.

## Running without a window

benchhub opens its page in the browser when it starts, unless a tab from before is still open: that tab finds the new benchhub within a few seconds. Every answer from benchhub names its version, so an open page, also one on another computer, loads itself again after an update; while a dialog is open or a page has unsaved changes it waits until you are done. (A tab the browser has put to sleep to save memory does not answer, so a second one opens.) `benchhub.exe -no-browser` never opens the browser. Other options:

- `-listen 127.0.0.1:7300` keeps benchhub on this PC only, for this run (it is not saved);
- `-config D:\bench\benchhub.yaml` uses another configuration file.

## Troubleshooting

| Symptom | Cause |
|---|---|
| "Port closed" in the header, `Access is denied` in the log file | Another program has the COM port open. |
| The COM number changed after replugging | Windows names an adapter without a unique USB serial number (every CH340, many CP210x) after the USB socket it is in: in another socket it gets another COM number. Plug it back into the same socket, or edit the device and choose the port again; keep **Find this adapter by its USB serial number** ticked if it is offered. The console's error, and a relay's, says where the same kind of adapter is now ("The same kind of adapter (…, 10C4:EA60) is at COM19 now"). To pin a number, set it in Device Manager: the port's **Properties → Port Settings → Advanced → COM Port Number**. |
| The window with benchhub's messages is gone | It closes on purpose once the icon is in the notification area. Right-click the icon and choose **Open log file**, or open `logs\benchhub.log`. |
| Garbage characters | Wrong baud rate. |
| The activity panel says "automatic login stopped" | The board kept asking: the user name or password in the device's settings is wrong, or the prompt texts match something else. Fix them and save; the login is tried again. |
| Keys stop reaching the board after pressing Esc (for example vi will not quit); a "Keys are not going to the terminal" hint appears | A browser extension with Vim-style keys (Vimium, Vimium C, Surfingkeys, …) takes Esc and moves focus out of the terminal. Exclude the benchhub address in the extension, or use **Keys → Esc** in the header. |
| <kbd>Ctrl</kbd>+<kbd>W</kbd> closes the browser tab instead of deleting a word in the shell | Browsers keep that shortcut and never pass it to a page. Press <kbd>Ctrl</kbd>+<kbd>Backspace</kbd> in the terminal, or use **Keys → Ctrl-W**; both send Ctrl-W. While you type in the terminal with <kbd>Ctrl</kbd> held, the browser asks before it closes the tab. |
| The agent cannot connect | Check the firewall prompt was allowed for the network the agent is on, that the address on the **Connect** tab is reachable from the agent's machine, and that the agent uses its user's current token, and that the user may see the board (a board hidden from it is reported as not found). |
| benchhub stopped by itself (the icon is gone) | Open `logs\benchhub.log` next to `benchhub.yaml`. Its last lines say why benchhub stopped: `stopping reason=…` (Ctrl+C, the window closed, Windows signing out), `benchhub stopped error=…`, or the stack trace of a crash, which the window cannot show. Please attach the file to a bug report. |
| `cannot listen on 0.0.0.0:7300` | benchhub is already running, or another program uses port 7300. Start with `-listen 0.0.0.0:7400`, then set that port in **Settings → Network** to keep it. |
| **Settings** or **Connect** says "The SSH server is not running: cannot listen on …" | Another program uses that port. Choose another SSH port in **Settings → Network**. The tab shows a red dot while the SSH server is not running. |
| J-Link **Not connected**: "SEGGER J-Link software not found in …" | Install it, or set **J-Link software folder** under **Advanced** in the Debug probe tab (the `JLink_V…` folder, or the `SEGGER` folder above it). |
| J-Link **Not connected**: "J-Link V… does not know the device" | That J-Link is older than the chip, or the chip name is wrong. Install the latest J-Link software; benchhub switches to the newest installed version on its own. |
| J-Link **Not connected**: "Could not connect to target" | The board is off, the SWD cable is loose, or the chip name is wrong. For nRF chips with access port protection, recover them once with `nrfutil device recover` (this erases them). |
| Flashing fails: "Timeout while programming sector … RAMCode did not respond in time" | The J-Link's firmware is too old to program this chip (seen with a J-Link V9 and the nRF54L10). For nRF chips install nrfutil (step 2), otherwise use a newer J-Link. |
| Flashing an nRF chip reports "worked on the second attempt only" | nrfutil could not identify the chip at first (`Unknown device family`), and benchhub ran it again. Once in a while is harmless; if it happens often, check the SWD cable and the board's supply. `probe_log` has both runs. |
| Memory reads fail with `gdb server error E01` | Ask the agent for `probe_log`: the J-Link GDB Server says why. |
| J-Link **Not connected** right after another tool was used | That tool still holds the probe; close it. benchhub reconnects within a few seconds. |
