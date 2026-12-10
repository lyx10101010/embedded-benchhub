# Several Cores on One Debug Probe: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A J-Link device lists the cores it reaches (`probe.cores`). Every probe operation, RTT console and person's GDB works on any core, and all cores' sessions run at the same time.

**Architecture:**
- **Driver:** each core is its own `jlink.Probe` session. Sessions on one J-Link share an unexported `link` that holds a probe-wide flash lock and the learned serial number. Flashing takes every session's operation lock, pauses all sessions, and waits only for the flashed core to come back.
- **Target layer:** `internal/target` reaches a core through an optional `MultiCore` interface. Every `Target.Probe*` method takes a core name; `""` and `"main"` mean the main core.
- **Transports:** REST adds `/probe/cores/{core}/…` routes, MCP adds a `core` argument, and SSH adds the host `gdb-<core>`.

**Tech Stack:** Go 1.x as pinned in `go.mod`; the MCP go-sdk v1.8.0; plain HTML, CSS and JS for the web UI; `internal/fakejlink` as the simulated J-Link.

**Spec:** `docs/superpowers/specs/2026-12-10-multi-core-probe-design.md` (issue #104). Read it before any task.

## Global Constraints

- Everything is in English except `README.zh-CN.md`, `docs/zh-CN/`, `i18n.js` and `server-i18n.js` (CLAUDE.md, Language).
- Commits use Conventional Commits. Every `feat`/`fix` subject ends with ` (#104)` and the number appears nowhere else. Commit as `git config user.name`/`user.email`. Do not push, tag or touch remotes.
- No private information: no IP addresses, real serial numbers or company names. Fake serial numbers like `000000123` are fine.
- `make check` must pass before each commit: gofmt, `go vet`, `go test -race ./...`, and notices.
- A configuration without `cores` is unchanged everywhere:
  - the YAML is written back byte for byte;
  - API and MCP output has no `cores` key;
  - behaviour is the same.
- An operation that names a core never runs on another core. That holds across hubs too: an older hub must refuse it, never act on its main core.
- A failing extra core never stops, slows or restarts the main core's session or its `rtt` console.
- Fixed names:
  - core name pattern: `^[a-z][a-z0-9-]{0,15}$`;
  - `main` is reserved;
  - console name: `rtt-<core>`;
  - SSH host: `gdb-<core>`;
  - API error code: `no_such_core`;
  - the first release with cores: `0.11.0`.
- Probe operations keep needing the whole board; reads keep needing `view`.
- Layering (`docs/design.md`):
  - `target` knows nothing about HTTP;
  - `api` and `mcpserver` only translate;
  - device-specific facts belong in `examples/` and docs, never in code.

## Review Focus

1. **Flashing while another core's session is between retries.** A held-off core retries every 3 s. A flash on the main core must never overlap that core's GDB server starting. `Run` must read `paused` and install its new `idle` channel under one `p.mu` hold. (Task 2: `TestFlashWhileACoreRetries`.)
2. **No serial configured and the main core never connects.** The extra cores wait for the serial without starting a server. Disconnecting still stops them at once. (Task 2: `TestExtraCoresWaitForTheSerialAndStillStop`.)
3. **Removing `cores` from a connected device.** The `rtt-net` console and the `cores` status go away, and the main core keeps working. (Task 4: `TestRemovingCoresRebuildsTheDevice`.)
4. **Core names in URLs are exact.** `cores/NET/…` and `cores/net%2F..` are `no_such_core`, never the main core. (Task 5: in `TestCoreRoutes`.)
5. **A single-core device's output stays byte-identical.** There is no `"cores"` key in REST `GET …/probe`, `list_targets` or `probe_status`. (Task 4: `TestSingleCoreStatusHasNoCores`; Task 6: in `TestMCPCoreArgument`.)

---

### Task 1: Configuration: `probe.cores`

**Files:**
- Modify: `internal/config/config.go`:
  - `Probe` (line ~179): add `Cores`;
  - `NormalizeTarget` (line ~587): add the checks;
  - `Clone` (line ~851): deep-copy the cores.
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  - `type ProbeCore struct`:
    - `Name string` `yaml:"name" json:"name"`
    - `Device string` `yaml:"device" json:"device"`
    - `RTT *bool` `yaml:"rtt,omitempty" json:"rtt,omitempty"`
    - `RTTAddress string` `yaml:"rtt_address,omitempty" json:"rtt_address,omitempty"`
    - `GDBPort int` `yaml:"gdb_port,omitempty" json:"gdb_port,omitempty"`
  - `Probe.Cores []ProbeCore` `yaml:"cores,omitempty" json:"cores,omitempty"`, placed last in `Probe`.
  - `func (c *ProbeCore) RTTEnabled() bool`: nil means on, as `Probe.RTTEnabled`.
  - `func CoreRTTConsole(core string) string`: returns `"rtt-" + core`.

- [ ] **Step 1: Write the failing tests**
  - `TestProbeCoresAccepted`: a J-Link target with `cores: [{name: net, device: " nRF5340_xxAA_NET "}]` normalizes:
    - the device is trimmed to `nRF5340_xxAA_NET`;
    - `RTTEnabled()` is true;
    - `Clone()` copies are independent: changing the clone's `Cores[0].Name` or `*RTT` leaves the original alone.
  - `TestProbeCoresRefused`: a table. Each case gives `NormalizeTarget`'s error, and the error contains:

    | Case | Error contains |
    |---|---|
    | OpenOCD driver with cores | `cores need the J-Link driver` |
    | name `Net` | `use 1-16 lower-case letters, digits or '-', starting with a letter` |
    | name `1net` | same |
    | name of 17 characters | same |
    | name `main` | `the core name "main" is reserved for the probe's own device` |
    | two cores named `net` | `duplicate core "net"` |
    | missing device | `core "net": the J-Link device name is required` |
    | `gdb_port: 80` | `the GDB port must be 1024 to 65535` |
    | `rtt_address: zz` | `RTT address "zz" is not a number` |
    | a serial console named `rtt-net` | `the console name "rtt-net" is taken by the RTT console of core "net"` |

  - `TestProbeCoresRTTOffFreesTheConsoleName`: with `rtt: false` on core `net`, a console named `rtt-net` is accepted.
  - `TestProbeWithoutCoresRoundTrips`: write an existing-style YAML with a J-Link probe and no `cores`, then `Load` it and `Save` it. The bytes are identical.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/config -run 'ProbeCores|WithoutCores'`

  Expected: build failure (`ProbeCore` undefined).

- [ ] **Step 3: Implement**
  - Add the types and helpers.
  - In `NormalizeTarget`'s `if t.Probe != nil` block, after the main probe's checks, call a new `normalizeCores(t *Target, names map[string]bool, rttOwner map[string]string) error`. It registers each enabled core console in `names`; `rttOwner[console] = core` lets the console loop print the error above.
  - The reserved name is a local constant `mainCore = "main"`, commented as matching `target.MainCore`. `config` must not import `target`.

- [ ] **Step 4: Run the tests and see them pass**

  Run: `go test ./internal/config`

  Expected: PASS.

- [ ] **Step 5: Commit**

  `feat(config): add probe cores for chips with several cores on one J-Link (#104)`

---

### Task 2: J-Link driver: one session per core (with the fake J-Link)

**Files:**
- Modify: `internal/fakejlink/fakejlink.go`
- Modify: `internal/drivers/jlink/probe.go`:
  - `Probe` struct;
  - `New` (140), `Run` (184), `serverArgs` (232), `serveOnce` (247);
  - `nrfutilSelect` (727), `commander` (746), `offline` (783).
- Create: `internal/drivers/jlink/cores.go` (the `link` type, `NewCores`, serial learning)
- Test: `internal/drivers/jlink/cores_test.go`. It reuses `fakeTools`, `startProbeWith` and `waitState` from `probe_test.go`. Add `startCores(t, serial string, change func(*Config), cores ...Core) ([]*Probe, context.Context)` next to them. It sets the main device to `nRF5340_xxAA_APP` and `Nrfutil` to the fake tools folder, and runs every session.

**Interfaces:**
- Produces:
  - `type Core struct { Name, Device, RTTAddress string }`: one more core on the same J-Link.
  - `func NewCores(cfg Config, cores []Core) ([]*Probe, error)`:
    - element 0 is the main core (`cfg.Device`);
    - the others follow in order;
    - every session gets its own four free ports;
    - every session must be `Run` by the caller.
  - `New(cfg)` stays and returns `NewCores(cfg, nil)[0]`.
  - Existing method signatures do not change: each session is a single-core `*Probe` as today.
- Fake J-Link additions (exported, for tests):
  - `fakejlink.HoldOff(device string, off bool) error`: while on, the GDB server for that device prints `Connecting to target...ERROR: Could not connect to target.` and exits 1.
  - `fakejlink.Serial = "000000123"`: printed as `S/N: 000000123` by every GDB server.
  - `fakejlink.OverlapMark = "overlap:"`: the log line a flasher writes when a GDB server is still running.

**Fake J-Link behaviour (Step 1 depends on it):**
- **Core of a device:** `_NET` (case-insensitive suffix) is `net`; anything else is `main`.
  - Image files: `main` uses `flash.bin`, as today. `net` uses `flash-net.bin`, `256 KiB`, mapped at `netFlashBase` (`0x01000000`).
  - The GDB server serves the image of its device's core at that core's base. `cpu` gains `flashBase uint64`, used by `mem` and `write`.
  - nrfutil `--core Network` programs `flash-net.bin` (segment address minus `netFlashBase`) and erases it.
  - Commander with `-device …_NET` does the same: `loadfile` and `erase` work on the net image.
  - Commander logs `commander device=<device> usb=<-USB value>` before running its script.
- **RTT:** tick lines are `net: tick N` for the `net` core and `app: tick N` otherwise, as today.
- **Overlap check:**
  - Each GDB server writes `<state>/servers/<pid>` holding its device name and removes it when it exits.
  - nrfutil program/erase and Commander first look for a file there whose pid is alive (`os.FindProcess(pid)` + `Signal(syscall.Signal(0))`, which compiles on Windows).
  - If one exists, they log `overlap: <device>`, print `ERROR: Cannot connect to J-Link: in use by J-Link GDB Server (<device>)` and exit 1.

- [ ] **Step 1: Write the failing tests** in `cores_test.go`. They use cores `main`=`nRF5340_xxAA_APP` and `net`=`nRF5340_xxAA_NET`, and nrfutil from `ToolsDir` unless stated.
  - `TestCoresRunTogether`:
    - both sessions reach `ready`;
    - the RTT of session 0 shows `app: tick`, session 1 shows `net: tick`;
    - the fake log has `gdbserver start device=nRF5340_xxAA_APP` and `gdbserver start device=nRF5340_xxAA_NET`, each with `usb=000000123`.
  - `TestHeldOffCoreFailsAlone`:
    - `HoldOff("nRF5340_xxAA_NET", true)` before `Run`;
    - main reaches `ready`; net reaches `error` with `LastError` containing `Could not connect to target`;
    - main's RTT shows a new `app: tick` 5 s later;
    - `HoldOff(…, false)`: net reaches `ready` within 10 s.
  - `TestFlashingOneCorePausesAll`:
    - flash a `.bin` with "NET-FW" at `0x01000000` on session 1;
    - the output is `000000123: Programmed`;
    - the fake log contains `core=Network` and no `overlap:`;
    - both sessions are `ready` again within 25 s;
    - `ReadMemory(0x01000000, 6)` on session 1 is `NET-FW`;
    - session 0's memory at 0 is unchanged.
    - Then with `Flasher: FlasherJLink`, erase session 0: no `overlap:`, and the log has `commander device=nRF5340_xxAA_APP usb=000000123`.
  - `TestDebuggerOnAnyCoreRefusesFlash`:
    - `Attach` on session 1;
    - `Flash` on session 0 returns `ErrDebugger`, and so does `Erase` on session 1;
    - after `release()`, `Flash` on session 0 succeeds.
  - `TestExtraCoresUseTheReportedSerial`:
    - `Serial: ""`;
    - both reach `ready`;
    - the net server's start line has `usb=000000123`;
    - an nrfutil flash on session 1 logs `sn=000000123`.
  - `TestFlashWaitsOnlyForTheFlashedCore`:
    - net held off;
    - `Erase` on session 0 returns nil within 15 s;
    - net stays `error`, and main is `ready`.
  - `TestFlashWhileACoreRetries` (Review Focus 1): net held off; erase session 0 five times in a row; the fake log has no `overlap:`.
  - `TestExtraCoresWaitForTheSerialAndStillStop` (Review Focus 2):
    - `Serial: ""` and main held off;
    - net stays `starting` and the fake log has no `device=nRF5340_xxAA_NET` start;
    - cancelling the context makes both `Run`s return within 2 s.
  - The existing tests in `probe_test.go` must pass without any edit: that is the single-core guarantee.

- [ ] **Step 2: Run them and see them fail**

  Run: `go test ./internal/drivers/jlink -run 'Cores|HeldOff|Flashing|Debugger|Serial|Retries'`

  Expected: build failure (`NewCores` undefined).

- [ ] **Step 3: Implement the fake** as described above.

- [ ] **Step 4: Implement the driver**
  - **`link` (unexported) in `cores.go`:**
    - `flashMu sync.Mutex`;
    - `members []*Probe`, index 0 being main;
    - `mu sync.Mutex`;
    - `serial string`;
    - `serialKnown chan struct{}`, closed once `serial` is set.
  - **`Probe` gains:**
    - `link *link`;
    - `core string`: `""` for main, else the core's name; used in log lines and busy text.
  - **`p.probeSerial()`:** `cfg.Serial`, else the learned one. Used by `serverArgs`, `nrfutilSelect` and `commander`.
  - **Learning the serial:** in `serveOnce`, the main session reads `(?m)^S/N:\s*(\d+)` from the server output after it connects, but only when `len(link.members) > 1`.
  - **Waiting for the serial:** a non-main session with no serial waits on `serialKnown` before it starts a server.
    - The wait selects on `ctx`, `p.stop` and `serialKnown`.
    - The state stays `starting`.
    - A stop returns nil, so no `error` state is set.
  - **`Run`:** check `paused` and assign `p.idle` under the same `p.mu` hold (Review Focus 1).
  - **`offline`:**
    1. Take `link.flashMu`.
    2. Take every member's `opMu` in member order. This is the only place more than one is held, which keeps the locking deadlock-free.
    3. If any member has `debugger`, return `ErrDebugger`.
    4. Set every member's `busy`. Others show `what + " (core " + name + ")"`, with name `main` for the main core.
    5. Pause all members concurrently.
    6. Run the flasher with this session's device and `nrfutilCore`.
    7. `setRun(after)` on this session.
    8. Un-pause the other members without waiting: split today's `resume` into `unpause()` and the wait.
    9. `p.resume(ctx)` this session as today (25 s).
    10. Clear `busy` on all and release the locks.
  - **`letGo`'s `TryLock`** stays as it is.

- [ ] **Step 5: Run all driver tests**

  Run: `go test -race ./internal/drivers/jlink ./internal/drivers/openocd`

  Expected: PASS. The OpenOCD tests share the fake.

- [ ] **Step 6: Commit**

  `feat(jlink): run a GDB server per core on one J-Link and pause them all to flash (#104)`

---

### Task 3: Target layer: operations name a core

**Files:**
- Modify: `internal/target/probe.go`. Change the signatures of every `Probe*` method, plus `SetDebugPort`, `AttachDebugger`, `ServeDebugger` and `ServeLocalDebugger`.
- Modify: `internal/target/target.go`:
  - the `Target` fields `debugPort` and `debugger` become maps keyed by core, `""` for main;
  - `Status()` (line ~335).
- Modify (call sites only, all passing `""`): `internal/api/probe.go`, `internal/mcpserver/probe.go`, `internal/sshserver/sshserver.go`, `internal/app/debug.go`, and any test that calls these methods.
- Test: `internal/target/cores_test.go`

**Interfaces:**
- Produces, in `package target`:
  - `const MainCore = "main"`
  - `var ErrNoSuchCore = errors.New("the probe has no such core")`
  - `type NoSuchCoreError struct { Core string; Cores []string }`:
    - `Error()` is `no core "<core>" on this probe; its cores are: main, net`;
    - `Unwrap()` returns `ErrNoSuchCore`.
  - `type MultiCore interface { Core(name string) (Probe, bool); CoreNames() []string }`. It is implemented by a `Probe` that reaches more cores. `CoreNames` starts with `"main"`.
  - `type CoreStatus struct` (state, run and the other fields as in `ProbeStatus`):
    - `Name` `json:"name"`
    - `Device` `json:"device"`
    - `State` `json:"state"`
    - `Run` `json:"run"`
    - `Busy` `json:"busy,omitempty"`
    - `LastError` `json:"last_error,omitempty"`
    - `Debugger` `json:"debugger,omitempty"`
    - `GDBPort int` `json:"gdb_port,omitempty"`
    - `RTT` `json:"rtt,omitempty"`
  - `ProbeStatus.Cores []CoreStatus` `json:"cores,omitempty"`
  - New signatures, with `core` right after the actor (`""` or `"main"` is the main core):
    - `ProbeHalt(ctx, a, core)`, `ProbeGo(ctx, a, core)`, `ProbeReset(ctx, a, core, halt)`
    - `ProbeReadMemory(ctx, a, core, addr, n)`, `ProbeWriteMemory(ctx, a, core, addr, data)`
    - `ProbeRegisters(ctx, a, core)`, `ProbeWriteRegister(ctx, a, core, name, value)`
    - `ProbeMonitor(ctx, a, core, command)`, `ProbeLog(a, core)`
    - `ProbeFlash(ctx, a, core, file, addr, label)`, `ProbeErase(ctx, a, core)`
    - `SetDebugPort(core string, port int)`
    - `AttachDebugger(ctx, a, core)`, `ServeDebugger(ctx, a, core, client)`, `ServeLocalDebugger(ctx, local, core, client)`
  - New methods:
    - `func (t *Target) ProbeCoreStatus(a Actor, core string) (CoreStatus, error)`: needs `view`.
    - `func (t *Target) CheckProbeCore(core string) error`: nil or a `NoSuchCoreError`; used by SSH before accepting.

- [ ] **Step 1: Write the failing tests** with a fake in `cores_test.go`. `fakeCores` implements `Probe` and `MultiCore` with cores `main` and `net`, records each call as `"<core> <op>"`, and fills `Status().Cores`.
  - `TestProbeCoreLookup`:
    - `ProbeHalt` with `""`, `"main"` and `"net"` records `main halt`, `main halt`, `net halt`;
    - `"NET"` returns an error with `errors.Is(err, ErrNoSuchCore)` and the message `its cores are: main, net`;
    - on a single-core fake (no `MultiCore`), `"net"` gives `NoSuchCoreError` with `its cores are: main`.
  - `TestProbeCoreDenials`:
    - a viewer gets `ErrForbidden` for `ProbeHalt(…, "net")`;
    - an agent holding only a console gets `ErrNotHolder` for `ProbeFlash(…, "net", …)`;
    - a viewer may `ProbeReadMemory(…, "net", …)` and `ProbeCoreStatus(…, "net")`.
  - `TestProbeEventsNameTheCore`. After flash, erase and halt on `net`, the timeline details are:
    - `flashed app.hex in <d> on core net`
    - `erased core net`
    - `halted the CPU on core net`

    The same operations on main keep today's text.
  - `TestDebuggerPerCore`:
    - attach on `net` while main has a debugger: allowed;
    - a second attach on `net`: `ErrDebugger`;
    - `Status().Probe.Cores[1]` shows `debugger` and the `gdb_port` set with `SetDebugPort("net", 4000)`;
    - the top-level `GDBPort` is main's.

- [ ] **Step 2: Run and see it fail**

  Run: `go test ./internal/target -run 'ProbeCore|EventsNameTheCore|DebuggerPerCore'`

  Expected: build failure.

- [ ] **Step 3: Implement**
  - `t.probeCore(core string) (Probe, string, error)` resolves the core; the returned name is `""` for main.
  - `probeSession` takes the core.
  - Event suffix: `" on core <name>"` for non-main cores. Erase on a core reads `erased core <name>`.
  - `Status()` copies each core's `gdb_port` and `debugger` from the maps into `Cores[i]`; index 0 is main, key `""`.
  - Update every call site to pass `""`. Behaviour must be unchanged.

- [ ] **Step 4: Run everything**

  Run: `go test -race ./...`

  Expected: PASS. Every existing test passes with `""`.

- [ ] **Step 5: Commit**

  `feat(hub): let probe operations, status and debuggers name a core (#104)`

---

### Task 4: App: build the cores, their RTT consoles and GDB ports

**Files:**
- Modify: `internal/app/probe.go`:
  - `probe` gains `name string` and `cores []*probe`;
  - `newProbe` returns every RTT console;
  - `probe` implements `target.MultiCore`.
- Modify: `internal/app/app.go`:
  - target build (~285-320): one console per RTT, each with its own core's probe;
  - `startTargetLocked` (~452-500): `Run` every core; one GDB listener per core.
- Modify: `internal/app/debug.go`: `serveGDB(ctx, t, core string, ln)`.
- Test: `internal/app/cores_e2e_test.go`. Use `fakeJLink`, `newEmptyBench` and `waitProbe` from `probe_e2e_test.go`. Add a helper `twoCoreDevice(tools string) map[string]any`: name `dk`, device `nRF5340_xxAA_APP`, serial `000000123`, cores `[{name: net, device: nRF5340_xxAA_NET}]`.

**Interfaces:**
- Consumes: `jlink.NewCores` (Task 2); `target.MultiCore`, `CoreStatus` and `SetDebugPort(core, port)` (Task 3); `config.ProbeCore` and `CoreRTTConsole` (Task 1).
- Produces:
  - `func (a *App) newProbe(tc config.Target) (*probe, []rttConsole, error)`, with `type rttConsole struct { spec config.Console; core *probe }`.
  - The main `*probe`'s `Status()` fills `Cores` only when it has extra cores:
    - `Cores[0]` is `{Name: "main", Device: pc.Device, RTT: "rtt" or ""}`;
    - each extra core uses its own device and `rtt-<name>` or `""`.
  - An extra core's `rttWhere` is `"J-Link RTT (<its device>)"`.

- [ ] **Step 1: Write the failing tests**
  - `TestTwoCoreBoard`:
    - create `dk` through `POST /api/v1/admin/targets`;
    - the saved config has one core `net`;
    - connect and release; wait for `ready`;
    - `Status().Probe.Cores` has `main` and `net`, both `ready`, with different non-zero `gdb_port` values, and `rtt` is `rtt` and `rtt-net`;
    - the consoles are `rtt` and `rtt-net`;
    - reading `rtt` shows `app: tick` and reading `rtt-net` shows `net: tick`, both live at once;
    - `tg.ProbeReadMemory(ctx, owner, "net", 0x01000000, 4)` succeeds.
  - `TestHeldOffNetCoreLeavesMainWorking`:
    - `fakejlink.HoldOff("nRF5340_xxAA_NET", true)` before connect;
    - main is `ready`; `Cores[1].State == "error"`, with `last_error` containing `Could not connect to target`;
    - `rtt` keeps ticking; `rtt-net` is not connected;
    - an owner's `ProbeHalt(…, "")` works.
  - `TestRemovingCoresRebuildsTheDevice` (Review Focus 3):
    - `PATCH` the connected `dk` without `cores`;
    - the consoles are `[rtt]`, `Status().Probe.Cores` is nil, and main reaches `ready`.
  - `TestSingleCoreStatusHasNoCores` (Review Focus 5): for the existing `nrf-01` setup, `GET /api/v1/targets/nrf-01/probe` has no `"cores"` substring.
  - `TestGDBPortPerCore`:
    - dial `Cores[1].GDBPort` as `TestPersonAttachesTheirOwnGDB` (`debug_e2e_test.go:93`) does, with its `newGDB(t, conn)` helper;
    - `g.ask("m01000000,4")` answers 8 hex digits;
    - `Status().Probe.Cores[1].Debugger` is set and the top-level `Debugger` is empty.

- [ ] **Step 2: Run and see it fail**

  Run: `go test ./internal/app -run 'TwoCore|HeldOff|RemovingCores|SingleCoreStatus|GDBPortPerCore'`

  Expected: FAIL. There is no `rtt-net` and no cores in the status.

- [ ] **Step 3: Implement** as in the Interfaces block.
  - OpenOCD builds no extra cores; config refuses them.
  - The loopback port per core uses `listenGDB(core.GDBPort)`; `-1` means none, as for main.

- [ ] **Step 4: Run**

  Run: `go test -race ./internal/app`

  Expected: PASS, the existing probe and debug e2e tests included.

- [ ] **Step 5: Commit**

  `feat(hub): give each probe core its session, RTT console and GDB port (#104)`

---

### Task 5: REST: `/probe/cores/{core}/…`

**Files:**
- Modify: `internal/api/probe.go`:
  - `probeRoutes` (73) mirrors every route except `files` under `p + "/cores/{core}"`, and adds `GET p+"/cores/{core}"` → `probeCoreStatus`, which calls `t.ProbeCoreStatus`;
  - every handler passes `r.PathValue("core")`, which is empty on the old routes.
- Modify: `internal/api/api.go`: `Classify` maps `target.ErrNoSuchCore` to HTTP 404, code `no_such_core`.
- Test: `internal/app/cores_e2e_test.go`

**Interfaces:**
- Consumes: the Task 3 signatures.
- Produces:
  - routes `GET|POST /api/v1/targets/{target}/probe/cores/{core}/{flash,erase,reset,halt,go,memory,registers,monitor,log}`;
  - `GET /api/v1/targets/{target}/probe/cores/{core}` returning `target.CoreStatus`.

- [ ] **Step 1: Write the failing test** `TestCoreRoutes`, on the two-core `dk` as the owner with the whole board:
  - `POST …/probe/cores/net/halt`, then `GET …/probe/cores/net`: `run` is `halted`, and `GET …/probe` (main) still says `running`.
  - `POST …/probe/cores/net/go`.
  - Upload `net.bin` with "NET-FW" through `POST …/probe/files`, then `POST …/probe/cores/net/flash` with `{"file_id":…,"address":"0x01000000"}`. Then `GET …/probe/cores/net/memory?address=0x01000000&length=6` shows `NET-FW`.
  - `GET …/probe/cores/main/log` equals `GET …/probe/log`.
  - Review Focus 4: `POST …/probe/cores/NET/halt` gives 404 `no_such_core`, and so does `cores/net%2F..`. Main's `run` is still `running`.
  - `GET /api/v1/targets/dk/events` has `flashed net.bin` with `on core net`.
  - Every other mirrored route answers 200 once on `cores/net`:
    - `POST reset` with `{"halt":true}`;
    - `GET registers` and `POST registers` with `{"name":"r3","value":"0x1"}`;
    - `POST memory` at `0x20000000`;
    - `POST monitor` with `{"command":"regs"}`;
    - `POST erase`.
  - Denial paths:
    - a viewer gets 403 `forbidden` on `POST …/cores/net/halt`;
    - an agent holding only console `rtt` gets 409 `not_holder` on `POST …/cores/net/erase`.

- [ ] **Step 2: Run and see it fail**

  Run: `go test ./internal/app -run TestCoreRoutes`

  Expected: 404 page not found on the core routes.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run**

  Run: `go test -race ./internal/api ./internal/app`

  Expected: PASS.

- [ ] **Step 5: Commit**

  `feat(api): add probe routes for each core (#104)`

---

### Task 6: MCP: `core` on every probe tool

**Files:**
- Modify: `internal/mcpserver/probe.go`:
  - `probeIn` (58) gains `Core`;
  - every tool passes `in.Core`;
  - `probe_status` with a core returns that core's `CoreStatus`;
  - `probeInstructions` and `flashInstructions` get the lines below.
- Test: `internal/app/cores_e2e_test.go`

**Interfaces:**
- Produces: `Core string` `json:"core,omitempty" jsonschema:"a core of the board's probe as list_targets names it, for example net; omit for the main core"`.
- Instruction text to add to `probeInstructions`, verbatim:

  ```
  - A probe can reach several cores of one chip (list_targets shows
    "cores", for example main and net). Every probe tool takes "core";
    leave it out for the main core. Each core's RTT is its own console
    ("rtt-net"). Flashing or erasing one core pauses the others meanwhile;
    on chips whose cores share one flash it also changes the others'.
  ```

- [ ] **Step 1: Write the failing test** `TestMCPCoreArgument`, on the two-core `dk` with an agent and flash on:
  - `probe_halt {core: net}` and `probe_status {core: net}` show `halted`; `probe_status` without core shows main `running`;
  - `probe_flash {core: net, content_base64: "NET-FW", file_name: "net.bin", address: "0x01000000"}` succeeds;
  - `probe_read_memory {core: net, …}` shows `|NET-FW|`;
  - every other probe tool succeeds once with `core: net`: `probe_reset {halt: true}`, `probe_registers`, `probe_write_register`, `probe_write_memory`, `probe_monitor {command: "regs"}`, `probe_log`, `probe_go`, `probe_erase`;
  - `probe_go {core: "nope"}` is an error containing `no_such_core` and `its cores are: main, net`;
  - `list_targets` output contains `"rtt-net"` and `"cores"`;
  - for the single-core board of `TestJLinkBoardFromTheWebUIToTheAgent`, `probe_status` output has no `"cores"` (Review Focus 5).

- [ ] **Step 2: Run and see it fail**

  Run: `go test ./internal/app -run TestMCPCoreArgument`

  Expected: FAIL: the go-sdk rejects the additional property `core`.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run**

  Run: `go test -race ./internal/mcpserver ./internal/app`

  Expected: PASS.

- [ ] **Step 5: Commit**

  `feat(mcp): add a core argument to the probe tools (#104)`

---

### Task 7: Mesh: older hubs refuse, flash switch kept

**Files:**
- Modify: `internal/api/remote.go`:
  - `agentGroup` (148) also matches `probe/cores/{core}/flash|erase`;
  - `proxy` (176) translates an older hub's plain 404 on a core route;
  - `forward` passes the tail to `proxy`.
- Modify: `internal/api/probe.go`: `probeFlash` and `probeErase` on core routes refuse an agent of a hub too old to check its flash switch.
- Modify: `internal/update/update.go`: add `AtLeast`.
- Modify: `internal/mcpserver/mesh.go`: `forward` (131) translates the older hub's refusal of `core`.
- Test: `internal/api/remote_test.go` (its `fakeRemote` and test servers), `internal/mcpserver/mesh_test.go`, `internal/update/update_test.go`

**Interfaces:**
- Produces:
  - `func AtLeast(v, release string) bool` in `update`: true when `v` is `release`, a later release, or a build made from one (`releaseOf`). False for builds that are not made from a release.
  - In `api`: `const firstCoresRelease = "0.11.0"`.
  - In `api`: `type staleHub struct{ hub string }`:
    - `Error()` is `hub <hub> is too old to apply its flash setting to cores; update it`;
    - `Unwrap()` returns `ErrToolOff`, so the code is `tool_off`.
  - The edge's translation: an `ErrorBody{Code: "no_such_core", Error: "hub <hub> does not support cores; update it"}` with HTTP 404. MCP uses the same code and text.

- [ ] **Step 1: Write the failing tests**
  - `TestAtLeast` in `update`:
    - `AtLeast("v0.11.0","0.11.0")` is true;
    - `"v0.11.0-3-gabc123"` is true;
    - `"v0.10.1-30-gabc123"` is false;
    - `"v0.12.0"` is true;
    - `"dev"` is false.
  - `TestAgentGroupCores` (table on `agentGroup`):
    - `/probe/cores/net/flash` and `/probe/cores/net/erase` give `flash`;
    - `/probe/cores/net/halt` gives no group;
    - `/probe/cores/net%2Fx/flash` gives `flash`: the segment unescapes to one name.
  - `TestEdgeFlashSwitchCoversCores`: the edge's agents may not flash (`AgentsMayUse` false). `POST /api/v1/targets/lab-b%2Fdk/probe/cores/net/flash` as an agent gets `tool_off`, and the fake owner records no call.
  - `TestOlderHubAnswersCoreRoutes`:
    - the fake owner `lab-b` answers `/probe/cores/…` with Go's plain `404 page not found` (`http.NotFound`);
    - the edge replies 404 JSON `no_such_core` with `hub lab-b does not support cores; update it`;
    - a JSON 404 from the owner (`{"code":"not_found"}`) passes through unchanged.
  - `TestStaleHubAgentRefusedOnCoreFlash`: an owner-side `api.Server` whose `Remote.Hubs()` lists the origin hub with `Version: "v0.10.1"`.
    - An agent principal with that `OriginID` posting to `…/probe/cores/net/flash` gets `tool_off` with the stale-hub text.
    - With `Version: "v0.11.0"` the request gets past this check: on a board without that core, it ends in `no_such_core`.
    - The old route `…/probe/flash` is not affected.
  - `TestForwardedCoreToOlderHub` (mcpserver):
    - the fake hub `lab-b` serves an MCP server whose `probe_halt` takes only `{target}` (its own `mcp.NewServer`, with the tool's input struct lacking `core`);
    - `probe_halt {target: "lab-b/dk", core: "net"}` through the edge returns `no_such_core` with `lab-b does not support cores; update it`;
    - the fake hub's handler never ran.
    - If this test shows the go-sdk accepting the extra property, stop and report. The anti-goal then needs the edge to check the hub's version before forwarding `core`; that changes the spec.

- [ ] **Step 2: Run and see them fail**

  Run: `go test ./internal/update ./internal/api ./internal/mcpserver -run 'AtLeast|AgentGroupCores|FlashSwitchCoversCores|OlderHub|StaleHub|ForwardedCore'`

  Expected: FAIL.

- [ ] **Step 3: Implement**
  - The 404 translation lives in `proxy`'s `ModifyResponse`, only when the forwarded tail is a core route. It applies only when the status is 404 and the `Content-Type` is not `application/json`.
  - The MCP translation lives in `forward`, only when the arguments carry a non-empty `core`. It replaces a `bad_request` result whose text contains `core`.

- [ ] **Step 4: Run**

  Run: `go test -race ./...`

  Expected: PASS.

- [ ] **Step 5: Commit**

  `feat(mesh): keep core calls and the flash switch safe across hub versions (#104)`

---

### Task 8: SSH: `gdb-<core>`

**Files:**
- Modify: `internal/sshserver/sshserver.go` (~225-265):
  - host `gdb` is main;
  - `gdb-<core>` is that core, checked with `t.CheckProbeCore` before `Accept`;
  - the rejection message is the `NoSuchCoreError` text.
- Test: `internal/app/debug_e2e_test.go`, next to `TestGDBThroughTheSSHServer` (201).

- [ ] **Step 1: Write the failing test** `TestGDBThroughTheSSHServerToACore`:
  - `-L`-style `direct-tcpip` to host `gdb-net` on the two-core `dk` answers `$?#3f`;
  - host `gdb-nope` is rejected with a message containing `its cores are: main, net`;
  - host `gdb` still reaches main.
- [ ] **Step 2: Run and see it fail**

  Run: `go test ./internal/app -run ToACore`

  Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run**

  Run: `go test -race ./internal/app ./internal/sshserver`

  Expected: PASS.

- [ ] **Step 5: Commit**

  `feat(ssh): forward a person's GDB to any probe core (#104)`

---

### Task 9: Spike on the bench (checkpoint, owner involved)

No product code. The web UI work does not start until this task's checks pass or the owner decides otherwise.

- [ ] **Step 1: Build**

  Run: `make check && make windows`

  Expected: `dist/benchhub-windows-amd64.exe`. Note its `--version` output; it is a development build made from `v0.10.1`.

- [ ] **Step 2: Hand off.** Give the owner:
  - the exe's path on this machine;
  - the steps: stop the hub, back up `benchhub.yaml` and the exe, swap in the test build, start it;
  - the YAML change.
    - Under `nrf5340-dk-1`'s `probe:`, add:

      ```yaml
          cores:
            - name: net
              device: nRF5340_xxAA_NET
      ```

    - Delete the `nrf5340-dk-1.net` device.
    - Leave `nrf5340-dk-2` and `nrf5340-dk-2.net` as they are.
  - Wait for the owner to say it is running.
- [ ] **Step 3: Check 1, both sessions up together.**
  - `list_targets` / `probe_status` for `nrf5340-dk-1` show `cores` `main` and `net`.
  - After connecting, both show `ready`.
  - `console_read` on `rtt` shows the application's boot lines. `rtt-net` connects; the network-core image prints nothing on RTT, so "connected" is the bar.
  - Leave it 5 minutes: neither session restarts (`probe_log` for each core shows one server start).
- [ ] **Step 4: Check 2, network core held off.**
  - `probe_erase` on main. That erases the application, so the network core stays held off.
  - Main is `ready` and `rtt` reconnects. `net` goes `error` with the J-Link's message, and main is not disturbed for 2 minutes.
  - Flash the application back (`nrf5340_node` `build/fw/nrf5340_node/zephyr/zephyr.hex`). `net` comes back to `ready` by itself.
- [ ] **Step 5: Check 3, flash each core.**
  - Flash the network core with `build/fw/ipc_radio/zephyr/zephyr.hex` on `core: net`, then the application on main.
  - Both report success and both sessions return to `ready`.
  - On `rtt`, the node's `boot` event appears and `ble status` reports the controller up.
- [ ] **Step 6: Client schemas.** If the MCP client's tool schemas predate the swap and lack `core`, run the core calls through REST. Use the `cores/{core}` routes with the token handling of `nrf5340_node/tools/benchhub/upload.py` (`upload.DIRECT`, token never printed).
- [ ] **Step 7: Report and restore.**
  - Write the results in the conversation, with tool outputs.
  - Ask the owner to put back the released exe and the backed-up YAML. Confirm with `list_targets` that `nrf5340-dk-1.net` is back.
  - **If check 1 or 2 failed:** stop. The fallback (spec, approach 2 for extra cores) is decided with the owner before any further task.

---

### Task 10: Web UI: the cores in the device editor

**Files:**
- Modify: `internal/webui/static/index.html`. In the probe panel (~445-500), below `#f-jrtt` and above `#probe-advanced`, add:
  - `<fieldset id="f-cores">` with legend "Other cores on this probe";
  - `<div id="f-cores-rows">`;
  - `<button type="button" id="f-core-add">`;
  - `<datalist id="core-devices">` with only `nRF5340_xxAA_NET`.
- Modify: `internal/webui/static/app.js`:
  - `syncProbeFields` (2691) hides `#f-cores` for OpenOCD;
  - the form fill and the save (`body.probe = {…}` at 2818/2835) read and write `cores`;
  - each row has name, device (`list="core-devices"`), an RTT checkbox, an Advanced `<details>` with RTT address and GDB port, and a remove button.
- Modify: `internal/webui/static/i18n.js` (zh-CN strings for every new label) and `server-i18n.js` (every config error added in Task 1).
- Test: `internal/webui/webui_test.go`

- [ ] **Step 1: Write the failing test** `TestProbeCoresEditor`:
  - the `probe` panel of the device editor contains `id="f-cores"`, `id="f-cores-rows"`, `id="f-core-add"` and `id="core-devices"`;
  - the datalist lists `nRF5340_xxAA_NET` and nothing else;
  - `app.js` contains `cores:` inside the probe body it sends.

  `TestScriptFindsItsElements` and the i18n tests must stay green with the new strings.
- [ ] **Step 2: Run and see it fail**

  Run: `go test ./internal/webui`

  Expected: FAIL.

- [ ] **Step 3: Implement.**
- [ ] **Step 4: Check it**
  - Run `go test ./internal/webui ./internal/app`; expect PASS.
  - A round trip: start `go run ./cmd/benchhub` with a temporary config and `-no-browser`, add a device with core `net` in a **headless** browser, save, and check that `benchhub.yaml` holds `cores`. Never open a GUI browser on this host.
- [ ] **Step 5: Commit**

  `feat(web): edit a probe's other cores (#104)`

---

### Task 11: Web UI: core switcher on the device page

**Files:**
- Modify: `internal/webui/static/index.html`: inside `#probe-box`, add `<div id="probe-cores" role="tablist">`, hidden when there are no cores.
- Modify: `internal/webui/static/app.js`:
  - `renderProbe(tg, p)` (1689) draws one tab per `p.cores` entry, each with the core name and a state pill from `state`, and shows the chosen core's state, error, run state and GDB port;
  - `state.probeCore[tg.name]` (default `main`) is the choice;
  - `probeAction` (1760), `onFlashFile` (1776) and `openMemory` (1965) prefix the probe path with `/cores/<core>` when the choice is not `main`;
  - the Flash and Erase confirmations name the core and add the shared-flash warning.
- Modify: `i18n.js` and `server-i18n.js` (`no core %q on this probe…`, `hub … does not support cores…`, `hub … is too old…`).
- Test: `internal/webui/webui_test.go`

- [ ] **Step 1: Write the failing test** `TestProbeCoreSwitcher`:
  - `#probe-cores` exists inside `#probe-box`;
  - `app.js` builds probe URLs through one function `probePath(tg, rest)` that adds `/cores/` + `encodeURIComponent(core)`;
  - no other `"/probe/"` string concatenation remains outside it;
  - the confirmation text keys exist in `i18n.js`.
- [ ] **Step 2: Run and see it fail**

  Run: `go test ./internal/webui -run ProbeCoreSwitcher`

  Expected: FAIL.

- [ ] **Step 3: Implement.**
- [ ] **Step 4: Check it**
  - Run `go test ./internal/webui`; expect PASS.
  - In a headless browser on a fake two-core device (Task 4's setup through `go run`), switching to `net` and pressing Halt makes `GET …/probe/cores/net` say `halted`.
- [ ] **Step 5: Commit**

  `feat(web): switch the probe panel between cores (#104)`

---

### Task 12: Documentation and example

**Files:**
- Modify: `docs/debugging.md` and `docs/zh-CN/debugging.md`: a new section "Chips with several cores" (中文：「多核芯片」) covering:
  - the YAML from the spec;
  - the nRF5340 example;
  - what a held-off core looks like (`error` on that core only; it recovers once the application starts it);
  - that flashing one core pauses the others;
  - the shared-flash warning (RP2040, STM32H7);
  - moving from two devices to one: add `cores`, connect, check both cores, delete the `.net` device;
  - SSH `gdb-<core>` and one loopback port per core.
- Modify: `docs/mcp-tools.md` and `docs/zh-CN/mcp-tools.md`: `core` on the probe tools, `no_such_core` in the error table, and `rtt-<core>`.
- Modify: `docs/design.md` and `docs/zh-CN/design.md`: under Debug probes, sessions per core, the link-wide flash lock, and the mesh rules (path routes, `0.11.0` check).
- Modify: `docs/mesh.md` and `docs/zh-CN/mesh.md`: one paragraph on core calls to older hubs and the flash-switch check.
- Modify: `README.md` and `README.zh-CN.md`: one line in the probe feature list.
- Create: `examples/targets/nrf5340dk-jlink.yaml`, with `serial` left as a placeholder comment.

- [ ] **Step 1: Write the docs.** Every English change has its zh-CN counterpart in the same commit.
- [ ] **Step 2: Check them**

  Run: `make check`

  Expected: PASS.

  Also run `go test ./internal/config -run TestExamplesParse`, which loads every file in `examples/targets/`, the new one included.
- [ ] **Step 3: Commit**

  `docs: describe chips with several cores on one probe (#104)`

---

### Task 13: Branch finish

- [ ] **Step 1: Full verification**

  Run: `make check && make windows && make linux`

  Expected: all succeed.

- [ ] **Step 2: Rebase** onto `main` (`git fetch` is not needed; use the local `main`).

  Run `git rebase main`, then re-run `make check`. The history is linear.

- [ ] **Step 3: Report** to the owner: the branch, the commits, the test results and the spike results. Push, tag and release happen only when the owner asks; the release is `v0.11.0` (minor).
