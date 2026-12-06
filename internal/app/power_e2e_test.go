//go:build !windows

package app

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

// withRelay gives the bench's board a power switch: a simulated LCUS relay
// board whose relay 1 sits in the board's supply line.
func withRelay(t *testing.T) func(*config.Config, *fakedev.Device) {
	return func(cfg *config.Config, dev *fakedev.Device) {
		r, err := fakedev.WireTo(dev)
		if err != nil {
			t.Skipf("no pty: %v", err)
		}
		t.Cleanup(func() { _ = r.Close() })
		cfg.Targets[0].Power = &config.Power{Driver: config.PowerLCUS, Port: r.Path, CycleMS: 300}
	}
}

// The reason for a power switch: an agent gets a board back into its
// bootloader without a person pulling the plug.
func TestAgentPowerCyclesIntoTheBootloader(t *testing.T) {
	b := newBench(t, withRelay(t))
	b.dev.Start()
	cs := b.mcp(agentSecret)

	if out, isErr := call(t, cs, "power_status", nil); isErr || !strings.Contains(out, `"state": "unknown"`) {
		t.Fatalf("power_status before the first command: %s", out)
	}
	if out, isErr := call(t, cs, "power_cycle", nil); !isErr || !strings.Contains(out, "not_holder") {
		t.Fatalf("power_cycle without control: %s", out)
	}
	if out, isErr := call(t, cs, "acquire_control", nil); isErr {
		t.Fatal(out)
	}
	// Let the first boot reach the shell, so the countdown below is new.
	if out, isErr := call(t, cs, "console_expect", map[string]any{"pattern": "BusyBox", "since": 0, "timeout_ms": 5000}); isErr {
		t.Fatal(out)
	}
	boots := b.dev.Boots()
	// The autoboot window is shorter than an agent's next call, so the
	// reply to the countdown has to be part of the power cycle.
	out, isErr := call(t, cs, "power_cycle", map[string]any{
		"off_ms": 200, "expect": "Hit any key to stop autoboot", "send": "4", "timeout_ms": 5000,
	})
	if isErr || !strings.Contains(out, `"state": "on"`) || !strings.Contains(out, "matched") {
		t.Fatalf("power_cycle: %s", out)
	}
	if out, isErr := call(t, cs, "console_expect", map[string]any{"pattern": `MT7628 # $`, "since": 0, "timeout_ms": 5000}); isErr {
		t.Fatalf("no bootloader prompt: %s", out)
	}
	if got := b.dev.Boots(); got != boots+1 {
		t.Fatalf("the board booted %d times after the cycle, want 1", got-boots)
	}

	if out, isErr := call(t, cs, "power_off", nil); isErr || !strings.Contains(out, `"state": "off"`) {
		t.Fatalf("power_off: %s", out)
	}
	if out, _ := call(t, cs, "list_targets", nil); !strings.Contains(out, `"power"`) {
		t.Fatalf("list_targets lacks the power switch: %s", out)
	}
	time.Sleep(100 * time.Millisecond)
	if got := b.dev.Boots(); got != boots+1 {
		t.Fatal("the board booted while its power was off")
	}
	// Without "expect", the reply says where the new output starts.
	out, isErr = call(t, cs, "power_on", nil)
	if isErr || !strings.Contains(out, `"state": "on"`) {
		t.Fatalf("power_on: %s", out)
	}
	m := regexp.MustCompile(`since=(\d+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("power_on does not say where the new output starts: %s", out)
	}
	since, _ := strconv.Atoi(m[1])
	if out, isErr := call(t, cs, "console_expect", map[string]any{"pattern": "Hit any key", "since": since, "timeout_ms": 5000}); isErr {
		t.Fatalf("the board did not start when power came back: %s", out)
	}
	tg, _ := b.app.Registry.Get("board-01")
	evs, _ := tg.Events().Since(0)
	found := false
	for _, e := range evs {
		if e.Kind == "power" && strings.Contains(e.Detail, "power-cycled") && e.Actor != nil && e.Actor.Name == "claude" {
			found = true
		}
	}
	if !found {
		t.Fatal("the power cycle is not in the timeline")
	}
}

// A power switch is the bluntest tool on the bench: nobody without control
// may press it.
func TestPowerIsRefusedWithoutControl(t *testing.T) {
	b := newBench(t, withRelay(t))
	b.dev.Start()
	p := "/api/v1/targets/board-01/power"

	if code, body := b.rest("GET", p, viewerSecret, nil); code != http.StatusOK || body["state"] != "unknown" {
		t.Fatalf("a viewer reads the state: %d %v", code, body)
	}
	b.agentsAt("view")
	for _, op := range []string{"/off", "/on", "/cycle"} {
		if code, body := b.rest("POST", p+op, viewerSecret, nil); code != http.StatusForbidden || body["code"] != "forbidden" {
			t.Fatalf("viewer %s: %d %v", op, code, body)
		}
	}
	b.agentsAt("")
	for _, op := range []string{"/off", "/on", "/cycle"} {
		if code, body := b.rest("POST", p+op, agentSecret, nil); code != http.StatusConflict || body["code"] != "not_holder" {
			t.Fatalf("agent without control %s: %d %v", op, code, body)
		}
		if code, _ := b.rest("POST", p+op, "", nil); code != http.StatusUnauthorized {
			t.Fatalf("no token %s: %d", op, code)
		}
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("acquire: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/off", agentSecret, nil); code != http.StatusConflict || body["code"] != "held" {
		t.Fatalf("agent while a person holds the board: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/cycle", humanSecret, map[string]any{"off_ms": 3600000}); code != http.StatusBadRequest {
		t.Fatalf("an hour off: %d %v", code, body)
	}
	boots := b.dev.Boots()
	// Without off_ms, the device's own setting (300 ms here) applies.
	start := time.Now()
	if code, body := b.rest("POST", p+"/cycle", humanSecret, nil); code != http.StatusOK || body["state"] != "on" {
		t.Fatalf("cycle by the holder: %d %v", code, body)
	}
	if d := time.Since(start); d < 300*time.Millisecond || d > 1500*time.Millisecond {
		t.Fatalf("the cycle took %s, want the device's 300 ms", d)
	}
	deadline := time.Now().Add(3 * time.Second)
	for b.dev.Boots() == boots && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if b.dev.Boots() != boots+1 {
		t.Fatal("the board did not restart")
	}

	// A disconnected device touches no hardware.
	if code, body := b.rest("POST", "/api/v1/targets/board-01/disconnect", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("disconnect: %d %v", code, body)
	}
	if code, body := b.rest("POST", p+"/off", humanSecret, nil); code != http.StatusConflict || body["code"] != "disconnected" {
		t.Fatalf("power off while disconnected: %d %v", code, body)
	}
}

func TestBoardWithoutAPowerSwitch(t *testing.T) {
	b := newBench(t)
	if code, body := b.rest("GET", "/api/v1/targets/board-01/power", humanSecret, nil); code != http.StatusNotFound || body["code"] != "no_power" {
		t.Fatalf("status: %d %v", code, body)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/power/off", humanSecret, nil); code != http.StatusNotFound || body["code"] != "no_power" {
		t.Fatalf("off: %d %v", code, body)
	}
	// Agents are not even offered the power tools on such a bench; see
	// TestAgentIsOfferedOnlyToolsTheBenchCanUse.
}

func TestPowerConfigValidation(t *testing.T) {
	base := func(p config.Power) config.Target {
		return config.Target{Name: "b", Consoles: []config.Console{{Driver: "serial", Port: "/dev/ttyUSB0"}}, Power: &p}
	}
	bad := map[string]config.Power{
		"unknown driver":         {Driver: "smartplug"},
		"lcus without a port":    {Driver: "lcus"},
		"relay 9":                {Driver: "lcus", Port: "/dev/ttyUSB1", Channel: 9},
		"unknown contact":        {Driver: "hid", Contact: "both"},
		"an hour off":            {Driver: "hid", CycleMS: 3600000},
		"the console's own port": {Driver: "lcus", Port: "/dev/ttyUSB0"},
	}
	for name, p := range bad {
		tc := base(p)
		if err := config.NormalizeTarget(&tc); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	tc := base(config.Power{Driver: "HID", Serial: " AB12C "})
	if err := config.NormalizeTarget(&tc); err != nil {
		t.Fatal(err)
	}
	if p := tc.Power; p.Driver != "hid" || p.Serial != "AB12C" || p.Channel != 1 || p.Contact != "nc" || p.CycleMS != 2000 {
		t.Fatalf("defaults: %+v", p)
	}
}
