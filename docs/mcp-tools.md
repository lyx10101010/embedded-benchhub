# MCP tools

[简体中文](zh-CN/mcp-tools.md)

benchhub serves MCP over streamable HTTP at `/mcp`. An agent signs in with `Authorization: Bearer <token>`, the token of one of the hub's agents. Add an agent under **Settings → AI tools**, which shows its token and the command to paste once, or with `benchhub agent add NAME` while benchhub is stopped. Give each agent its own entry, so the bench, the timeline and the session log can tell agents apart.

```sh
claude mcp add --transport http benchhub http://<bench-pc>:7300/mcp \
  --header "Authorization: Bearer <agent token>"
```

**New token** next to the agent under **Settings → AI tools** (or `benchhub agent token NAME`) replaces the token: the old one stops working at once, and so does every connection opened with it. **Remove** does the same and deletes the agent.

The server keeps no session between requests. It speaks MCP `2026-07-28`, where a client sends no handshake (`server/discover`, then `tools/list` and `tools/call`, each carrying the version), and every older version back to `2024-11-05`, where a client starts with `initialize`.

The owner of the hub decides on each board's **Sharing** tab what the hub's agents may do there: `none`, `view` or `operate` (`operate` when nothing is set). An agent never gets more than `operate`. `list_targets` and `status` show only the boards the agent may see, each with `your_level`. A board the agent may not see is reported as not found, as if it did not exist.

Acquiring control and writing need `operate`; reading (`console_read`, `console_expect`, `get_log`, the probe's reads and `power_status`) needs `view`. The level is the same for every console of a board. A call the level does not allow fails with `[forbidden]`.

Every tool takes `target` and `console`. Both can be left out when this hub has only one board, and `console` defaults to the board's first console. `target` is a board name, or `hub/board` for a board of a linked hub (see [Boards of other hubs](#boards-of-other-hubs)). A bare name always means a board of this hub, and only this hub's boards count when deciding whether `target` may be left out. Errors start with a stable code in brackets, such as `[held]`.

## Which tools an agent is offered

Every tool an agent is offered takes room in its context, used or not. All 46 tools take about 8300 tokens, and the instructions about 3000 more. So benchhub offers only what the bench can use:

| Group | Tools | Offered when |
|---|---|---|
| Basic | `list_targets`, `status`, `acquire_control`, `release_control`, `connect`, `disconnect`, `console_read`, `console_write`, `console_expect`, `console_expect_send`, `console_exec` | always |
| Serial line | `console_break`, `console_set_lines`, `console_config` | a device has a serial console |
| New address | `console_address` | a device has a serial or an SSH console |
| File transfer | `console_send_file` | a device has a serial console |
| Files | `console_put_file`, `console_get_file` | a device has an SSH console |
| Serial flash | `serial_flash`, `esptool` | a serial console has a flashing tool, and the owner turned the group on |
| Debug probe | the ten `probe_*` tools that do not rewrite flash | a device has a debug probe |
| Flash | `probe_flash`, `probe_erase` | a device has a debug probe, and the owner turned the group on |
| Power | the four `power_*` tools | a device has a power switch |
| Bluetooth LE | the eight `ble_*` tools | benchhub has Bluetooth support on this system (Windows, Linux), and the owner turned the group on |
| Log | `get_log`, `watch` | always |

The bench's owner can turn off every group except the basic one under **Settings → AI tools**, to save an agent's context or to keep agents away from, say, the power switch. A group that is off is neither listed nor callable, and the instructions leave it out. A bench with only serial consoles, with the serial line and log groups off, offers 13 tools in about 4200 tokens. A change shows the next time the agent lists the tools, which most clients do when they connect.

Flash, Serial flash and Bluetooth LE are off until the owner turns them on: what the flash tools write to a chip is not undone by a reset, and Bluetooth reaches every device in range, not only the bench's boards. While one of these is off, the REST API refuses an agent's token for it as well, with `tool_off`, since hiding the tools alone would leave a way around them. The REST API and the web UI are otherwise not affected, and people can always flash from the web UI or with their own token.

In `benchhub.yaml` the settings are lists of group names, for example `mcp_tools_off: [probe, log]` and `mcp_tools_on: [flash, serial_flash]`. The names are `line`, `address`, `transfer`, `files`, `serial_flash`, `probe`, `flash`, `power`, `ble` and `log`.

## Tools

Control is held per console. A tool that writes to a console needs that console. A tool that acts on the whole board (`connect`, `disconnect`, power, everything that changes the probe, `serial_flash`, `esptool`) needs the whole board: every console and the board's own operations. `acquire_control` with `consoles` takes those consoles; without `consoles` it takes the whole board.

| Tool | Needs control | What it does |
|---|---|---|
| `list_targets` | no | The boards the agent may see, each with `your_level`, its consoles and its control state. Each console shows whether it is connected, its offsets and byte counts, its own `your_level` and its holder. The board's control summary is `free`, `human`, `agent`, or `partial` when different users hold parts of it. Of a console the agent may not view, only the name, state and level are shown. A console's `state` is `connecting` while its port is being opened, `open`, `reconnecting` after the port was lost, `failed` when it has not opened within 10 seconds (benchhub keeps trying; `last_error` says why), `paused` while a flashing tool has the port, or `closed` while the board is disconnected. `brief: true` gives one line per board instead of JSON, for example `router-01: connected, operate; consoles uart (serial, free, auto_login), shell (ssh, held by you) — test router`. `match` keeps the boards whose name or description contains a text, `hub` the boards of one linked hub, `local` this hub's own, and `connected` those whose ports are open; a hub whose boards are left out is not asked. When a filter leaves no board, the answer says so, and a `hub` that no hub is called comes with the names of the hubs there are. A board with notes from its owner shows `has_notes`, not the notes themselves. A board whose firmware crashed since benchhub started shows `last_crash`, and in the brief line how long ago that was (see [Crashes](#crashes)). |
| `status` | no | The same for one board, followed by the owner's notes on it. |
| `acquire_control` | — | Take the consoles in `consoles` (for example `["shell"]`), or the whole board when `consoles` is left out. The agent gets all of it or nothing. The reply ends with the owner's notes on the board, if there are any (see [Notes on a board](#notes-on-a-board)). Fails with `[held]` when a person or another agent holds any of it (the error names the console and the holder), and with `[forbidden]` when the agent may not operate it, for example when it may only view the board, or has `operate` on some consoles only and asked for the whole board. An agent never takes control from anyone. What an agent holds on a board is released after `agent_idle_release` (10 minutes by default) without a write. |
| `release_control` | — | Give back the consoles in `consoles`, or everything the agent holds on the board when `consoles` is left out. Releasing one console of a whole-board hold also gives up the board's own operations; the other consoles stay held. |
| `connect` | the whole board | Open the board's ports: serial or SSH consoles and the debug probe. Boards start disconnected (`"connected": false`), unless the owner set them to connect when benchhub starts. Fails with `[in_use]` naming the board that uses the same serial port or probe; `take_over: true` disconnects that board first, unless someone else holds its control. |
| `disconnect` | the whole board | Close the board's ports, so that another board profile or another program can use them. Old output stays readable. |
| `console_read` | no | Without `since`, the latest output. With `since`, the output after that offset, waiting up to `wait_ms` when nothing is new. Returns `next`. |
| `console_write` | its console | Send keys, with C escapes: `\r` Enter, `\x03` Ctrl-C, `\x04` Ctrl-D, `\e` Escape. `literal` sends the text unchanged. |
| `console_expect` | no | Wait for a regular expression in the clean output. Without `since`, only new output counts. |
| `console_expect_send` | its console | Wait for a regular expression and send a reply from inside the server the moment it matches. |
| `console_exec` | its console | Send a command line, skip its echo, wait for the prompt and return the output. Shells limit the length of a line (busybox to about 510 characters) and run what they kept; when the device echoes only part of the command, the result carries a `warning`. Split long commands. A command may span several lines, such as a here-document that writes a script: the echo of every line is skipped and `output` holds what all of them printed. Nothing is written while an earlier command has not returned to the prompt (`console_busy`) or the shell shows its `>` continuation prompt (`continuation_prompt`); `interrupt: true` sends Ctrl-C first. A command that leaves the shell at `>` fails as soon as the output settles there, not at the timeout. |
| `console_break` | its console | Send a line break of `ms` milliseconds (default 250, at most 5000). |
| `console_set_lines` | its console | Set DTR and/or RTS. |
| `console_config` | its console | Change the baud rate. |
| `console_address` | its console, to change something | Show or change where a console is reached: `address` (SSH), `forget_host_key` (SSH) or `port` (serial). See [A board that comes back elsewhere](#a-board-that-comes-back-elsewhere). |
| `console_send_file` | its console | Send a file to a bootloader over the serial line. `protocol` is `kermit` (U-Boot `loadb`) or `ymodem` (U-Boot `loady`); `command` is typed first to start the receiver. The file is `file_id` from an upload to `POST /api/v1/targets/<target>/files?name=…`, or `content_base64` with `file_name`. The call lasts as long as the transfer. See [file-transfer.md](file-transfer.md). |
| `console_put_file` | its console | Copy a file to `path` on a Linux board over an SSH console (`console` defaults to the board's first SSH console), beside the shell: nothing is typed. The file is `content` (text), `content_base64`, or `file_id` from an upload. It replaces a file only when the copy is complete and its size (and md5, with `md5sum` on the board) is checked, so a running program can be replaced; a replaced file keeps its mode unless `mode` (`755`) is given. See [file-transfer.md](file-transfer.md#files-on-a-linux-board). |
| `console_get_file` | its console | Read the file at `path` of a Linux board over an SSH console: text as text, anything else as base64, with its size and md5. At most `max_bytes` (64 KiB by default, 1 MiB at most); larger files over REST. |
| `serial_flash` (Serial flash group) | the whole board | Program a chip through its serial console with the console's flashing tool (esptool for ESP32), then reset it. `files` lists up to 16 files, each with `file_id` (or `content_base64` and `file_name`) and its flash offset `address`; `erase_all` wipes the flash first, or with no files only erases. The console is closed while the tool runs. The result says where the new firmware's output starts. See [esp32.md](esp32.md). |
| `esptool` (Serial flash group) | the whole board | Run esptool or espefuse (`program`) on a console that has esptool as its flashing tool, with the agent's own `args`: eFuses, encrypted writes, reading the flash or the chip's security state. benchhub puts `--port` first, and the device's `--chip` and (for esptool) `--baud` when `args` give none. Arguments name files by their name alone: `files` puts uploads (`file_id`, or `content_base64` with `file_name`; `name` renames one) in the run's own folder, and the files the program writes there come back with a `file_id`, small ones inline. `--port`, paths, drives, Windows device names, `@file` and espefuse's `execute_scripts` are refused. `reset: true` resets the chip once the console is open again, after `--after no_reset`. Runs to completion like `serial_flash`. See [esp32.md](esp32.md#running-esptool-and-espefuse-yourself). |
| `get_log` | no | The session log of a day: output, keys sent and by whom, control changes. The reply holds at most `max_bytes` (16384 by default), newest kept, and says how many earlier entries it left out: one output entry can hold minutes of output. `skip_output` leaves the output out, to see only keys, control changes and port events. It also searches several boards over days: see [Searching the log](#searching-the-log). |
| `watch` | no | Wait for up to 12 hours until an output line matches `pattern` or a board crashes: see [Waiting for hours](#waiting-for-hours). |

Waits default to 10 s and are capped at 120 s per call; only `watch` goes on for longer. A read returns at most 256 KiB, 16 KiB by default.

While a call waits, benchhub sends a progress notification every 15 s. Without them a waiting call sends nothing until it ends, and Claude Code gives up on an HTTP request that sends nothing for about a minute ("The operation timed out."). The client's own limit per call still applies; in Claude Code that is `MCP_TOOL_TIMEOUT`, or `timeout` in the server's MCP settings.

### Calls made together

A client may run tools one after another even when the agent calls them together. Claude Code runs MCP tools in parallel only when they are read-only (`list_targets`, `console_read`, `console_expect`, …); a tool that changes a device waits until the calls before it have finished. A `console_expect_send` called together with the action that should trigger its pattern therefore waits out its timeout first, and the action runs after it. Instead:

- Act first, then wait from the offset the action returned. `console_write` says where the output it causes starts; pass that as `since` to `console_expect`, and nothing printed in between is missed.
- When the reply must be instant, which is what `console_expect_send` is for, start the action with a delay so that the expect is already waiting. For example, call `console_exec` with `cmd: "(sleep 3; reboot) &"` (or the same on another board that sends the frame you wait for), then `console_expect_send`.

### Notes on a board

The owner can write notes on a board, in the **General** tab of its page or as `notes` in `benchhub.yaml`: how to enter the bootloader, what must not be done, what the prompts look like. An agent gets them at the end of every `acquire_control` reply. Every tool that changes a board needs control first, so no agent starts work without them, and there is no extra tool to remember or to pay context for. `status` shows them without taking control, `list_targets` only says `has_notes`.

- Whoever may see the board may read its notes, the owner and agents of other hubs included, so they are no place for passwords. Only the board's owner changes them; an agent that finds something worth noting should tell the person it works for.
- They have at most 2000 characters, because the agent reads them each time it takes control.
- They are advice, not a lock: benchhub does not stop a call that goes against them.
- A board of another hub shows its notes when that hub runs a version that has them.

### Searching the log

The session log has every line of every board with its time, so what happened during a long test can be asked afterwards instead of watched. With any of `pattern`, `since`, `until`, `with` or `count`, `get_log` searches it:

| Argument | Meaning |
|---|---|
| `pattern` | A regular expression, matched line by line without escape sequences. Only the output lines it matches are returned. Without it, everything in that time is: output, keys, control changes. |
| `since`, `until` | How long ago (`90m`, `8h`, `2d`), a time of the last 24 hours (`14:05`), or a day and time (`2026-01-02 14:05`), by the clock of the hub that has the board. `since` defaults to the start of the day, `until` to now; at most 31 days apart. |
| `with` | More boards, each `board` or `board:console`, merged with `target` by time. All of them must be on the same hub, because the clocks of two PCs differ. |
| `count` | Count the matching lines instead of listing them: for each console, and each text that the pattern's first group matched, how many there were, the first and the last. |

For example, how many packets a node sent and a gateway received in two hours:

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

- Whatever interrupted a board's output in that time is always listed, and so is a board without any output, so that "nothing found" is not mistaken for "nothing happened".
- A line has the time of its end, to the millisecond, as the bench's PC received it.
- The newest lines are kept when there are more than `limit` (200) or `max_bytes` allow; `count` always covers them all.

### Waiting for hours

A long test needs somebody who waits. An agent that sleeps, or reads the console every two minutes, spends its context on waiting, and still misses a crash in between. `watch` waits inside benchhub:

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

| Argument | Meaning |
|---|---|
| `target`, `console`, `with` | The boards, as for [`get_log`](#searching-the-log). All must be connected and on the same hub. |
| `pattern` | A regular expression for an output line to wait for. Without it, only crashes count. |
| `minutes` | How long at most: 60 by default, 720 at most. |
| `keep_going` | Do not stop at the first match or crash. The reply comes when the time is up and counts them, like `count` in `get_log`. |

- It only reads: it needs no control and stands in nobody's way. People see on the board's timeline that an agent is watching, and for how long.
- It counts what is printed after the call. Start the watch first, or look with `get_log` for what came before.
- It goes on when a port closes and opens again or somebody saves the board's settings, and the reply lists such interruptions. It ends early when the board is removed or renamed, or the agent may not watch it any longer.
- An agent may have 8 at a time; one watch can cover several boards.
- In an interactive session, Claude Code moves a tool call that takes longer than two minutes to the background, so the agent works on and is told when the watch ends; with `claude -p` it waits for the answer. Another client may give up on the call instead. Nothing is lost then, nor when benchhub restarts: `get_log` with `since` has everything the watch would have told.

### Crashes

benchhub recognises when a board's firmware crashes, by what ESP-IDF (`Guru Meditation Error`, `abort() was called`, `assert failed`, a stack overflow, a corrupt heap, a brownout), Zephyr (`ZEPHYR FATAL ERROR`, `ASSERTION FAIL`) and the Linux kernel (`Kernel panic`, `Oops`, `Unable to handle kernel`, a soft lockup) print. Everything a crash prints within 3 seconds is one crash. It looks at serial and RTT consoles, not at SSH ones, where such a line is more often an old log that somebody reads; reading one on a serial console counts as a crash too.

A crash goes into the board's timeline and session log. The page marks the board with a red **!** until its console was opened. Agents see it in `list_targets` and `status`, and `get_log` lists it with every search. For firmware that crashes with other words, give them to `watch` or `get_log` as the `pattern`.

### A board that comes back elsewhere

After a reboot, an upgrade or a reinstall a board can have another IP address, another SSH host key or another COM number, and its console does not open any more. `console_address` lets the agent put that right without a person at the bench. `status` points it out when a console does not open.

Without a change it shows how the console is reached. For a serial console it also lists the bench PC's serial ports and who uses them (a board the agent may not see is `another board`):

```
board-01/uart0: COM26 (not there now)
serial ports of the PC:
  COM47  USB-SERIAL CH340 (1A86:7523)  free
  COM19  USB-SERIAL CH340 (1A86:7523)  in use by board-02
```

A port marked `not working` is plugged in, but Windows has not started its driver, so it does not open.

A change is saved, and the call waits up to 15 seconds for the first connection. The reply has the old value, so that a wrong change can be taken back:

```
board-01/shell: root@192.0.2.71:22 (was root@192.0.2.27:22), host key unchanged
connected; new output starts at since=71891
```

| Argument | What it does |
|---|---|
| `address` | The new address of an SSH console, `host` or `host:port`. Without a port the old one is kept. |
| `forget_host_key` | Drop the saved host key. The next connection saves the one it finds. |
| `port` | The new serial port, one that the PC has now. A console that follows its adapter by USB serial number follows the new adapter from then on. |

- **Only that console changes.** The agent needs control of it alone. The board's other consoles stay open and with whoever holds them, so the agent can read the new IP address on the serial console (`ip addr`) and then move the SSH console. The output so far stays, and its offsets go on.
- **A new address keeps the host key.** benchhub logs in there only when it finds the same key, so the password does not go to another device that got the board's old or new address. A host key mismatch therefore means one of two things: the address belongs to another device now, or the board was reinstalled. Only the second is a reason for `forget_host_key`. When in doubt, compare the key with the one the board shows on its serial console.
- The user, the password and the key file can neither be changed nor seen.
- A port that another connected board uses gives `in_use`; it is never taken over. Nothing changes while a flash or a file transfer has the console (`flash_running`, `transfer_running`).
- A disconnected board can be given its new address too; `connect` then opens the console there.
- The timeline and the session log say who changed what, with the old value and the fingerprint that was forgotten.

**What this allows.** An agent that changes the address and forgets the host key makes benchhub log in at an address of the agent's choice, with the saved password or the bench PC's own SSH keys. The group is on unless the owner turns it off under **Settings → AI tools**, and there is no REST route around it: only the owner can change these settings over REST. Agents of other hubs need `operate` on the board, and the group on at both hubs.

### Debug probe tools

For boards with a debug probe, a J-Link or one driven through OpenOCD (`list_targets` shows `probe`). They take `target`, and `core` for a J-Link that reaches several cores of one chip (`list_targets` shows `cores`, for example `main` and `net`); leave `core` out for the main core. The cores take turns on the J-Link: a tool on another core takes it from the main core until that core has been idle for 15 seconds, or longer while it is halted ([debugging.md](debugging.md#chips-with-several-cores)). Taking the J-Link needs control, so a read of a core that does not have it needs control too. Addresses and values are strings such as `"0x20000000"`.

| Tool | Needs control | What it does |
|---|---|---|
| `probe_status` | no | Probe state (`starting`, `ready`, `busy`, `error`; `standby` for a core waiting for its turn), CPU state (`running`, `halted`, `unknown`), the last error, the probe software in use and the flasher. With OpenOCD the CPU state also follows a chip that stopped by itself, at a fault handler's breakpoint or a watchpoint, within about a second. |
| `probe_flash` (Flash group) | the whole board | Program firmware (`.hex`, `.elf`, `.srec` or `.bin`), then reset and run it. Pass `file_id` from an HTTP upload, or `content_base64` with `file_name`. A `.bin` needs `address`. With a J-Link, Nordic chips go through nrfutil when it is installed (files are converted to Intel HEX for it) and other chips through J-Link Commander; a J-Link device name that ends in `_NET` (the nRF5340's network core) makes nrfutil program that core (`--core Network`), and `probe_erase` erases only it; with OpenOCD, through OpenOCD's `program`. The reply ends with what the flasher reported: one line per nrfutil task, or the end of J-Link Commander's or OpenOCD's output. When nrfutil cannot identify the chip (`Unknown device family`), benchhub runs it once more after two seconds, and the reply shows both attempts. Flashing another core than the main one restarts the main core too, since its firmware talks to the other cores. A read-back protected core is refused with a message saying that `probe_erase` recovers it. |
| `probe_erase` (Flash group) | the whole board | Erase the whole chip, or with `core` that core. On the nRF5340, erasing the main (application) core erases the network core too. A Nordic core that is read-back protected is recovered instead (`nrfutil device recover`), and the reply says so; recovering the nRF5340's network core erases both cores, and the application core is recovered after it. |
| `probe_reset` | the whole board | Reset. The CPU runs again unless `halt` is true. |
| `probe_halt`, `probe_go` | the whole board | Halt or resume the CPU. |
| `probe_read_memory` | no | `address` and `length` (up to 64 KiB). Returns a hex dump. benchhub does not halt the CPU for it: an Arm chip is read while it runs, an ESP32 only while halted. Memory the probe cannot read is an error, never zeros; with OpenOCD the error carries OpenOCD's reason (`Failed to read memory at 0x60000000`), and `probe_log` has the rest. |
| `probe_write_memory` | the whole board | `address`, and `data` as hex bytes in memory order (`"efbeadde"` writes 0xdeadbeef). RAM and peripherals only. A write that reaches flash, as the probe software's memory map marks it, is refused (`this is flash`) because the chip would ignore it; flash goes through `probe_flash`. |
| `probe_registers` | no | The core registers, by the core's own names: `r0`…`xpsr` on Arm (with OpenOCD also `msp`, `psp`, `primask`, `basepri`, `faultmask`, `control` and the FPU's), `pc`, `a0`…`a15`, `ps`, `exccause`, … on an ESP32's Xtensa core. The CPU must be halted. |
| `probe_write_register` | the whole board | `name` as `probe_registers` shows it, and `value`. The CPU must be halted. |
| `probe_monitor` | the whole board | `command`: a J-Link GDB Server monitor command (`regs`, `memU32 0x20000000`, `reset 0`, …), or with OpenOCD an OpenOCD command (`reset init`, `mdw 0x20000000 4`, `wp 0x20000100 4 w`, …). Returns its output. |
| `probe_log` | no | The recent output of the J-Link GDB Server and of each flash or erase run (nrfutil or J-Link Commander) with their command lines, or OpenOCD's output; `lines` sets how many (default 60). The server logs each request and why one failed. |

If the board's firmware uses SEGGER RTT, its channel 0 is a console named `rtt`. Use `console_read`, `console_write` and `console_exec` on it as on a serial port. On a probe with several cores only the main core has RTT, and `rtt` pauses while another core has the J-Link.

Upload a large image first, so that it stays out of the agent's context:

```sh
curl -H "Authorization: Bearer <agent token>" --data-binary @build/zephyr/zephyr.hex \
  "http://<bench-pc>:7300/api/v1/targets/<target>/probe/files?name=zephyr.hex"
# → {"id": "3f2a…", "name": "zephyr.hex", "size": …, "sha256": …}
```

Then call `probe_flash` with that `file_id`. For `serial_flash`, `esptool` and `console_send_file` the upload goes to `…/targets/<target>/files` instead, and a file that `esptool` wrote is fetched from `GET …/targets/<target>/files/<file_id>`. A board of another hub is one path segment, with the slash escaped: `/api/v1/targets/lab-b%2Fesp32-box/files?name=app.bin`. Upload to the hub the agent is connected to; it passes the file on.

### Power tools

For boards whose supply runs through a USB relay (`list_targets` shows `power`); see [power.md](power.md). They take `target`.

| Tool | Needs control | What it does |
|---|---|---|
| `power_status` | no | `on`, `off` or `unknown`: a relay that cannot be read back and has not been switched since benchhub started, so the board is most likely on. |
| `power_cycle` | the whole board | Off, wait `off_ms` (default: the device's setting, usually 2000), on. With `expect` it then waits for that pattern in the console output since before the power went off, and with `send` replies from inside the server the moment it matches; `console` and `timeout_ms` work as in `console_expect_send`. Use it to stop in a bootloader whose autoboot window is shorter than the time until your next call. |
| `power_off` | the whole board | Off until `power_on`. Do not leave a board off when you are done. |
| `power_on` | the whole board | On. |

`power_on` and `power_cycle` say where the console output after them starts (`since=N`); pass it to `console_expect` or `console_read`.

### Bluetooth LE tools

The bench PC's Bluetooth adapter connects to any device in range, as a phone would; see [ble.md](ble.md). The adapter belongs to the PC, not to a board, so the levels of boards do not apply: an agent of this hub may use every Bluetooth tool once the group is on (see above). These tools take no `target`; they take the device's `address` from a scan (`C0:11:22:33:44:55`; lower case and `-` are accepted). A characteristic is named by `characteristic`, its UUID (short, like `2a19`, for the standard ones, in full otherwise), and also by `service` when two services have it.

A connection belongs to whoever opened it. "Opener only" below means another agent gets `ble_in_use`; a person may still disconnect it.

| Tool | Who | What it does |
|---|---|---|
| `ble_scan` | anyone | Listens for `seconds` (default 5, at most 30) and lists what advertises nearby, strongest first: address, name, RSSI, service UUIDs, manufacturer and service data. `name` (part of the name) and `service` (an advertised service UUID) narrow the list. |
| `ble_connect` | anyone | Connects to `address` and returns the connection with the device's services and characteristics, and what each allows (`read`, `write`, `write_without_response`, `notify`, `indicate`). When you are connected already it returns the same again. |
| `ble_disconnect` | opener only | Closes the connection. |
| `ble_connections` | anyone | The open connections: address, name, who opened it, since when, last use, subscribed characteristics, and `next`. |
| `ble_read` | anyone | Reads a characteristic: `{"length", "hex", "text"}`, with `text` only when the value is printable. |
| `ble_write` | opener only | Writes `hex` (for example `01ff`) or `text` (C escapes allowed); `no_response` writes without response. Says where the notifications after it start (`since=N`). |
| `ble_subscribe` | opener only | Turns a characteristic's notifications (or indications) on, or off with `off`. |
| `ble_notifications` | anyone | The notifications received from sequence number `since` on: `{"items": [{"seq", "time", "characteristic", "hex", "text"}], "next", "lost"}`. With `timeout_ms` it waits for the first one when none has arrived yet; with `idle_ms` it then collects more until the device has been quiet that long (two minutes at most). The server keeps the last 1000 per device; `lost` counts older ones that were asked for. |

At most four devices are connected at once. A connection whose opener makes no Bluetooth call for 10 minutes is closed. A device that resets drops the connection: the next call on it says so, and `ble_connect` opens a new one. Subscriptions do not survive that.

## Boards of other hubs

When the bench's hub is linked to other hubs ([mesh.md](mesh.md)), the agent uses their boards through the hub it is connected to. Its MCP setup does not change.

- `list_targets` lists this hub's boards, then the boards of every reachable hub that the agent may see there, named `hub/board`, each with `hub` and `path` (the hubs a request passes through, ending with the board's hub). When a hub did not answer in time, or two hubs claim its name, the text ends with a line such as `unreachable hubs: lab-d (no_answer)`. `local: true` lists this hub's boards without asking any other hub, and `hub` asks only that one.
- Use the name exactly as `list_targets` shows it, for example `target: "lab-b/imx"`. A tool that takes a board's `target` is passed on to the hub that owns the board, and the answer comes back as that hub gave it: its text, its `[code]` errors, its partial output. Names in the answer carry the hub, so a name copied from it reaches the same board again.
- That hub decides what the agent may do. It knows the agent by the ID of the agent's hub, and gives it the level its owner set for that hub on the board's **Sharing** tab, or else the level for **All other hubs**, which is `none` (not found) unless the owner changed it. Agents never get more than `operate` anywhere. There the agent shows as `name@hub`, for example `claude@lab-a`.
- Waits, `console_expect_send` and `power_cycle` with `expect` run on the owning hub, so a short autoboot window is still caught two hops away. Progress notifications keep coming while the call waits.
- The switches of both hubs apply. A group that is off on the agent's hub, or that the owning hub does not offer to agents, fails with `[tool_off]` naming the hub (`the flash tools are turned off for agents on this hub`, `lab-b does not offer the flash tools to agents: they are turned off there, or its benchhub is too old and needs an update`). The agent's hub offers the groups of its own hardware and those the reachable hubs offer, as far as its own owner leaves them on: a bench without a probe offers the probe tools when a linked hub has one.
- Bluetooth is always the adapter of the hub the agent is connected to: a `ble_*` tool with another hub's board fails with `[bad_request]`. GDB and the admin API are not passed on either.
- If the link breaks, the call fails with `[mesh_unreachable]`. Wait and retry; do not look for the board elsewhere. Control the agent holds there is kept for a while after the owning hub loses the link (2 minutes by default), so the agent can carry on when it comes back.

## Error codes

| Code | Meaning | What to do |
|---|---|---|
| `not_holder` | You do not hold what the call needs. The message says what: `call acquire_control with consoles ["shell"] (or for the whole board)` for a console tool, `this needs the whole board: call acquire_control without consoles` for `connect`, `disconnect`, power, probe and `serial_flash`. | Acquire that, then retry. |
| `held` | Someone else holds a console, or a part of the board, that you need. The message names the console and the holder. | Do not take it; ask the human. Another console may still be free. |
| `revoked` | A human took the console (or the whole board) while your call was waiting. You keep the consoles that were not taken. A flash or erase is not stopped this way: it runs to completion and returns its result, and after a serial flash the chip is reset. | Stop, read the console, and ask before acquiring again. |
| `forbidden` | Your access does not allow the operation: for example you may only view the board. HTTP 403. | Do not retry. Ask the owner of the board's hub for access. |
| `timeout` | The pattern or prompt did not appear in time. The message includes the last 40 lines of output seen so far (a successful `console_expect` likewise shows the last 40 lines before the match); `console_read` shows the rest. | Read it, then adjust the pattern or the timeout. After an `exec` timeout the command may still be running: send `\x03` and expect the prompt from the offset `console_write` returned. |
| `disconnected` | The board is disconnected: its ports are closed. | `acquire_control`, then `connect`. |
| `in_use` | Another connected board uses the same serial port or probe. The message names it. | Ask the human; `connect` with `take_over` switches. For `console_address`: pick another port. |
| `console_busy` | An earlier `console_exec` timed out and the console is not back at its prompt: the command may still be running. Nothing was written. The message includes the recent output. | Wait and call again, or stop the command: send `\x03`, or pass `interrupt: true`. |
| `continuation_prompt` | The shell shows `>`: it holds an unfinished line (an unclosed quote, or a line it cut at about 500 characters) and would take new input as the rest of it. | Send `\x03`, or pass `interrupt: true`; shorten or fix the command. On a device whose own prompt is `>`, set the console's prompt to match it, or pass `prompt`. |
| `not_connected` | The board is connected but this console's port is closed (unplugged, or in use by another program). A flash or erase started while the board is being disconnected is refused with this code too. | Check the console's `state` and `last_error` in `list_targets`; `connecting` and `reconnecting` resolve within seconds. If the board has another address or port now, see [A board that comes back elsewhere](#a-board-that-comes-back-elsewhere). |
| `not_taking_input` | The device took nothing written to it for a few seconds, and the write was given up. Typically a USB serial port that the firmware only prints to and never reads, such as ESP-IDF's secondary console on an ESP32's USB-Serial-JTAG port. HTTP 504. | Type on the console the firmware reads (often the UART), or change the firmware to read this port. |
| `unsupported` | The port lacks the feature: for example a break on an SSH console, or a file copied over a serial console (files go over SSH consoles only), or a board whose SSH server does not run commands. Also for a hub that is too old for what was asked ("lab-b has no watch yet; update it"). | — |
| `not_found` | Unknown board or console, a board hidden from you (access `none`), or an unknown upload id. | Check `list_targets`; upload the file again. |
| `removed` | The device was removed or reconfigured while the call ran. | Check `list_targets` and start again. |
| `bad_request` | The call itself is wrong: a missing or malformed argument, or a Bluetooth tool given another hub's board. | Fix the call. |
| `no_probe` | The board has no debug probe. | — |
| `no_such_core` | The board's probe has no core of that name; the message lists its cores. Also for a board of a hub too old to know cores ("hub lab-b does not support cores; update it"): the call never reaches that board's main core. HTTP 404. | Check `cores` in `list_targets`; leave `core` out for the main core. |
| `tool_off` | Over REST: the owner has not turned on flashing or Bluetooth LE for agents (over MCP such tools are not offered at all). For a board of another hub, over MCP too: the group is off on this hub, or the board's hub does not offer it to agents; the message names the hub. | Ask that hub's owner to turn it on under **Settings → AI tools**, or to update a hub that is too old to have the tool. |
| `no_flasher` | `serial_flash`, `esptool`: the console has no flashing tool. | Use a console that `list_targets` shows with `flasher`, or ask the human to set one up. |
| `tool_missing` | `serial_flash`, `esptool`: the flashing tool (esptool, or espefuse) cannot run on the board's hub, for example because it is not installed. The port and the chip were left alone. HTTP 503. | Ask the human to install it on that hub or set its path in the device's settings, then call again. |
| `tool_failed` | `esptool`: the program ran and failed. The result has all it printed and the files it wrote; the port is back. HTTP 502. | Read its output before running it again. |
| `flash_running` | The chip is being flashed already. Returned by `serial_flash`, `esptool`, `probe_flash` and `probe_erase` during another flash, by the other probe tools while esptool has the chip, and by `disconnect`, or `connect` with `take_over` on a device that shares the port, while esptool has the port. One chip takes one flash at a time, whichever port or probe it comes through. | Wait for the other flash to end. |
| `updating` | `serial_flash`, `esptool`, `probe_flash` or `probe_erase` was refused because benchhub is installing an update and restarts soon. HTTP 409. | Flash after the restart. |
| `transfer_running` | A file is being sent on this console; nothing else can be typed until it ends. | Wait for it. |
| `no_receiver` | `console_send_file`: the device never answered. | Stop in the bootloader and pass its receive command as `command`. |
| `transfer_failed` | `console_send_file`: too many retries, or the device cancelled. | Read the console; try a lower baud rate. |
| `folder_not_writable` | benchhub cannot write to its own folder on the bench PC: an upload could not be stored, or a setting could not be saved. HTTP 500. | Nothing in the call can help. Tell the human: the owner sees in the page which folder it is and what to do. |
| `file_failed` | `console_put_file`, `console_get_file`: a command on the board failed. The message has the board's words, such as `No such file or directory`, `Permission denied` or `No space left on device`, or says that the size or md5 did not match. HTTP 409. | Fix the path or make room; check the folder exists. |
| `ble_not_connected` | No Bluetooth connection to the device is open: it was never opened, the device reset, someone disconnected it, or it was unused for 10 minutes. The message says which. | `ble_connect`, then retry. |
| `ble_in_use` | Someone else opened this Bluetooth connection; `holder` names them. | Only read, or ask the human. |
| `ble_too_many` | Four Bluetooth devices are connected already. | Disconnect one of yours (`ble_connections`). |
| `ble_failed` | The request reached the device, and the device or the adapter failed it: for example a characteristic that needs pairing, or a device going out of range. The message has the adapter's words. | Retry; check on its console that the device still runs. |
| `ble_unsupported` | benchhub has no Bluetooth support on this system (macOS). | — |
| `no_power` | The board has no power switch. | Reboot it another way (`reboot`, `probe_reset`), or ask the human. |
| `probe_not_ready` | The probe is not connected (yet). The message has the reason: for example the J-Link software or OpenOCD is missing, the board is off, benchhub lost its connection to OpenOCD and is starting it again, or the nRF5340's application holds the network core off (`RESET.NETWORK.FORCEOFF`), or benchhub erased the core and it has not been flashed since. | Check `probe_status`; ask the human. |
| `debugger_attached` | A person's own debugger (GDB) has the probe, or another core of it (the message names the core). | Wait for the person; `probe_status` shows who. Consoles still work. |
| `target_running` | Registers need a halted CPU. | `probe_halt` first. |
| `core_halted` | Another core of the chip is halted, and it keeps the J-Link until it runs again. The message names it. HTTP 409. | `probe_go` on that core, then try again. |
| `mesh_unreachable` | A board of another hub: there is no route to that hub, or the link to it broke during the call. HTTP 502. | Wait and retry; do not look for the board elsewhere. Control you held there is kept for a while. |
| `mesh_conflict` | Two hubs claim that hub's name, so benchhub uses neither. HTTP 409. | Ask the humans to rename one of the hubs. |
| `mesh_busy` | Too many requests at once on the link to that hub. HTTP 503. | Retry shortly. |
| `mesh_loop` | A request came back to a hub it had already passed, while the links were changing. HTTP 508. | Retry shortly. |

## Consoles that ask for a login

A board may ask for a user name and password on its serial console after every reboot. When the bench's owner has set up an automatic login for the console, `list_targets` shows `"auto_login": true` for it, and benchhub answers those prompts itself the moment they appear. Do not type the login; wait for the shell prompt:

```text
console_write   data: "reboot\r"                     → note "since"
console_expect  pattern: "root@\\S+:~# $"  since: <since>  timeout_ms: 120000
```

Without an automatic login you answer the prompts yourself with `console_expect_send`, and you need the password from the human.

## Typical session

```text
list_targets
acquire_control                                → the whole board; consoles: ["shell"] takes only the shell
connect                                        → if the board shows "connected": false (needs the whole board)
console_read                                   → see what is on screen, note next
console_exec        cmd: "uname -a"
console_write       data: "reboot\r"
console_expect_send pattern: "Hit any key to stop autoboot"  send: "4"  timeout_ms: 90000
console_expect      pattern: "MT7628 # $"
console_exec        cmd: "printenv"
release_control
```

## REST equivalents

Every tool except `console_address`, `esptool` and `watch` has a REST endpoint under `/api/v1/targets/{target}`. For a board of another hub, `{target}` is `hub%2Fboard` with the slash escaped, and the request is passed on to that hub like a tool call. `GET /api/v1/mesh/hubs` lists the other hubs with their `path` and `state` (`ok`, `no_answer`, `conflict`).

| Method and path | Body |
|---|---|
| `GET /api/v1/targets?match=&hub=&local=1&connected=1` | → the boards you may see, each with `your_level`, and each console with its own `your_level`; the query, all of it optional, narrows the list as for `list_targets` |
| `GET /api/v1/targets/{target}` | → one board, as `status` shows it, with `has_notes` instead of the notes |
| `GET /api/v1/targets/{target}/notes` | → `{"notes": "…"}`, empty without notes |
| `POST …/control/acquire`, `POST …/control/release` | `{"consoles": ["shell"]}` (optional; an empty or missing body means the whole board) → the new `control`: `{"state": "free"\|"human"\|"agent"\|"partial", "holder", "since", "consoles": [{"name", "state", "holder", "since"}]}` |
| `POST …/connect`, `POST …/disconnect` | `{"take_over": true}` (connect, optional) → the board's status |
| `GET …/consoles/{console}/read?since=&max_bytes=&wait_ms=&raw=` | |
| `POST …/consoles/{console}/write` | `{"data": "ls\\r"}` → `{"written", "since"}`; pass `since` to `expect` |
| `POST …/consoles/{console}/expect` | `{"pattern": "...", "since": 0, "timeout_ms": 5000}` |
| `POST …/consoles/{console}/expect_send` | `{"pattern": "...", "send": "4", "timeout_ms": 90000}` |
| `POST …/consoles/{console}/exec` | `{"cmd": "uname -a", "prompt": "...", "timeout_ms": 10000, "interrupt": false}` |
| `POST …/consoles/{console}/break` | `{"ms": 250}` |
| `POST …/consoles/{console}/lines` | `{"dtr": false, "rts": true}` |
| `POST …/consoles/{console}/config` | `{"baud": 115200}` |
| `POST …/files?name=uImage.bin` (body: the file), `POST …/consoles/{console}/send` | `{"protocol": "kermit", "file_id": "…", "command": "loadb"}` → `{"bytes", "seconds", "next"}` |
| `POST …/consoles/{console}/put` | `{"file_id": "…", "path": "/usr/bin/app", "mode": "755"}` → `{"path", "bytes", "md5", "checked", "seconds"}`; upload the file with `POST …/files` first. `checked` is `md5`, or `size` on a board without `md5sum` |
| `POST …/consoles/{console}/get` | `{"path": "/var/log/app.log", "max_bytes": 0}` → the file itself (`application/octet-stream`), with its md5 in the `Benchhub-Md5` header; `max_bytes` 0 means 64 MiB |
| `POST …/consoles/{console}/flash` | `{"files": [{"file_id": "…", "address": "0x10000"}], "erase_all": false}` → `{"log", "reset", "reset_note", "next"}`; upload the files with `POST …/files` |
| `GET …/power`, `POST …/power/on`, `POST …/power/off`, `POST …/power/cycle` | `{"off_ms": 2000}` (cycle, optional) → the switch's state |
| `GET /api/v1/ble/scan?seconds=5&name=&service=` | → the advertising devices. The Bluetooth endpoints belong to the bench, not to a target. |
| `GET /api/v1/ble/connections` | → the open connections |
| `GET /api/v1/ble/events?since=0&timeout_ms=25000` | → the Bluetooth activity after `since` |
| `POST /api/v1/ble/connect` | `{"address": "C0:11:22:33:44:55"}` → the connection with its `services` |
| `GET /api/v1/ble/devices/{address}`, `POST …/disconnect` | → the connection, or why it ended |
| `GET /api/v1/ble/devices/{address}/read?characteristic=2a19&service=` | → `{"length", "hex", "text"}` |
| `POST /api/v1/ble/devices/{address}/write` | `{"characteristic": "…", "hex": "01ff"}` or `"text"`, `"no_response"` → `{"ok", "written", "next"}` |
| `POST /api/v1/ble/devices/{address}/subscribe` | `{"characteristic": "…", "off": false}` |
| `GET /api/v1/ble/devices/{address}/notifications?since=0&timeout_ms=3000&idle_ms=` | → `{"items", "next", "lost"}` |
| `GET …/events?since=`, `GET …/log?day=&console=&limit=` | |
| `GET …/log?pattern=&since=&until=&with=&console=&limit=&skip_output=` | A search, with any of `pattern`, `since`, `until` or `with` (repeat it for more boards) → `{"from", "to", "total", "lines", "groups", "ungrouped", "events", "event_total", "silent", "warnings"}`; `groups` are the counts |
| `GET …/probe` | |
| `POST …/probe/files?name=app.hex` | the file itself → `{"id", "name", "size", "sha256"}` |
| `POST …/probe/flash` | `{"file_id": "…", "address": "0x0"}` → `{"ok", "file", "log"}` |
| `POST …/probe/erase`, `POST …/probe/halt`, `POST …/probe/go` | |
| `POST …/probe/reset` | `{"halt": false}` |
| `GET …/probe/memory?address=0x20000000&length=64` | → `{"address", "length", "hex", "dump"}` |
| `POST …/probe/memory` | `{"address": "0x20000000", "data": "efbeadde"}` |
| `GET …/probe/registers`, `POST …/probe/registers` | `{"name": "r0", "value": "0x1"}` |
| `POST …/probe/monitor` | `{"command": "regs"}` → `{"output"}` |
| `GET …/probe/log` | → `{"log"}` |

An error has an HTTP status (400 `bad_request`, 401, 403, 404, 408 `timeout`, 409 for control and most conflicts, 501, 502, 503, 504 `not_taking_input`, 508 `mesh_loop`) and a JSON body `{"error", "code", "holder"?, "resource"?, "partial"?, "device"?}`. A refused control request names the `resource` (a console, or `board`) and its `holder`; `in_use` names the `device` that has the port; `partial` is the output seen before a timeout.
