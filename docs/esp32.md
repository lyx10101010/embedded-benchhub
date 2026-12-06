# Flashing ESP32 boards over the serial port

Most Espressif boards have no debug probe, only a USB serial port, and are programmed through it with Espressif's [esptool](https://github.com/espressif/esptool). benchhub runs esptool for you on the port of a serial console, so that one cable serves both the console and flashing, and an agent can build, flash and read the boot log without a person in between.

> **Status.** Tried on an ESP32-S3-DevKitM-1, through both its ports: the USB-to-UART bridge and the chip's own USB port (USB-Serial-JTAG). Separate files and a merged image flashed, and the boot log was complete from the ROM's first line both ways. Other boards may differ in the ways listed under [What may differ on your board](#what-may-differ-on-your-board).

For flashing through a debug probe instead (ESP32-C3 and -S3 have JTAG on their USB port), see [openocd.md](openocd.md). The serial way needs nothing but the cable and works on every ESP32 and ESP8266 board.

## What to install

esptool, on the bench machine. benchhub does not include it.

```sh
pip install esptool        # then: esptool version
```

ESP-IDF installs it as well. benchhub looks for `esptool` and `esptool.py` on `PATH`, then tries `python -m esptool`. If it is somewhere else, give the full path in the device's settings.

## Setting it up

In the device's settings, open the serial console of the board's USB port and unfold **Flashing over this port**:

| Field | What to enter |
|---|---|
| **Tool** | esptool |
| **Chip** | esptool's name for the chip (`esp32`, `esp32c3`, `esp32s3`, …), or empty to let esptool detect it |
| **Speed while flashing** | Empty for 460800. It is independent of the console's own baud rate. |
| **Program** | Empty when esptool is on `PATH`; otherwise its full path |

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
```

## Flashing

**Flash…** above the terminal takes up to three files, each with its flash offset. An ESP-IDF build lists files and offsets in `build/flasher_args.json`; typically:

| File | Offset |
|---|---|
| `bootloader.bin` | `0x0` (ESP32-C3, -S3, -C6) or `0x1000` (ESP32, ESP32-S2) |
| `partition-table.bin` | `0x8000` |
| the application | `0x10000` |

A single merged image goes to `0x0`. **Erase the whole flash first** also wipes what the firmware stored on the chip, such as Wi-Fi settings.

What happens:

1. benchhub closes the console's serial port, because esptool needs the port to itself. The console shows "the port is with esptool" and takes no keys.
2. esptool puts the chip into its bootloader, writes and verifies the files, and leaves the chip there.
3. benchhub opens the port again and resets the chip itself with a pulse on RTS. Doing the reset after reopening means the boot log is in the console from its first line.

If the tool fails, its own output is shown, and the port comes back all the same.

One chip takes one flash at a time. While esptool runs, a flash or erase through the debug probe, or through the board's other serial port, is refused (`flash_running`), and so are the probe's other operations: esptool has reset the chip into its loader, and a halt or reset would break the flash. The same holds the other way round while the probe flashes. A flash that has started runs to completion even when a person takes control or the agent's connection drops, because stopping esptool halfway would leave the chip half-written; it is given up after 30 minutes. The chip is reset when it finishes, also under a person who took control meanwhile.

While esptool runs, nothing else may have its port: disconnecting the board, connecting another device on the same port with take over, and editing or removing the device are refused (`flash_running`) until it is done, and so is installing an update. Stopping benchhub (Ctrl+C, the tray's Quit, the service stopping) does stop esptool, and the timeline says the chip may be half-written: flash it again after the restart.

From a script:

```sh
benchhub flash esp-board 0x0 bootloader.bin 0x8000 partition-table.bin 0x10000 app.bin
benchhub flash -erase-all esp-board          # erase only
```

## Agents

Agents get the tool `serial_flash`, but only after you tick **Flash over the serial port** under **Settings → AI tools**: like flashing through a debug probe, it is off until the bench's owner turns it on, and while it is off the REST API refuses an agent's token too (`tool_off`).

Flashing needs the whole board (it also resets the chip), so call `acquire_control` without `consoles`; it is refused while someone else holds any console. A typical run:

```text
acquire_control                                → the whole board
serial_flash   files: [{file_id: "…", address: "0x0"}, {file_id: "…", address: "0x8000"}, {file_id: "…", address: "0x10000"}]
               → "the chip was reset; its output starts at since=18234"
console_expect pattern: "app_main|Guru Meditation" since: 18234
release_control
```

Files are uploaded first with `POST /api/v1/targets/<device>/files?name=app.bin`, or passed inline as `content_base64` when they are small.

## What may differ on your board

- **The reset after flashing.** It needs the usual auto-reset circuit (RTS to the chip's enable pin) or the USB port built into the chip. On a port without modem lines, benchhub says the chip was not reset: press the board's reset button.
- **Entering the bootloader.** esptool does this through DTR and RTS as well. A board without the circuit needs its BOOT button held while it is reset; then flash.
- **Boards with the chip's own USB port** (ESP32-C3, -S3): the serial port may disappear for a moment when the chip resets. benchhub reopens it within about a second, so the first lines of the boot log can be missing; on the ESP32-S3-DevKitM-1 nothing was missing. Give the console the adapter's USB serial number rather than a port name, so that it is found again if the name changes.
- **Typing on the chip's own USB port.** ESP-IDF's default console is on the UART; the copy it sends to the USB-Serial-JTAG port is output only, and the firmware never reads that port. What is typed there is not taken: the USB port refuses it, and after a few seconds benchhub gives the write up and says `not_taking_input`. Type on the UART, or build the firmware with the USB-Serial-JTAG port as its primary console (`CONFIG_ESP_CONSOLE_USB_SERIAL_JTAG`).
- **esptool versions.** benchhub passes the option names of esptool 4 (`write_flash`, `--after no_reset`). esptool 5 renamed them (`write-flash`, `no-reset`) and is expected to accept the old names; this has not been checked.
