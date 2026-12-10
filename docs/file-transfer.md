# Sending a file to a bootloader over the console

[简体中文](zh-CN/file-transfer.md)

A board whose network is gone, or whose firmware no longer boots, still has its bootloader and its serial line. U-Boot can take a file over that line, and benchhub sends it the way a terminal program would.

A Linux board that is up and has an SSH console takes a file much faster over SSH, and gives one back: see [Files on a Linux board](#files-on-a-linux-board).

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

Click **Send file…** in the bar above the terminal, or drop the file on the terminal of a board without a debug probe. The button is there for serial consoles; on an SSH console it is **Copy file…** and copies the file to the board instead (below). Choose the **Protocol**. **Type first** is the bootloader's receive command, typed for you right before the transfer (`loadb`, `loady`, or with an address, `loadb 0x80100000`); leave it empty if you typed the command yourself. The dialog shows the progress, and **Stop** ends the transfer and tells the bootloader to give up.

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

## Files on a Linux board

A board that runs Linux and has an SSH console takes files over that console's SSH connection: no web server on the PC, no `wget` on the board, no base64 pasted into the shell. benchhub opens a second channel beside the shell and runs `cat` there, so nothing is typed into the shell and nothing shows up in its output. It needs only what BusyBox has: `sh`, `cat`, `cp`, `mv`, `chmod`, `wc` and `rm`, and `md5sum` for the check when the board has it. The board's SSH server must run commands (`ssh board ls` works), which OpenSSH and Dropbear do.

### Copying a file to the board

- **It replaces a file only when the copy is complete.** The file is written beside its target as `.<name>.benchhub`, its size (and its md5 when the board has `md5sum`) is checked, and then it is renamed over the target. So a copy that fails or is stopped leaves the old file as it was, and a running program (`/usr/bin/app`) can be replaced: it keeps running from the old file until it is restarted, with no "Text file busy".
- **A file that is replaced keeps its mode and owner.** Pass a mode (`755`) to set it; a new file gets `0644` under the usual umask.
- The folder must exist; a path that ends in `/` or names a folder is refused.

### Getting a file from the board

The file must be a regular file (not `/dev/…` or `/proc/…` files whose size is unknown). Its size is read first, and a file larger than the limit is refused before anything is sent. The md5 of what arrived is given with it; it is not checked on the board, since a log that is still being written changes meanwhile.

### From the browser

When the console shown is an SSH console, **Copy file…** in the bar above the terminal, or dropping a file on the terminal, opens the dialog that copies it to the board. The path defaults to `/tmp/<name>`; **Make it executable** sets mode 755. The terminal menu (the button next to the device settings) has **Download a file…**, which asks for a path and downloads that file of the board.

### For agents

```text
acquire_control   consoles: ["shell"]
console_put_file  path: "/etc/app.conf"  content: "level=debug\n"
console_put_file  path: "/usr/bin/app"  file_id: "3f2a…"  mode: "755"
console_exec      cmd: "systemctl restart app"
console_get_file  path: "/var/log/app.log"  max_bytes: 262144
```

`content` takes text as it is, `content_base64` a small binary, and `file_id` a file uploaded first with `POST /api/v1/targets/<target>/files?name=…`, as for `console_send_file`. `console_get_file` returns text as text and anything else as base64, 64 KiB at most unless `max_bytes` says more (up to 1 MiB). Larger files go over HTTP:

```sh
curl -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"path": "/var/log/app.log"}' -o app.log \
  "http://bench-pc:7300/api/v1/targets/router-01/consoles/shell/get"
```

The answer is the file itself, with its md5 in the `Benchhub-Md5` header.

### From a script

```sh
benchhub take router-01 shell
benchhub put -mode 755 router-01 build/app /usr/bin/app
benchhub get router-01 /var/log/app.log                      # into ./app.log
benchhub get router-01 /etc/os-release -                     # to standard output
```

`-console` picks the SSH console when the board has several; without it, the first one is used.

### Rules and limits

- Both directions need control of the SSH console, as typing does (`not_holder`, `held`), and `operate` on it; a person takes the console on the fly when it is free. A person who takes the console back stops an agent's copy (`revoked`), and the file on the board stays as it was.
- Files may be up to 64 MiB. The timeline records who copied which file, its size and its md5; the file's bytes are not in the session log.
- Over a serial console the tools answer `unsupported`: use `console_send_file` there, for the bootloader.
- What the board said when a command failed (`No such file or directory`, `Permission denied`, `No space left on device`, a size or md5 that does not match) comes back with the code `file_failed`.
