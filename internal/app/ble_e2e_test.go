//go:build !windows

package app

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/ble"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

const (
	boardBLE     = "C0:00:00:00:00:01"
	neighbourBLE = "C0:00:00:00:00:02"
)

// withBLE gives the bench a simulated Bluetooth adapter that hears two
// peripherals: the board, set up as the device's Bluetooth side, and a
// neighbour's gadget that is nobody's business.
func withBLE(t *testing.T, set config.BLE) (func(*config.Config, *fakedev.Device), *fakedev.Peripheral, *fakedev.Peripheral) {
	board := fakedev.NewPeripheral("SimSensor", boardBLE)
	neighbour := fakedev.NewPeripheral("Somebody's Watch", neighbourBLE)
	neighbour.RSSI = -80
	radio := fakedev.NewRadio(board, neighbour)
	old := BLEAdapter
	BLEAdapter = func() ble.Adapter { return radio }
	t.Cleanup(func() { BLEAdapter = old })
	return func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].BLE = &set
	}, board, neighbour
}

var nextSince = regexp.MustCompile(`since=(\d+)`)

// What Bluetooth is for: an agent checks the board's radio side the way a
// person would with a phone, and sees the answer.
func TestAgentUsesTheBoardOverBluetooth(t *testing.T) {
	setup, board, neighbour := withBLE(t, config.BLE{Name: "SimSensor"})
	b := newBench(t, setup)
	b.dev.Start()
	cs := b.mcp(agentSecret)

	if names, instructions := b.toolNames(); !has(names, "ble_") || !strings.Contains(instructions, "Bluetooth LE") {
		t.Fatalf("no Bluetooth tools or instructions: %v", names)
	}
	out, isErr := call(t, cs, "list_targets", nil)
	if isErr || !strings.Contains(out, `"ble"`) || !strings.Contains(out, `"state": "disconnected"`) {
		t.Fatalf("list_targets: %s", out)
	}

	// A scan hears everything, and marks the bench's own board.
	out, isErr = call(t, cs, "ble_scan", nil)
	if isErr || !strings.Contains(out, boardBLE) || !strings.Contains(out, neighbourBLE) || !strings.Contains(out, `"target": "board-01"`) {
		t.Fatalf("ble_scan: %s", out)
	}
	if strings.Count(out, `"target"`) != 1 {
		t.Fatalf("the neighbour is marked as a bench device: %s", out)
	}
	if out, _ := call(t, cs, "ble_scan", map[string]any{"target": "board-01"}); strings.Contains(out, neighbourBLE) || !strings.Contains(out, boardBLE) {
		t.Fatalf("ble_scan for the device: %s", out)
	}
	if out, _ := call(t, cs, "ble_scan", map[string]any{"name": "watch"}); strings.Contains(out, boardBLE) || !strings.Contains(out, neighbourBLE) {
		t.Fatalf("ble_scan by name: %s", out)
	}

	if out, isErr := call(t, cs, "ble_connect", nil); !isErr || !strings.Contains(out, "not_holder") {
		t.Fatalf("ble_connect without control: %s", out)
	}
	if out, isErr := call(t, cs, "ble_read", map[string]any{"characteristic": "2a19"}); !isErr || !strings.Contains(out, "ble_not_connected") {
		t.Fatalf("ble_read before connecting: %s", out)
	}
	if out, isErr := call(t, cs, "acquire_control", nil); isErr {
		t.Fatal(out)
	}
	out, isErr = call(t, cs, "ble_connect", nil)
	if isErr || !strings.Contains(out, `"state": "connected"`) || !strings.Contains(out, fakedev.BLEUARTRX) || !strings.Contains(out, `"write_without_response"`) {
		t.Fatalf("ble_connect: %s", out)
	}
	if !board.Connected() || neighbour.Connected() {
		t.Fatalf("connected: board %v, neighbour %v", board.Connected(), neighbour.Connected())
	}
	// A connected board no longer advertises.
	if out, _ := call(t, cs, "ble_scan", nil); strings.Contains(out, boardBLE) {
		t.Fatalf("the connected board still advertises: %s", out)
	}

	if out, isErr := call(t, cs, "ble_read", map[string]any{"characteristic": "0x2A19"}); isErr || !strings.Contains(out, `"hex": "64"`) {
		t.Fatalf("battery level: %s", out)
	}
	if out, isErr := call(t, cs, "ble_read", map[string]any{"characteristic": "2a00"}); isErr || !strings.Contains(out, `"text": "SimSensor"`) {
		t.Fatalf("device name: %s", out)
	}
	if out, isErr := call(t, cs, "ble_read", map[string]any{"characteristic": "2a01"}); !isErr || !strings.Contains(out, "it has: 2a00, 2a19") {
		t.Fatalf("a characteristic the board lacks: %s", out)
	}
	if out, isErr := call(t, cs, "ble_read", map[string]any{"characteristic": fakedev.BLEUARTRX}); !isErr || !strings.Contains(out, "does not allow read") {
		t.Fatalf("reading a write-only characteristic: %s", out)
	}

	// Write, and get the board's answer as a notification.
	if out, isErr := call(t, cs, "ble_subscribe", map[string]any{"characteristic": fakedev.BLEUARTTX}); isErr || !strings.Contains(out, fakedev.BLEUARTTX) {
		t.Fatalf("ble_subscribe: %s", out)
	}
	out, isErr = call(t, cs, "ble_write", map[string]any{"characteristic": fakedev.BLEUARTRX, "text": "led on"})
	m := nextSince.FindStringSubmatch(out)
	if isErr || m == nil {
		t.Fatalf("ble_write: %s", out)
	}
	out, isErr = call(t, cs, "ble_notifications", map[string]any{"since": 0, "timeout_ms": 3000})
	if isErr || !strings.Contains(out, `"text": "echo: led on"`) || !strings.Contains(out, `"next": 1`) {
		t.Fatalf("ble_notifications: %s", out)
	}
	if w := board.Writes(); len(w) != 1 || w[0] != fakedev.BLEUARTRX+"=led on" {
		t.Fatalf("the board saw %v", w)
	}
	if out, isErr := call(t, cs, "ble_write", map[string]any{"characteristic": fakedev.BLEUARTRX, "hex": "01 ff", "no_response": true}); isErr {
		t.Fatalf("ble_write hex: %s", out)
	}
	if out, isErr := call(t, cs, "ble_notifications", map[string]any{"since": 1, "timeout_ms": 3000}); isErr || !strings.Contains(out, `"hex": "6563686f3a2001ff"`) {
		t.Fatalf("second notification: %s", out)
	}
	if out, isErr := call(t, cs, "ble_write", map[string]any{"characteristic": fakedev.BLEUARTRX}); !isErr {
		t.Fatalf("a write without a value: %s", out)
	}
	// The board's own notifications.
	if out, isErr := call(t, cs, "ble_subscribe", map[string]any{"characteristic": "2a19"}); isErr {
		t.Fatal(out)
	}
	board.SetBattery(42)
	if out, isErr := call(t, cs, "ble_notifications", map[string]any{"since": 2, "timeout_ms": 3000}); isErr || !strings.Contains(out, `"hex": "2a"`) || !strings.Contains(out, `"characteristic": "2a19"`) {
		t.Fatalf("battery notification: %s", out)
	}

	// The board resets: the agent sees it and connects again.
	board.Drop()
	deadline := 200
	for ; deadline > 0; deadline-- {
		if out, _ := call(t, cs, "status", nil); strings.Contains(out, "the board ended the Bluetooth connection") {
			break
		}
	}
	if deadline == 0 {
		t.Fatal("the lost connection never showed in status")
	}
	if out, isErr := call(t, cs, "ble_connect", nil); isErr {
		t.Fatalf("reconnect: %s", out)
	}
	if out, isErr := call(t, cs, "ble_disconnect", nil); isErr || !strings.Contains(out, `"state": "disconnected"`) || board.Connected() {
		t.Fatalf("ble_disconnect: %s", out)
	}
	if out, _ := call(t, cs, "get_log", nil); !strings.Contains(out, "Bluetooth") {
		t.Logf("session log: %s", out)
	}
}

// A board that is not advertising is a finding, not a hang.
func TestBluetoothBoardThatIsSilent(t *testing.T) {
	setup, board, neighbour := withBLE(t, config.BLE{Address: strings.ToLower(boardBLE)})
	b := newBench(t, setup)
	b.dev.Start()
	board.SetAdvertising(false)
	cs := b.mcp(agentSecret)
	if out, isErr := call(t, cs, "acquire_control", nil); isErr {
		t.Fatal(out)
	}
	out, isErr := call(t, cs, "ble_connect", nil)
	if !isErr || !strings.Contains(out, "is the board advertising") {
		t.Fatalf("ble_connect to a silent board: %s", out)
	}
	if neighbour.Connected() {
		t.Fatal("connected to the neighbour instead")
	}
	if out, _ := call(t, cs, "status", nil); !strings.Contains(out, `"last_error"`) {
		t.Fatalf("status after the failure: %s", out)
	}
	board.SetAdvertising(true)
	if out, isErr := call(t, cs, "ble_connect", nil); isErr || !board.Connected() {
		t.Fatalf("ble_connect by address: %s", out)
	}
}

// Over REST the same rules hold: reading is open, changing needs control,
// and there is no way to name a device other than the bench's own.
func TestBluetoothOverREST(t *testing.T) {
	setup, board, _ := withBLE(t, config.BLE{Name: "SimSensor"})
	b := newBench(t, setup)
	b.dev.Start()
	p := "/api/v1/targets/board-01/ble"

	if code, raw := b.raw("GET", "/api/v1/ble/scan?seconds=1", viewerSecret); code != http.StatusOK || !strings.Contains(raw, boardBLE) || !strings.Contains(raw, `"target":"board-01"`) {
		t.Fatalf("scan as a viewer: %d %s", code, raw)
	}
	if code, _ := b.raw("GET", "/api/v1/ble/scan", ""+"wrong-token-0123456789"); code != http.StatusUnauthorized {
		t.Fatalf("scan with a wrong token: %d", code)
	}
	if code, raw := b.raw("GET", "/api/v1/ble/scan?seconds=600", agentSecret); code == http.StatusOK {
		t.Fatalf("a ten-minute scan was accepted: %s", raw)
	}
	if code, body := b.rest("GET", p, viewerSecret, nil); code != http.StatusOK || body["state"] != "disconnected" || body["peer"] != "SimSensor" {
		t.Fatalf("status: %d %v", code, body)
	}
	for _, op := range []string{"/connect", "/disconnect"} {
		if code, body := b.rest("POST", p+op, viewerSecret, nil); code != http.StatusForbidden || body["code"] != "read_only" {
			t.Fatalf("viewer %s: %d %v", op, code, body)
		}
		if code, body := b.rest("POST", p+op, agentSecret, nil); code != http.StatusConflict || body["code"] != "not_holder" {
			t.Fatalf("agent without control %s: %d %v", op, code, body)
		}
	}
	// A request cannot choose another device: the body is not read for one.
	if code, _ := b.rest("POST", p+"/connect", agentSecret, map[string]any{"address": neighbourBLE}); code != http.StatusConflict {
		t.Fatalf("connect with an address: %d", code)
	}
	if board.Connected() {
		t.Fatal("a refused connect reached the board")
	}

	// A person connects without asking for control first.
	code, body := b.rest("POST", p+"/connect", humanSecret, nil)
	if code != http.StatusOK || body["state"] != "connected" || body["services"] == nil {
		t.Fatalf("connect: %d %v", code, body)
	}
	write := map[string]any{"characteristic": fakedev.BLEUARTRX, "text": "x"}
	if code, body := b.rest("POST", p+"/write", viewerSecret, write); code != http.StatusForbidden || body["code"] != "read_only" {
		t.Fatalf("viewer write: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/write", agentSecret, write); code != http.StatusConflict || body["code"] != "held" {
		t.Fatalf("agent write while a person holds the board: %d %v", code, body)
	}
	sub := map[string]any{"characteristic": fakedev.BLEUARTTX}
	if code, body := b.rest("POST", p+"/subscribe", agentSecret, sub); code != http.StatusConflict || body["code"] != "held" {
		t.Fatalf("agent subscribe while a person holds the board: %d %v", code, body)
	}
	if len(board.Writes()) != 0 {
		t.Fatalf("refused writes reached the board: %v", board.Writes())
	}
	// Reading stays open to everyone.
	if code, body := b.rest("GET", p+"/read?characteristic=2a19", viewerSecret, nil); code != http.StatusOK || body["hex"] != "64" {
		t.Fatalf("read as a viewer: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/subscribe", humanSecret, sub); code != http.StatusOK {
		t.Fatalf("subscribe: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/write", humanSecret, write); code != http.StatusOK || body["written"] != float64(1) {
		t.Fatalf("write: %d %v", code, body)
	}
	if code, raw := b.raw("GET", p+"/notifications?since=0&timeout_ms=3000", viewerSecret); code != http.StatusOK || !strings.Contains(raw, `"text":"echo: x"`) {
		t.Fatalf("notifications: %d %s", code, raw)
	}
	// Disconnecting the device in benchhub hangs up the radio link too.
	if code, body := b.rest("POST", "/api/v1/targets/board-01/disconnect", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("disconnect the device: %d %v", code, body)
	}
	if board.Connected() {
		t.Fatal("the Bluetooth link outlived the device's connection")
	}
}

// A bench without a Bluetooth device does not spend the agent's context
// on the tools, and its owner can turn them off.
func TestBluetoothToolsOnlyWhenSetUp(t *testing.T) {
	b := newBench(t)
	if names, instructions := b.toolNames(); has(names, "ble_") || strings.Contains(instructions, "Bluetooth") {
		t.Fatalf("Bluetooth tools without a Bluetooth device: %v", names)
	}
	if code, body := b.rest("GET", "/api/v1/targets/board-01/ble", agentSecret, nil); code != http.StatusNotFound || body["code"] != "no_ble" {
		t.Fatalf("status without Bluetooth: %d %v", code, body)
	}

	setup, _, _ := withBLE(t, config.BLE{Name: "SimSensor"})
	b = newBench(t, setup)
	if names, _ := b.toolNames(); !has(names, "ble_") {
		t.Fatalf("no Bluetooth tools: %v", names)
	}
	if code, body := b.local("PATCH", "/api/v1/admin/settings", map[string]any{"mcp_tools_off": []string{"ble"}}); code != http.StatusOK {
		t.Fatalf("turning the group off: %d %v", code, body)
	}
	if names, _ := b.toolNames(); has(names, "ble_") {
		t.Fatalf("Bluetooth tools after turning them off: %v", names)
	}
}
