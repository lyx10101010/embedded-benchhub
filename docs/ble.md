# Bluetooth LE: the bench PC as the phone

A board with a Bluetooth LE radio is usually checked by hand: take a phone, scan, connect, read a value, write one, watch what comes back. benchhub does that with the bench PC's own Bluetooth adapter, so an agent can flash new firmware, check that the board advertises, connect, exchange data and compare with the console output, without anyone picking up a phone.

> **Partly tried on real hardware.** Scanning works on a real Windows bench PC. Connecting, reading, writing and notifications are tested against a simulated adapter and a simulated board only, and the Linux (BlueZ) side has only been compiled.

## What it does and does not do

The bench PC is the **central** (the side a phone takes); the board is the **peripheral** (it advertises and is connected to).

| Can do | Cannot do |
|---|---|
| Scan: who advertises nearby, with name, address, signal strength, service UUIDs, manufacturer data | Be a peripheral: advertise, or offer services for the board to connect to |
| Connect to the board and list its services and characteristics | Pair or bond: a characteristic that needs an encrypted link fails to read or write |
| Read and write characteristics, with or without response | Set the connection interval, the PHY or the transmit power |
| Receive notifications and indications | Capture packets off the air |
| | Classic Bluetooth (audio, keyboards). A classic serial port (SPP) module that Windows shows as a COM port needs none of this: add it as a serial console. |

## What you need

- A Bluetooth adapter that supports Bluetooth LE (Bluetooth 4.0 or later), built in or a USB dongle, switched on.
- **Windows 10 or later**: nothing to install.
- **Linux**: BlueZ 5.48 or later with `bluetoothd` running; the user that runs benchhub must be allowed to use it (on most systems: a member of the `bluetooth` group, or a logged-in desktop user).
- macOS is not supported.

To check the adapter after installing:

```sh
benchhub ble scan
```

It lists what advertises nearby, strongest first. An error such as "is Bluetooth turned on?" means the adapter is off or missing.

## Setting up a board

In the device's settings, open **Bluetooth**, tick **This board is a Bluetooth LE device** and click **Scan for the board**. Pick the board from the list; its name and address are filled in. Or in `benchhub.yaml`:

```yaml
targets:
  - name: sensor-node
    consoles:
      - name: uart0
        port: COM8
    ble:
      name: MySensor                # the name the board advertises
      address: C0:11:22:33:44:55    # optional
```

Give the name, the address or both:

- With an **address**, benchhub connects to exactly that device.
- With only a **name**, it scans for four seconds and takes the strongest device that advertises this name. Use this for a board that changes its address (most boards with a random address keep it across resets; some pick a new one each time).

**Only this board can be connected to.** A scan hears every phone, watch and lock in the room; none of them is the bench's business, so there is no way to connect to a device by an address taken from a scan.

## Using it

On the device's page, **Bluetooth** shows whether a connection is open, with **Connect** and **Disconnect**. Reading and writing characteristics is done by agents and scripts; the web page has no browser for them.

An agent's session, with the tools described in [mcp-tools.md](mcp-tools.md#bluetooth-le-tools):

```
ble_scan(target: "sensor-node")           → the board advertises, RSSI -52
acquire_control
ble_connect                               → services and characteristics
ble_read(characteristic: "2a19")          → {"hex": "64"}        battery 100 %
ble_subscribe(characteristic: "6e400003-b5a3-f393-e0a9-e50e24dcca9e")
ble_write(characteristic: "6e400002-b5a3-f393-e0a9-e50e24dcca9e", text: "led on")
                                          → notifications after this start at since=0
ble_notifications(since: 0, timeout_ms: 3000)
                                          → what the board answered
console_read                              → what the firmware logged meanwhile
```

Things to know:

- **Control.** Connecting, disconnecting, writing and subscribing follow the console rules: an agent needs control, a person takes it by acting, a viewer cannot. Scanning, reading a characteristic and reading the notifications are open to everyone, as reading the console is.
- **The connection belongs to the device, not to the caller.** It stays open when control changes hands, and closes when the device is disconnected or removed in benchhub.
- **Notifications are kept by the server**: the last 1000, each with a sequence number. They stay readable after the connection ends.
- **A board that resets drops the connection.** The device's status then shows "disconnected" with the reason, the timeline has an entry, and the next `ble_connect` opens a new connection. Subscriptions have to be turned on again.
- **A connected board usually stops advertising**, so it is missing from a scan while benchhub (or a phone) is connected to it.
- **UUIDs** are written short for the standard ones (`2a19`) and in full otherwise; both forms are accepted for either.
- On Linux the list of characteristics does not say which of them can be read, written or subscribed to; the board answers when you try.

## When it does not work

| What you see | Likely cause |
|---|---|
| "Bluetooth adapter: … is Bluetooth turned on?" | No adapter, or switched off; on Linux `bluetoothd` is not running. benchhub tries again on the next call, no restart needed. |
| "… was not heard in a 4s scan" | The board is off, not advertising, out of range, or still connected to a phone. Check its console output. |
| "connecting to …: no answer within 15s" | The board stopped advertising between the scan and the connection, or it accepts only a bonded device. |
| A read or write fails with an authentication or encryption error | The characteristic needs pairing, which benchhub does not do. |
| The board's name is missing from a scan | The name is in the scan response, which arrives a moment after the advertisement; scan a little longer. |
