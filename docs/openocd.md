# Other debug probes through OpenOCD

[简体中文](zh-CN/openocd.md)

A SEGGER J-Link is driven by SEGGER's software. Every other probe goes through [OpenOCD](https://openocd.org/): ST-Link, CMSIS-DAP and DAPLink, the JTAG built into newer ESP32 chips, and whatever else OpenOCD has an interface script for. benchhub starts the OpenOCD you installed, as it starts the J-Link GDB Server, and offers the same buttons in the page and the same tools to agents.

> **Status.** This driver is new. On real hardware it has flashed, reset, halted and read an RP2350 (Raspberry Pi Pico 2 W) through a CMSIS-DAP probe; an STM32F401 (NUCLEO-F401RE) through its on-board ST-Link, including watchpoints, faults and register writes; and an ESP32-S3 through its own USB JTAG with Espressif's OpenOCD. Other probes and chips have only run against a simulated OpenOCD. Please report what you find, with the output of `probe_log`.

## What to install

benchhub ships no OpenOCD. Install one on the bench PC:

| For | Install | Notes |
|---|---|---|
| STM32, RP2040 and other Arm chips | A current OpenOCD, for example the [xPack OpenOCD](https://xpack-dev-tools.github.io/openocd-xpack/) build | Old distribution packages lack newer chips. |
| RP2350 (Raspberry Pi Pico 2, Pico 2 W) | Raspberry Pi's build: `openocd-…-x64-win.zip` (or the Linux or macOS archive) from the [pico-sdk-tools releases](https://github.com/raspberrypi/pico-sdk-tools/releases). The Raspberry Pi Pico extension for VS Code installs the same build. | OpenOCD 0.12.0 has no `target/rp2350.cfg`. |
| ESP32 | Espressif's build, [openocd-esp32](https://github.com/espressif/openocd-esp32) (ESP-IDF installs it) | Mainline OpenOCD cannot flash ESP32 chips. |

`openocd` must run from a new command prompt. If it does not, set **OpenOCD program** under **Advanced** in the device's **Debug probe** tab to the program or its folder.

On Windows some probes also need a driver:

- **ST-Link**: ST's ST-Link driver.
- **CMSIS-DAP**: none for most probes.
- **ESP32 built-in JTAG**: Espressif's USB JTAG driver (ESP-IDF's installer offers it), or WinUSB set with Zadig for the "USB JTAG/serial debug unit" interface.

## Setting up a device

In the device's settings open the **Debug probe** tab, tick **This board has a debug probe**, and under **Probe** choose **OpenOCD: ST-Link, CMSIS-DAP, ESP32 built-in JTAG and others**.

| Setting | What to enter |
|---|---|
| **Adapter** | The probe: **ST-Link**, **CMSIS-DAP / DAPLink**, or **Named by the board script (ESP32 built-in JTAG)**. **Other script…** takes any interface script of your OpenOCD. |
| **Chip or board script** | The script for the chip, as you would pass it after `-f`: `target/stm32f4x.cfg`, `target/rp2040.cfg`, `board/esp32c3-builtin.cfg`, … |
| **Probe serial number** | Only needed with several probes of the same kind attached. |
| **Speed (kHz)** | Empty keeps the script's default. Some scripts set none, `target/rp2350.cfg` among them, and OpenOCD then runs at 100 kHz, which makes flashing slow: enter 4000, for example. Lower it for long or poor wiring. |
| **Extra OpenOCD commands** (Advanced) | One per line, run in order before `init`, for example `transport select swd`. |
| **Reset the chip after connecting** (Advanced) | OpenOCD halts the CPU when benchhub connects, and benchhub lets it run on. With this ticked, benchhub resets the chip instead, each time OpenOCD has started. Tick it for the RP2350 (see below). |

Examples:

| Board | Adapter | Script |
|---|---|---|
| ST Nucleo (ST-Link on board) | ST-Link | `target/stm32f4x.cfg`, or the script of the chip's family |
| A board on a CMSIS-DAP probe | CMSIS-DAP / DAPLink | the chip's script, for example `target/rp2040.cfg` |
| Raspberry Pi Pico 2 or Pico 2 W on a CMSIS-DAP probe | CMSIS-DAP / DAPLink | `target/rp2350.cfg` (`target/rp2350-riscv.cfg` for firmware built for the RISC-V cores) |
| ESP32-C3 or -S3 through its own USB port | Named by the board script | `board/esp32c3-builtin.cfg`, `board/esp32s3-builtin.cfg` |

Many probes label their pins for JTAG. For SWD, wire **TCK** (or CK) to the board's SWCLK, **TMS** (or IO) to SWDIO, and GND to GND; TDI and TDO stay free.

In `benchhub.yaml`:

```yaml
targets:
  - name: nucleo-01
    consoles:
      - {name: uart0, driver: serial, port: COM9, baud: 115200}
    probe:
      driver: openocd
      adapter: interface/stlink.cfg
      target: target/stm32f4x.cfg
      # speed: 4000                     # kHz; empty keeps the script's default
      # openocd: C:\tools\openocd      # the program or its folder
      # serial: 066DFF…                 # with several probes attached
      # commands: ["transport select swd"]
      # reset_on_connect: true          # for an RP2350
```

### Raspberry Pi Pico 2 (RP2350)

Tick **Reset the chip after connecting**. When OpenOCD connects to an RP2350, it reads the flash chip's ID by running a few instructions on the chip, and these turn off the coprocessors the running firmware has set up (the GPIO coprocessor and the FPU). The firmware then stops with a HardFault the next time it uses them, typically within a second. Without the setting, press **Reset** after connecting. This happens once each time OpenOCD starts; flashing and resetting afterwards are fine.

Set **Speed (kHz)** too, for example to 4000: `target/rp2350.cfg` sets none.

## What works how

- **Reset, halt, run, memory, registers** work as with a J-Link. OpenOCD halts the CPU when benchhub connects to it; benchhub lets it run again at once, or resets it when **Reset the chip after connecting** is ticked.
- **Flash** programs, verifies and starts a `.hex`, `.elf` or `.bin` (`program … verify reset`). A `.bin` needs its address. While it flashes, RTT is stopped and OpenOCD does not save the RAM its flash algorithm borrows (`-work-area-backup 0`): the reset at the end throws that RAM away anyway, and writing it back was slow and failed on a DAPLink's HID transport.
- **CPU state**: benchhub asks OpenOCD every second whether the CPU runs, so a chip that stopped by itself (at a fault handler's breakpoint instruction, or a watchpoint set with `probe_monitor "wp …"`) shows as halted.
- **ESP32 flashing** takes one `.bin` at a time with its address, as the build prints them (for example the bootloader at `0x0` or `0x1000`, the partition table at `0x8000`, the application at `0x10000`). An `.elf` or `.hex` is refused, because OpenOCD would write it at the addresses inside it, which on an ESP32 are not flash offsets. The chip's USB port is also its serial console: add a serial console on that port to the same device. Without a probe, the same chips are flashed through that serial port with esptool; see [esp32.md](esp32.md).
- **ESP32 memory**: Espressif's OpenOCD reads an ESP32's memory through the halted CPU, so call `probe_halt` first and `probe_go` after.
- **ESP32 registers**: Espressif's OpenOCD names no registers to GDB for the Xtensa cores (ESP32, -S2, -S3), so benchhub reads them with OpenOCD's `reg` command: `pc`, `a0`…`a15` (the current register window), `ar0`…`ar63`, `ps`, `sar`, `exccause`, `excvaddr`, `epc1`, … The 128-bit vector registers are left out.
- **Erase** erases the first flash bank and leaves the CPU halted.
- **Memory writes** (`probe_write_memory`) reach RAM and peripherals. A write that reaches flash, as OpenOCD's memory map marks it, is refused: OpenOCD would answer OK and the chip would ignore it (an STM32 only sets error flags in its flash controller). Program flash with **Flash…**.
- **Errors** carry OpenOCD's own words where it gave some, such as `Failed to read memory at 0x60000000`.
- **A lost connection**: OpenOCD closes benchhub's GDB connection after some protocol errors. benchhub notices on the next operation, shows **Not connected** with the reason, and starts OpenOCD again, which takes a few seconds. The CPU then runs, or is reset when **Reset the chip after connecting** is ticked.
- **RTT** is the `rtt` console, as with a J-Link, when the firmware uses SEGGER RTT. benchhub looks for the firmware's control block after connecting, after flashing and after a reset, so a chip without RTT firmware, such as a new board, can still be flashed. If the console stays silent, set the control block's address under **Advanced** (`arm-none-eabi-nm app.elf | grep _SEGGER_RTT` prints it). RTT is not offered for ESP32 chips.
- **Monitor commands** (`probe_monitor`) are OpenOCD commands: `reset init`, `flash info 0`, `mdw 0x20000000 4`, `wp 0x20000aba 1 w` (stop when the firmware writes that byte), `rwp 0x20000aba`.
- **Your own GDB** attaches as described in [debugging.md](debugging.md).

OpenOCD's ports stay on the bench PC: benchhub starts it bound to `127.0.0.1`, with its telnet and Tcl ports off.

### Finding a crash

This worked on a Raspberry Pi Pico 2 and applies to any Cortex-M; an ESP32 follows after the list.

1. The console goes quiet and `probe_status` shows `halted`: the firmware is in a fault handler. `probe_registers` shows the PC there, and the LR holds an `EXC_RETURN` value such as `0xffffffe9`.
2. Read the exception frame at SP with `probe_read_memory` (r0–r3, r12, LR, PC, xPSR: 32 bytes) and the fault registers at `0xe000ed28` (CFSR, HFSR, DFSR, MMFAR, BFAR: 20 bytes). Pass the stacked PC and LR through `arm-none-eabi-addr2line -e app.elf` to get the source line.
3. For a hang, halt, read the PC and go, a few times. The same PC every time is the loop.
4. On a chip with two cores, look at both. After `probe_monitor "targets <chip>.cpu1"`, `probe_monitor "reg pc"` reads the second core (on an ESP32, so does `probe_registers`); `targets <chip>.cpu0` goes back.
5. For memory that changes behind your back, a write watchpoint stops the CPU at the instruction that writes it. OpenOCD sets watchpoints only on a halted CPU: `probe_halt`, `probe_monitor "wp <address> <length> w"`, `probe_go`. `probe_status` shows `halted` once it hits. Remove it with `rwp <address>`. A device halted for long loses its Bluetooth connection.
6. For a stack overflow that corrupts memory silently on a Cortex-M33, set the stack limit with `probe_write_register` (`msplim_s` to the bottom of the stack, with the CPU halted). The next overflow faults at once with CFSR `0x00100000` (STKOF), at the instruction that moved SP.

On an ESP32 (tried on an ESP32-S3 through its own USB JTAG), ESP-IDF's panic handler notices the debugger. Instead of printing a backtrace and restarting, it stops the CPU at the faulting instruction ("Setting breakpoint at 0x… and returning"), and `probe_status` shows `halted`. `probe_registers` then shows `exccause` (28 LoadProhibited, 29 StoreProhibited, 20 InstrFetchProhibited, …), `excvaddr` (the address it tried to use) and `pc`; `xtensa-esp32s3-elf-addr2line -e app.elf <pc>` gives the line. `a0` is the return address with the register window in its top two bits: replace them with `0x4` (`0x8200e01a` becomes `0x4200e01a`). An address in ROM (`0x4000_0000`–`0x4006_0000` on the S3) resolves against ESP-IDF's ROM ELF files (`$ESP_ROM_ELF_DIR`). Resuming faults again; `probe_reset` restarts. A watchpoint stops with `debugcause` `0x4`.

## When it does not connect

The probe bar shows **Not connected** with OpenOCD's own reason, and `probe_log` has the whole output.

| Reason shown | Cause |
|---|---|
| "OpenOCD not found" | Install it, or set **OpenOCD program**. |
| "Can't find target/…cfg" | The script is not part of this OpenOCD. Check the name, or use a newer build (Espressif's for ESP32). |
| "open failed", "unable to find a matching CMSIS-DAP device", "No J-Link device found" | The probe is not plugged in, another program has it, or its Windows driver is missing. |
| "init mode failed", "Error connecting DP", "Examination failed" | The probe works but the chip does not answer: the board is off, the wiring or the script is wrong, or the speed is too high. |
| "error writing data", "CMSIS-DAP command mismatch", then OpenOCD stops (`probe_log`) | The probe speaks CMSIS-DAP v1 over USB HID (the log says which), and large transfers fail now and then. benchhub restarts OpenOCD; flash again, and reconnect the device if its serial console on the same probe has gone quiet. For good, update the probe's firmware to one with CMSIS-DAP v2 (USB bulk), which is also much faster. |
| "Target not halted" on erase or flash | Try **Reset** first. Some chips need `reset init` (send it with `probe_monitor`). |
