//go:build !windows

package app

import (
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

// The reason for this feature: an ESP32 with Secure Boot and flash
// encryption is repaired with esptool and espefuse commands that
// serial_flash does not make: read the eFuses, burn one, write
// encrypted. The agent runs them with its own arguments, on the console's
// port only and with files in a folder of the run's own.
func TestAgentRunsEsptoolAndEspefuse(t *testing.T) {
	setup, state := withEsptool(t)
	b := newBench(t, setup)
	recorded := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(state, name))
		return string(data)
	}

	// Off until the owner turns serial flashing on.
	if names, _ := b.toolNames(); has(names, "esptool") {
		t.Fatalf("esptool is offered before the owner turned it on: %v", names)
	}
	if code, got := b.admin("PATCH", "/api/v1/admin/settings", map[string]any{"mcp_tools_on": []string{"serial_flash"}}); code != http.StatusOK {
		t.Fatalf("turning serial_flash on: %d %v", code, got)
	}
	names, instructions := b.toolNames()
	if !has(names, "esptool") || !strings.Contains(instructions, "The esptool tool runs") {
		t.Fatalf("esptool is not offered after the owner turned it on: %v", names)
	}

	cs := b.mcp(agentSecret)
	summary := map[string]any{"program": "espefuse", "args": []string{"summary", "--format", "json", "SECURE_BOOT_EN"}}
	if out, isErr := call(t, cs, "esptool", summary); !isErr || !strings.Contains(out, "not_holder") {
		t.Fatalf("without control: %s", out)
	}
	b.agentsAt("view")
	if out, isErr := call(t, cs, "esptool", summary); !isErr || !strings.Contains(out, "forbidden") {
		t.Fatalf("an agent that may only view: %s", out)
	}
	b.agentsAt("")
	call(t, cs, "acquire_control", nil)
	for _, args := range [][]string{{"--port", "/dev/ttyS0", "chip_id"}, {"read_flash", "0", "0x10", "/tmp/out.bin"}, {"@flash_args"}} {
		if out, isErr := call(t, cs, "esptool", map[string]any{"args": args}); !isErr || !strings.Contains(out, "bad_request") {
			t.Fatalf("%q: %s", args, out)
		}
	}
	if out, isErr := call(t, cs, "esptool", map[string]any{"program": "espsecure"}); !isErr || !strings.Contains(out, "esptool or espefuse") {
		t.Fatalf("an unknown program: %s", out)
	}
	if recorded("calls") != "" {
		t.Fatalf("refused runs reached the tool: %s", recorded("calls"))
	}

	// espefuse, with the console's port and chip, and no speed.
	out, isErr := call(t, cs, "esptool", summary)
	if isErr || !strings.Contains(out, "espefuse succeeded") || !strings.Contains(out, `"SECURE_BOOT_EN": {"value": false}`) {
		t.Fatalf("summary: %s", out)
	}
	if got := recorded("calls"); got != "--port "+b.dev.Path+" --chip esp32c3 summary --format json SECURE_BOOT_EN\n" {
		t.Fatalf("espefuse was run with %q", got)
	}
	if recorded("programs") != "espefuse\n" {
		t.Fatalf("programs: %q", recorded("programs"))
	}
	b.waitConnected()

	// A burn needs --do-not-confirm: nothing answers espefuse's question.
	burn := []string{"burn_efuse", "SPI_BOOT_CRYPT_CNT", "0x1"}
	out, isErr = call(t, cs, "esptool", map[string]any{"program": "espefuse", "args": burn})
	if !isErr || !strings.Contains(out, "[tool_failed]") || !strings.Contains(out, "Type 'BURN'") || recorded("efuses") != "" {
		t.Fatalf("a burn without --do-not-confirm: %s", out)
	}
	b.waitConnected()
	out, isErr = call(t, cs, "esptool", map[string]any{"program": "espefuse", "args": append([]string{"--do-not-confirm"}, burn...)})
	if isErr || recorded("efuses") != "SPI_BOOT_CRYPT_CNT=0x1\n" {
		t.Fatalf("a confirmed burn: %s (%q)", out, recorded("efuses"))
	}
	b.waitConnected()

	// An encrypted write, as a repair makes it: files by name, an upload
	// and an inline one, in the run's own folder.
	code, appID := b.upload(agentSecret, "app.bin", []byte("APPLICATION"))
	if code != http.StatusCreated {
		t.Fatalf("upload: %d", code)
	}
	write := map[string]any{
		"args": strings.Fields("--no-stub --after no_reset write_flash --force --flash_mode keep --flash_freq keep --flash_size keep 0x23000 nvs.bin --encrypt-files 0x30000 app.bin"),
		"files": []any{
			map[string]any{"file_id": appID},
			map[string]any{"content_base64": base64.StdEncoding.EncodeToString([]byte("NVS")), "file_name": "nvs.bin"},
		},
		"reset": true,
	}
	out, isErr = call(t, cs, "esptool", write)
	if isErr || !strings.Contains(out, "esptool succeeded") || !strings.Contains(out, "since=") {
		t.Fatalf("write: %s", out)
	}
	// A pseudo terminal has no modem lines; a real port is reset here.
	if !strings.Contains(out, "NOT reset") {
		t.Fatalf("the write did not say how the chip was (not) reset: %s", out)
	}
	for name, want := range map[string]string{"flash-0x30000.bin": "APPLICATION", "flash-0x23000.bin": "NVS"} {
		if got := recorded(name); got != want {
			t.Fatalf("%s holds %q", name, got)
		}
	}
	calls := strings.Split(strings.TrimSpace(recorded("calls")), "\n")
	if last := calls[len(calls)-1]; !strings.HasPrefix(last, "--port "+b.dev.Path+" --chip esp32c3 --baud 460800 --no-stub --after no_reset write_flash") {
		t.Fatalf("esptool was run with %q", last)
	}
	dirs := strings.Split(strings.TrimSpace(recorded("dirs")), "\n")
	if _, err := os.Stat(dirs[len(dirs)-1]); !os.IsNotExist(err) {
		t.Fatalf("the run's folder %s is left: %v", dirs[len(dirs)-1], err)
	}
	b.waitConnected()

	// What the tool writes comes back, inline and over HTTP, to those who
	// may operate the board.
	out, isErr = call(t, cs, "esptool", map[string]any{"args": []string{"read_flash", "0x11000", "0x10", "keep.bin"}})
	if isErr || !strings.Contains(out, "keep.bin: 16 bytes") || !strings.Contains(out, "base64: "+base64.StdEncoding.EncodeToString([]byte(strings.Repeat("\xa5", 16)))) {
		t.Fatalf("read_flash: %s", out)
	}
	i := strings.Index(out, "file_id ")
	keepID := out[i+8 : i+24]
	b.waitConnected()
	// A larger binary, such as a backup of some partitions, would only
	// fill the agent's context: it comes back by its id alone.
	out, isErr = call(t, cs, "esptool", map[string]any{"args": []string{"read_flash", "0x11000", "0x5000", "big.bin"}})
	if isErr || !strings.Contains(out, "big.bin: 20480 bytes") || !strings.Contains(out, "file_id ") || strings.Contains(out, "base64:") {
		t.Fatalf("read_flash of 20 KiB: %.300s", out)
	}
	code, body := b.raw("GET", "/api/v1/targets/board-01/files/"+keepID, agentSecret)
	if code != http.StatusOK || body != strings.Repeat("\xa5", 16) {
		t.Fatalf("download: %d %q", code, body)
	}
	if code, _ := b.raw("GET", "/api/v1/targets/board-01/files/0123456789abcdef", agentSecret); code != http.StatusNotFound {
		t.Fatalf("an unknown file: %d", code)
	}
	b.waitConnected()
	b.agentsAt("view")
	if code, _ := b.raw("GET", "/api/v1/targets/board-01/files/"+keepID, agentSecret); code != http.StatusForbidden {
		t.Fatalf("download by an agent that may only view: %d", code)
	}
	b.agentsAt("")
	call(t, cs, "acquire_control", nil)

	// A file of one run goes into the next by its id.
	out, isErr = call(t, cs, "esptool", map[string]any{"args": []string{"write_flash", "0x11000", "keep.bin"}, "files": []any{map[string]any{"file_id": keepID}}})
	if isErr || recorded("flash-0x11000.bin") != strings.Repeat("\xa5", 16) {
		t.Fatalf("writing back: %s", out)
	}
	b.waitConnected()

	// A failure returns all esptool said, and the port all the same.
	t.Setenv(fakedev.EnvEsptoolFail, "Failed to connect to ESP32-C3: No serial data received.")
	out, isErr = call(t, cs, "esptool", map[string]any{"args": []string{"--no-stub", "get_security_info"}})
	if !isErr || !strings.Contains(out, "[tool_failed]") || !strings.Contains(out, "Detecting chip type") || !strings.Contains(out, "No serial data received") {
		t.Fatalf("a failed run: %s", out)
	}
	b.waitConnected()
}
