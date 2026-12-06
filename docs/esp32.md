# Flashing ESP32 boards over the serial port

[简体中文](zh-CN/esp32.md)

Most Espressif boards have no debug probe, only a USB serial port, and are programmed through it with Espressif's [esptool](https://github.com/espressif/esptool). benchhub runs esptool for you on the port of a serial console. One cable then serves both the console and flashing, and an agent can build, flash and read the boot log without a person in between.

> **Status.** Tried on an ESP32-S3-DevKitM-1 through both of its ports: the USB-to-UART bridge and the chip's own USB port (USB-Serial-JTAG). Separate files and a merged image flashed both ways, and the boot log was complete from the ROM's first line. Other boards may differ in the ways listed under [What may differ on your board](#what-may-differ-on-your-board).

To flash through a debug probe instead (ESP32-C3 and -S3 have JTAG on their USB port), see [openocd.md](openocd.md). The serial way needs nothing but the cable and works on every ESP32 and ESP8266 board.

## What to install

Install esptool on the bench PC; benchhub does not include it.

```sh
pip install esptool        # then: esptool version
```

ESP-IDF installs it as well. benchhub looks for `esptool` and `esptool.py` on `PATH`, then tries `python3 -m esptool` and `python -m esptool`. If esptool is somewhere else, give its full path in the device's settings.

## Setting it up

In the device's settings, open the serial console on the board's USB port and unfold **Flashing over this port**:

| Field | What to enter |
|---|---|
| **Tool** | esptool |
| **Chip** | esptool's name for the chip (`esp32`, `esp32c3`, `esp32s3`, …), or empty to let esptool detect it |
| **Speed while flashing** | Empty for 460800. It is independent of the console's own baud rate. |
| **Program** | Empty when esptool is on `PATH`, otherwise its full path |

In `benchhub.yaml`:

```yaml
consoles:
  - name: uart
    driver: serial
    port: COM7
    baud: 115200
    flash:
      tool: esptool
      chip: esp32c3
      # baud: 460800       # speed while flashing
      # program: C:\tools\esptool.exe
```

## Flashing

**Flash…** above the terminal takes up to three files, each with its flash offset. An ESP-IDF build lists the files and offsets in `build/flasher_args.json`; typically:

| File | Offset |
|---|---|
| `bootloader.bin` | `0x0` (ESP32-C3, -S3, -C6) or `0x1000` (ESP32, ESP32-S2) |
| `partition-table.bin` | `0x8000` |
| the application | `0x10000` |

A single merged image goes to `0x0`. **Erase the whole flash first** also wipes what the firmware stored on the chip, such as Wi-Fi settings.

What happens:

1. benchhub closes the console's serial port, because esptool needs the port to itself. The console shows "the port is with esptool" and takes no keys.
2. esptool puts the chip into its bootloader, writes and verifies the files, and leaves the chip there.
3. benchhub opens the port again and resets the chip itself with a pulse on RTS. Because the reset comes after the port is open, the boot log is in the console from its first line.

If the tool fails, the page shows its output, and the port comes back all the same.

One chip takes one flash at a time. While esptool runs, a flash or erase through the debug probe or through the board's other serial port is refused (`flash_running`), and so are the probe's other operations: esptool has reset the chip into its loader, and a halt or reset would break the flash. The same holds the other way round while the probe flashes.

A flash is also refused while the board is being disconnected (`not_connected`), and while benchhub installs an update (`updating`), because the restart would stop it halfway.

A flash that has started runs to completion, even when a person takes control or the agent's connection drops, because stopping esptool halfway would leave the chip half-written. It is given up after 30 minutes. The chip is reset when the flash ends, also when a person took control in the meantime.

Until esptool is done, nothing else may have its port. Disconnecting the board, connecting another device on the same port with take over, and editing or removing the device are refused (`flash_running`), and installing an update is refused too (`cannot_update`), since it restarts benchhub. Stopping benchhub (Ctrl+C, **Quit benchhub** in the tray, or the service stopping) does stop esptool, and the timeline says the chip may be half-written: flash it again after the restart.

From a script:

```sh
benchhub flash esp-board 0x0 bootloader.bin 0x8000 partition-table.bin 0x10000 app.bin
benchhub flash -erase-all esp-board          # erase only
```

## Agents

Agents get the tool `serial_flash` only after you tick **Flash over the serial port (esptool)** under **Settings → AI tools**. Like flashing through a debug probe, it is off until the bench's owner turns it on, and while it is off the REST API refuses an agent's token too (`tool_off`).

Flashing needs the whole board, since it also resets the chip, so call `acquire_control` without `consoles`. It is refused while someone else holds any console. A typical run:

```text
acquire_control                                → the whole board
serial_flash   files: [{file_id: "…", address: "0x0"}, {file_id: "…", address: "0x8000"}, {file_id: "…", address: "0x10000"}]
               → "the chip was reset; its output starts at since=18234"
console_expect pattern: "app_main|Guru Meditation" since: 18234
release_control
```

Upload the files first with `POST /api/v1/targets/<device>/files?name=app.bin`, or pass small ones inline as `content_base64`. One call takes up to 16 files.

## What may differ on your board

- **The reset after flashing** needs the usual auto-reset circuit (RTS to the chip's enable pin) or the USB port built into the chip. On a port without modem lines, benchhub says the chip was not reset: press the board's reset button.
- **Entering the bootloader**: esptool does this through DTR and RTS as well. On a board without that circuit, hold its BOOT button while you reset it, then flash.
- **Opening the port**: a console flashed with esptool keeps DTR and RTS off while it is open. Raised, they reach the chip's reset and boot pins: Windows raises both when a port opens and drops them one at a time when it closes, which reset an ESP32-S3-BOX-3 on every connect and sometimes left it silent in its bootloader. On Linux and macOS the system still raises them for a moment on open; benchhub drops RTS first, then DTR.
- **Boards flashed through the chip's own USB port** (ESP32-C3, -S3): the serial port may disappear for a moment when the chip resets. benchhub reopens it within about a second, so the first lines of the boot log can be missing; on the ESP32-S3-DevKitM-1 nothing was missing. Give the console the adapter's USB serial number rather than a port name, so that it is found again if the name changes.
- **Typing on the chip's own USB port**: ESP-IDF's default console is on the UART. The copy it sends to the USB-Serial-JTAG port is output only, and the firmware never reads that port. What you type there is not taken: the USB port refuses it, and after a few seconds benchhub gives the write up with `not_taking_input`. Type on the UART, or build the firmware with the USB-Serial-JTAG port as its primary console (`CONFIG_ESP_CONSOLE_USB_SERIAL_JTAG`).
- **esptool versions**: esptool 5 renamed its commands and choices (`write_flash` became `write-flash`, `no_reset` became `no-reset`). It still takes the old names but warns about each on every run. benchhub asks esptool for its version once (`esptool version`) and uses the new names from version 5 on, the old ones otherwise or when the version cannot be read. Checked with esptool 5.7.0 on an ESP32-S3.
