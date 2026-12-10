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

This port needs no sign-in, unlike everything else in benchhub. GDB cannot sign in, so benchhub cannot tell who connects. When the owner holds the whole board (for example after **Take the whole board** in the page), the debugger attaches as the owner. Otherwise it attaches as `local`, which stands for whoever sits at the bench PC and has the owner's rights on the board, and the control rules below apply: the attach is refused while anyone holds any part of the board, be it an agent, someone of another hub, or the owner holding only a console. Any account on the bench PC can attach to the probe this way, so on a shared machine set the port to `-1`. The timeline records it as "attached a debugger on this machine's GDB port". Other computers cannot reach the port; they come through SSH, which does sign in.

## From another computer

The GDB protocol has no login and the port controls the chip, so benchhub does not open it to the network. Come through benchhub's SSH server instead, which signs you in and knows who you are. Turn SSH on under **Settings → Network** first, then run on your computer:

```sh
ssh -p 7322 -N -L 3331:gdb:1 <device>@<bench-pc>
```

Log in with the owner's password or token, or with a public key added under **Settings → Account**. Leave the command running and attach as on the bench PC: `target remote localhost:3331`.

`<device>` is the device's name, as in the SSH command for consoles. `gdb:1` is fixed: the SSH server forwards to a device's debugger and to nothing else, so the tunnel is no way into the bench's network. Only the owner may attach a debugger this way; an agent that logs in with its token is refused.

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

## Chips with several cores

Some chips have more than one core behind one J-Link, each with its own J-Link device name: the nRF5340 has an application core (`nRF5340_xxAA_APP`) and a network core (`nRF5340_xxAA_NET`). One device covers them all. The probe's own device is the main core, and `cores` names the others:

```yaml
probe:
  driver: jlink
  device: nRF5340_xxAA_APP     # the main core
  cores:
    - name: net                # how the tools, the API and the page call it
      device: nRF5340_xxAA_NET
      # gdb_port: 3340         # optional, like the probe's own
```

In the page, the device's **Debug probe** tab has **Other cores on this probe**. [examples/targets/nrf5340dk-jlink.yaml](../examples/targets/nrf5340dk-jlink.yaml) is a whole board.

**The cores take turns on the J-Link.** Two GDB server sessions on one J-Link fight over it while they start, and a J-Link carries RTT for one session only. So benchhub keeps the main core's session running, and the console `rtt` is the main core's RTT; the other cores have none. Another core stands by (`standby`) until something uses it: a halt, a memory or register read, your own debugger. benchhub then stops the main core's session and starts that core's. Meanwhile the main core shows `busy` ("J-Link on net") and `rtt` pauses. When that core has been idle for 15 seconds, the J-Link goes back to the main core and `rtt` resumes. Using the main core in the meantime takes the J-Link back at once. A debugger attached to a core keeps the J-Link until it disconnects, and a halted core keeps it until it runs again: stopping its session would let it run. Using another core meanwhile fails with `core_halted`; resume the halted core first. If the server of another core stops by itself (the core reset, the cable was pulled), the J-Link goes back to the main core; the next operation on that core starts a new server. Taking the J-Link changes what the board does, so it needs control of the board, reads included: someone who may only watch can read the core that has the J-Link, not the others. In the page the probe bar has a tab per core with its state, and its buttons act on the chosen core.

**Flashing and erasing need no turn.** nrfutil (`--core Network` for the network core) or J-Link Commander runs with every session stopped, and the J-Link goes back to the main core afterwards.

- Flashing another core than the main one restarts the main core too. Its firmware talks to the other cores, like the nRF5340's Bluetooth host to the controller on the network core, and would keep talking to the core's old run: the next Bluetooth command would time out.
- On the nRF5340, erasing the application core erases the network core too.
- A core benchhub erased gets no turn until it is flashed again: J-Link would find it without firmware and locked. Over the API this is `probe_not_ready`. benchhub forgets this when it restarts or the device's settings change.
- A Nordic core that is read-back protected (APPROTECT) cannot be flashed. Erasing it recovers it (`nrfutil device recover`). Recovering the nRF5340's network core erases both cores, so benchhub recovers the application core after it, in the order Nordic gives. Then flash the network core first and the application second.
- On a chip whose cores share one flash, flashing or erasing one core's image changes what the others run.

**A core that is held off.** The nRF5340's application decides whether the network core runs (`RESET.NETWORK.FORCEOFF`). With firmware that does not start it (a blank chip, factory firmware, an application without Bluetooth) the network core cannot be reached. Before its turn benchhub reads that register through the main core and refuses with `probe_not_ready` and the reason. Flashing the network core works anyway.

**Why another core's session never starts by itself.** When J-Link connects to a core whose debug port is locked, as a blank or just-reset nRF5340 network core's is, it may unlock the core by mass-erasing the whole chip: both cores' flash, RAM and UICR. It does that without asking when an earlier answer is stored in its settings. So a core's session starts only when the core is used, never on connect or right after a flash. Using a core that is read-back protected while its firmware runs still lets J-Link do this; erase (recover) such a core on purpose instead.

**Your own GDB on a core.** Each core has its own GDB port for people; the page's **GDB** button shows the chosen core's. Over SSH, forward to `gdb-<core>:1`, for example `ssh -p 7322 -N -L 3332:gdb-net:1 <device>@<bench-pc>`. Attaching gives that core the J-Link until you disconnect.

**From two devices to one.** Earlier versions needed a device per core on the same J-Link, for example `nrf5340-dk` and `nrf5340-dk.net`. To move, add `cores` to the application core's device, connect it, check that the page or `probe_status` lists both cores and that a read of the network core's flash works (`probe_read_memory` with `core: "net"`), then delete the `.net` device. Agents pass `core: "net"` instead of the other device's name.

## When it does not work

| Symptom | Cause |
|---|---|
| No **GDB** button | The device has no debug probe, is disconnected, or its GDB port is set to `-1`. The button is also hidden for a board of another hub and for anyone who may only view the board. |
| `Connection refused` on the bench PC | The device is disconnected, or another program took the port; the timeline then says "no GDB port for people". |
| GDB connects and is closed at once | Another debugger is attached, the device was disconnected a moment ago, or someone else holds a console or the probe. The **Activity** panel shows "debugger refused" with the reason and who holds what. Take the whole board first, or wait until it is released. |
| `ssh: … administratively prohibited` | The forward is not to `gdb:1` or `gdb-<core>:1`, you logged in with an agent's token, the agent was removed, or the token you logged in with was replaced. |
| `ssh: … connect failed` | The device name is unknown, the device has no probe or no such core, or it is disconnected. |
| "Remote 'g' packet reply is too long", or wrong registers | The GDB is for another architecture. Use `arm-none-eabi-gdb` or `gdb-multiarch`, and load the firmware's ELF file first. |
