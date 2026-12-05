# Power control with a USB relay

A relay board on the bench PC's USB port, wired into the board's power supply, lets benchhub pull the plug for you. An agent can then restart a board that hangs, and reach the bootloader of a board whose network is gone, without anyone walking to the bench.

## What to buy

Either relay board works. Both cost about as much as a cup of coffee.

| Board | How it shows up | Read back | Notes |
|---|---|---|---|
| **LCUS-1** (also LCUS-2, -4, -8): a serial relay with a CH340 chip | A serial port (`COM7`, `/dev/ttyUSB1`) | No | benchhub remembers what it set last. After a restart of benchhub the state is "unknown" until the first command. |
| **USB HID relay** ("USB relay module", 1 to 8 relays, USB ID `16c0:05df`) | No serial port, no driver | Yes | Each board has a five-character name, so several can be told apart. Windows and Linux only. |

Many relay boards look alike, so check the listing before you order:

| What | Search for | The listing should say |
|---|---|---|
| Serial relay | `LCUS-1 USB relay module`, or `USB serial relay CH340 1 channel` | A **CH340** chip, type **LCUS-1**, one 5 V relay, and the commands `A0 01 01 A2` (on) and `A0 01 00 A1` (off). |
| HID relay | `USB HID relay module 1 channel 5V driverless` | **HID** or **driver-free**, no COM port, USB ID **16C0:05DF**; the device usually names itself `USBRelay1` (or `USBRelay2`, … by the number of relays). |
| A way into the supply line | `DC barrel jack adapter screw terminal male female pair` | A plug and a socket with screw terminals, in the size of the board's power connector. |

Boards with Bluetooth, Wi-Fi or a button-only relay are other products and will not work.

The size of the DC connector is the board's, not benchhub's. The most common one is 5.5 mm outside and 2.1 mm inside; 5.5 × 2.5 mm looks the same and fits loosely. Read the label of the power adapter or measure the plug, and if in doubt buy a pair of each. With the pair of adapters you do not have to cut the original cable.

## Wiring

Switch the **low-voltage DC side** only: the output of the board's power adapter (5 V, 12 V). These small relay boards are not for mains voltage.

The positive wire of the supply is opened and runs through the relay's contact; the negative wire goes straight through.

```
                          relay board (its USB cable goes to the bench PC)
                         ┌───────────────────────┐
                         │   NO     COM     NC   │   screw terminals
                         └──────────┬───────┬────┘
                                    │       │
 power adapter                      │       │                      the board
 ┌────────┐   socket adapter        │       │      plug adapter    ┌──────────┐
 │        │   ┌─────────┐           │       │      ┌─────────┐     │          │
 │        ├───┤ +  ─────┼───────────┘       └──────┼─────  + ├─────┤ DC input │
 │        │   │         │       positive           │         │     │          │
 │        ├───┤ −  ─────┼──────────────────────────┼─────  − ├─────┤          │
 └────────┘   └─────────┘   negative, straight     └─────────┘     └──────────┘
```

1. Plug the power adapter into the **socket** adapter, and the **plug** adapter into the board.
2. Join the two **−** terminals with a wire.
3. Connect the socket adapter's **+** to the relay's **COM**.
4. Connect the relay's **NC** to the plug adapter's **+**.
5. Leave **NO** empty.
6. Plug the relay's USB cable into the bench PC.

**Why NC.** NC is the normally closed contact: while the relay is idle, COM and NC are joined and the board has power. So the board stays on when benchhub is not running, when the bench PC restarts and when the relay's USB cable is pulled; only "off" energises the relay and cuts the power. This is what benchhub assumes unless you tell it otherwise. Use **NO** (normally open) only if you want the opposite: a board that is off unless benchhub turns it on, and say so under **Wired through** in the device's settings.

Before you power it up:

- **Check the polarity.** Most adapters have the positive pole on the inner contact, but not all. Measure the socket adapter's two terminals with a multimeter; a reversed supply can destroy the board.
- **Check the current.** The relays on these boards are usually rated for 10 A; a board that draws 1 to 2 A is far below that. Do not switch more than the relay's rating.
- **Try it by hand.** Without the relay's USB cable the board must start as usual. With it, **Off** in the web UI must cut the power and **On** bring it back. If **On** turns the board off, the wire is on NO: move it to NC, or change **Wired through**.

A board powered from USB needs its 5 V wire switched instead; use a USB cable with a breakout or a USB power switch board.

## Setting it up

1. Plug the relay board in. Close any other program that uses it.
2. In the web UI open the device's page under **Devices** (the pencil above the terminal opens it), go to its **Power** tab and tick **This board's power goes through a USB relay**.
   - **Relay board**: the serial relay or the USB HID relay.
   - **Relay's serial port** (serial relay): the relay's own port, not the console's. `benchhub ports` lists them; an LCUS board shows as a CH340.
   - **Relay board's name** (HID relay): needed only when several are plugged in. The page lists the names it finds.
   - **Relay number**: which relay the supply goes through, as numbered on the relay board (K1 is 1); 1 on a single-relay board. It is not the number of relays the board has. Each relay of a 2-, 4- or 8-relay board can switch another device: give each device its own relay number.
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

Switching needs the whole board: every console and the board's own operations. Agents must hold the whole board (`acquire_control` without `consoles`). A person takes it on the fly when every console is free or theirs. Nobody may switch while someone else holds any console, so an agent working in the shell keeps a person from cutting the power under it; the browser's **Off**, **On** and **Power cycle** are then disabled, with a tooltip that says who holds which console, and someone who manages the board gets **Take the whole board** behind a confirmation. Switching needs `operate` on the whole board: a user who may only view, or whose grant covers only some consoles, never may; everyone who can see the board can see the state. The device must be connected. Every switch is in the timeline and the session log, with who did it.

In the browser, **Off** and **Power cycle** ask before they act.

If a person takes control of any console back in the middle of an agent's power cycle, the power still comes back on at once.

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
