//go:build !windows

package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

// withEsptool gives the board's console a simulated esptool and returns
// the folder where it records what it did.
func withEsptool(t *testing.T) (func(*config.Config, *fakedev.Device), string) {
	t.Helper()
	prog, state := fakeEsptool(t)
	return func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Consoles[0].Flash = &config.Flash{Tool: config.FlashEsptool, Chip: "esp32c3", Program: prog}
	}, state
}

// fakeEsptool makes the simulated esptool, with espefuse next to it, and
// returns its program and the folder where it records what they did.
func fakeEsptool(t *testing.T) (prog, state string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	prog = filepath.Join(dir, "esptool")
	for _, name := range []string{"esptool", "espefuse"} {
		if err := os.Symlink(exe, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	state = t.TempDir()
	t.Setenv(fakedev.EnvEsptool, state)
	return prog, state
}

// The reason for serial flashing: most Espressif boards have no debug
// probe, only a USB serial port. The agent flashes through it and then
// reads the new firmware's output from the same console.
func TestAgentFlashesOverTheSerialPort(t *testing.T) {
	setup, state := withEsptool(t)
	b := newBench(t, setup)
	const settings = "/api/v1/admin/settings"
	flashURL := "/api/v1/targets/board-01/consoles/uart0/flash"
	upload := func(secret, name, body string) string {
		req, _ := http.NewRequest("POST", b.srv.URL+"/api/v1/targets/board-01/files?name="+name, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		m := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&m)
		id, _ := m["id"].(string)
		if id == "" {
			t.Fatalf("upload: %d %v", resp.StatusCode, m)
		}
		return id
	}
	boot := upload(agentSecret, "bootloader.bin", "BOOTLOADER")
	one := map[string]any{"files": []any{map[string]any{"file_id": boot, "address": "0x0"}}}

	// As installed, agents may not flash: neither over MCP nor over REST.
	names, _ := b.toolNames()
	if has(names, "serial_flash") {
		t.Fatalf("serial_flash is offered before the owner turned it on: %v", names)
	}
	cs := b.mcp(agentSecret)
	call(t, cs, "acquire_control", nil)
	if code, got := b.rest("POST", flashURL, agentSecret, one); code != http.StatusForbidden || got["code"] != "tool_off" {
		t.Fatalf("agent flash over REST while it is off: %d %v", code, got)
	}
	if _, err := os.Stat(filepath.Join(state, "calls")); err == nil {
		t.Fatal("the refused flash reached esptool")
	}
	call(t, cs, "release_control", nil)
	if code, got := b.admin("PATCH", settings, map[string]any{"mcp_tools_on": []string{"serial_flash"}}); code != http.StatusOK {
		t.Fatalf("turning serial_flash on: %d %v", code, got)
	}
	names, instructions := b.toolNames()
	if !has(names, "serial_flash") || !strings.Contains(instructions, "serial_flash") {
		t.Fatalf("serial_flash is not offered after the owner turned it on: %v", names)
	}
	if has(names, "probe_") {
		t.Fatalf("probe tools on a bench without a probe: %v", names)
	}
	if out, _ := call(t, cs, "list_targets", nil); !strings.Contains(out, `"flasher": "esptool"`) {
		t.Fatalf("list_targets does not show the flashing tool: %s", out)
	}

	// The rules of control hold.
	b.agentsAt("view")
	if code, got := b.rest("POST", flashURL, viewerSecret, one); code != http.StatusForbidden || got["code"] != "forbidden" {
		t.Fatalf("viewer: %d %v", code, got)
	}
	b.agentsAt("")
	app := base64.StdEncoding.EncodeToString([]byte("APPLICATION"))
	flash := map[string]any{"files": []any{
		map[string]any{"file_id": boot, "address": "0x0"},
		map[string]any{"content_base64": app, "file_name": "app.bin", "address": "0x10000"},
	}}
	if out, isErr := call(t, cs, "serial_flash", flash); !isErr || !strings.Contains(out, "not_holder") {
		t.Fatalf("flash without control: %s", out)
	} else if strings.Contains(out, "output") || strings.Contains(out, "printed nothing") {
		t.Fatalf("a refusal speaks of esptool's output, though esptool never ran: %s", out)
	}
	call(t, cs, "acquire_control", nil)
	if out, isErr := call(t, cs, "serial_flash", map[string]any{"files": []any{map[string]any{"file_id": boot}}}); !isErr || !strings.Contains(out, "address") {
		t.Fatalf("a file without an address: %s", out)
	}
	if out, isErr := call(t, cs, "serial_flash", map[string]any{"files": []any{map[string]any{"file_id": "nope", "address": "0x0"}}}); !isErr || !strings.Contains(out, "not_found") {
		t.Fatalf("an unknown file: %s", out)
	}

	out, isErr := call(t, cs, "serial_flash", flash)
	if isErr || !strings.Contains(out, "bootloader.bin at 0x0") || !strings.Contains(out, "app.bin at 0x10000") || !strings.Contains(out, "Hash of data verified.") {
		t.Fatalf("serial_flash: %s", out)
	}
	// A pseudo terminal has no modem lines; a real port is reset here.
	if !strings.Contains(out, "NOT reset") || !strings.Contains(out, "since=") {
		t.Fatalf("serial_flash did not say how the chip was (not) reset: %s", out)
	}
	if strings.Contains(out, "(100 %)") {
		t.Fatalf("the progress line esptool redraws was not cleaned up: %s", out)
	}
	for name, want := range map[string]string{"flash-0x0.bin": "BOOTLOADER", "flash-0x10000.bin": "APPLICATION"} {
		if got, _ := os.ReadFile(filepath.Join(state, name)); string(got) != want {
			t.Fatalf("%s holds %q", name, got)
		}
	}
	calls, _ := os.ReadFile(filepath.Join(state, "calls"))
	for _, want := range []string{"--chip esp32c3", "--port " + b.dev.Path, "--after no_reset", "write_flash 0x0 "} {
		if !strings.Contains(string(calls), want) {
			t.Fatalf("esptool was run without %q: %s", want, calls)
		}
	}
	// esptool could open the port, so the console had let go of it; and
	// the console has it back: the new firmware's output arrives.
	b.waitConnected()
	var since int
	if _, err := fmt.Sscanf(out[strings.Index(out, "since="):], "since=%d", &since); err != nil {
		t.Fatalf("no offset in %s", out)
	}
	b.dev.Start()
	if out, isErr := call(t, cs, "console_expect", map[string]any{"pattern": "Hit any key", "since": since, "timeout_ms": 5000}); isErr {
		t.Fatalf("the console did not come back after the flash: %s", out)
	}
	var seen bool
	tg, _ := b.app.Registry.Get("board-01")
	evs, _ := tg.Events().Since(0)
	for _, e := range evs {
		seen = seen || e.Kind == "flash" && strings.Contains(e.Detail, "app.bin at 0x10000")
	}
	if !seen {
		t.Fatal("no timeline entry for the flash")
	}

	// A failure returns what esptool said, and the port all the same.
	t.Setenv(fakedev.EnvEsptoolFail, "Failed to connect to ESP32-C3: No serial data received.")
	out, isErr = call(t, cs, "serial_flash", flash)
	if !isErr || !strings.Contains(out, "No serial data received") {
		t.Fatalf("a failed flash: %s", out)
	}
	b.waitConnected()
	t.Setenv(fakedev.EnvEsptoolFail, "")

	// Erase only, over REST, by a person.
	if code, _ := b.rest("POST", "/api/v1/targets/board-01/control/acquire", humanSecret, nil); code != http.StatusOK {
		t.Fatal("a person could not take control")
	}
	code, got := b.rest("POST", flashURL, humanSecret, map[string]any{"erase_all": true})
	if code != http.StatusOK || !strings.Contains(got["log"].(string), "Chip erase completed") {
		t.Fatalf("erase over REST: %d %v", code, got)
	}
	if code, got := b.rest("POST", flashURL, humanSecret, map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("a flash without files: %d %v", code, got)
	}
}

// A console without a flashing tool, and one that cannot have any.
func TestSerialFlashNeedsAToolOnTheConsole(t *testing.T) {
	b := newBench(t)
	if code, _ := b.rest("POST", "/api/v1/targets/board-01/control/acquire", humanSecret, nil); code != http.StatusOK {
		t.Fatal("a person could not take control")
	}
	code, got := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/flash", humanSecret, map[string]any{"erase_all": true})
	if code != http.StatusNotFound || got["code"] != "no_flasher" {
		t.Fatalf("a console without a tool: %d %v", code, got)
	}
	if names, _ := b.toolNames(); has(names, "serial_flash") {
		t.Fatalf("serial_flash without a flashing tool on the bench: %v", names)
	}
}
