# Design

[简体中文](zh-CN/design.md)

benchhub runs next to the hardware and is the only process that opens it. Humans reach it from a browser; AI agents reach it over MCP. Both see the same byte stream. Who may write is decided by who holds control, and by the access a user has on the board.

```
board UART ── USB adapter ── bench PC: benchhub (owns the port)
                                 ├── web UI (xterm.js over WebSocket)   ← humans
                                 ├── MCP, streamable HTTP at /mcp       ← AI agents
                                 ├── REST at /api/v1                    ← scripts
                                 └── links at /mesh/v1/link             ← other hubs (Mesh)
```

## Targets, resources, drivers

A **target** is one board on the bench. A target owns **resources**:

| Kind | Interface | Drivers |
|---|---|---|
| Console | `stream.Port` (read, write, optional break / DTR / RTS / baud) | serial; SSH (a shell on the board over the network, host key pinned on first use); J-Link RTT channel 0 |
| Debug probe | `target.Probe` (flash, erase, reset, halt, go, memory, registers) | SEGGER J-Link; OpenOCD (ST-Link, CMSIS-DAP, ESP32 and others) |
| Power | `target.Power` (on, off; the target adds cycle) | USB relay boards: LCUS serial relays, USB HID relays |
| Bluetooth LE (of the bench, not of a device) | `ble.Adapter` (scan, connect; the connection reads, writes, subscribes) | the PC's Bluetooth adapter as the central: WinRT on Windows, BlueZ on Linux |

Control is held per console, plus one more resource, `board`, for the operations that act on the whole board: power, the probe, flashing over serial, connect, disconnect and GDB attach. Whoever holds a console may write to it and nobody else may; whoever holds the whole board (every console and `board`) may also switch the power, flash and use the probe. That rules out an agent flashing a chip, or cutting its power, while a human types on one of its consoles, and still lets an agent work in the Linux shell while a person types on the serial console. See [Writing: human-first control](#writing-human-first-control).

## Power

A power switch is one relay of a USB relay board, wired into the board's supply (`internal/drivers/relay`; wiring and setup in [power.md](power.md)).

- **Two boards.** An LCUS serial relay takes four-byte commands at 9600 baud and cannot be read back, so benchhub remembers what it set and reports `unknown` until the first command. A USB HID relay (`16c0:05df`) is driven with feature reports and read back; it is reached through `hid.dll` on Windows and `hidraw` on Linux, without cgo.
- **No port is held.** The relay is opened for each command and closed again. A relay that was unplugged needs no reconnect logic, and two device profiles of one board can share it; such profiles share one switch object, so they agree on the state.
- **Contact.** `contact: nc` (the default) means the supply runs through the normally-closed contact: power on is the idle relay, so the board stays on when benchhub is not running.
- **Rules.** Switching needs the whole board (whoever may operate the board needs control of every console, people take it on the fly when every resource is free or theirs, users who may only view see the state) and a connected device. A power cycle that loses control halfway still turns the power back on.
- **Bootloaders.** The MCP tool `power_cycle` can wait for a pattern and reply inside the server (`expect`, `send`), because the autoboot window is shorter than the time until an agent's next call.

Tests use `fakedev.Relay`, a simulated LCUS board on a pseudo terminal that cuts the simulated board's supply.

## Bluetooth LE

The bench PC's Bluetooth adapter is a tool of the whole bench. benchhub uses it as a central, so an agent can do what a person does with a phone, with any device in range (`internal/bluetooth`, driver in `internal/drivers/ble`; use in [ble.md](ble.md)).

- **A tool, not a device's resource.** Agents use Bluetooth to check devices being developed: a board on the bench, or a kit that was never added. v0.1.0 tied the adapter to one device, which had to be set up first, and allowed connecting only to that device. That kept agents away from strangers' devices but made every new device a configuration change. Now a connection is opened by address, taken from a scan.
- **Off for agents by default.** Reaching every phone, watch and lock in range is the owner's decision. The `ble` tool group is in `mcpserver.DefaultOff`. The REST API refuses agents with `tool_off` (`api.agentMayUse`) while the group is off, so hiding the MCP tools is not undone by calling the REST endpoints instead. The agent instructions say to connect only to devices the user asked about.
- **A permission per user.** The adapter belongs to the PC, so Bluetooth is not a level on a board. Each user has a `ble` switch (off by default); administrators always may. Every Bluetooth endpoint and tool checks it first and answers `forbidden` without it (`api.ErrNoBluetooth`). For agents the tool group must also be on.
- **A connection has an owner.** Whoever connects owns the connection. Only the owner writes, subscribes and disconnects. Others read, as anyone may read a console. A person may disconnect any connection, as people may take back control of a console. A device's control is not involved: Bluetooth uses none of a device's ports, so no device needs to be connected.
- **Named by address.** The adapter refuses a second connection to one address, so the address names the connection and an agent needs no connection ID to remember. `ble_connections` lists what is open, for an agent that lost track.
- **Bounded.** At most four connections. A connection whose owner makes no call for 10 minutes is closed, so a forgotten one does not hold a device that someone else needs. The reason is kept and returned on the owner's next call.
- **State lives in the server.** MCP is stateless, so the hub holds the connections. Notifications go into a bounded list (1000 per device) with sequence numbers, read like console output with `since`; a reader that fell behind is told how many it lost. `idle` collects a burst in one call.
- **Disconnects are findings.** When a device ends the connection, the hub records why and adds an entry to the Bluetooth activity log. Next to a board's console output, this shows a reset or a crash. The activity log is written to the session logs under `_bluetooth`, a name no device can have.
- **Library.** `tinygo.org/x/bluetooth` reaches WinRT and BlueZ without cgo, so the Windows build still cross-compiles. Its calls cannot be cancelled; the driver waits for them in a goroutine and stops waiting when the caller's context ends. The library does not pair, so neither does benchhub. macOS would need cgo, so it gets a stub and no Bluetooth page.

Tests use `fakedev.Radio` and `fakedev.Peripheral`: an adapter and devices in memory, with a battery level and a UART-style service that echoes what is written as a notification.

## Several consoles on one device

A target's consoles are a list: a board's serial console and an SSH shell, or two serial ports, belong to one device. Each console is held separately, and the whole board is all of them (see Writing: human-first control). The Consoles tab of the device page (`#/devices/<name>/consoles`) edits the list through one form: each console is a settings object, and switching consoles stores the form into its object first. The first console is the default for agents and the page. A console's ring buffer and saved passwords are carried over an edit by its name; when the Consoles tab renames a console the page sends the former name (`renamed_from`, never stored), so they follow the console. Two serial consoles of one device cannot name the same port.

## A person's own debugger

A probe's GDB server takes one debugger, and that is benchhub. `Probe.Attach` hands it over: benchhub closes its own connection, returns one for the person's GDB, and refuses every other probe operation with `ErrDebugger` until the release function reconnects it. `Target.ServeDebugger` wraps that in the control rules (attaching takes the whole board on the fly, for a person only: an agent, or a person without operate access to the board, is refused; losing any of it ends the session) and relays the bytes. On the fly never takes from anyone, so an attach is refused while anyone else holds any part of the board, also for a user who manages it. To debug anyway, that user first takes the whole board on purpose (**Take the whole board** in the page, behind a confirmation, Ctrl-] then `w` over SSH, or `benchhub take <device>`), then attaches.

Two ways lead there, and neither is an open port on the network, because the GDB protocol has no login and controls the chip:

- a loopback port per connected device with a probe (`internal/app/debug.go`), for the person at the bench PC. It is the one place that needs no sign-in, as the owner decided: GDB cannot sign in, so a connection attaches as the board's holder when that is a person of this hub (kind `human`, no origin) holding the whole board, and as the reserved actor `local` (`auth.LocalAdmin`) in every other case (`Target.ServeLocalDebugger`); any program on the machine can use the port. `local` takes the board on the fly, so it is refused while an agent, a user of another hub or a console-only holder has any of it: nobody is named for a debugger they may not have started, and no hold grows. It is `127.0.0.1` only, and a device's **GDB port for people** of `-1` closes it;
- a `direct-tcpip` channel in `internal/sshserver`, for everyone else, as the actor they logged in as. The SSH server forwards to the host name `gdb` of the device named by the SSH user and rejects every other destination.

## Tool groups

The MCP server is stateless, and `mcpserver.Handler` picks the server for each request: one per set of tool groups, built on first use. `internal/app` computes the set from the configuration (a group needs its hardware, on some device or for Bluetooth on the system, and must be on: not in `mcp_tools_off`, or in `mcp_tools_on` for a group that is off by default), so adding a device or changing the setting needs no restart. The instructions are assembled from the same groups. A tool that is not offered is not registered, so it cannot be called either.

Most groups only save context, so turning one off leaves the REST API alone. The flash groups (`flash`: `probe_flash`, `probe_erase`; `serial_flash`) are a safeguard instead: each is off unless listed in `mcp_tools_on`, and while it is off `internal/api` refuses an agent's token on its routes with `tool_off`. Otherwise an agent could reach around the missing tool with its token.

## Automatic login

A serial console may carry a `login` section: up to three regular expressions with the answer to each (`wake_prompt` → Enter, `user_prompt` → the user name, `password_prompt` → the password). `target.RunLogin` runs next to a connected device's consoles, follows each such console's ring buffer and types the answer when a pattern matches the output since it last typed. Boards that ask for a login after every reboot then need nobody to type, and an agent that reboots a board only waits for its shell prompt.

- **It acts as the bench, not as the holder of control.** The login is set up by the bench's owner; it works whoever holds the board, or nobody.
- **Only new output counts.** A prompt that was on screen before the device was connected may be stale, and a user name typed into a shell would run as a command.
- **The password answers only its own login.** With a user name prompt configured, a password prompt is answered only within 30 seconds after benchhub sent the user name: `su`, `sudo` and `passwd` print the same words.
- **It gives up.** After three logins within a minute it stops and says so in the timeline; a wrong password would otherwise hammer the board or lock the account.
- **The password stays on the bench.** It is in `benchhub.yaml` like an SSH console's password, is never sent to the web UI (only `password_set`), and is not written to the timeline or the session log's sent bytes; the board does not echo it either.
- It stays out of a running file transfer.

## Flashing over a serial port

Chips that are programmed through their UART (Espressif's, with esptool) have no probe to hang a driver on, so the flashing tool belongs to a serial console: `target.ConsoleSpec.Flasher`. Use is in [esp32.md](esp32.md).

- **The tool needs the port to itself.** `stream.Console.Suspend` closes the port and keeps `Run` from reopening it until the tool is done; `target.SerialFlash` marks the console as busy the way a file transfer does, so nothing can be typed meanwhile, and gives the port back whether the tool worked or not.
- **benchhub resets the chip, not the tool.** The tool is told to leave the chip in its bootloader. Once the port is open again, the `Flasher` pulses the modem lines, so the boot log is in the ring from its first line.
- **`target` does not know esptool.** It sees the `Flasher` interface; `internal/app` builds one from `internal/drivers/esptool`, which only finds the program, builds its arguments and collects its output.
- **Control as for power**: the caller needs the whole board. Like a probe flash, the tool runs to completion when control is taken back or the caller goes away (a dropped request or mesh link), because stopping it would leave the chip half-written; `target.SerialFlashLimit` (30 minutes) bounds it. The chip is reset when the tool is done, also under whoever took control meanwhile. The tools for it are in a group of their own that is off by default, as flashing through a probe is.
- **Nothing else opens the port meanwhile.** Since control no longer stops the tool, `Disconnect`, `Yield` (a sibling device on the same port connecting with take over) and `BeginClose` (editing or removing the device) refuse with `ErrFlashing` while a serial flash runs. The other way round, a disconnect under way keeps a new flash from starting (`not_connected`), and so does an edit or removal of the device. `internal/app` refuses to install an update while any flash runs, and from that check until the restart new flashes are refused with `ErrUpdating` (`409 updating`) through `Target.SetFlashGate`. The one thing that stops the tool is benchhub stopping: the flash's context ends with the app's (`Target.SetLifetime`), so esptool does not outlive benchhub and write the chip under the next start's console; the timeline says the chip may be half-written.

## File transfer to a bootloader

`internal/xfer` sends a file over a console with Kermit (U-Boot `loadb`) or YMODEM (U-Boot `loady`); use and limits are in [file-transfer.md](file-transfer.md).

- **Only a `Link`.** The package sees a writer and a byte reader with a timeout. `target.SendFile` makes one from a console: writes go to the port, reads come out of the ring buffer from the offset the transfer started at. So the transfer is visible to everyone watching, and needs no second reader on the port.
- **Kermit as U-Boot takes it:** stop-and-wait, block check 1, `#` quoting of control characters, no 8th-bit or repeat prefixes, long packets only when the receiver offers them (U-Boot 1.1.3 does not).
- **Owning the input.** A transfer takes the console's input for its duration: other writes fail with `transfer_running`. It runs under the holder's context, so a person taking control back stops it, and the receiver is told to give up (Ctrl-C for Kermit, CAN for YMODEM).
- **Not in the session log.** The file's bytes bypass the TX log; the timeline records the file, its size and the speed.

The receiving sides (`ReceiveKermit`, `ReceiveYmodem`) behave like U-Boot's and serve the simulated board's `loadb` and `loady`.

## Debug probes

The J-Link driver (`internal/drivers/jlink`) runs the SEGGER programs the user installed; benchhub ships no SEGGER files. They are found in the configured folder, on `PATH`, or in the usual install folders (newest version first).

- **A J-Link GDB Server per probe** runs for as long as the device exists, started with `-nohalt -localhostonly` and free localhost ports. benchhub talks the GDB remote protocol to it: `monitor halt/go/reset` for run control, `m`/`M` packets for memory, `g` (then `p` for the rest) and `P` for registers (names and order from the server's target description). Memory reads do not halt the CPU. The server's output and the flasher's are kept (64 KiB) for `probe_log`, and `probe_monitor` passes monitor commands through. If the server dies (probe unplugged, board off), it is restarted every few seconds; the error shows in the UI.
- **The RTT telnet port** of that server is a console named `rtt`. The banner J-Link prints on every connection is removed. Input is sent 8 bytes at a time, because the firmware's RTT down buffer holds only 15 and J-Link drops what does not fit. A new connection takes input only after a second: J-Link accepts the connection before it has found the firmware's control block and drops what is written until then.
- **Flashing and erasing** stop the GDB server, run the flasher, and start the server again. The flasher is J-Link Commander (a script: `r`, `h`, `loadfile`, `r`, `g`; or `erase`), or for Nordic chips Nordic's nrfutil when it is installed (`device program` with `chip_erase_mode=ERASE_RANGES_TOUCHED_BY_FIRMWARE,reset=RESET_SYSTEM`, or `device erase --all`). Through a pipe nrfutil prints nothing unless it runs with `--json`; benchhub passes it and turns each finished task into a line such as `<probe serial number>: Programmed` (nrfutil names a task after its probe), or the task's error when it fails. nrfutil takes Intel HEX only, so `internal/firmware` converts `.bin`, ELF and S-record files. nrfutil programs the nRF54L with old J-Links (a V9 with 2021 firmware) where J-Link Commander's flash loader times out. A flash is not cancelled when a human takes control back: stopping halfway would leave the chip half-written.
- **Firmware files** arrive over `POST …/probe/files` or inline in `probe_flash`. They are stored by content hash under `uploads/` next to the configuration; the 30 most recent are kept.

Probe operations need the whole board: agents must hold it; people take it on the fly when every resource is free or theirs; a user with only `view` access can only read memory, registers and the status. Every change (flash, erase, halt, register and memory writes) goes into the timeline.

### OpenOCD

`internal/drivers/openocd` is the second probe driver, built the same way: it keeps an OpenOCD running as a GDB server and talks to it with `internal/drivers/gdbrsp`. What differs:

- **Start-up.** OpenOCD gets the adapter's and the chip's scripts and one `-c` per command: `bindto 127.0.0.1`, a free `gdb_port`, the telnet and Tcl ports disabled, then `init`. Nothing of it listens beyond the machine.
- **It halts on attach.** OpenOCD halts the CPU when a GDB client connects; the driver resumes it at once, so connecting a device does not stop the board.
- **Everything goes through the one connection.** Reset, flashing (`program`, or `program_esp` for ESP32 chips) and erasing are OpenOCD commands sent as GDB monitor commands, so OpenOCD is not stopped for flashing as the J-Link GDB Server is.
- **RTT** comes from OpenOCD's own RTT server and is not offered for ESP32 chips.
- **A dropped connection is a restart.** OpenOCD closes a GDB connection after some protocol errors and goes on running. `gdbrsp` reports a broken connection as `ErrConnection`, never as a reply; the driver then takes the client out of use, shows why, and restarts OpenOCD through the same path as a debugger that could not hand the probe back.
- **Flash is not memory.** `gdbrsp` reads the server's memory map, as GDB does, and refuses memory writes into flash regions: OpenOCD would accept them and the chip ignore them.

Both drivers have the same operations; `internal/app` holds either behind one small interface and adapts it to `target.Probe`.

Tests use `internal/fakejlink`: the test binary, started under the SEGGER program names, acts as a GDB server with RAM, flash and registers, an RTT port, and a Commander that writes the flash image the server serves.

## Reading: one ring, many cursors

Each console keeps a ring buffer (4 MiB by default). Every byte the board sends gets an absolute offset. Readers never consume data. Each reader keeps its own cursor and asks for "everything after offset N":

- the browser streams from the offset where it connected (plus 64 KiB of history);
- an agent calls `console_read` without `since` to see the latest output, then passes the returned `next` to follow along;
- `console_expect` and `console_exec` scan from an offset without disturbing anyone else.

When a reader falls more than a ring behind, the read reports how many bytes were `lost`. Nothing is skipped silently.

Agents get text with ANSI escape sequences, carriage returns and other control characters removed. Matching runs on that clean text, while results still point at raw offsets.

## Writing: human-first control

Each resource of a target (a console, or `board`) is free or held by one named user (`target.Actor`: kind and name), a `human` or an `agent`; the target as a whole is `free`, `human` or `agent` when one user holds all of it, and `partial` when anything else is held (`target.Control`, in `internal/target/control.go`; the design is in [the per-console control spec](superpowers/specs/2026-12-05-console-control-design.md)). What a user may do on a target is a level, decided by the board's owner in `access` (`internal/target/access.go`):

| Level | Allows |
|---|---|
| `none` | nothing: the board is hidden, and reported as not found |
| `view` | reading consoles, status and logs |
| `operate` | also acquiring control of what is free and writing to the consoles granted |
| `manage` | also taking control of a resource from whoever holds it |

- **Where the levels come from.** A board's `access` has a `default` for every signed-in user of this hub, a `mesh` level for users of other hubs (default `none`; see Mesh) and `grants` per user, each optionally limited to some consoles. Without an `access` block the default is `view`. Administrators have `manage` everywhere. Agents are capped at `operate` and are never administrators, because taking control from a person is a person's decision. A grant limited to some consoles lets the user write there only: operations on the whole board (power, flashing, reset, connect, disconnect, a debugger) need `operate` on the board **and** on every console, so a grant that lowers one console to `view` also keeps its user from taking the whole board. Grants are edited from either side: a device's `access` (`GET`/`PUT /api/v1/admin/targets/{name}`, which carries `access_revision`) or a user's grants on every board (`GET`/`PUT /api/v1/admin/users/{name}/grants`, a body of `{"grants": [...], "revision": "..."}`). A save sends back the revision it loaded and is refused with `409 conflict` when the grants changed meanwhile, so one editor does not undo another's change. A device save that carries `access` without `access_revision` is refused with `409 conflict` too; one that leaves `access` out keeps the device's access. A save of a device that does not exist is `404 not_found`.
- **Policy lives in `target`.** `Acquire`, `Session` and the write operations check the level and fail with `ErrForbidden`; `api` and `mcpserver` only translate it, to `403 forbidden`. `Status` carries the caller's highest level as `your_level`, and each console the caller's level on it; of a console the caller may not view only the name and state are shown, and the page does not open its stream. A board whose level is `none` is left out of listings and answered as not found, so its existence is not revealed.
- Reading needs `view` on what is read (`MayRead`): a console's output, its lines in the session log and its stream need `view` on that console; the probe, the power switch and the board's own events need `view` on the whole board. Seeing a board because of one console's grant does not show the rest of it.
- Events that name who holds what (changes of control, a refused debugger) carry the resources they are about (`Event.Resources`, never sent; `resources` in the session log) and are shown, in the timeline, the WebSocket and the session log, only to those with `view` on each console named (`MaySee`). An event about `board` needs `view` on every console, or on the board itself when it has no consoles, as `ControlFor` hides a whole-board holder from someone who may not watch every console.
- Open browser streams and SSH sessions act as their user is configured at each message, not as when they opened: a demoted or removed user loses the rights at once, and a removed user's stream ends.
- **Resources.** A console's resource is named after the console; `board` cannot be a console name (a config that has one fails to load). `board` is only ever held together with every console: it cannot be acquired alone, and whoever loses any console of a whole-board hold loses `board` with it and keeps the other consoles.
- **Acquire** (`Acquire(actor, consoles)`; leaving out `consoles` means the whole board) is atomic: the actor gets every resource asked for or nothing changes. Free resources go to anyone allowed. A resource held by someone else is taken only by someone with `manage` on that resource, and the board's `manage` covers every resource while a grant limited to some consoles covers those consoles only. An agent never takes from anyone. Otherwise a `HeldError` names the first resource refused and its holder.
- **Release** (`Release(actor, consoles)`; no `consoles` releases everything the actor holds on the board). Releasing one console of a whole-board hold also gives up `board`.
- **What an operation needs.** Console operations (write, `exec`, `expect_send`, break, send file, lines, console config) need that console. Power, every probe write, `serial_flash`, connect, disconnect and GDB attach need the whole board.
- **Agents** must call `acquire_control`, with `consoles` for the ones they use or without for the whole board, and it only succeeds on what is free. The error of a tool that lacks control says what to acquire.
- **People** acquire on the fly: typing takes only that console, when it is free; the power, probe and flash buttons and a GDB attach take the whole board when every resource is free or theirs. On the fly never takes from anyone. Taking from someone is an explicit click by someone with `manage`: **Take control** for a console, **Take the whole board** (behind a confirmation that names who loses what) for the board. Keystrokes never take control from anyone by accident.
- Someone with `manage` can take a resource at any time, including from an agent. Someone with `operate` waits until it is released. Every agent call that is waiting on that resource fails at once with `revoked`; the holder's other consoles stay theirs.
- Each holder gets a context per resource that is cancelled when that resource is lost. Device operations that write (`exec`, `expect_send`) run under the context of the console, and whole-board operations under all of them, so a session ends when the holder loses any resource it needs.
- **Status** (`Control`) is `{state, holder?, since?, consoles: [{name, state, holder?, since?}]}`, one shape for the REST API, the WebSocket, MCP and the page. Releasing a console the board does not have (or `board`) is `not_found` over REST and MCP, since `Release` would quietly ignore a typo. The timeline names what changed: "acquired control of shell", "acquired control of the whole board", "took control of uart from agent:x", "released control of shell".

## Connecting

A device starts disconnected, also after a restart: its consoles and its J-Link are built but not run, so benchhub opens no port by itself. `Connect` runs them (a serial or SSH console opens and keeps retrying; the J-Link GDB Server starts), `Disconnect` stops them and the GDB Server exits. Old output stays in the ring and stays readable; writes, `expect`, `exec`, break and probe operations fail with `disconnected`.

- Agents must hold the whole board to connect or disconnect. People may do it while nothing on the board is held by someone else, without taking control, so they can connect a board for an agent. Nobody may while someone else holds any resource of it. A user needs `operate` on the whole board; `view`, and a grant limited to some consoles, never are enough.
- Several devices may name the same serial port or J-Link (profiles for different boards). Connecting one whose port another connected device uses fails with `in_use` and that device's name. With `take_over`, those devices are disconnected first, unless someone else holds their control. A J-Link without a serial number counts as any J-Link.
- A serial console with `usb_serial` is found by the serial number of its USB adapter each time its port is opened, because port names follow the order adapters are plugged in. `port` is then the name the adapter had last: it is saved again when the adapter turns up elsewhere, and it picks the port when several have the same serial number (cheap adapters share one; an adapter with several ports has one for all). An adapter that is not plugged in is an error; benchhub does not open `port` instead, which could be another board. Two consoles with different serial numbers never count as the same port.
- Editing a connected device reconnects it with the new settings (unless its new port is in use); an edited disconnected device stays disconnected.

## Catching short windows

Bootloaders often give one or two seconds to interrupt autoboot. A round trip through the network and a language model can miss that. `console_expect_send` registers the pattern and the reply inside the server. The reply goes out the moment the pattern appears in the stream.

## Running commands

`console_exec` takes the current end offset, sends the command and the console's newline, and waits for the end of the echoed line. It then waits for the prompt regexp and returns the clean text in between. Each console has a default prompt in the configuration, and callers can override it per call.

## Timeline and session log

Every control change, agent write, break, exec, `expect_send` and port state change is an event in the target's in-memory timeline. The browser shows it, so a human can see exactly what an agent did.

The same events, plus every received line and every write, are appended to a JSON-lines session log: `logs/<target>/<YYYY-MM-DD>.jsonl`. Each write records who sent it. Agents can read the log with `get_log`.

## Configuration and device management

The first start writes a configuration with no devices and no users: `benchhub.yaml` next to the executable, or `./benchhub.yaml` if one exists. After that the web UI manages devices:

- the admin API (`/api/v1/admin/*`) adds, changes and removes devices, changes settings, and manages users, their tokens and their access to boards;
- every change is validated (`config.NormalizeTarget`) and then written atomically to the file with mode 0600.

Devices change at runtime. The target registry is mutable, and `internal/app` handles the consoles:

- **Add:** build the device's consoles, disconnected.
- **Edit:** stop the old consoles and wait for them to release the port, then build the new ones, and connect them if the device was connected. The timeline and the console history (the ring) carry over, so the browser keeps its scrollback. Whoever held control loses it (`removed`).
- **Remove:** stop the consoles and close the target. Pending calls fail with `removed`, and the session logs stay on disk.

Browsers watching a device that changes get a `reload` message and reconnect.

## Idle release

A holder who stops working would otherwise block everyone else indefinitely. Every write, break and line change refreshes the holder's activity time, on all the resources they hold on that board; an operation in flight counts as activity. A loop releases everything a holder has on the board together after `idle_release` without activity for people, or `agent_idle_release` for agents (both default to 10 minutes; `0` disables it) and records a timeline event. Agents are released too, because a person with only `operate` cannot take control from them, and an agent that forgot `release_control` would block the board.

## Updates

Releases are GitHub releases (`docs/releasing.md`), so the updater needs no server of its own. `internal/update` asks GitHub's REST API for the latest release (60 requests an hour are allowed without a token; benchhub asks once a day, and when the administrator clicks), downloads the archive named for this platform, and checks it against the release's `SHA256SUMS` before unpacking. The program is replaced by renaming: the running file becomes `benchhub.old` (Windows lets a running program be renamed, not deleted) and is deleted on the next start; if the new file cannot be moved in, the old one is put back.

`internal/app` only looks by itself. Installing is an administrator's decision, through `/api/v1/admin/update/install`; other users and agents are refused like the rest of the admin API. A build made from a release, as `git describe` names it (`v0.2.8-2-ga925d8a`, `v0.2.8-dirty`), counts as that release: a later release replaces it, the same one does not. Any other development build (`dev`, a bare commit) shows the latest release but does not install it. After the program is replaced, `cmd/benchhub` shuts down as for Quit and runs the new file: `exec` in place on Linux and macOS, keeping the process ID for service managers; a new process on Windows. It passes on the devices that were connected, which the new process connects again, because benchhub otherwise starts with every device disconnected.

## Mesh

Hubs can be linked, so that a board of another hub is used as `hub/board` (use and trust model in [mesh.md](mesh.md); the design in [the phase 3 spec](superpowers/specs/2026-12-05-hub-mesh-design.md)). The hub the board is plugged into stays its only arbiter: the REST and WebSocket API is the wire protocol, and the owning hub serves a forwarded request with the same handlers, and so the same access and control checks in `target`, as a local one. Other hubs only carry it.

- **Identity.** A hub has an Ed25519 key, made on its first start and kept as `mesh.key` (`json:"-"`, never in a page, log or error). Its ID is the first 16 bytes of the SHA-256 of the public key, 32 hex digits, shown in groups of four. `(*Config).EnsureMeshIdentity` makes the key and a default name from the host name; `LoadOrCreate` and the CLI call it, `Load` never does, so a read does not invent a key. The mesh section always exists, so every hub accepts handshakes and records requests.
- **Names.** A hub has a name (`^[a-z0-9][a-z0-9-]{0,31}$`, so never a user name or a board path), which is only what it calls itself; the ID is its identity. A link is keyed by the other hub's ID and learns its name (`Options.OnLinkName`), which `sameLink` ignores so saving it does not restart the link. `api.SplitName` splits a target argument: a bare name, or this hub's own name as the prefix, is a local board and never leaves the hub; the "one board, name optional" rule counts local boards only.
- **The link** (`internal/mesh/link.go`, `handshake.go`). `GET /mesh/v1/link` on the public port, upgraded to a WebSocket; inside it mutual TLS 1.3 (protocol 2) where each side presents a self-signed X.509 certificate of its key. The acceptor requires one Ed25519 leaf and takes the dialer's ID from it; the dialer skips chain checks and instead fails unless the leaf's ID is the link's ID, before it sends anything. Then one JSON line each way (at most 1 KiB): the dialer's `{name, web_port, proto, version}` (the ID is never in the JSON; `web_port`, in both lines, is 0 when the web listener is on loopback only and the other hub is not on this machine, since it could not dial back there) and the acceptor's result, `accepted`, `pending` or `refused` with a reason. The acceptor decides in order: its own ID, a malformed name, its own name, another protocol, an ID in `mesh.ignored` (all refused); no link with that ID (pending, and the ID becomes a request); the link is off (refused); otherwise accepted. Only `accepted` goes on to a yamux session (keepalive every 15 s, a 256 KiB window per stream, at most 256 streams). The dialer's first stream is the control stream (newline-delimited JSON: `hello` with the mesh protocol version, routes, withdrawals); every other stream carries one HTTP/1.1 exchange, which may upgrade to a console WebSocket. Failed handshakes and new requests are throttled per remote address (`auth.LinkTurn`, the login throttle). Two live links that present one name are refused at `register`, and the refused side backs off. A link with an address dials, with backoff from 1 s to 60 s; a pending answer is asked again every 5 s for 10 minutes, then every 30 s. Addresses tried in order: the configured one, the source IP of the last session from that ID with the web port it presented, and the four newest discovery heard for that ID. When both dial, the link dialed by the lower ID stays. A change to a link's users does not restart it (`sameLink` compares ID, address and off). Only a link's live session serves claims: a session that lost to a duplicate, or was detached, speaks for nobody while it closes.
- **Requests** (`pending.go`). An unknown ID that completes TLS is a pending request kept in memory: ID, name, address, first and last attempt. At most 16, at most 2 per source IP, expiring 15 minutes after the last attempt; a new one counts as a failed handshake for the throttle. Accepting creates the link with the chosen users and dials the requester at once; ignoring adds the ID to `mesh.ignored`, which holds at most 256: when it is full, the ID ignored longest ago is dropped. Adding an ignored ID by hand (page, REST or `benchhub link add`) lifts the ignore.
- **Discovery** (`discovery.go`, with the socket options in `discovery_unix.go` and `discovery_windows.go`). Fixed UDP port 7300 with `SO_REUSEADDR`. A hub broadcasts `{magic, v, id, name, web_port, version}` at start and about every 30 s to 255.255.255.255 and each interface's broadcast address; receivers drop anything malformed, read at most 512 bytes and take the host from the packet's source, never from a field. The nearby list expires entries after 90 s and holds at most 64, at most 2 per source IP (a host's newest), so one host announcing made-up IDs or ports cannot fill it. An announcement wakes a waiting link only when it brings a source IP not yet heard for that ID, so repeats cannot cut a link's backoff. It runs only while the web server listens on a non-loopback address (`Node.SetWeb`, called by the app when it listens and when the listener moves) and `mesh.discovery` is not false; a failed bind is logged once and does not stop the hub. It is a hint only: trust comes from the key. The page adds a nearby hub only through the same confirmation as a request (full ID to compare, users, the grant warning), without the address it was heard at, and marks a nearby name that another hub also presents.
- **Routing** (`routes.go`, a pure table). Hubs announce hubs, not boards, so a board hidden from users of other hubs is not even named. A route is a path vector (as BGP's AS path) with the origin's ID, its MCP tool groups and version. A route whose path holds this hub, or is longer than 16, is dropped, and a neighbour may send at most 256. The best route per name is the shortest path, ties to the neighbour whose name sorts first, so every hub decides alike. Changes are sent in batches every 200 ms, the full table when a link comes up and every 5 minutes; a link that goes down withdraws what it announced. When two IDs claim one name anywhere, the name is in conflict and requests for it fail with `mesh_conflict`, so a user never lands on the wrong board. The origin's own route also carries its directory (`directory.go`): its users' names and kinds (`users`, the first 256 by name, polled from the app every second through `Options.Directory`), its last 64 user renames (`renames`, `{seq, from, to}`) and `dir_version` (`mesh.directory_version`, which `config.Save` advances on every save), signed with the hub's mesh key together with its name and ID (`key`, the public key, and `sig`). Routes themselves stay unsigned; the signature binds only the directory to the ID, whose hash the key must give. A receiver drops a directory that is unsigned, fails the signature, or is not as `cleanUsers`/`CleanRenames` would make it, and keeps the route. A verified directory is passed on unchanged, and for each ID the newest version any neighbour sent is used and passed on, so a neighbour sending an older one cannot hold a newer one back. The fields are optional, so a hub of an older version still parses the route, and drops them when it passes it on. An announcement gives the directories at most three quarters of the 256 KiB control line, leaving out those of the farthest hubs first; their routes still go. Each route keeps the size of its directory from when it was checked, and the table counts its changes, so a link's writer builds an announcement only when something changed. `Node.Directory` lists each ID with a verified directory once, under the name its newest directory gives, with its users filtered by the `users` list of the link its best route came through.
- **Requests.** Three roles: the **edge** (the hub the user signed in to), **transit** hubs and the **owner**. Inside the auth middleware, `api.Server.forward` sends `/api/v1/targets/{hub/board}/…` with `httputil.ReverseProxy` over `Remote.Transport(principal, hub)`, the console WebSocket likewise; the edge's own `agentMayUse` runs first, so an edge whose owner keeps flashing off for agents keeps it off everywhere. `/api/v1/admin/…` is never forwarded. The transport sets `Benchhub-Mesh-To`, `-User`, `-Kind`, `-Origin` and `-Via`; the public port deletes these headers from every request, so a browser or an agent cannot send them. Each hop checks that the link it came from may speak for the user (the link's `users`), that `Via` does not hold itself (`mesh_loop`), and passes a request for another hub on to its next hop. At the owner, `auth.Remote` builds the principal (`Actor.Origin` set, kind from the owner's own user list for a known name, never `Admin` or `BLE`) and `api.Server.MeshHandler` serves it: an allow list of the board routes, the console WebSocket, `GET /api/v1/targets` and `/mcp`, without login, tickets, admin, settings, updates, ports, relays or Bluetooth. Its replies name boards `lab-b/imx`, so a name copied from a reply reaches the same board again. A mesh stream's `RemoteAddr` is never loopback, so `auth.IsLocal` cannot be true for it.
- **Access.** `target.Level` gives an actor with `Origin` set the board's `access.mesh` (default `none`) instead of `default`, and agents stay capped at `operate`. A grant names the hub of its user: a plain name matches only a user of this hub (`Origin` empty); an actor with `Origin` set matches `name@<Origin>`, or else `name@*` (any linked hub). `Origin` is the hub the user signed in to, also across hops. `config.CheckGrantUser` checks the three forms, and `config.CheckAccess` refuses `name@<this hub>`. A configuration from before (no `grants_by_hub`) has its grants to names that are not users of this hub rewritten to `name@*` once, at load, which keeps their old meaning; links' `users` lists keep plain names.
- **Renames that follow.** `config.RenameUser` appends each rename to `mesh.renames` (seq only grows; the newest 64 kept). The node calls `Options.OnDirectory` after every change of the route table, which wakes the app's `followLoop` (it also looks every 2 s, so a newly added grant is followed). `followHubs` hands the hubs with a verified directory and not in conflict, and every ID and name the route table has (`Node.Routed`), to `config.FollowHubs`. It ignores a directory older than `mesh.seen_versions[id]`; works out all hub renames (a known name in `mesh.known_hubs` that differs from the signed one) from one snapshot, drops a move whose old name another ID was known by or is reached under, or whose new name another ID has or ends with, and moves each grant at most once; then applies the renames newer than `mesh.applied[id]` in seq order (a lower last seq changes nothing). Skipped moves are logged once each. Only hubs that a grant names are remembered, which bounds what a neighbour can make this hub save; a hub met for the first time starts at its latest seq. The change goes through `changeUsers` (checks, save, access applied, under the app's lock), and each grant moved is a mesh activity entry. `GET /api/v1/admin/mesh/users` (`App.MeshUsers`) lists this hub's users and the reached hubs' users for the Access tab.
- **Listing.** `GET /api/v1/targets` on the edge returns this hub's boards, then asks every reachable hub for the boards this user may see, concurrently, waiting 3 s for each, with each answer cached 2 s per user and concurrent requests coalesced (`api.Fanout`). Each entry is an `api.Board`, a status with `hub` and `path`. Hubs that did not answer or are in conflict are in `GET /api/v1/mesh/hubs`.
- **MCP.** A receiving middleware in `internal/mcpserver/mesh.go` looks at the raw arguments of `tools/call` for a tool this hub knows to take a `target`. For another hub's board it refuses the `ble` group, and groups that are off at the edge or not announced by the owner (`tool_off`, naming the hub), rewrites `target` to the bare name and posts one `tools/call` to the owner's `/mcp` over the transport, with MCP `2026-07-28`, which needs no handshake. The owner's mesh MCP handler takes the principal from the request context and is built from the owner's groups; its result comes back unchanged. `list_targets` merges the boards like the REST list and ends with the hubs that did not answer. An edge offers the tool groups of its own hardware and those reachable hubs announce, as far as its own owner leaves them on.
- **Backpressure.** Nothing is buffered but the owner's ring. Every hop copies a stream with a fixed buffer and yamux gives each stream its own window, so a slow reader pushes back to its own cursor in the owner's ring and nobody else waits; a reader that falls a ring behind gets `lost`, as locally.
- **Failures.** No route or a broken stream is `mesh_unreachable` (502) at the edge; at the owner the request's context ends. The node remembers since when each hub has been unreachable (`Node.Lost`); `internal/app`'s grace loop calls `Target.ReleaseWhere` for actors of a hub lost for longer than `mesh.holder_grace` (2 minutes, at most 1 hour), which releases what they hold with a timeline entry; it does the same at once for holders of a linked hub whose link's `users` no longer allows them. `target` knows nothing about links.
- **Audit.** The owner's session log is the record; the actor carries its origin (`alice@lab-a`). Edge and transit hubs log no operations. Each hub writes its mesh activity (links up and down, refused handshakes and claims, link requests, discovery problems, conflicts, holders released) to `logs/_mesh/<day>.jsonl`, shown in Settings → Mesh.
- **Administration.** `GET`/`PUT /api/v1/admin/mesh` (name, ID, discovery, holder grace, links, hubs, `pending` requests, `nearby` hubs), `POST /api/v1/admin/mesh/links` `{id, address?, users?}`, `PUT`/`DELETE /api/v1/admin/mesh/links/{id}`, `POST …/pending/{id}/accept` and `…/ignore`, and `GET /api/v1/admin/mesh/activity`, through `api.MeshManager`; `{id}` is parsed with `config.ParseHubID`. `internal/app` validates, saves and calls `Node.SetConfig`, which applies at once. A hub always has a name: `PUT` refuses `name: ""`. `benchhub mesh [name NAME]` and `benchhub link add|list|rm` edit the file while benchhub is stopped (`mesh` and `link list` may print any time).

## Security

| Caller | How it is recognised | Can |
|---|---|---|
| Anyone without a credential, the bench PC's browser included | nothing: every HTTP request but `/`, the static files, `POST /api/v1/login`, `GET`/`POST /api/v1/setup` and the mesh link (which has its own key authentication) is answered `401` | nothing; the bench PC has no special rights |
| Administrator user | a session from signing in with name and password, or the user's personal token, from any machine | everything, including the admin API; `manage` on every board |
| Person | the same, for a user of kind `human` | what the board's `access` gives them: `none`, `view`, `operate` or `manage` |
| AI agent | the personal token of a user of kind `agent` | the same levels, never above `operate`; never an administrator |
| SSH login (`ssh -p 7322 <user>+<device>@<bench-pc>`), off until turned on in Settings | the user's password or personal token, or a public key listed under the user (`ssh_keys`); a bare `<device>` login works with a personal token alone | what the user may do over HTTP; the local machine has no special rights over SSH |
| Person at the bench PC, on a device's loopback GDB port only | a TCP connection to `127.0.0.1` on the port a connected probe device opens (`internal/app/debug.go`); GDB cannot sign in, so there is no credential, as the owner decided | attach a debugger as the board's holder when a person of this hub holds the whole board; otherwise as the reserved actor `local` (`auth.LocalAdmin`), a person and an administrator, and so only when nobody holds any part of the board (an agent, a user of another hub or a console-only holder refuses it); no HTTP request is ever this actor |
| User of another hub (`alice@lab-a`) | a request over a link to a hub this one is linked to, which proves it holds the key of the ID the link names (TLS), after an administrator of this hub added that ID; each link can limit the users the other hub may speak for (`users`; everyone by default) | what the board's `access` gives them: a grant to `name@hub` or `name@*`, otherwise `access.mesh` (default `none`); never an administrator, never Bluetooth, agents at most `operate`; only the boards' routes, never the admin API (see Mesh) |

A user is `{name, kind, admin, password_hash, token, ssh_keys, ble}` in `users` (`internal/config/users.go`). The name `local` is reserved for the person at the loopback GDB port. Passwords are stored as bcrypt hashes and are for people only: an agent has only its token. A session (`POST /api/v1/login`, `bhs_…`, made by the page and by `benchhub login`) lasts 7 days from its last use and survives restarts: `sessions.json` next to the configuration (mode 0600) holds only the SHA-256 of each secret with the user and the created and last-used times, saved when a session is made or ended and at most once a minute for last-used updates; a missing or corrupt file means no sessions, logged once, not fatal. A session names the user, so a change to the user applies at once, and it is never accepted as an SSH password, because one seen in a log would otherwise give a shell on the hardware. Password logins, from the page or SSH, run at most four bcrypt comparisons at once, and after failures the next attempts from that address, and for that user name from any address, wait 250 ms doubling up to 5 s (`internal/auth/throttle.go`). Each attempt takes its turn before it starts, so attempts sent together run one after another; an attempt still in progress counts as a failure when the next turn is taken, so a burst is spaced as if each attempt failed. A success resets only its own address and name. User names are remembered by their SHA-256, so a long name costs no more memory than a short one. An attempt whose turn is more than 30 s away is refused at once with `ErrTooManyAttempts`: REST answers `429 too_many_attempts` with `Retry-After`, SSH fails the authentication as for a wrong password, and a warning naming the user name (cut to 64 bytes) and the address is logged. Unknown names are counted the same way, so the refusal reveals nothing about which users exist. A configuration with the old `tokens:` or `ssh_authorized_keys:` sections is refused at load, with a message pointing to [linux-service.md](linux-service.md).

A user can be renamed (`POST /api/v1/admin/users/{name}/rename` `{"name": "new"}`, the **Rename** button on the user's page, or `benchhub user rename OLD NEW` with benchhub stopped; `config.RenameUser`, `App.RenameUser`). The new name follows the user-name rule, is not reserved and is not another user's. A name that a plain grant already holds is refused too, because whoever added that grant meant someone else, and so is a name in a link's `users` list, which is a user of that other hub; grants to `name@hub` are users of other hubs and never clash. What follows the name: the user's grants on every board, and the browser sessions, which `auth.SetUsersRenaming` moves to the new name in the same step as the users change, so they are not ended as a removed user's (a password changed at the same time still ends them; a rename made with `benchhub user` while benchhub is stopped does end them, since the next start drops saved sessions of names that are no longer users). The token, password and SSH keys stay with the user. What does not follow: control held under the old name is released on every board, and the user's Bluetooth connections close (as they do when a user is removed); open console streams, which authenticated under the old name, end with code `renamed` and the new name, and the page opens them again under it and updates the top bar; SSH sessions end and the user logs in with the new name. A name that is removed or renamed away starts a new epoch (`auth.Principal` carries it), so a WebSocket ticket or stream of the old user never becomes a later user of that name; timeline, session log and activity entries are history and keep the old name; and other hubs' links whose `users` list this user by name must be changed there. The rename is added to `mesh.renames`, so `name@hub` grants on other hubs follow it (see Mesh).

An administrator may delete their own account, from the user's page or `DELETE /api/v1/admin/users/{name}`, while another administrator could still sign in to the page (`setupNeededIn`, checked in the same step as the removal so that two administrators cannot both leave at once). The last one is refused with `403 forbidden`, and the page turns the button off with the reason. Deleting yourself asks you to type your name, and the page then signs out. Nobody may take away their own administrator flag.

`auth.FromRequest` knows two credentials only: `Authorization: Bearer` with a personal token or a session, and a WebSocket ticket (below). The `X-Benchhub-Local` header means nothing any more; the mesh transport still deletes it from forwarded requests so an older hub cannot be fooled.

### The first administrator: the setup code

A hub with no user who can sign in to the page as an administrator (`admin`, kind `human`, password set; `internal/app/setup.go`) would lock everyone out, so it offers setup. That covers new installs and installs whose only administrator used to be the passwordless bench browser. While setup is needed, benchhub makes a code at every start and whenever setup becomes needed again: 12 characters from an alphabet without `0`, `O`, `1`, `I` and `L`, shown as `ABCD-EFGH-JKMN`; input ignores case, spaces and dashes (`auth.NewSetupCode`, `NormalizeSetupCode`).

- **Where the code goes:** once to stdout; `setup-code.txt` next to the configuration (mode 0600, deleted when setup completes); the fragment of the address the launcher opens (`http://localhost:7300/#setup=CODE`, which never reaches a server or its logs); on Windows, the tray's **Show setup code**. The run log gets the setup line without the code ("… enter the setup code from setup-code.txt next to the configuration …"): `benchhub.log` may be readable by other accounts, and the logger copies to the console, which has the code once already. It is in no response, error or log line.
- **`GET /api/v1/setup`** answers `{"needed": bool}` and never the code. **`POST /api/v1/setup`** `{code, name, password}` is refused with `409 setup_done` when setup is not needed. The code is compared in constant time and a wrong one counts as a failed login of the address (the throttle below). The name follows the user-name rule, the password `MinPasswordLength`; a name that exists as a human without a password becomes the administrator (and gets a new token unless it was an administrator already: whoever holds the old one knows no setup code), any other existing name is a `400`. Setups run one at a time, so of two at once exactly one wins. Success saves the configuration, deletes the file, logs one line in the run log ("first administrator NAME created with the setup code") and answers `{token, actor, admin}` like login, so the page is signed in at once.
- **`benchhub user add NAME -admin`**, with benchhub stopped, completes setup too.
- The page shows its setup dialog when `GET /api/v1/setup` says `needed` and the page has no stored credential; `#setup=` pre-fills the code and is then removed from the address bar.

`auth.IsLocal` grants nothing. Only the page watcher (`internal/app/page.go`), which tells the launcher and the tray that a page is open in a browser on this machine, calls it, so a restart does not open a second tab. Its checks each block one attack:
- the loopback peer address keeps other machines out;
- the `Host` check defeats DNS rebinding, where a hostile site points its own name at 127.0.0.1;
- a present `Origin` must match `Host`, which keeps pages from other sites out.

WebSockets authenticate with a single-use, 30-second ticket obtained over the authenticated API. Same-origin checks apply.

Other measures:
- Secrets are generated by `crypto/rand` and compared in constant time. Replacing a token (**New token**, or setup claiming a passwordless person) takes effect at once: the old token no longer signs in, and the streams, tickets and SSH sessions opened with it end ("the token this connection signed in with was replaced"). A token login's principal keeps the SHA-256 of its token for that check, never the token.
- benchhub serves plain HTTP, so a password crosses a LAN in clear text. It adds no TLS: [linux-service.md](linux-service.md) names an SSH tunnel and a TLS reverse proxy as the remedies.
- benchhub listens on the LAN (`0.0.0.0:7300`) by default so remote agents can connect. It must never be exposed to the internet: a console is usually a root shell.
- Settings can narrow that to `127.0.0.1` or to one of the machine's addresses (a wired LAN, not a VPN). On one non-loopback address benchhub also opens the same port on `127.0.0.1`: `http://localhost:7300/` keeps working on the machine, which is where the launcher and the tray send you and where the setup code is filled in, and without it the only way to the page from that machine would be the LAN address. The SSH server moves to the same address.
- The SSH server is off by default, so a bench opens one port unless someone needs SSH. Settings moves either port while benchhub runs: the new port is opened first, so a port in use changes nothing; then the old port and its connections close.
- The web UI is served with a strict Content-Security-Policy.

## Languages of the web UI

The page is in English or Chinese: the globe menu in the top bar (Auto follows the browser), and the sign-in and setup dialogs have the same choice. The browser keeps it in `localStorage`. The page's own words change, and so do the server's error messages, which the page translates where it shows them (`tServer` in `app.js`): the server keeps writing English, so agents, logs and the API stay in one language. Device and user names, paths, console output and log entries stay as they are.

Adding a language:

- `internal/webui/static/i18n.js` holds one table per language, keyed by the exact English text, with `{name}` placeholders kept as they are.
- `app.js` wraps every word it shows in `t("…")`, with values as `t("… {name} …", { name })`; English kept in tables is marked with `tKey("…")`. `registerPage` and `translatePage` are only for the static text of `index.html`.
- `internal/webui/static/server-i18n.js` translates the server's errors: `messages` is keyed by the exact Go format string of an error (`errors.New`, `fmt.Errorf`), its `%s`, `%q`, `%d`, `%v`, `%w` becoming `{1}`, `{2}`, … in order; `%w` and `%v` are translated in turn, and an error wrapped as `outer: inner` is translated part by part. A message no template covers stays English after a line saying what its `code` means (`codes`). A test fails when a key is no longer in the server's code, so a changed message is translated again.
- The Go tests in `internal/webui` read both files: every text `app.js` shows goes through `t`, and every key has a translation. Add a table and add the language to the menus in `index.html`.

## Packages

| Package | Role |
|---|---|
| `internal/stream` | ring buffer, console port loop, ANSI stripping, expect / expect-send / exec |
| `internal/target` | targets, control arbitration, timeline, device operations |
| `internal/drivers/serial` | serial ports via go.bug.st/serial |
| `internal/drivers/sshconsole` | a shell on the board over SSH |
| `internal/drivers/gdbrsp`, `internal/drivers/proc` | client for the GDB remote protocol, and helpers for running a GDB server as a child process; shared by the probe drivers |
| `internal/drivers/jlink` | SEGGER J-Link: GDB Server supervisor, GDB remote protocol client, Commander scripts, RTT console |
| `internal/drivers/openocd` | OpenOCD as a GDB server for ST-Link, CMSIS-DAP, ESP32 and other probes |
| `internal/drivers/esptool` | Espressif's esptool: finds the program, builds its arguments, collects its output |
| `internal/firmware` | firmware images (Intel HEX, binary, ELF, S-record) read into segments and written as Intel HEX |
| `internal/drivers/relay` | USB relay boards as power switches: LCUS serial relays, USB HID relays |
| `internal/drivers/ble` | the PC's Bluetooth adapter as a Bluetooth LE central: scan, connect, GATT read, write, notifications |
| `internal/bluetooth` | the bench's Bluetooth LE connections: owners, limits, idle close, notifications, activity |
| `internal/xfer` | Kermit and YMODEM senders (and bootloader-style receivers for the simulated board) |
| `internal/uploads` | uploaded files: firmware for flashing, images for a bootloader |
| `internal/sshserver` | SSH access to consoles for people's own terminals |
| `internal/client` | REST and WebSocket client for the `benchhub` command's client subcommands (`list`, `exec`, `attach`, ...); no rules of its own |
| `internal/auth` | users' tokens and passwords, browser sessions, and WebSocket tickets |
| `internal/audit` | session logs |
| `internal/update` | the latest GitHub release: download, checksum, replacing the program |
| `internal/mesh` | links to other hubs (dial, accept, handshake, yamux session, link requests, LAN discovery), the route table, the transport that carries requests to other hubs, the inbound dispatcher with transit, and the mesh activity events |
| `internal/api` | REST and WebSocket; forwarding of boards of other hubs, the list fan-out, and `MeshHandler` for requests that arrive over the mesh |
| `internal/mcpserver` | MCP tools (official Go SDK, stateless streamable HTTP); forwarding of tool calls for boards of other hubs |
| `internal/webui` | embedded browser UI |
| `internal/app` | wiring from configuration to a running server |
| `internal/fakedev` | simulated board and simulated relay board on pseudo terminals, and a simulated Bluetooth adapter and peripherals, for tests and demos |
| `internal/fakessh`, `internal/fakejlink` | simulated SSH board and J-Link tools for tests and demos |

`internal/mesh` knows HTTP only as bytes on streams and a few headers. It imports `auth` (to build a remote principal) and `config`, never `target`, `api` or `mcpserver`. `api` defines the `Remote` interface it needs (`Self`, `Hubs`, `Transport`) with types of its own, `mcpserver` uses the same through its options, and `internal/app` adapts `*mesh.Node` to it, so neither transport imports `mesh`. `target` gained only `Actor.Origin` (with the kind the other hub claimed), `Access.Mesh` and `ReleaseWhere`, and nothing about links or HTTP.
