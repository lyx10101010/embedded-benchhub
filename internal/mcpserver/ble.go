package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// bleInstructions extend Instructions for boards with Bluetooth LE.
const bleInstructions = `

Boards with Bluetooth LE (list_targets shows "ble"): the bench PC's
Bluetooth adapter is the central, the board is the peripheral.
- ble_scan lists what advertises nearby; "target" marks the bench's own
  boards. Only those can be connected to. A board that is connected
  usually stops advertising, so it is missing from a scan.
- ble_connect needs control and returns the board's services and
  characteristics. Name a characteristic by its UUID: short ("2a19") for
  the standard ones, in full otherwise.
- ble_read needs no control; ble_write and ble_subscribe do.
- Notifications are kept by the server: ble_subscribe turns them on,
  ble_notifications returns them with a sequence number. Pass the "next"
  of one call as "since" of the following one, and give timeout_ms to wait
  for the board's answer after a ble_write.
- A board that resets drops the connection: status shows "disconnected"
  and you call ble_connect again. Compare with the console output to see
  why.
- Pairing is not supported: a characteristic that needs an encrypted link
  fails to read or write.`

func (t *tools) registerBLE(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "ble_scan", Annotations: ro(),
		Description: "Listen for Bluetooth LE advertisements near the bench: address, name, signal strength, service UUIDs and manufacturer data, strongest first. Use it to check that a board advertises and what."}, t.bleScan)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_connect",
		Description: "Connect over Bluetooth LE to the board, as a phone would, and list its services and characteristics. Needs control. Returns the open connection's list when already connected."}, t.bleConnect)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_disconnect",
		Description: "Close the Bluetooth LE connection to the board. Needs control."}, t.bleDisconnect)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_read", Annotations: ro(),
		Description: "Read a characteristic of the connected board; returns the value as hex and, when printable, as text."}, t.bleRead)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_write", Annotations: rw(),
		Description: "Write a characteristic of the connected board, as hex bytes or as text. Needs control."}, t.bleWrite)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_subscribe",
		Description: "Turn the notifications (or indications) of a characteristic on or off. The server keeps what arrives; read it with ble_notifications. Needs control."}, t.bleSubscribe)
	mcp.AddTool(s, &mcp.Tool{Name: "ble_notifications", Annotations: ro(),
		Description: "Return the notifications the board sent since a sequence number, waiting up to timeout_ms for the first when there are none yet."}, t.bleNotifications)
}

type bleScanIn struct {
	Seconds int    `json:"seconds,omitempty" jsonschema:"how long to listen (default 5, max 30)"`
	Name    string `json:"name,omitempty" jsonschema:"only devices whose advertised name contains this text, ignoring case"`
	Target  string `json:"target,omitempty" jsonschema:"only the advertisement of this bench device"`
}

func (t *tools) bleScan(ctx context.Context, _ *mcp.CallToolRequest, in bleScanIn) (*mcp.CallToolResult, any, error) {
	if t.opts.BLEScan == nil {
		return nil, nil, errors.New("Bluetooth is not available on this bench")
	}
	if in.Target != "" {
		if _, err := t.opts.Registry.Get(in.Target); err != nil {
			return nil, nil, toolErr(err, "")
		}
	}
	found, err := t.opts.BLEScan(ctx, time.Duration(in.Seconds)*time.Second, in.Name, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(asJSON(found)), nil, nil
}

func (t *tools) bleConnect(ctx context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	a, err := actorFrom(req)
	if err != nil {
		return nil, nil, err
	}
	tg, err := t.opts.Registry.Get(in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	svcs, err := tg.BLEConnect(ctx, a)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	st, _ := tg.BLEStatus()
	return text(asJSON(map[string]any{"status": st, "services": svcs})), nil, nil
}

func (t *tools) bleDisconnect(ctx context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	a, err := actorFrom(req)
	if err != nil {
		return nil, nil, err
	}
	tg, err := t.opts.Registry.Get(in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := tg.BLEDisconnect(ctx, a); err != nil {
		return nil, nil, toolErr(err, "")
	}
	st, _ := tg.BLEStatus()
	return text(asJSON(st)), nil, nil
}

// bleChar names a characteristic.
type bleChar struct {
	Target         string `json:"target,omitempty" jsonschema:"target name; may be omitted when there is only one target"`
	Characteristic string `json:"characteristic" jsonschema:"UUID of the characteristic: short like 2a19 or in full"`
	Service        string `json:"service,omitempty" jsonschema:"UUID of its service; only needed when two services have this characteristic"`
}

func (t *tools) bleRead(ctx context.Context, _ *mcp.CallToolRequest, in bleChar) (*mcp.CallToolResult, any, error) {
	tg, err := t.opts.Registry.Get(in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	b, err := tg.BLERead(ctx, in.Service, in.Characteristic)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(asJSON(api.BLEValue(b))), nil, nil
}

type bleWriteIn struct {
	bleChar
	Hex        string `json:"hex,omitempty" jsonschema:"the value as hex bytes, for example 01ff or '01 ff'; give this or text"`
	Text       string `json:"text,omitempty" jsonschema:"the value as text; C escapes such as \\r\\n and \\x03 are allowed"`
	NoResponse bool   `json:"no_response,omitempty" jsonschema:"write without response (write command): the board does not confirm"`
}

func (t *tools) bleWrite(ctx context.Context, req *mcp.CallToolRequest, in bleWriteIn) (*mcp.CallToolResult, any, error) {
	a, err := actorFrom(req)
	if err != nil {
		return nil, nil, err
	}
	tg, err := t.opts.Registry.Get(in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	data, err := api.BLEData(in.Hex, in.Text)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	st, _ := tg.BLEStatus()
	if err := tg.BLEWrite(ctx, a, in.Service, in.Characteristic, data, in.NoResponse); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(fmt.Sprintf("wrote %d bytes; notifications after this call start at since=%d", len(data), st.Next)), nil, nil
}

type bleSubscribeIn struct {
	bleChar
	Off bool `json:"off,omitempty" jsonschema:"turn the notifications off instead of on"`
}

func (t *tools) bleSubscribe(ctx context.Context, req *mcp.CallToolRequest, in bleSubscribeIn) (*mcp.CallToolResult, any, error) {
	a, err := actorFrom(req)
	if err != nil {
		return nil, nil, err
	}
	tg, err := t.opts.Registry.Get(in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := tg.BLESubscribe(ctx, a, in.Service, in.Characteristic, !in.Off); err != nil {
		return nil, nil, toolErr(err, "")
	}
	st, _ := tg.BLEStatus()
	return text(asJSON(st)), nil, nil
}

type bleNotificationsIn struct {
	Target    string `json:"target,omitempty" jsonschema:"target name; may be omitted when there is only one target"`
	Since     int64  `json:"since,omitempty" jsonschema:"sequence number to read from: the next value of a previous call, or of ble_write; 0 returns everything kept"`
	TimeoutMS int    `json:"timeout_ms,omitempty" jsonschema:"when nothing has arrived yet, wait this long for the first notification (default 0: do not wait; max 120000)"`
}

func (t *tools) bleNotifications(ctx context.Context, _ *mcp.CallToolRequest, in bleNotificationsIn) (*mcp.CallToolResult, any, error) {
	tg, err := t.opts.Registry.Get(in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	var wait time.Duration
	if in.TimeoutMS > 0 {
		wait = target.ClampWait(in.TimeoutMS)
	}
	page, err := tg.BLENotifications(ctx, in.Since, wait)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(asJSON(page)), nil, nil
}
