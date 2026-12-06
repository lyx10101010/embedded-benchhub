# Debugging with your own GDB

[简体中文](zh-CN/debugging.md)

benchhub keeps the debug probe for itself and for agents: it runs the probe's GDB server and talks to it. To set breakpoints and single-step, you do not have to disconnect the device and start the vendor's tools. Your own GDB attaches through benchhub, which steps aside for as long as it is attached.

## On the bench PC

While a device with a debug probe is connected, the bar under the header shows **GDB :3331** (the port may differ). Click it to copy the command, then in GDB:

```text
(gdb) file build/zephyr/zephyr.elf
(gdb) target remote localhost:3331
(gdb) break main
(gdb) monitor reset
(gdb) continue
```

Use the GDB for your chip: `arm-none-eabi-gdb` for Cortex-M, or `gdb-multiarch`.

The port is chosen when the device connects, the first free one from 3331 up. To fix it, set **GDB port for people** under **Advanced** in the device's **Debug probe** tab; `-1` turns it off. It listens on the bench PC only (`127.0.0.1`).

This port needs no sign-in, unlike everything else in benchhub. GDB cannot sign in, so benchhub cannot tell who connects. When a person of this hub holds the whole board (for example after **Take the whole board** in the page), the debugger attaches as that person. Otherwise it attaches as `local`, an administrator that stands for whoever sits at the bench PC, and the control rules below apply: the attach is refused while anyone holds any part of the board, be it an agent, a user of another hub, or a person who holds only a console. Any account on the bench PC can attach to the probe this way, so on a shared machine set the port to `-1`. The timeline records it as "attached a debugger on this machine's GDB port". Other computers cannot reach the port; they come through SSH, which does sign in.

## From another computer

The GDB protocol has no login and the port controls the chip, so benchhub does not open it to the network. Come through benchhub's SSH server instead, which signs you in and knows who you are. Turn SSH on under **Settings → Network** first, then run on your computer:

```sh
ssh -p 7322 -N -L 3331:gdb:1 <user>+<device>@<bench-pc>
```

Log in with your user's password or personal token, or with a public key listed under your user on the **Users** tab. Leave the command running and attach as on the bench PC: `target remote localhost:3331`.

`<user>+<device>` is your user name and the device's name, as in the SSH command for consoles. A bare `<device>` works when the password is a personal token. `gdb:1` is fixed: the SSH server forwards to a device's debugger and to nothing else, so the tunnel is no way into the bench's network. Only people may attach a debugger, and they need `operate` on the whole board. A user who may only view, an agent, or a user whose grant covers only some consoles is refused.

## VS Code (Cortex-Debug)

With the port reachable on `localhost`, on the bench PC or through the tunnel:

```json
{
  "name": "Attach through benchhub",
  "type": "cortex-debug",
  "request": "attach",
  "servertype": "external",
  "gdbTarget": "localhost:3331",
  "executable": "${workspaceFolder}/build/zephyr/zephyr.elf"
}
```

## What happens on the bench

Attaching needs the whole board and takes it on the fly, but only when nobody else holds any part of it: every console as well as the probe. If someone does, for example an agent working in the shell, the attach is refused. GDB only sees its connection closed, and the page's **Activity** panel says "debugger refused" with the console and who holds it, to those who may watch that console. Attach after they release. If you manage the board, you can take the whole board first on purpose: **Take the whole board** in the page's control menu (it asks first and names who loses what), Ctrl-] then `w` in an SSH session, or `benchhub take <device>`. Then attach. An agent that held a console loses it, and its pending call fails with `revoked`. Only people attach; agents use the probe tools.

The probe is yours while you are attached. The probe buttons in the page are disabled, and the probe tools and REST calls fail with `debugger_attached`; `probe_status` and the page say who is attached. Consoles are not affected: everyone can still read them, and RTT keeps flowing. Only one debugger can be attached at a time.

When you disconnect, benchhub takes the probe back within a second. You keep control of the whole board until you release it or the idle time passes; being attached does not count as idle. The CPU stays as your debugger left it (GDB's `detach` lets it run, `kill` may not), so the page shows **Connected** rather than **Running** until the next reset or halt.

The timeline records who attached and detached, and every refused attach with the reason. Disconnecting the device, or someone else taking any part of the board, ends the debug session.

## When it does not work

| Symptom | Cause |
|---|---|
| No **GDB** button | The device has no debug probe, is disconnected, or its GDB port is set to `-1`. The button is also hidden for a board of another hub and for users who may only view the board. |
| `Connection refused` on the bench PC | The device is disconnected, or another program took the port; the timeline then says "no GDB port for people". |
| GDB connects and is closed at once | Another debugger is attached, the device was disconnected a moment ago, or someone else holds a console or the probe. The **Activity** panel shows "debugger refused" with the reason and who holds what. Take the whole board first, or wait until it is released. |
| `ssh: … administratively prohibited` | The forward is not to `gdb:1`, your user may not operate the whole board (or is an agent), or your user was removed or the token you logged in with was replaced. |
| `ssh: … connect failed` | The device name is unknown, the device has no probe, or it is disconnected. |
| "Remote 'g' packet reply is too long", or wrong registers | The GDB is for another architecture. Use `arm-none-eabi-gdb` or `gdb-multiarch`, and load the firmware's ELF file first. |
