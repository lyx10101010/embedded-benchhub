# Debugging with your own GDB

benchhub keeps the debug probe for itself and for agents: it runs the probe's GDB server and talks to it. When you want to set breakpoints and single-step, you do not have to disconnect the device and start the vendor's tools. Your own GDB attaches through benchhub, which steps aside for as long as it is attached.

## On the bench PC

While a device with a debug probe is connected, the bar under the header shows **GDB :3331** (the port may differ; click the button to copy the command). In GDB:

```text
(gdb) file build/zephyr/zephyr.elf
(gdb) target remote localhost:3331
(gdb) break main
(gdb) monitor reset
(gdb) continue
```

Use the GDB for your chip: `arm-none-eabi-gdb` for Cortex-M, or `gdb-multiarch`.

The port is chosen when the device connects: the first free one from 3331 up. To fix it, set **GDB port for people** under **Advanced** in the device's Debug probe tab; `-1` turns it off. It listens on the bench PC only (`127.0.0.1`).

## From another computer

The GDB protocol has no login, and the port controls the chip, so benchhub does not open it to the network. Come through benchhub's SSH server, which knows who you are. Turn SSH on in **Settings → Network** first; then, on your computer:

```sh
ssh -p 7322 -N -L 3331:gdb:1 <user>+<device>@<bench-pc>
```

Log in with your user's password or personal token, or with a public key listed under your user in **Settings → Users**. Leave that command running and attach as on the bench PC: `target remote localhost:3331`.

`<user>+<device>` is your user name and the device's name, as in the SSH command for consoles. A bare `<device>` works when the password is a personal token. `gdb:1` is fixed: the SSH server forwards to a device's debugger and to nothing else, so this is not a way into the bench's network. Only people may attach a debugger, and they need `operate` on the whole board; a user who may only view, an agent, or a user whose grant covers only some consoles cannot.

## VS Code (Cortex-Debug)

With the port reachable on `localhost` (directly on the bench PC, or through the tunnel):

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

- **Attaching takes control**, as typing does. You can attach at any time; an agent that held the board loses control (its pending call fails with `revoked`).
- **The probe is yours while you are attached.** The probe buttons in the web UI are disabled, and probe tools and REST calls fail with `debugger_attached`; `probe_status` and the page say who is attached. Consoles are not affected: everyone can still read them, and RTT keeps flowing.
- **One debugger at a time.**
- **When you disconnect**, benchhub takes the probe back within a second. Control stays with you until you release it or the idle time passes; being attached does not count as idle.
- The CPU is left as your debugger left it (GDB's `detach` lets it run, `kill` may not), so the state shows **Connected** rather than **Running** until the next reset or halt.
- The timeline records who attached and detached.
- Disconnecting the device, or someone else taking control, ends the debug session.

## When it does not work

| Symptom | Cause |
|---|---|
| No **GDB** button | The device has no debug probe, is disconnected, or the GDB port is set to `-1`. |
| `Connection refused` on the bench PC | The device is disconnected, or another program took the port; the activity panel says "no GDB port for people". |
| GDB connects and is closed at once | Another debugger is attached, or the device was just disconnected. |
| `ssh: … administratively prohibited` | The forward is not to `gdb:1`, your user may not operate the whole board (or is an agent), or the device has no probe. |
| "Remote 'g' packet reply is too long" or wrong registers | The GDB is for another architecture. Use `arm-none-eabi-gdb` or `gdb-multiarch` and load the firmware's ELF file first. |
