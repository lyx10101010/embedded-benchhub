# MCP tools

benchhub serves MCP over streamable HTTP at `/mcp`. Authenticate with `Authorization: Bearer <token>`, where the token is the personal token of a user of kind `agent` (the **Users** tab, or the **Connect** tab, which creates one and shows the command). Each agent has its own user, so the bench, the timeline and the session log tell agents apart.

```sh
claude mcp add --transport http benchhub http://<bench-pc>:7300/mcp \
  --header "Authorization: Bearer <agent token>"
```

The server keeps no session between requests. It speaks MCP `2026-07-28`, where a client asks without a handshake (`server/discover`, then `tools/list` and `tools/call` that carry the version themselves), and the versions before it back to `2024-11-05`, where a client starts with `initialize`.

What an agent may do is decided per board by its owner (levels `none`, `view`, `operate`, `manage`; an agent never has more than `operate`). `list_targets` and `status` list only the boards the agent may see, each with `your_level`, the agent's level on it. A board the agent may not see is reported as not found, as if it did not exist. Acquiring control and writing need `operate`; a grant limited to some consoles allows acquiring and writing those consoles only, not the whole board and so not whole-board operations such as `connect`, power, flashing and reset. Reading needs `view` on what is read: `console_read` and `console_expect` on that console, `get_log` shows only the consoles the agent may view (and the board's own events only with `view` on the whole board), and the probe's reads (`probe_status`, `probe_read_memory`, `probe_registers`, `probe_log`) and `power_status` need `view` on the whole board. A call the agent's level does not allow fails with `[forbidden]`.

All tools accept `target` and `console`. Both can be omitted when there is only one target, and the console defaults to the target's first one. `target` is a board name, or `hub/board` for a board of another hub linked to this one (see [Boards of other hubs](#boards-of-other-hubs)); a bare name is always a board of this hub, and only this hub's boards count for leaving it out. Errors start with a stable code in brackets, for example `[held]`.

## Which tools an agent is offered

Every tool an agent is offered takes room in its context, whether it uses the tool or not: all 40 tools are about 6400 tokens, plus about 1950 for the instructions. So benchhub offers only what is of use:

| Group | Tools | Offered when |
|---|---|---|
| Basic | `list_targets`, `status`, `acquire_control`, `release_control`, `connect`, `disconnect`, `console_read`, `console_write`, `console_expect`, `console_expect_send`, `console_exec` | always |
| Serial line | `console_break`, `console_set_lines`, `console_config` | a device has a serial console |
| File transfer | `console_send_file` | a device has a serial console |
| Serial flash | `serial_flash` | a serial console has a flashing tool **and the owner turned the group on** |
| Debug probe | the ten `probe_*` tools that do not rewrite flash | a device has a debug probe |
| Flash | `probe_flash`, `probe_erase` | a device has a debug probe **and the owner turned the group on** |
| Power | the four `power_*` tools | a device has a power switch |
| Bluetooth LE | the eight `ble_*` tools | the system has Bluetooth support (Windows, Linux) **and the owner turned the group on** |
| Log | `get_log` | always |

The bench's owner can turn every group except the basic one off under **Settings → AI tools**, to save an agent's context or to keep agents away from, say, the power switch. A group that is off is neither listed nor callable, and the instructions leave it out. The REST API and the web UI are not affected, except for the groups that are off by default (flash, serial flash, Bluetooth LE): while one of those is off, agent tokens get `tool_off` from the REST API too. A bench with only serial consoles, with the serial line and log groups turned off, offers 12 tools in about 2200 tokens.

A change shows the next time an agent lists the tools, which most clients do when they connect.

The **Flash** and **Serial flash** groups are off until the owner turns them on, because what they write to a chip is not undone by a reset. While one is off, the REST API refuses an agent's token as well, with code `tool_off`; hiding the tools alone would leave that way around them. People can always flash from the web UI or with their own token.

In `benchhub.yaml` the settings are `mcp_tools_off: [probe, log]` and `mcp_tools_on: [flash, serial_flash]`.

## Tools

Control is held per console. A tool that writes to a console needs that console; a tool that acts on the whole board (`connect`, `disconnect`, power, everything that changes the probe, `serial_flash`) needs the whole board: every console and the board's own operations. `acquire_control` with `consoles` takes those consoles, without `consoles` the whole board.

| Tool | Needs control | What it does |
|---|---|---|
| `list_targets` | no | The boards the agent may see, with `your_level` on each, consoles (connected, offsets, byte counts, `your_level` and the holder of each console) and control state: the board's summary (`free`, `human`, `agent`, or `partial` when parts of it are held by different users) and who holds each console. Of a console the agent may not view, only its name, state and level are shown. A console's `state` is `connecting` while its port is being opened, `open`, `reconnecting` after the port was lost, `failed` when it has not opened within 10 seconds (benchhub keeps trying; `last_error` says why), `paused` while a flashing tool has it, or `closed` when the board is disconnected. |
| `status` | no | The same for one board. |
| `acquire_control` | — | Take control of the consoles in `consoles` (for example `["shell"]`), or of the whole board when `consoles` is left out. Atomic: the agent gets all of it or nothing. Fails with `[held]` if a person or another agent holds any of it (the error names the console and the holder), and with `[forbidden]` when the agent may not operate it, for example when it may only view the board or has `operate` on some consoles only (so it cannot take the whole board). An agent never takes control from anyone. Control an agent holds, on all its consoles together, is released after `agent_idle_release` (10 minutes by default) without a write. |
| `release_control` | — | Give control of the consoles in `consoles` back, or everything the agent holds on the board when `consoles` is left out. Releasing a console of a whole-board hold also gives up the board's own operations; the other consoles stay. |
| `connect` | the whole board | Open the board's ports: serial or SSH consoles and the J-Link. Boards start disconnected (`"connected": false`). Fails with `[in_use]` naming the board that uses the same serial port or J-Link; `take_over: true` disconnects that board first, unless someone else holds its control. |
| `disconnect` | the whole board | Close the board's ports, so another board profile or program can use them. Old output stays readable. |
| `console_read` | no | Without `since`: the latest output. With `since`: output after that offset, waiting up to `wait_ms` if nothing is new. Returns `next`. |
| `console_write` | its console | Send keys. C escapes: `\r` Enter, `\x03` Ctrl-C, `\x04` Ctrl-D, `\e` Escape. Set `literal` to send the text unchanged. |
| `console_expect` | no | Wait for a regexp in clean output. Without `since`, only new output counts. |
| `console_expect_send` | its console | Wait for a regexp and send a reply from inside the server the moment it matches. |
| `console_exec` | its console | Send a command line, skip the echo, wait for the prompt, return the output. Shells limit the length of a line (busybox to about 510 characters) and run what they keep; when the device echoes only part of the command, the result carries a `warning` saying so. Split long commands. A command may span several lines, such as a here-document that writes a script: the echo of every line is skipped and `output` holds what all of them printed. It writes nothing while an earlier command has not returned to the prompt (`console_busy`) or the shell shows its `>` continuation prompt (`continuation_prompt`); `interrupt: true` sends Ctrl-C first. A command that leaves the shell at `>` fails as soon as the output settles there, not at the timeout. |
| `console_break` | its console | Send a line break (`ms`, default 250, max 5000). |
| `console_send_file` | its console | Send a file to a bootloader over the serial line: `protocol` `kermit` (U-Boot `loadb`) or `ymodem` (U-Boot `loady`); `command` is typed first to start the receiver; `file_id` from an upload to `POST /api/v1/targets/<target>/files?name=…`, or `content_base64` with `file_name`. The call lasts as long as the transfer. See [file-transfer.md](file-transfer.md). |
| `serial_flash` (Serial flash group) | the whole board | Program a chip through its serial console with the console's flashing tool (esptool for ESP32), then reset it. `files`: each with `file_id` (or `content_base64` and `file_name`) and the flash offset `address`; `erase_all` wipes the flash first, or alone only erases. The console is closed while the tool runs; the result names the offset of the new firmware's output. See [esp32.md](esp32.md). |
| `console_set_lines` | its console | Set DTR and/or RTS. |
| `console_config` | its console | Change the baud rate. |
| `get_log` | no | Session log for a day: output, keys sent and by whom, control changes. |

Limits: waits default to 10 s and are capped at 120 s per call. A read returns at most 256 KiB (16 KiB by default).

While a call waits, benchhub sends a progress notification every 15 s. Without them a waiting call sends nothing until it ends, and Claude Code gives up on an HTTP request that sends nothing for about a minute ("The operation timed out."). A client's own limit per call still applies; in Claude Code that is `MCP_TOOL_TIMEOUT`, or `timeout` in the server's MCP settings.

### Calls made together

A client may run tools one after another even when the agent calls them together. Claude Code runs MCP tools in parallel only when they are read-only (`list_targets`, `console_read`, `console_expect`, …); a tool that changes a device waits until the calls before it have finished. A `console_expect_send` called together with the action that should trigger its pattern therefore waits out its timeout first, and the action runs afterwards. Instead:

- Act first, then wait from the offset the action returned. `console_write` reports where the output it causes starts; pass that as `since` to `console_expect`, and nothing printed in between is missed.
- When the reply must be instant, which is what `console_expect_send` is for, start the action with a delay so the expect is already waiting: for example `console_exec` with `cmd: "(sleep 3; reboot) &"`, or the same on another board that sends the frame you wait for, then call `console_expect_send`.

### Debug probe tools

For boards with a J-Link (`list_targets` shows `probe`). They take `target` only. Addresses and values are strings such as `"0x20000000"`.

| Tool | Needs control | What it does |
|---|---|---|
| `probe_status` | no | Probe state (`starting`, `ready`, `busy`, `error`), CPU state (`running`, `halted`, `unknown`), last error, the J-Link software in use and the flasher. With OpenOCD the CPU state also follows a chip that stopped by itself, at a fault handler's breakpoint or a watchpoint, within about a second. |
| `probe_flash` (Flash group) | the whole board | Program firmware, then reset and run it. Pass `file_id` from an HTTP upload, or `content_base64` with `file_name`. A `.bin` needs `address`. Nordic chips go through nrfutil when it is installed (files are converted to Intel HEX for it), others through J-Link Commander; with OpenOCD, OpenOCD's `program`. The reply ends with what the flasher reported: one line per nrfutil task, or the end of J-Link Commander's or OpenOCD's output. When nrfutil cannot identify the chip (`Unknown device family`), benchhub runs it once more after two seconds; the reply then shows both attempts and says so. |
| `probe_erase` (Flash group) | the whole board | Erase the whole chip. |
| `probe_reset` | the whole board | Reset; the CPU runs again unless `halt` is true. |
| `probe_halt`, `probe_go` | the whole board | Halt or resume the CPU. |
| `probe_read_memory` | no | `address`, `length` (up to 64 KiB). Returns a hex dump. benchhub does not halt the CPU for it: an Arm chip is read while it runs, an ESP32 only while halted. Memory the probe cannot read is an error, never zeros; with OpenOCD the error carries OpenOCD's reason (`Failed to read memory at 0x60000000`), and `probe_log` has the rest. |
| `probe_write_memory` | the whole board | `address`, `data` as hex bytes in memory order (`"efbeadde"` writes 0xdeadbeef). RAM and peripherals only; flash goes through `probe_flash`. A write that reaches flash, as the probe software's memory map marks it, is refused (`this is flash`): the chip would ignore it. |
| `probe_registers` | no | Core registers, by the core's own names: `r0`…`xpsr` on Arm (with OpenOCD also `msp`, `psp`, `primask`, `basepri`, `faultmask`, `control` and the FPU's), `pc`, `a0`…`a15`, `ps`, `exccause`, … on an ESP32's Xtensa core. The CPU must be halted. |
| `probe_write_register` | the whole board | `name` as `probe_registers` shows it, `value`. The CPU must be halted. |
| `probe_monitor` | the whole board | `command`: a J-Link GDB Server monitor command (`regs`, `memU32 0x20000000`, `reset 0`, …), or with OpenOCD an OpenOCD command (`reset init`, `mdw 0x20000000 4`, `wp 0x20000100 4 w`, …). Returns its output. |
| `probe_log` | no | The recent output of the J-Link GDB Server and of each flash or erase run (nrfutil or J-Link Commander), with their command lines, or OpenOCD's output; `lines` (default 60). The server logs each request and why one failed. |

If the board's firmware uses SEGGER RTT, its channel 0 is a console named `rtt`: use `console_read`, `console_write` and `console_exec` on it as on a serial port.

Uploading a large image first keeps it out of the agent's context:

```sh
curl -H "Authorization: Bearer <agent secret>" --data-binary @build/zephyr/zephyr.hex \
  "http://<bench-pc>:7300/api/v1/targets/<target>/probe/files?name=zephyr.hex"
# → {"id": "3f2a…", "name": "zephyr.hex", "size": …, "sha256": …}
```

Then call `probe_flash` with `file_id`.

### Power tools

For boards whose supply runs through a USB relay (`list_targets` shows `power`); see [power.md](power.md). They take `target`.

| Tool | Needs control | What it does |
|---|---|---|
| `power_status` | no | `on`, `off` or `unknown` (a relay that cannot be read back and has not been set since benchhub started; the board is most likely on). |
| `power_cycle` | the whole board | Off, wait (`off_ms`; default: the device's setting, usually 2000), on. With `expect` it then waits for that pattern in the console output from before the power went off, and with `send` replies inside the server the moment it matches; `console` and `timeout_ms` as in `console_expect_send`. Use this to stop in a bootloader: its autoboot window is shorter than the time until your next call. |
| `power_off` | the whole board | Off, until `power_on`. Do not leave a board off when you are done. |
| `power_on` | the whole board | On. |

`power_on` and `power_cycle` say where the console output after them starts (`since=N`); pass it to `console_expect` or `console_read`.

### Bluetooth LE tools

The bench PC's Bluetooth adapter connects to any device in range, as a phone would; see [ble.md](ble.md). The adapter belongs to the PC, not to a board, so every Bluetooth tool needs the agent's user to have the Bluetooth permission (the **Users** tab; off by default). Without it a call fails with `[forbidden]`. These tools belong to the bench, not to a target: they take the device's `address` from a scan instead (`C0:11:22:33:44:55`; lower case and `-` are accepted). A characteristic is named by `characteristic`, its UUID (short like `2a19` for the standard ones, in full otherwise), and by `service` too when two services have it.

A connection belongs to whoever opened it. "Owner only" below means another agent gets `ble_in_use`; a person may still disconnect it.

| Tool | Who | What it does |
|---|---|---|
| `ble_scan` | anyone | Listens for `seconds` (default 5, at most 30) and lists what advertises nearby, strongest first: address, name, RSSI, service UUIDs, manufacturer and service data. `name` (part of the name) and `service` (an advertised service UUID) narrow the list. |
| `ble_connect` | anyone | Connects to `address` and returns the connection with the device's services and characteristics, and what each allows (`read`, `write`, `write_without_response`, `notify`, `indicate`). Returns the same again when you are connected already. |
| `ble_disconnect` | owner only | Closes the connection. |
| `ble_connections` | anyone | Lists the open connections: address, name, owner, since when, last use, subscribed characteristics, and `next`. |
| `ble_read` | anyone | Reads a characteristic: `{"length", "hex", "text"}`; `text` only when the value is printable. |
| `ble_write` | owner only | Writes `hex` (for example `01ff`) or `text` (C escapes allowed); `no_response` writes without response. Says where the notifications after it start (`since=N`). |
| `ble_subscribe` | owner only | Turns the notifications (or indications) of a characteristic on, or off with `off`. |
| `ble_notifications` | anyone | Returns the notifications received from sequence number `since` on: `{"items": [{"seq", "time", "characteristic", "hex", "text"}], "next", "lost"}`. With `timeout_ms` it waits for the first when none has arrived yet; with `idle_ms` it then collects more until the device has been quiet that long (two minutes at most). The server keeps the last 1000 per device; `lost` counts older ones that were asked for. |

At most four devices are connected at once. A connection whose owner makes no Bluetooth call for 10 minutes is closed. A device that resets drops the connection; the next call on it says so, and `ble_connect` opens a new one. Subscriptions do not survive that.

## Boards of other hubs

When the bench's hub is linked to other hubs ([mesh.md](mesh.md)), the agent uses their boards through the hub it is connected to; its MCP setup does not change.

- `list_targets` lists this hub's boards, then the boards of every reachable hub that the agent may see there, named `hub/board`, each with `hub` and `path` (the hubs a request passes, ending with the board's hub). When a hub did not answer in time, or two hubs claim its name, the text ends with a line such as `unreachable hubs: lab-d (no_answer)`.
- Use the name exactly as `list_targets` shows it, for example `target: "lab-b/imx"`. A tool that takes a board's `target` is passed on to the hub that owns the board, and its answer comes back as that hub gave it: its texts, its `[code]` errors, its partial output. Names in the answer carry the hub, so a name copied from it reaches the same board again.
- That hub decides what the agent may do, with the same rules. The agent is `name@hub` there (`claude@lab-a`): it has the level a grant to its name gives it on the board, otherwise the board's level for users of other hubs, which is `none` (not found) unless the owner opened the board. Agents never get more than `operate` anywhere.
- Waits, `console_expect_send` and `power_cycle` with `expect` run on the owning hub, so a short autoboot window is still caught two hops away. Progress notifications keep coming while the call waits.
- The switches of both hubs apply: a group that is off on the agent's hub, or that the owning hub does not offer agents, fails with `[tool_off]` naming the hub (`the flash tools are turned off for agents on this hub`, `lab-b does not offer the flash tools to agents`). The agent's hub offers the groups of its own hardware and those the reachable hubs offer, as far as its own owner leaves them on: a bench without a probe offers the probe tools when a linked hub has one.
- Bluetooth is always the adapter of the hub the agent is connected to: a `ble_*` tool with another hub's board fails with `[bad_request]`. GDB and the admin API are not passed on either.
- If the link breaks, the call fails with `[mesh_unreachable]`. Wait and retry; do not look for the board elsewhere. Control the agent holds there is kept for a while (2 minutes by default) after the owning hub loses the link, so the agent can carry on when it comes back.

## Error codes

| Code | Meaning | What to do |
|---|---|---|
| `not_holder` | You do not hold what the call needs. The message says what: `call acquire_control with consoles ["shell"] (or for the whole board)` for a console tool, `this needs the whole board: call acquire_control without consoles` for `connect`, `disconnect`, power, probe and `serial_flash`. | Acquire that, then retry. |
| `held` | Someone else holds a console, or part of the board, that you need. The message names the console and the holder. | Do not take it; ask the human. Another console may still be free. |
| `revoked` | A human took the console (or the whole board) while your call was waiting. You keep the consoles that were not taken. A flash or erase is not stopped this way: it runs to completion and returns its result, and the chip is reset after a serial flash. | Stop, read the console, ask before acquiring again. |
| `forbidden` | Your access to this device, or to this console, does not allow the operation: for example you may only view the board, your grant covers only some consoles, or your user has no Bluetooth permission. HTTP 403. | Do not retry. Ask the board's owner for access. |
| `timeout` | The pattern or prompt did not appear in time. The message includes the output seen so far. | Read it; adjust the pattern or the timeout. After an `exec` timeout the command may still be running: send `\x03` and expect the prompt from the offset `console_write` returned. |
| `disconnected` | The board is disconnected: its ports are closed. | `acquire_control`, then `connect`. |
| `in_use` | Another connected board uses the same serial port or J-Link. The message names it. | Ask the human; `connect` with `take_over` switches. |
| `console_busy` | An earlier `console_exec` timed out and the console is not back at its prompt: the command may still be running. Nothing was written. The message includes the recent output. | Wait and call again, or stop the command: send `\x03`, or pass `interrupt: true`. |
| `continuation_prompt` | The shell shows `>`: it holds an unfinished line (unclosed quote, or a line it cut at about 500 characters) and would take new input as the rest of it. | Send `\x03`, or pass `interrupt: true`; shorten or fix the command. A device whose own prompt is `>`: set the console's prompt to match it, or pass `prompt`. |
| `not_connected` | The board is connected but its serial port is closed (unplugged, in use by another program). | Check the console's `state` and `last_error` in `list_targets`; `connecting` or `reconnecting` resolves within seconds. |
| `not_taking_input` | The device took nothing written to it for a few seconds, and the write was given up. Typically a USB serial port whose firmware only prints to it and never reads, such as ESP-IDF's secondary console on an ESP32's USB-Serial-JTAG port. | Type on the console the firmware reads (often the UART), or change the firmware to read this port. |
| `unsupported` | The port lacks the feature (for example break). | — |
| `not_found` | Unknown target or console, a board hidden from you (access `none`), or an unknown upload id. | Check `list_targets`; upload the file again. |
| `no_probe` | The board has no debug probe. | — |
| `tool_off` | REST: the owner has not turned on flashing or Bluetooth LE for agents; over MCP such tools are not offered at all. For a board of another hub, over MCP too: the group is off on this hub, or the board's hub does not offer it to agents; the message names the hub. | Ask that hub's owner to turn it on under **Settings → AI tools**. |
| `no_flasher` | `serial_flash`: the console has no flashing tool. | Use a console that `list_targets` shows with `flasher`, or ask the human to set one. |
| `flash_running` | `serial_flash`, `probe_flash` or `probe_erase` while the chip is being flashed already, or another probe tool while esptool has the chip; also `disconnect`, or `connect` with `take_over` on a device that shares the port, while esptool has it. One chip takes one flash at a time, whichever port or probe it comes through. | Wait for the other flash to end. |
| `transfer_running` | A file is being sent on this console; nothing else can be typed until it ends. | Wait for it. |
| `no_receiver` | `console_send_file`: the device never answered. | Stop in the bootloader and pass its receive command as `command`. |
| `transfer_failed` | `console_send_file`: too many retries, or the device cancelled. | Read the console; try a lower baud rate. |
| `ble_not_connected` | No Bluetooth connection to the device is open: never opened, the device reset, someone disconnected it, or it was unused for 10 minutes. The message says which. | `ble_connect`, then retry. |
| `ble_in_use` | Someone else opened this Bluetooth connection; `holder` names them. | Read only, or ask the human. |
| `ble_too_many` | Four Bluetooth devices are connected already. | Disconnect one of yours (`ble_connections`). |
| `ble_failed` | The request reached the device, and the device or the adapter failed it: for example a characteristic that needs pairing, or a device going out of range. The message has the adapter's words. | Retry; check that the device still runs (its console). |
| `ble_unsupported` | benchhub has no Bluetooth support on this system (macOS). | — |
| `no_power` | The board has no power switch. | Reboot it another way (`reboot`, `probe_reset`), or ask the human. |
| `probe_not_ready` | The probe is not connected (yet). The message has the reason, for example the J-Link software or OpenOCD is missing, the board is off, or benchhub lost its connection to OpenOCD and is starting it again. | Check `probe_status`; ask the human. |
| `debugger_attached` | A person's own debugger (GDB) has the probe. | Wait for the person; `probe_status` shows who. Consoles still work. |
| `target_running` | Registers need a halted CPU. | `probe_halt` first. |
| `mesh_unreachable` | A board of another hub: no route to that hub, or the link to it broke during the call. HTTP 502. | Wait and retry; do not look for the board elsewhere. Control you held there is kept for a while. |
| `mesh_conflict` | Two hubs claim that hub's name, so benchhub uses neither. HTTP 409. | Ask the humans to rename one of the hubs. |
| `mesh_busy` | Too many requests at once on the link to that hub. HTTP 503. | Retry shortly. |
| `mesh_loop` | A request came back to a hub it already passed, while the links were changing. HTTP 508. | Retry shortly. |

## Consoles that ask for a login

A board may ask for a user name and password on its serial console after every reboot. When the bench's owner has set up an automatic login for the console, `list_targets` shows `"auto_login": true` for it, and benchhub answers those prompts itself the moment they appear. Do not type the login; wait for the shell prompt:

```text
console_write   data: "reboot\r"                     → note "since"
console_expect  pattern: "root@\\S+:~# $"  since: <since>  timeout_ms: 120000
```

Without an automatic login you have to answer the prompts yourself with `console_expect_send`, and you need the password from the human.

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

Every tool has a REST endpoint under `/api/v1/targets/{target}`. For a board of another hub `{target}` is `hub%2Fboard`, the slash escaped, and the request is passed on to that hub like the tool call. `GET /api/v1/mesh/hubs` lists the other hubs with their `path` and `state` (`ok`, `no_answer`, `conflict`).

| Method and path | Body |
|---|---|
| `GET /api/v1/targets` | → the boards you may see, each with `your_level`, and each console with its own `your_level` |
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
| `POST …/consoles/{console}/flash` | `{"files": [{"file_id": "…", "address": "0x10000"}], "erase_all": false}` → `{"log", "reset", "reset_note", "next"}`; files are uploaded with `POST …/files` |
| `GET …/power`, `POST …/power/on`, `POST …/power/off`, `POST …/power/cycle` | `{"off_ms": 2000}` (cycle, optional) → the switch's state |
| `GET /api/v1/ble/scan?seconds=5&name=&service=` | → the advertising devices. The Bluetooth endpoints are the bench's, not under a target. |
| `GET /api/v1/ble/connections` | → the open connections |
| `GET /api/v1/ble/events?since=0&timeout_ms=25000` | → the Bluetooth activity after `since` |
| `POST /api/v1/ble/connect` | `{"address": "C0:11:22:33:44:55"}` → the connection with its `services` |
| `GET /api/v1/ble/devices/{address}`, `POST …/disconnect` | → the connection, or why it ended |
| `GET /api/v1/ble/devices/{address}/read?characteristic=2a19&service=` | → `{"length", "hex", "text"}` |
| `POST /api/v1/ble/devices/{address}/write` | `{"characteristic": "…", "hex": "01ff"}` or `"text"`, `"no_response"` → `{"ok", "written", "next"}` |
| `POST /api/v1/ble/devices/{address}/subscribe` | `{"characteristic": "…", "off": false}` |
| `GET /api/v1/ble/devices/{address}/notifications?since=0&timeout_ms=3000&idle_ms=` | → `{"items", "next", "lost"}` |
| `GET …/events?since=`, `GET …/log?day=&console=&limit=` | |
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

Errors use HTTP status codes (401, 403, 404, 408 timeout, 409 control or `mesh_conflict`, 501, 502 `mesh_unreachable`, 503, 508 `mesh_loop`) with a JSON body `{"error", "code", "holder"?, "resource"?, "partial"?}`; a refused control request names the `resource` (a console) and its `holder`.
