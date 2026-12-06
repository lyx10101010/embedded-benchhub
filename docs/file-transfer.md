# Sending a file to a bootloader over the console

[简体中文](zh-CN/file-transfer.md)

A board whose network is gone, or whose firmware no longer boots, still has its bootloader and its serial line. U-Boot can take a file over that line, and benchhub sends it the way a terminal program would.

## What the bootloader needs

Stop the board in its bootloader and type `help`:

| U-Boot command | Protocol | Where it is found |
|---|---|---|
| `loadb` | Kermit | Almost every U-Boot, including the old vendor builds (U-Boot 1.1.3 on MediaTek / Ralink routers has only this one). |
| `loady` | YMODEM | Mainline U-Boot and most current boards. |

Both load the file into RAM at the address you give (or `$loadaddr`) and print its size. Nothing is written to flash; that takes a later command of your own (`bootm`, `cp.b`, `sf write`, `nand write`, …).

Other bootloaders with an XMODEM-1K/YMODEM receiver work with the YMODEM setting as long as they ask for blocks with `C`.

## How long it takes

A serial line carries ten bits per byte, and the protocols add a little on top.

| Baud rate | Speed | 1 MB | 8 MB |
|---|---|---|---|
| 57600 | about 5 KB/s | 3.5 min | 27 min |
| 115200 | about 10 KB/s | 1.7 min | 14 min |
| 921600 | about 80 KB/s | 13 s | 1.7 min |

If the bootloader can raise its baud rate (`setenv baudrate 921600`), do that first and change the console's baud rate to match (`console_config`, or the device's settings). benchhub does not change it for you. Old U-Boot versions take only short Kermit packets (94 bytes); newer ones are offered 1000-byte packets, which is a little faster. The dialog in the browser shows the estimate for the chosen file at the console's baud rate.

## From the browser

Click **Send file…** in the bar above the terminal, or drop the file on the terminal of a board without a debug probe. The button is there for serial consoles only. Choose the **Protocol**. **Type first** is the bootloader's receive command, typed for you right before the transfer (`loadb`, `loady`, or with an address, `loadb 0x80100000`); leave it empty if you typed the command yourself. The dialog shows the progress, and **Stop** ends the transfer and tells the bootloader to give up.

## For agents

```text
acquire_control                                                           → the whole board, for power_cycle
power_cycle        expect: "Hit any key to stop autoboot"  send: "4"     → or reboot + console_expect_send
console_exec       cmd: "help"                                           → loadb or loady?
console_send_file  protocol: "kermit"  command: "loadb 0x80100000"  file_id: "3f2a…"
console_exec       cmd: "crc32 0x80100000 0x4e20"                        → if the bootloader has crc32
```

The file is uploaded over HTTP first, because a firmware image does not fit in a tool call:

```sh
curl -H "Authorization: Bearer $TOKEN" --data-binary @uImage.bin \
  "http://bench-pc:7300/api/v1/targets/router-01/files?name=uImage.bin"
# → {"id": "3f2a…", "name": "uImage.bin", "size": …}
```

The upload needs `operate` on at least one console of the board. Small files may be passed as `content_base64` with `file_name` instead. The reply of `console_send_file` gives the size, the time, and where the device's output after the transfer starts (`since=N`).

## From a script

```sh
benchhub take router-01
benchhub send -command "loadb" router-01 uImage.bin              # Kermit
benchhub send -protocol ymodem -command "loady" router-01 uImage.bin
```

`-protocol` defaults to `kermit`. The command prints the progress on standard error and the result on standard output.

## Rules

Sending needs control of the console the file goes over, as typing does; someone else may hold the board's other consoles. A person takes that console on the fly when it is free. For an agent, `acquire_control` with `consoles: ["uart"]` is enough, unless the same session also power cycles the board.

While a transfer runs, nothing else can be typed on that console, not even by whoever started it (`transfer_running`). A person who takes that console back stops an agent's transfer at once (`revoked`), and the bootloader is told to give up.

The timeline records which file was sent, by whom, how large and how fast. The file's bytes are not in the session log. Files may be up to 64 MiB.

## When it fails

| Message | Cause |
|---|---|
| `no_receiver`: "the device does not answer; start its receive command first (U-Boot: loadb for Kermit, loady for YMODEM)" | The board is not in its bootloader, the command name is wrong (`loadb` or `loady`?), or the baud rate does not match. |
| `transfer_failed`: "the transfer failed after repeated retries" | The line is noisy or the board went away halfway. Try a lower baud rate. |
| `transfer_failed`: "the device stopped the transfer" | The bootloader cancelled, for example because the file does not fit in memory. |
| Lines of `Unknown command` after a failed start | The first packets were typed into the bootloader's prompt. They are harmless there. |
