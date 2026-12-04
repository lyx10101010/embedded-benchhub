//go:build !windows

package app

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/ble"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

const (
	devkitBLE = "C0:00:00:00:00:01"
	watchBLE  = "C0:00:00:00:00:02"
	// agent2Secret is a second agent, to try someone else's connection.
	agent2Secret = "agent2-secret-0123456789"
)

// withBLE gives the bench a simulated Bluetooth adapter that hears two
// devices: a development kit being tested, which is not one of the bench's
// boards, and somebody's watch. Every harness user, and a second agent,
// codex, may use Bluetooth. on lets agents use Bluetooth on this bench.
func withBLE(t *testing.T, on bool) (func(*config.Config, *fakedev.Device), *fakedev.Peripheral, *fakedev.Peripheral) {
	devkit := fakedev.NewPeripheral("DevKit", devkitBLE)
	watch := fakedev.NewPeripheral("Somebody's Watch", watchBLE)
	watch.RSSI = -80
	radio := fakedev.NewRadio(devkit, watch)
	old := BLEAdapter
	BLEAdapter = func() ble.Adapter { return radio }
	t.Cleanup(func() { BLEAdapter = old })
	return func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Users = append(cfg.Users, config.User{Name: "codex", Kind: config.KindAgent, Token: agent2Secret, BLE: true})
		for i := range cfg.Users {
			cfg.Users[i].BLE = true
		}
		if on {
			cfg.MCPToolsOn = append(cfg.MCPToolsOn, "ble")
		}
	}, devkit, watch
}

var nextSince = regexp.MustCompile(`since=(\d+)`)

// What Bluetooth is for: an agent checks a device being developed the way
// a person would with a phone, and sees the answer. The device need not be
// one of the bench's, and no bench device needs to be connected.
func TestAgentTestsABluetoothDevice(t *testing.T) {
	setup, devkit, watch := withBLE(t, true)
	b := newDisconnectedBench(t, setup)
	cs := b.mcp(agentSecret)

	if names, instructions := b.toolNames(); !has(names, "ble_connections") || !strings.Contains(instructions, "Connect only to devices the user asked you to test") {
		t.Fatalf("no Bluetooth tools or instructions: %v", names)
	}

	out, isErr := call(t, cs, "ble_scan", nil)
	if isErr || !strings.Contains(out, devkitBLE) || !strings.Contains(out, watchBLE) {
		t.Fatalf("ble_scan: %s", out)
	}
	if out, _ := call(t, cs, "ble_scan", map[string]any{"name": "watch"}); strings.Contains(out, devkitBLE) || !strings.Contains(out, watchBLE) {
		t.Fatalf("ble_scan by name: %s", out)
	}
	if out, _ := call(t, cs, "ble_scan", map[string]any{"service": "180d"}); strings.Contains(out, devkitBLE) {
		t.Fatalf("ble_scan by a service nobody advertises: %s", out)
	}

	if out, isErr := call(t, cs, "ble_read", map[string]any{"address": devkitBLE, "characteristic": "2a19"}); !isErr || !strings.Contains(out, "ble_not_connected") {
		t.Fatalf("ble_read before connecting: %s", out)
	}
	out, isErr = call(t, cs, "ble_connect", map[string]any{"address": strings.ToLower(devkitBLE)})
	if isErr || !strings.Contains(out, `"connected": true`) || !strings.Contains(out, fakedev.BLEUARTRX) || !strings.Contains(out, `"write_without_response"`) || !strings.Contains(out, `"name": "claude"`) {
		t.Fatalf("ble_connect: %s", out)
	}
	if !devkit.Connected() || watch.Connected() {
		t.Fatalf("connected: devkit %v, watch %v", devkit.Connected(), watch.Connected())
	}
	if out, _ := call(t, cs, "ble_connections", nil); !strings.Contains(out, devkitBLE) || !strings.Contains(out, `"name": "DevKit"`) {
		t.Fatalf("ble_connections: %s", out)
	}
	// A connected device no longer advertises.
	if out, _ := call(t, cs, "ble_scan", nil); strings.Contains(out, devkitBLE) {
		t.Fatalf("the connected device still advertises: %s", out)
	}

	at := func(args map[string]any) map[string]any { args["address"] = devkitBLE; return args }
	if out, isErr := call(t, cs, "ble_read", at(map[string]any{"characteristic": "0x2A19"})); isErr || !strings.Contains(out, `"hex": "64"`) {
		t.Fatalf("battery level: %s", out)
	}
	if out, isErr := call(t, cs, "ble_read", at(map[string]any{"characteristic": "2a00"})); isErr || !strings.Contains(out, `"text": "DevKit"`) {
		t.Fatalf("device name: %s", out)
	}
	if out, isErr := call(t, cs, "ble_read", at(map[string]any{"characteristic": "2a01"})); !isErr || !strings.Contains(out, "it has: 2a00, 2a19") {
		t.Fatalf("a characteristic the device lacks: %s", out)
	}

	// Write, and get the device's answer as a notification.
	if out, isErr := call(t, cs, "ble_subscribe", at(map[string]any{"characteristic": fakedev.BLEUARTTX})); isErr || !strings.Contains(out, fakedev.BLEUARTTX) {
		t.Fatalf("ble_subscribe: %s", out)
	}
	out, isErr = call(t, cs, "ble_write", at(map[string]any{"characteristic": fakedev.BLEUARTRX, "text": "led on"}))
	if isErr || nextSince.FindStringSubmatch(out) == nil {
		t.Fatalf("ble_write: %s", out)
	}
	out, isErr = call(t, cs, "ble_notifications", at(map[string]any{"since": 0, "timeout_ms": 3000}))
	if isErr || !strings.Contains(out, `"text": "echo: led on"`) || !strings.Contains(out, `"next": 1`) {
		t.Fatalf("ble_notifications: %s", out)
	}
	if w := devkit.Writes(); len(w) != 1 || w[0] != fakedev.BLEUARTRX+"=led on" {
		t.Fatalf("the device saw %v", w)
	}
	if out, isErr := call(t, cs, "ble_write", at(map[string]any{"characteristic": fakedev.BLEUARTRX})); !isErr {
		t.Fatalf("a write without a value: %s", out)
	}
	// A burst, collected in one call.
	if out, isErr := call(t, cs, "ble_subscribe", at(map[string]any{"characteristic": "2a19"})); isErr {
		t.Fatal(out)
	}
	go func() {
		for i := 0; i < 3; i++ {
			devkit.SetBattery(byte(40 + i))
			time.Sleep(20 * time.Millisecond)
		}
	}()
	out, isErr = call(t, cs, "ble_notifications", at(map[string]any{"since": 1, "timeout_ms": 3000, "idle_ms": 300}))
	if isErr || !strings.Contains(out, `"hex": "28"`) || !strings.Contains(out, `"hex": "2a"`) || !strings.Contains(out, `"next": 4`) {
		t.Fatalf("burst: %s", out)
	}

	// The device resets: the agent is told and connects again.
	devkit.Drop()
	deadline := time.Now().Add(3 * time.Second)
	for {
		out, _ := call(t, cs, "ble_read", at(map[string]any{"characteristic": "2a19"}))
		if strings.Contains(out, "the device ended the connection") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lost connection never showed: %s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if out, isErr := call(t, cs, "ble_connect", map[string]any{"address": devkitBLE}); isErr {
		t.Fatalf("reconnect: %s", out)
	}
	if out, isErr := call(t, cs, "ble_disconnect", map[string]any{"address": devkitBLE}); isErr || devkit.Connected() {
		t.Fatalf("ble_disconnect: %s", out)
	}

	// People see what the agent did, and so does the log on disk.
	code, raw := b.raw("GET", "/api/v1/ble/events", viewerSecret)
	for _, want := range []string{"connected to DevKit (C0:00:00:00:00:01)", "wrote 6 bytes", "ended the connection", "disconnected from"} {
		if code != http.StatusOK || !strings.Contains(raw, want) {
			t.Fatalf("activity lacks %q: %d %s", want, code, raw)
		}
	}
	if b.app.bleLog == nil {
		t.Fatal("no Bluetooth activity log")
	}
}

// Agents reach every device in range, so they get Bluetooth only when the
// owner turns it on, over MCP and over REST alike. People with the
// Bluetooth permission always may.
func TestBluetoothIsOffForAgentsByDefault(t *testing.T) {
	setup, devkit, _ := withBLE(t, false)
	b := newDisconnectedBench(t, setup)
	if names, instructions := b.toolNames(); has(names, "ble_") || strings.Contains(instructions, "Bluetooth") {
		t.Fatalf("Bluetooth tools while off: %v", names)
	}
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/v1/ble/scan"},
		{"GET", "/api/v1/ble/connections"},
		{"GET", "/api/v1/ble/events"},
		{"POST", "/api/v1/ble/connect"},
		{"GET", "/api/v1/ble/devices/" + devkitBLE + "/read?characteristic=2a19"},
	} {
		code, body := b.rest(r.method, r.path, agentSecret, map[string]any{"address": devkitBLE})
		if code != http.StatusForbidden || body["code"] != "tool_off" || !strings.Contains(body["error"].(string), "Bluetooth LE is turned off for agents") {
			t.Fatalf("agent %s %s while off: %d %v", r.method, r.path, code, body)
		}
	}
	if devkit.Connected() {
		t.Fatal("a refused connect reached the device")
	}
	if code, raw := b.raw("GET", "/api/v1/ble/scan?seconds=1", viewerSecret); code != http.StatusOK || !strings.Contains(raw, devkitBLE) {
		t.Fatalf("viewer scan: %d %s", code, raw)
	}
	if code, body := b.rest("POST", "/api/v1/ble/connect", humanSecret, map[string]any{"address": devkitBLE}); code != http.StatusOK || body["connected"] != true {
		t.Fatalf("a person connects: %d %v", code, body)
	}

	// The settings offer the group, off.
	_, settings := b.local("GET", "/api/v1/admin/settings", nil)
	found := false
	for _, g := range settings["mcp_tools"].([]any) {
		g := g.(map[string]any)
		if g["name"] == "ble" {
			found = true
			if g["on"] != false || g["available"] != true || g["default_off"] != true {
				t.Fatalf("ble group: %v", g)
			}
		}
	}
	if !found {
		t.Fatalf("no ble group in %v", settings["mcp_tools"])
	}
	if code, body := b.local("PATCH", "/api/v1/admin/settings", map[string]any{"mcp_tools_on": []string{"ble"}}); code != http.StatusOK {
		t.Fatalf("turning Bluetooth on: %d %v", code, body)
	}
	if names, _ := b.toolNames(); !has(names, "ble_") {
		t.Fatalf("no Bluetooth tools after turning them on: %v", names)
	}
	if code, raw := b.raw("GET", "/api/v1/ble/connections", agentSecret); code != http.StatusOK || !strings.Contains(raw, `"name":"alice"`) {
		t.Fatalf("agent lists connections: %d %s", code, raw)
	}
}

// Bluetooth reaches every device in range, so a user needs an
// administrator's leave to use it, over REST and MCP alike.
func TestBLENeedsPermission(t *testing.T) {
	setup, devkit, _ := withBLE(t, true)
	b := newDisconnectedBench(t, setup, func(cfg *config.Config, _ *fakedev.Device) {
		for i := range cfg.Users {
			if cfg.Users[i].Name == "alice" || cfg.Users[i].Name == "claude" {
				cfg.Users[i].BLE = false
			}
		}
	})
	const why = "Bluetooth is not turned on for you; an administrator can turn it on under Settings, Users"
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/v1/ble/scan?seconds=1"},
		{"GET", "/api/v1/ble/connections"},
		{"POST", "/api/v1/ble/connect"},
		{"GET", "/api/v1/ble/devices/" + devkitBLE + "/read?characteristic=2a19"},
	} {
		code, body := b.rest(r.method, r.path, humanSecret, map[string]any{"address": devkitBLE})
		if code != http.StatusForbidden || body["code"] != "forbidden" || body["error"] != why {
			t.Fatalf("alice %s %s without Bluetooth: %d %v", r.method, r.path, code, body)
		}
	}
	cs := b.mcp(agentSecret)
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"ble_scan", map[string]any{"seconds": 1}},
		{"ble_connect", map[string]any{"address": devkitBLE}},
		{"ble_connections", nil},
	} {
		if out, isErr := call(t, cs, c.tool, c.args); !isErr || out != "[forbidden] "+why {
			t.Fatalf("claude %s without Bluetooth: %v %s", c.tool, isErr, out)
		}
	}
	if devkit.Connected() {
		t.Fatal("a refused connect reached the device")
	}

	for _, name := range []string{"alice", "claude"} {
		if code, body := b.local("PATCH", "/api/v1/admin/users/"+name, map[string]any{"ble": true}); code != http.StatusOK || body["ble"] != true {
			t.Fatalf("turn Bluetooth on for %s: %d %v", name, code, body)
		}
	}
	if code, raw := b.raw("GET", "/api/v1/ble/scan?seconds=1", humanSecret); code != http.StatusOK || !strings.Contains(raw, devkitBLE) {
		t.Fatalf("alice scans with Bluetooth: %d %s", code, raw)
	}
	if out, isErr := call(t, cs, "ble_scan", map[string]any{"seconds": 1}); isErr || !strings.Contains(out, devkitBLE) {
		t.Fatalf("claude scans with Bluetooth: %s", out)
	}
}

// Over REST a connection belongs to whoever opened it: other agents read
// but do not change it, viewers only look, and a person may end it.
func TestBluetoothConnectionsHaveOwners(t *testing.T) {
	setup, devkit, _ := withBLE(t, true)
	b := newDisconnectedBench(t, setup)
	p := "/api/v1/ble/devices/" + devkitBLE

	if code, _ := b.raw("GET", "/api/v1/ble/scan", "wrong-token-0123456789"); code != http.StatusUnauthorized {
		t.Fatalf("scan with a wrong token: %d", code)
	}
	if code, raw := b.raw("GET", "/api/v1/ble/scan?seconds=600", agentSecret); code == http.StatusOK {
		t.Fatalf("a ten-minute scan was accepted: %s", raw)
	}
	if code, body := b.rest("POST", "/api/v1/ble/connect", agentSecret, map[string]any{"address": "the devkit"}); code != http.StatusBadRequest {
		t.Fatalf("connect to a bad address: %d %v", code, body)
	}
	code, body := b.rest("POST", "/api/v1/ble/connect", agentSecret, map[string]any{"address": devkitBLE})
	if code != http.StatusOK || body["connected"] != true || body["services"] == nil {
		t.Fatalf("connect: %d %v", code, body)
	}

	write := map[string]any{"characteristic": fakedev.BLEUARTRX, "text": "x"}
	if code, body := b.rest("POST", "/api/v1/ble/connect", agent2Secret, map[string]any{"address": devkitBLE}); code != http.StatusConflict || body["code"] != "ble_in_use" {
		t.Fatalf("second agent connect: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/write", agent2Secret, write); code != http.StatusConflict || body["code"] != "ble_in_use" || body["holder"].(map[string]any)["name"] != "claude" {
		t.Fatalf("second agent write: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/subscribe", agent2Secret, map[string]any{"characteristic": fakedev.BLEUARTTX}); code != http.StatusConflict || body["code"] != "ble_in_use" {
		t.Fatalf("second agent subscribe: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/disconnect", agent2Secret, nil); code != http.StatusConflict || body["code"] != "ble_in_use" {
		t.Fatalf("second agent disconnect: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/write", humanSecret, write); code != http.StatusConflict || body["code"] != "ble_in_use" {
		t.Fatalf("a person writes on the agent's connection: %d %v", code, body)
	}
	if len(devkit.Writes()) != 0 {
		t.Fatalf("refused writes reached the device: %v", devkit.Writes())
	}
	// Reading stays open.
	if code, body := b.rest("GET", p+"/read?characteristic=2a19", viewerSecret, nil); code != http.StatusOK || body["hex"] != "64" {
		t.Fatalf("read as a viewer: %d %v", code, body)
	}
	if code, raw := b.raw("GET", "/api/v1/ble/connections", agent2Secret); code != http.StatusOK || !strings.Contains(raw, `"owner":{"kind":"agent","name":"claude"}`) {
		t.Fatalf("connections: %d %s", code, raw)
	}
	// The owner writes.
	if code, body := b.rest("POST", p+"/subscribe", agentSecret, map[string]any{"characteristic": fakedev.BLEUARTTX}); code != http.StatusOK {
		t.Fatalf("subscribe: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/write", agentSecret, write); code != http.StatusOK || body["written"] != float64(1) {
		t.Fatalf("write: %d %v", code, body)
	}
	if code, raw := b.raw("GET", p+"/notifications?since=0&timeout_ms=3000", viewerSecret); code != http.StatusOK || !strings.Contains(raw, `"text":"echo: x"`) {
		t.Fatalf("notifications: %d %s", code, raw)
	}
	// A person ends it, and the agent is told who did.
	if code, body := b.rest("POST", p+"/disconnect", humanSecret, nil); code != http.StatusOK || body["connected"] != false {
		t.Fatalf("a person disconnects: %d %v", code, body)
	}
	if devkit.Connected() {
		t.Fatal("still connected")
	}
	if code, body := b.rest("GET", p+"/read?characteristic=2a19", agentSecret, nil); code != http.StatusConflict || body["code"] != "ble_not_connected" || !strings.Contains(body["error"].(string), "human:alice") {
		t.Fatalf("read after a person disconnected: %d %v", code, body)
	}
}

// A device that resets during a call: the agent learns that the device
// ended the connection, not the adapter's words for the failed call. A
// failure on the device's side is not the agent's bad request.
func TestBluetoothDeviceGoesAwayDuringACall(t *testing.T) {
	setup, devkit, _ := withBLE(t, true)
	b := newDisconnectedBench(t, setup)
	cs := b.mcp(agentSecret)
	read := map[string]any{"address": devkitBLE, "characteristic": "2a19"}
	if out, isErr := call(t, cs, "ble_connect", map[string]any{"address": devkitBLE}); isErr {
		t.Fatal(out)
	}
	devkit.DropLate(200 * time.Millisecond)
	if out, isErr := call(t, cs, "ble_read", read); !isErr || !strings.Contains(out, "ble_not_connected") || !strings.Contains(out, "the device ended the connection") {
		t.Fatalf("read as the device resets: %s", out)
	}
	deadline := time.Now().Add(2 * time.Second)
	for devkit.Connected() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if out, isErr := call(t, cs, "ble_connect", map[string]any{"address": devkitBLE}); isErr {
		t.Fatal(out)
	}
	devkit.DropLate(time.Minute) // the end is not reported in time
	if out, isErr := call(t, cs, "ble_read", read); !isErr || !strings.Contains(out, "ble_failed") {
		t.Fatalf("read that the device failed: %s", out)
	}
	p := "/api/v1/ble/devices/" + devkitBLE
	if code, body := b.rest("GET", p+"/read?characteristic=2a19", agentSecret, nil); code != http.StatusBadGateway || body["code"] != "ble_failed" {
		t.Fatalf("REST read that the device failed: %d %v", code, body)
	}
}

// A device that is not advertising is a finding, not a hang.
func TestBluetoothDeviceThatIsSilent(t *testing.T) {
	setup, devkit, watch := withBLE(t, true)
	b := newDisconnectedBench(t, setup)
	devkit.SetAdvertising(false)
	cs := b.mcp(agentSecret)
	out, isErr := call(t, cs, "ble_connect", map[string]any{"address": devkitBLE})
	if !isErr || !strings.Contains(out, "is it advertising and in range") {
		t.Fatalf("ble_connect to a silent device: %s", out)
	}
	if watch.Connected() {
		t.Fatal("connected to the watch instead")
	}
	devkit.SetAdvertising(true)
	if out, isErr := call(t, cs, "ble_connect", map[string]any{"address": devkitBLE}); isErr || !devkit.Connected() {
		t.Fatalf("ble_connect once it advertises: %s", out)
	}
}

// Without Bluetooth on the system (macOS) there are no tools, the
// endpoints say why, and the settings say why the group is not offered.
func TestNoBluetoothOnThisSystem(t *testing.T) {
	old := bleSupported
	bleSupported = false
	t.Cleanup(func() { bleSupported = old })
	setup, _, _ := withBLE(t, true)
	b := newDisconnectedBench(t, setup)
	if names, _ := b.toolNames(); has(names, "ble_") {
		t.Fatalf("Bluetooth tools without Bluetooth: %v", names)
	}
	if code, body := b.rest("GET", "/api/v1/ble/scan", humanSecret, nil); code != http.StatusNotImplemented || body["code"] != "ble_unsupported" {
		t.Fatalf("scan: %d %v", code, body)
	}
	_, settings := b.local("GET", "/api/v1/admin/settings", nil)
	for _, g := range settings["mcp_tools"].([]any) {
		if g := g.(map[string]any); g["name"] == "ble" && (g["available"] != false || !strings.Contains(g["why"].(string), "no Bluetooth support")) {
			t.Fatalf("ble group: %v", g)
		}
	}
}
