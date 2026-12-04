# Bluetooth LE: the bench PC as the phone

A device with a Bluetooth LE radio is usually checked by hand: take a phone, scan, connect, read a value, write one, watch what comes back. benchhub does that with the bench PC's own Bluetooth adapter. An agent can flash new firmware, check that the device advertises, connect, exchange data and compare with the console output, without anyone picking up a phone.

Bluetooth is a tool of the whole bench, not of one device. Any device in range can be connected to: a board on the bench, or a development kit you are holding.

> **Partly tried on real hardware.** Scanning works on a real Windows bench PC. Connecting, reading, writing and notifications are tested only against a simulated adapter and a simulated device. The Linux (BlueZ) side has only been compiled.

## What it does and does not do

The bench PC is the **central**, the side a phone takes. The device is the **peripheral**: it advertises and is connected to.

| Can do | Cannot do |
|---|---|
| Scan: who advertises nearby, with name, address, signal strength, service UUIDs and manufacturer data | Be a peripheral: advertise, or offer services for a device to connect to |
| Connect to up to four devices at once, and list their services and characteristics | Pair or bond: a characteristic that needs an encrypted link fails to read or write |
| Read and write characteristics, with or without response | Set the connection interval, the PHY or the transmit power |
| Receive notifications and indications | Capture packets off the air |
| | Classic Bluetooth (audio, keyboards). A classic serial port (SPP) module that Windows shows as a COM port needs none of this: add it as a serial console. |

## What you need

- A Bluetooth adapter that supports Bluetooth LE (Bluetooth 4.0 or later), built in or a USB dongle, switched on.
- **Windows 10 or later**: nothing to install.
- **Linux**: BlueZ 5.48 or later with `bluetoothd` running. The user that runs benchhub must be allowed to use it: on most systems a member of the `bluetooth` group, or a logged-in desktop user.
- macOS is not supported.

To check the adapter after installing:

```sh
benchhub ble scan
```

It lists what advertises nearby, strongest first. `-name TEXT` and `-service UUID` narrow the list. An error such as "is Bluetooth turned on?" means the adapter is off or missing.

## Letting agents use it

Agents can reach every device in range, not only your boards: phones, watches and door locks too. So the **Bluetooth LE** tools are off for agents until you tick them under **Settings → AI tools**.

While they are off:

- an agent is not offered the `ble_` tools;
- an agent gets `403 tool_off` from the REST API.

People can use Bluetooth from the web page when their user has the Bluetooth permission.

## Who may use it

The adapter belongs to the PC, not to a board, so access levels on boards do not apply. Each user has a Bluetooth permission instead: tick **May use this bench's Bluetooth adapter** under **Settings → Users** (or `benchhub user add NAME -ble`). It is off by default. Administrators and the browser on the bench PC always may. Without it every Bluetooth call, from the web page, REST, MCP or the command line, fails with `forbidden`. An agent needs the permission of its user and the **Bluetooth LE** group above.

The instructions benchhub gives agents tell them to connect only to the devices you asked them to test.

## The Bluetooth page

**Bluetooth** under **Bench** in the sidebar opens the page. It is shown when benchhub can use Bluetooth on this system.

- **Nearby** scans for five seconds. You can filter by name, and **Connect** opens a connection of your own.
- **Connections** lists what is open, who opened each connection, how long ago, and how long since its owner last used it. **Details** shows the device's services, a **Read** button for each readable characteristic, and its latest notifications. **Disconnect** ends a connection; you can end an agent's, too.
- **Activity** lists every scan, connection, write and subscription, and how each connection ended. The same entries go to the session logs, under `logs/_bluetooth/`.

Users without the Bluetooth permission do not get the page.

## Using it from an agent

These are the tools described in [mcp-tools.md](mcp-tools.md#bluetooth-le-tools):

```
ble_scan(name: "sensor")                  → MySensor at C0:11:22:33:44:55, RSSI -52
ble_connect(address: "C0:11:22:33:44:55") → services and characteristics
ble_read(address: …, characteristic: "2a19")
                                          → {"hex": "64"}        battery 100 %
ble_subscribe(address: …, characteristic: "6e400003-b5a3-f393-e0a9-e50e24dcca9e")
ble_write(address: …, characteristic: "6e400002-b5a3-f393-e0a9-e50e24dcca9e", text: "led on")
                                          → notifications after this start at since=0
ble_notifications(address: …, since: 0, timeout_ms: 3000)
                                          → what the device answered
console_read                              → what the firmware logged meanwhile
ble_disconnect(address: …)
```

Things to know:

- **A connection belongs to whoever opened it.** Only its owner writes, subscribes and disconnects. Others may read characteristics and notifications, as anyone may read a console. A person may disconnect any connection, as people can take back control of a console.
- **No bench device has to be connected.** Bluetooth does not use the device's ports.
- **Four connections at most.** A fifth gets `ble_too_many`.
- **Unused connections are closed.** When the owner makes no Bluetooth call for 10 minutes, benchhub closes the connection and notes this in the activity. The owner's next call says why the connection is gone.
- **Notifications are kept by the server.** It keeps the last 1000 for each device, each with a sequence number, and they stay readable after the connection ends. `idle_ms` collects a burst: after the first notification, the call keeps collecting until the device has been quiet that long.
- **A device that resets drops the connection.** The call under way or the next one fails with `ble_not_connected`, "the device ended the connection", and the activity has an entry. `ble_connect` opens a new connection; subscriptions have to be turned on again.
- **A device that stops answering** (halted under a debugger, hung firmware) fails a read, write or subscription after 10 seconds with `ble_failed`, "gave no answer". A device that reset may also say nothing until Windows notices the link is gone; benchhub waits a moment longer for that and then reports `ble_not_connected`. Other failures that come from the device or the adapter, such as a characteristic that needs pairing, are `ble_failed` too.
- **On Windows the link outlives `ble_disconnect` by a few seconds**: the device still counts itself connected for 3 to 4 seconds and does not advertise meanwhile. A `ble_connect` right after still works; it may take longer while benchhub looks for the device.
- **A connected device usually stops advertising**, so it is missing from a scan while benchhub, or a phone, is connected to it.
- **UUIDs** are written short for the standard ones (`2a19`) and in full otherwise. Both forms are accepted for either.
- On Linux the list of characteristics does not say which of them can be read, written or subscribed to. The device answers when you try.

## Upgrading from v0.1.0

In v0.1.0 a device could be set up as a Bluetooth LE device, with its advertised name or address. That setting is no longer used. benchhub removes it from `benchhub.yaml` the first time it starts, and logs a warning that names the device. Note the address first if you need it, or scan for the device again.

## When it does not work

| What you see | Likely cause |
|---|---|
| "Bluetooth adapter: … is Bluetooth turned on?" | No adapter, or it is switched off. On Linux, `bluetoothd` is not running. benchhub tries again on the next call; no restart is needed. |
| "… was not heard in a 4s scan" | The device is off, not advertising, out of range, or still connected to a phone. If it is on the bench, check its console output. |
| "connecting to …: no answer within 15s" | The device stopped advertising between the scan and the connection, or it accepts only a bonded device. |
| `ble_in_use` | Someone else opened this connection. The error names them. |
| `tool_off` for an agent | Bluetooth LE is off for agents: tick it under Settings → AI tools. |
| A read or write fails with an authentication or encryption error | The characteristic needs pairing, which benchhub does not do. |
| The device's name is missing from a scan | The name is in the scan response, which arrives a moment after the advertisement. Scan a little longer. |
