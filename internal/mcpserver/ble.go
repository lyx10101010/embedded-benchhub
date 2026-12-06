package mcpserver

import (
	"context"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// bleInstructions extend Instructions when the owner lets agents use
// Bluetooth LE.
const bleInstructions = `

Bluetooth LE: the bench PC's adapter is the central; any device in range
is a peripheral you may test, such as a board being developed.
- ble_scan lists what advertises nearby, strongest first; filter by name
  or by an advertised service UUID. A device that is connected usually
  stops advertising, so it is missing from a scan.
- ble_connect takes the address from the scan and returns the device's
  services and characteristics. Name a characteristic by its UUID: short
  ("2a19") for the standard ones, in full otherwise.
- Connect only to devices the user asked you to test. People nearby have
  phones, watches and locks that are none of your business.
- A connection is yours: only you write, subscribe and disconnect, though
  others may read. A person may disconnect it. Disconnect when you are
  done; a connection you leave unused for 10 minutes is closed.
- ble_connections lists the open connections, yours and others'.
- Notifications are kept by the server: ble_subscribe turns them on,
  ble_notifications returns them with a sequence number. Pass the "next"
  of one call as "since" of the following one. Give timeout_ms to wait
  for the device's answer after a ble_write, and idle_ms to collect a
  burst until the device goes quiet.
- A device that resets drops the connection: ble_read and the others say
  so, and you call ble_connect again. If the device is on the bench, its
  console output tells why.
- Pairing is not supported: a characteristic that needs an encrypted link
  fails to read or write.`

func (t *tools) registerBLE(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "ble_scan", Annotations: ro(),
		Description: "Listen for Bluetooth LE advertisements near the bench: address, name, signal strength, service UUIDs and manufacturer data, strongest first."}, t.bleScan)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_connect",
		Description: "Connect over Bluetooth LE to the device at an address, as a phone would, and list its services and characteristics. The connection is yours until you disconnect it. Returns the list again when you are connected already."}, t.bleConnect)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_disconnect",
		Description: "Close your Bluetooth LE connection to a device."}, t.bleDisconnect)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_connections", Annotations: ro(),
		Description: "List the open Bluetooth LE connections: address, name, who owns each, the subscribed characteristics and the next notification sequence number."}, t.bleConnections)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_read", Annotations: ro(),
		Description: "Read a characteristic of a connected device; returns the value as hex and, when printable, as text."}, t.bleRead)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_write", Annotations: rw(),
		Description: "Write a characteristic of a device you connected to, as hex bytes or as text."}, t.bleWrite)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_subscribe",
		Description: "Turn the notifications (or indications) of a characteristic on or off, on a device you connected to. The server keeps what arrives; read it with ble_notifications."}, t.bleSubscribe)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_notifications", Annotations: ro(),
		Description: "Return the notifications a device sent since a sequence number, waiting up to timeout_ms for the first when there are none yet, and with idle_ms collecting more until the device is quiet that long."}, t.bleNotifications)
}

// bleActor returns the caller of a Bluetooth tool, who must be this hub's
// own owner or agent to use the adapter, as over REST.
func (t *tools) bleActor(req *mcp.CallToolRequest) (target.Actor, error) {
	p, err := principalFrom(req)
	if err != nil {
		return target.Actor{}, err
	}
	if !p.MayUseBLE() {
		return target.Actor{}, toolErr(api.ErrNoBluetooth, "")
	}
	return p.Actor, nil
}

type bleScanIn struct {
	Seconds int    `json:"seconds,omitempty" jsonschema:"how long to listen (default 5, max 30)"`
	Name    string `json:"name,omitempty" jsonschema:"only devices whose advertised name contains this text, ignoring case"`
	Service string `json:"service,omitempty" jsonschema:"only devices that advertise this service UUID, short like 180f or in full"`
}

func (t *tools) bleScan(ctx context.Context, req *mcp.CallToolRequest, in bleScanIn) (*mcp.CallToolResult, any, error) {
	a, err := t.bleActor(req)
	if err != nil {
		return nil, nil, err
	}
	found, err := t.opts.Bluetooth.Scan(ctx, a, time.Duration(in.Seconds)*time.Second, in.Name, in.Service)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(asJSON(found)), nil, nil
}

type bleAddressIn struct {
	Address string `json:"address" jsonschema:"the device's Bluetooth address from ble_scan, like C0:11:22:33:44:55"`
}

func (t *tools) bleConnect(ctx context.Context, req *mcp.CallToolRequest, in bleAddressIn) (*mcp.CallToolResult, any, error) {
	a, err := t.bleActor(req)
	if err != nil {
		return nil, nil, err
	}
	if _, err := t.opts.Bluetooth.Connect(ctx, a, in.Address); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return t.bleStatus(a, in.Address)
}

func (t *tools) bleStatus(a target.Actor, address string) (*mcp.CallToolResult, any, error) {
	st, err := t.opts.Bluetooth.Status(a, address)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(asJSON(st)), nil, nil
}

func (t *tools) bleDisconnect(_ context.Context, req *mcp.CallToolRequest, in bleAddressIn) (*mcp.CallToolResult, any, error) {
	a, err := t.bleActor(req)
	if err != nil {
		return nil, nil, err
	}
	if err := t.opts.Bluetooth.Disconnect(a, in.Address); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text("disconnected"), nil, nil
}

func (t *tools) bleConnections(_ context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	if _, err := t.bleActor(req); err != nil {
		return nil, nil, err
	}
	return text(asJSON(t.opts.Bluetooth.Connections())), nil, nil
}

// bleChar names a characteristic of a connected device.
type bleChar struct {
	Address        string `json:"address" jsonschema:"the device's Bluetooth address"`
	Characteristic string `json:"characteristic" jsonschema:"UUID of the characteristic: short like 2a19 or in full"`
	Service        string `json:"service,omitempty" jsonschema:"UUID of its service; only needed when two services have this characteristic"`
}

func (t *tools) bleRead(ctx context.Context, req *mcp.CallToolRequest, in bleChar) (*mcp.CallToolResult, any, error) {
	a, err := t.bleActor(req)
	if err != nil {
		return nil, nil, err
	}
	b, err := t.opts.Bluetooth.Read(ctx, a, in.Address, in.Service, in.Characteristic)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(asJSON(api.BLEValue(b))), nil, nil
}

type bleWriteIn struct {
	bleChar
	Hex        string `json:"hex,omitempty" jsonschema:"the value as hex bytes, for example 01ff or '01 ff'; give this or text"`
	Text       string `json:"text,omitempty" jsonschema:"the value as text; C escapes such as \\r\\n and \\x03 are allowed"`
	NoResponse bool   `json:"no_response,omitempty" jsonschema:"write without response (write command): the device does not confirm"`
}

func (t *tools) bleWrite(ctx context.Context, req *mcp.CallToolRequest, in bleWriteIn) (*mcp.CallToolResult, any, error) {
	a, err := t.bleActor(req)
	if err != nil {
		return nil, nil, err
	}
	data, err := api.BLEData(in.Hex, in.Text)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	st, err := t.opts.Bluetooth.Status(a, in.Address)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := t.opts.Bluetooth.Write(ctx, a, in.Address, in.Service, in.Characteristic, data, in.NoResponse); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(fmt.Sprintf("wrote %d bytes; notifications after this call start at since=%d", len(data), st.Next)), nil, nil
}

type bleSubscribeIn struct {
	bleChar
	Off bool `json:"off,omitempty" jsonschema:"turn the notifications off instead of on"`
}

func (t *tools) bleSubscribe(ctx context.Context, req *mcp.CallToolRequest, in bleSubscribeIn) (*mcp.CallToolResult, any, error) {
	a, err := t.bleActor(req)
	if err != nil {
		return nil, nil, err
	}
	if err := t.opts.Bluetooth.Subscribe(ctx, a, in.Address, in.Service, in.Characteristic, !in.Off); err != nil {
		return nil, nil, toolErr(err, "")
	}
	st, err := t.opts.Bluetooth.Status(a, in.Address)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	st.Services = nil
	return text(asJSON(st)), nil, nil
}

type bleNotificationsIn struct {
	Address   string `json:"address" jsonschema:"the device's Bluetooth address"`
	Since     int64  `json:"since,omitempty" jsonschema:"sequence number to read from: the next value of a previous call, or of ble_write; 0 returns everything kept"`
	TimeoutMS int    `json:"timeout_ms,omitempty" jsonschema:"when nothing has arrived yet, wait this long for the first notification (default 0: do not wait; max 120000)"`
	IdleMS    int    `json:"idle_ms,omitempty" jsonschema:"after the first notification, keep collecting until none arrives for this long (default 0: return at once); for bursts such as a log download"`
}

func (t *tools) bleNotifications(ctx context.Context, req *mcp.CallToolRequest, in bleNotificationsIn) (*mcp.CallToolResult, any, error) {
	a, err := t.bleActor(req)
	if err != nil {
		return nil, nil, err
	}
	var wait, idle time.Duration
	if in.TimeoutMS > 0 {
		wait = target.ClampWait(in.TimeoutMS)
	}
	if in.IdleMS > 0 {
		idle = target.ClampWait(in.IdleMS)
	}
	page, err := t.opts.Bluetooth.Notifications(ctx, a, in.Address, in.Since, wait, idle)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(asJSON(page)), nil, nil
}
