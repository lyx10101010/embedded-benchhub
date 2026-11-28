# Power control with a USB relay

A relay board on the bench PC's USB port, wired into the board's power supply, lets benchhub pull the plug for you. An agent can then restart a board that hangs, and reach the bootloader of a board whose network is gone, without anyone walking to the bench.

## What to buy

Either kind works. Both cost about as much as a cup of coffee.

| Board | How it shows up | Read back | Notes |
|---|---|---|---|
| **LCUS-1** (also LCUS-2, -4, -8): a serial relay with a CH340 chip | A serial port (`COM7`, `/dev/ttyUSB1`) | No | benchhub remembers what it set last. After a restart of benchhub the state is "unknown" until the first command. |
| **USB HID relay** ("USB relay module", 1 to 8 relays, USB ID `16c0:05df`) | No serial port, no driver | Yes | Each board has a five-character name, so several can be told apart. Windows and Linux only. |

You also need a way into the supply line without cutting the original cable: a pair of DC barrel adapters with screw terminals (one plug, one socket) that match the board's power connector.

## Wiring

Switch the **low-voltage DC side** only: the output of the board's power adapter (5 V, 12 V). These small relay boards are not for mains voltage.

1. Run the positive wire of the supply through the relay: one side to **COM**, the other to **NC**. Connect ground straight through.
2. Use the **NC** (normally closed) contact. The board then has power whenever the relay is idle: when benchhub is not running, when the bench PC restarts, when the relay's USB cable is pulled. Only "off" energises the relay.
3. Use **NO** (normally open) only if you want the opposite: a board that is off unless benchhub turns it on. Tell benchhub so in the device settings.

A board powered from USB needs its 5 V wire switched instead; use a USB cable with a breakout or a USB power switch board.

## Setting it up

1. Plug the relay board in. Close any other program that uses it.
2. In the web UI open the device's settings (the pencil) and tick **This board's power goes through a USB relay**.
   - **Relay board**: the serial relay or the USB HID relay.
   - **Relay's serial port** (serial relay): the relay's own port, not the console's. `benchhub ports` lists them; an LCUS board shows as a CH340.
   - **Relay board's name** (HID relay): needed only when several are plugged in. The dialog lists the names it finds.
   - **Relay number**: 1 on a single-relay board.
   - **Wired through**: NC or NO, as you wired it.
   - **Cycle off time**: how long a power cycle keeps the board off. Two seconds suits most boards; use more for boards with large capacitors.
3. Save and **Connect** the device. A **Power** group appears above the terminal: **Power cycle…**, **Off…** and **On**.

Two device profiles of one board (for example its serial console and its SSH shell) may name the same relay. They show the same state.

In `benchhub.yaml` it looks like this:

```yaml
targets:
  - name: router-01
    consoles:
      - {name: uart0, driver: serial, port: COM5, baud: 57600}
    power:
      driver: lcus        # or hid
      port: COM7          # lcus: the relay's serial port
      # serial: AB12C     # hid: the board's name, with several plugged in
      channel: 1
      contact: nc         # or no
      cycle_ms: 2000
```

### Linux: permission for a HID relay

A HID relay belongs to root until a udev rule says otherwise. Create `/etc/udev/rules.d/60-usb-relay.rules`:

```
SUBSYSTEM=="hidraw", ATTRS{idVendor}=="16c0", ATTRS{idProduct}=="05df", TAG+="uaccess", MODE="0660", GROUP="plugdev"
```

Then run `sudo udevadm control --reload` and plug the relay in again. A serial relay needs what any serial port needs: membership of the `dialout` group.

## Who may switch the power

The rules are those of the console. Agents must hold control. A person takes control on the fly when the board is free. Nobody may switch while someone else holds control, and a watch-only token never may; everyone can see the state. The device must be connected. Every switch is in the timeline and the session log, with who did it.

In the browser, **Off** and **Power cycle** ask before they act.

If a person takes control back in the middle of an agent's power cycle, the power still comes back on at once.

## Agents

| Tool | What it does |
|---|---|
| `power_status` | on, off or unknown |
| `power_cycle` | off, wait, on. With `expect` and `send` it then waits for a line of the boot output and replies inside the server. |
| `power_off`, `power_on` | switch and leave it |

The bootloader's autoboot window is usually shorter than the time between two calls of an agent, so the reply has to travel with the power cycle:

```text
acquire_control
power_cycle     expect: "Hit any key to stop autoboot"  send: "4"  timeout_ms: 30000
console_expect  pattern: "MT7628 # $"  since: <next from the reply>
```

From a script: `benchhub power router-01 cycle` (also `on`, `off`, `status`; `-off 5s` sets the off time).

## Trying it without hardware

On Linux or macOS, `go run ./cmd/fakedev -relay` prints the path of a simulated board and of a simulated LCUS relay wired into its supply. Add a device with the first path as its serial port and the second as its relay port.

## Troubleshooting

| Symptom | Cause |
|---|---|
| The state says **Unknown** | A serial relay cannot be read, and benchhub has not switched it since it started. The board is most likely on. |
| "relay on COM7: … Access is denied" | Another program has the relay's port open, or the port is the console's. |
| The relay clicks but the board stays on | The supply does not run through the relay contact, or ground was switched instead of the positive wire. |
| **On** turns the board off | The contact setting is the wrong way round: change **Wired through**. |
| "no USB HID relay is plugged in" | The board is not a `16c0:05df` HID relay, or on Linux the udev rule is missing. |
| "several USB HID relays are plugged in" | Enter the name of the one to use; the message lists them. |
