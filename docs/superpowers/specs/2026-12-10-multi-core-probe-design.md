# Several cores on one debug probe

Status: approved by the owner, 2026-12-10. Issue #104. Follows issue #103, which made a device whose
J-Link name ends in `_NET` flash and erase the nRF5340's network core.

## Why

A J-Link session works on one core, picked by the J-Link device name
(`nRF5340_xxAA_APP`, `nRF5340_xxAA_NET`). benchhub gives a device one probe
with one device name, so a board with two cores is configured today as two
devices on the same J-Link: `nrf5340-dk-1` for the application core and
`nrf5340-dk-1.net` for the network core. That is one board entered twice,
and the two entries fight over the probe: only one can be connected at a
time (`in_use`), so working on the network core means disconnecting the
application core, and its RTT console, first.

The owner wants a board to be one device: configure it once, then flash,
erase, reset, halt, read memory, watch RTT and attach GDB on any of its
cores.

## Goals

- A J-Link probe lists the cores it reaches. The probe's own `device` is the
  main core; `cores` adds named others (`net`: `nRF5340_xxAA_NET`).
- Every probe operation can name a core: flash, erase, reset, halt, go,
  memory and register reads and writes, monitor commands, the log, the
  status, and a person's GDB. Without a core it is the main core, exactly as
  today.
- While the device is connected, every core has its own session at the same
  time, so each core's RTT channel is a live console (`rtt-net`) next to the
  main core's `rtt`.
- Flashing or erasing one core never leaves another core's session talking
  to the probe in the middle of it.
- A core that cannot be reached (the nRF5340's network core while the
  application firmware holds it off) shows an error on that core only. The
  main core and its console keep working.
- Existing configurations, API clients, MCP clients and older hubs in a mesh
  keep working unchanged.

## Non-goals

- OpenOCD. Its multi-core support is several targets in one OpenOCD with one
  GDB port each, which is a different design; `cores` on an OpenOCD probe is
  refused when the configuration is checked.
- Control per core. Probe operations keep needing the whole board, as today.
- Merging existing pairs of devices (`x` and `x.net`) automatically. The docs
  say how to move to one device; the owner deletes the old one.
- Picking the core from a firmware image's addresses, or splitting an image
  that spans two cores. The caller names the core. (A device-specific
  memory map would have to live in code, which the project keeps out.)
- Chip-wide operations across cores ("erase everything"). Erase each core.

## Anti-goals

- An operation that names a core must never run on another core. In
  particular a newer hub must never send a core-specific request to an older
  hub that would ignore the core and act on the main core.
- A failing secondary core must never stop, slow down or restart the main
  core's session or its RTT console.
- Nothing changes for a device without `cores`: same config file, same API
  responses, same MCP tool output.

## Approaches considered

1. **A session per core, all running together (chosen).** Each core gets its
   own J-Link GDB Server on the shared probe while the device is connected.
   SEGGER supports several connections to one J-Link, and Nordic's tools
   debug the nRF5340's two cores this way. Every core is usable at any
   moment and every RTT console is live. Costs: one GDB server per core, and
   flashing has to pause all of them.
2. **One session, switched on demand.** Only one core's GDB server runs;
   using another core stops it and starts the other. No reliance on several
   connections to one probe, but switching to the network core cuts the
   application core's RTT console, which is the console people watch while
   they work on the other core. Rejected.
3. **Only flash and erase name a core.** A small change (the flasher already
   runs with the GDB server stopped), but the network core's RTT, run control
   and memory stay out of reach, so the second device would still be needed
   for anything but flashing. Rejected as not solving the problem.

## Design

### Configuration

```yaml
probe:
  driver: jlink
  device: nRF5340_xxAA_APP     # the main core, as today
  serial: "000123456789"
  rtt: true                    # the main core's console "rtt", as today
  gdb_port: 0
  cores:                       # new, J-Link only
    - name: net
      device: nRF5340_xxAA_NET
      rtt: true                # console "rtt-net"; default on
      rtt_address: ""          # optional, as for the main core
      gdb_port: 0              # 0 picks a free port, -1 none; as for the main core
```

- `config.Probe` gains `Cores []ProbeCore` with `Name`, `Device`, `RTT`,
  `RTTAddress` and `GDBPort`; the fields mean what the main core's do.
- Checks when the configuration is read or saved:
  - `cores` only with the J-Link driver;
  - a name is 1 to 16 characters of `a-z`, `0-9` and `-`, starts with a
    letter, and is unique within the probe;
  - `main` is reserved (it names the main core where a name is needed, see
    Status);
  - a core's device name is required;
  - the console `rtt-<name>` must not clash with one of the device's other
    consoles.
- Interface, speed, serial, flasher, nrfutil and tools folder are the
  probe's, shared by every core.
- A configuration without `cores` is written back byte for byte as before.

### Driver: one J-Link, several sessions

The J-Link driver splits what belongs to the physical probe from what
belongs to a core.

- **The probe** (`jlink.Probe`): configuration shared by all cores, the
  software and flasher it found, and one operation lock. It owns the
  sessions.
- **A session** (one per core): its device name, its GDB server process and
  ports (GDB, RTT telnet, SWO, telnet: four free ports, as today), its state,
  run state, last error, debugger flag and log.
- `jlink.New` takes the main core and the extra cores and returns the probe.
  Operations take the core's name (empty is the main core).

Behaviour:

- **Running.** `Run` starts every session's server loop. Each restarts on its
  own after a failure, as the single server does today (every few seconds).
  A session's failure sets that session's state and error only.
- **Same probe for every session.** Every session's server gets
  `-select USB=<serial>`. Without a configured serial, extra sessions wait
  until the main session's GDB server has printed the probe's serial number
  (read from its output; `Status.Serial` is only the configured value
  today), then select it. Flashing passes the same serial to the flasher.
  Several J-Links on one PC therefore never split one device's cores across
  two probes.
- **Unreachable cores.** A server that cannot connect to its core keeps
  retrying with the existing restart loop; the session shows `error` with
  the server's message (for the nRF5340: the network core is held off by the
  application core until that firmware starts it). Before relying on this,
  the spike below checks that a server stuck connecting to one core does not
  hold up the other core's server.
- **Flash and erase.** They run "offline" as today, but for the whole probe:
  take the probe's operation lock, pause **every** session, run the flasher
  for the named core (nrfutil with that core's `--core`, or J-Link Commander
  with that core's `-device`), then resume every session. Every session shows
  `busy` meanwhile.
  - nrfutil's core comes from the device name as today: `_NET` gives
    `--core Network`, anything else no `--core`.
  - A debugger attached to any core refuses flash and erase (`ErrDebugger`),
    since pausing would cut it.
  - The result waits only for the flashed core's session to come back, as
    the single session does today (up to 25 s, else "done, but the J-Link
    did not reconnect"). The other sessions resume in the background and
    show their own state. Erasing the nRF5340's application core always
    leaves the network core held off; that must not make the erase slow or
    failed. (Builder's call, accepted.)
- **Everything else** (halt, go, reset, memory, registers, monitor, RTT,
  attach) goes to that core's session only. Operations on two different
  cores may run at the same time; one session runs one operation at a time,
  as today.

`internal/app`'s `probeDev` interface gains the core argument. The OpenOCD
driver keeps one session and refuses any core but the main one, so `app`
holds both drivers behind the same interface.

### Target layer

- `target.Probe`'s operations take a core name; `""` is the main core.
- `Target.Probe*` methods take the core and return `ErrNoSuchCore` (a new
  error, API code `no_such_core`) for an unknown name. The control rules do
  not change: every write needs the whole board; reads need `view`.
- Timeline events name the core when it is not the main one, for example
  `flashed app.hex on core net`.
- A person's debugger is per core: attaching to `net` while someone debugs
  the main core is allowed (both need the whole board, so in practice it is
  the same person). `Target.ServeDebugger` and `ServeLocalDebugger` take the
  core.

### Status

`target.ProbeStatus` keeps its fields as the main core's, so older pages and
hubs read it as before. It gains:

```json
"cores": [
  {"name": "main", "device": "nRF5340_xxAA_APP", "state": "ready", "run": "running", "gdb_port": 3331, "rtt": "rtt"},
  {"name": "net", "device": "nRF5340_xxAA_NET", "state": "error", "run": "unknown",
   "last_error": "Could not connect to target", "gdb_port": 3332, "rtt": "rtt-net"}
]
```

- `cores` is present only when the probe has extra cores. The first entry is
  the main core, named `main`.
- Each entry has the per-session fields: `state`, `run`, `busy`,
  `last_error`, `debugger`, `gdb_port`, and `rtt` (its console's name, or
  empty).
- `list_targets` and `probe_status` show the same list.

### REST API

- Today's routes stay and act on the main core.
- The same operations on another core live under
  `/api/v1/targets/{target}/probe/cores/{core}/…`, mirroring every probe
  route (`flash`, `erase`, `reset`, `halt`, `go`, `memory`, `registers`,
  `monitor`, `log`). `GET …/probe/cores/{core}` is that core's status.
- `…/probe/cores/main/…` is the main core.
- Uploads (`POST …/probe/files`) are not per core: a file is flashed onto
  whichever core the flash names.
- **Why a path and not a parameter**: an older hub ignores a query or body
  field it does not know and would act on its main core. It answers an
  unknown path with 404, so the newer hub (the API layer for a mesh board)
  can report "hub X does not support cores; update it" (code
  `no_such_core`).

### MCP

- Every `probe_*` tool gains an optional `core` (string): "a core of the
  board's probe as `list_targets` names it, for example `net`; omit for the
  main core".
- The tool descriptions and `docs/mcp-tools.md` say that a board can have
  several cores and that flashing one core pauses the others.
- An unknown core fails with `no_such_core` and lists the board's cores.

### A person's GDB

- **Loopback port**: each core with a `gdb_port` other than `-1` gets its
  own loopback listener (`internal/app/debug.go`), from 3331 up as today.
  The probe panel shows each core's port.
- **SSH**: `-L <port>:gdb:1` stays the main core. `-L <port>:gdb-<core>:1`
  is another core. An unknown core is refused with a message that lists the
  cores.

### Web UI

- **Device editor**: under the J-Link fields, an "Other cores on this probe"
  list. Each row has a name, a J-Link device name (suggested:
  `nRF5340_xxAA_NET`), an RTT checkbox, an Advanced group (RTT address, GDB
  port), and an add/remove button. Hidden for OpenOCD.
  - Only chips whose cores have their own flash are suggested. On chips
    whose cores share one flash (an RP2040, a dual-core STM32H7), erasing or
    flashing "a core" goes through the shared flash and affects the other
    core's firmware too. The editor does not suggest them; `docs/debugging.md`
    warns about them.
- **Device page**: with several cores, the probe panel gets a core switcher
  (`main` / `net`, each with its own state pill). The panel's buttons,
  memory viewer, error line and GDB port act on and show the chosen core.
  The Flash and Erase confirmations name the core and say that on chips
  whose cores share flash the other cores are affected too. Each core's RTT console
  appears in the console list like `rtt`.
- New strings go into `i18n.js` and `server-i18n.js`.

### Mesh

- A board of another hub shows its cores when that hub sends them. Calls for
  a non-main core go to the path routes, so an older hub refuses them
  instead of misdirecting them (see REST API).
- Nothing new in the route announcements: the presence of `cores` in a
  board's status is the capability.
- **The flash switch across hubs** (found by the builder check). Today the
  hub an agent is connected to enforces its own flash switch for remote
  boards by recognising the flash paths (`agentGroup` in
  `internal/api/remote.go`: `probe/flash`, `probe/erase`,
  `consoles/{name}/flash`). An older hub does not recognise
  `probe/cores/{core}/flash`, so it would forward an agent's call even with
  its flash switch off. That would break `docs/mesh.md`'s promise that an
  owner who keeps flashing off keeps it off for every hub's agents.
  - Newer hubs add the core paths to `agentGroup`, so they enforce their own
    switch for them as for `probe/flash`.
  - The board's hub refuses an agent of another hub on the core flash and
    erase routes when that agent's own hub (`Actor.OriginID`) announces a
    version older than the first release with cores, or one that is not a
    release version: such a hub may have forwarded the call without checking
    its switch. The refusal is `tool_off` with "hub X is too old to apply its
    flash setting to cores; update it".
  - Not the announced `Groups`: a hub without probe hardware does not
    announce `flash` even when its owner lets agents flash, so checking it
    would refuse calls that are allowed. (My call, after reading
    `localGroups`.)
- **MCP towards an older hub.** An older hub's MCP rejects the undeclared
  `core` argument, so nothing runs; the reply is a `bad_request`, which the
  newer hub turns into `no_such_core` with "hub X does not support cores;
  update it".

### Documentation and examples

- `docs/debugging.md` gets a "Chips with several cores" section: the config,
  the nRF5340 example, what an unreachable core looks like, and how to move
  from two devices to one (add `cores`, check, delete the `.net` device).
- Also updated: `docs/mcp-tools.md` (`core` on the tools), `docs/design.md`
  (Debug probes: sessions per core, offline flashing pauses all),
  `README.md`, `examples/` (an nRF5340-DK device).
- Every change gets its `docs/zh-CN/` and `README.zh-CN.md` counterpart in
  the same commit.

## Testing

- **fakejlink**: simulate a probe with several cores.
  - One fake GDB server per `-device`, and the RTT for each.
  - A "core held off" switch: that core's server fails to connect until the
    switch is flipped.
  - nrfutil and Commander record which core they were asked to work on.
- **config**: valid `cores`; every refusal (OpenOCD, bad or duplicate name,
  `main`, missing device, console clash); a file without `cores` round-trips
  unchanged.
- **jlink driver**:
  - sessions start and fail independently;
  - flash and erase pause and resume every session and pass the right core;
  - a debugger on any core refuses flash and erase;
  - extra sessions select the main session's reported serial.
- **e2e (`internal/app`)**, on a fake two-core board:
  - each MCP tool and REST route with and without `core`;
  - `no_such_core`;
  - two RTT consoles live at once;
  - a held-off network core keeps the main console working;
  - the timeline names the core;
  - the denial paths: a viewer is refused writes, and a caller without the
    whole board is refused flash on a secondary core.
- **mesh e2e**:
  - a secondary-core call to a hub that does not know the route comes back
    as `no_such_core`, and nothing runs on its main core;
  - an agent whose hub announces an older version is refused `tool_off` on
    a core flash or erase route by the board's hub, even though that hub
    forwarded it;
  - an agent of a current hub with flashing off is refused by its own hub
    on a core flash route, as for `probe/flash`.
- **web**: the editor round-trips `cores`; the i18n tables have every new
  message.
- **SSH**: `gdb-<core>` forwarding, and the refusal for an unknown core.

## Delivery and hardware check

- **Issue and commits**: an issue in `lyx10101010/embedded-benchhub`, then
  `feat` commits that name it, on a branch rebased onto `main`.
- **Spike first, on the bench, with a test build (the owner's choice).**
  The updater installs only published releases, so the spike does not go
  through a release:
  1. Once the driver, target, REST and MCP parts work (before any web UI
     work), build `benchhub-windows-amd64.exe` (`make windows`) and hand it to
     the owner.
  2. The owner stops the bench hub, swaps in the test build and starts it.
     Then they edit `benchhub.yaml` from a snippet: `nrf5340-dk-1` gets
     `cores: [{name: net, device: nRF5340_xxAA_NET}]`, and `nrf5340-dk-1.net`
     is removed. `nrf5340-dk-2` and its `.net` device stay as they are, for
     comparison.
  3. The agent runs the checks through MCP:
     1. both servers on one J-Link stay up together, with `rtt` and
        `rtt-net` live;
     2. a network core held off (the application core erased) leaves the
        main session and its console working;
     3. flashing each core pauses and resumes both sessions, and the chip
        runs afterwards.
  4. The owner puts the released build and the old configuration back.
  5. The web UI work starts only after the checks.

  If check 1 or 2 fails, the design falls back to approach 2 for the extra
  cores only: their sessions start when used, and stop again on a conflict.
  That fallback is decided then, with the owner.
- **Release**: a minor version (new feature). After the release, the
  owner's nRF5340-DK pair becomes one device each, and the nrf5340_node
  project's docs stop mentioning `.net` devices.

## Left to the plan

- The exact Go types and where the session code lives inside
  `internal/drivers/jlink`.
- How the web UI's core switcher looks, within the description above.
- Commit boundaries.
