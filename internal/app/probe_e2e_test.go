//go:build !windows

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/fakejlink"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// TestMain lets this test binary stand in for the SEGGER programs and for
// esptool.
func TestMain(m *testing.M) {
	if os.Getenv(fakedev.EnvEsptool) != "" && strings.HasPrefix(filepath.Base(os.Args[0]), "esptool") {
		os.Exit(fakedev.Esptool(os.Args[1:]))
	}
	if os.Getenv(fakejlink.EnvMode) != "" {
		os.Exit(fakejlink.Main(os.Args))
	}
	os.Exit(m.Run())
}

// fakeJLink makes a folder that looks like a J-Link installation.
func fakeJLink(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"JLinkGDBServerCLExe", "JLinkExe", "nrfutil", "openocd"}
	if runtime.GOOS == "windows" {
		names = []string{"JLinkGDBServerCL.exe", "JLink.exe", "nrfutil.exe"}
	}
	for _, n := range names {
		if err := os.Symlink(exe, filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", t.TempDir()) // keep a real nrfutil out of reach
	t.Setenv(fakejlink.EnvMode, "1")
	t.Setenv(fakejlink.EnvState, t.TempDir())
	return dir
}

func waitProbe(t *testing.T, tg *target.Target, state string) target.ProbeStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := tg.Status().Probe
		if st != nil && st.State == state {
			return *st
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe never reached %q: %+v", state, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestJLinkBoardFromTheWebUIToTheAgent(t *testing.T) {
	tools := fakeJLink(t)
	b := newEmptyBench(t)
	settings := b.json("GET", "/api/v1/admin/settings", "", nil, 200)
	agent, viewer := settings["agent_token"].(string), settings["viewer_token"].(string)
	b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"mcp_tools_on": []string{"flash"}}, 200)

	device := map[string]any{"name": "nrf-01", "consoles": []any{},
		"probe": map[string]any{"device": "nRF54L10_M33", "tools_dir": tools}}
	if _, body := b.call("POST", "/api/v1/admin/targets", "", device); !strings.Contains(string(body), `"consoles":[]`) {
		t.Fatalf("a device without consoles must list them as [] for the web UI: %s", body)
	}
	if _, body := b.call("GET", "/api/v1/admin/targets/nrf-01", "", nil); !strings.Contains(string(body), `"consoles":[]`) {
		t.Fatalf("GET: consoles must be [], not null: %s", body)
	}
	saved := b.savedTargets()[0]
	if saved.Probe == nil || saved.Probe.Driver != "jlink" || saved.Probe.Interface != "SWD" {
		t.Fatalf("saved probe: %+v", saved.Probe)
	}
	tg, _ := b.app.Registry.Get("nrf-01")
	if st := tg.Status(); st.Connected || st.Probe.State != "disconnected" {
		t.Fatalf("a new J-Link device connected on its own: %+v", st)
	}
	b.json("POST", "/api/v1/targets/nrf-01/connect", "", nil, 200)
	b.json("POST", "/api/v1/targets/nrf-01/control/release", "", nil, 200)
	st := waitProbe(t, tg, "ready")
	if st.Run != "running" || st.Device != "nRF54L10_M33" {
		t.Fatalf("probe status: %+v", st)
	}
	if cs := tg.Status().Consoles; len(cs) != 1 || cs[0].Name != "rtt" || cs[0].Driver != "rtt" {
		t.Fatalf("RTT console missing: %+v", cs)
	}

	cs := (&bench{t: t, srv: b.srv, app: b.app}).mcp(agent)

	// Reading needs no control; the RTT console carries the firmware's log.
	out, isErr := call(t, cs, "console_read", map[string]any{"target": "nrf-01", "console": "rtt", "wait_ms": 3000})
	if isErr || !strings.Contains(out, "app: tick") {
		t.Fatalf("RTT read: %s", out)
	}
	if out, isErr := call(t, cs, "probe_halt", map[string]any{"target": "nrf-01"}); !isErr || !strings.Contains(out, "acquire") && !strings.Contains(out, "not_holder") {
		t.Fatalf("halt without control: %v %s", isErr, out)
	}

	call(t, cs, "acquire_control", map[string]any{"target": "nrf-01"})
	fw := base64.StdEncoding.EncodeToString([]byte("FIRMWARE-V1"))
	out, isErr = call(t, cs, "probe_flash", map[string]any{"target": "nrf-01", "content_base64": fw, "file_name": "app.bin", "address": "0x2000"})
	if isErr || !strings.Contains(out, "flashed app.bin") {
		t.Fatalf("flash: %s", out)
	}
	out, isErr = call(t, cs, "probe_read_memory", map[string]any{"target": "nrf-01", "address": "0x2000", "length": 11})
	if isErr || !strings.Contains(out, "|FIRMWARE-V1|") {
		t.Fatalf("memory after flash: %s", out)
	}
	if out, isErr := call(t, cs, "probe_registers", map[string]any{"target": "nrf-01"}); !isErr || !strings.Contains(out, "target_running") {
		t.Fatalf("registers while running: %s", out)
	}
	call(t, cs, "probe_halt", map[string]any{"target": "nrf-01"})
	out, _ = call(t, cs, "probe_write_register", map[string]any{"target": "nrf-01", "name": "r3", "value": "0xcafe"})
	if out != "r3 = 0xcafe" {
		t.Fatalf("write register: %s", out)
	}
	out, isErr = call(t, cs, "probe_registers", map[string]any{"target": "nrf-01"})
	if isErr || !strings.Contains(out, "r3       0x0000cafe") || !strings.Contains(out, "pc       0x00001000") {
		t.Fatalf("registers: %s", out)
	}
	call(t, cs, "probe_write_memory", map[string]any{"target": "nrf-01", "address": "0x20000100", "data": "efbeadde"})
	out, _ = call(t, cs, "probe_read_memory", map[string]any{"target": "nrf-01", "address": "0x20000100", "length": 4})
	if !strings.Contains(out, "ef be ad de") {
		t.Fatalf("RAM write: %s", out)
	}
	// Bad data is a request error with a code, as every other error is.
	if out, isErr := call(t, cs, "probe_write_memory", map[string]any{"target": "nrf-01", "address": "0x20000100", "data": "xyz"}); !isErr || !strings.HasPrefix(out, "[bad_request] ") {
		t.Fatalf("bad data: %v %s", isErr, out)
	}
	out, _ = call(t, cs, "probe_go", map[string]any{"target": "nrf-01"})
	if !strings.Contains(out, `"run": "running"`) {
		t.Fatalf("go: %s", out)
	}

	// For diagnosis: the GDB Server's own output, and raw monitor commands.
	out, isErr = call(t, cs, "probe_log", map[string]any{"target": "nrf-01"})
	if isErr || !strings.Contains(out, "-LocalhostOnly 1") || !strings.Contains(out, "J-Link GDB Server V8.00") {
		t.Fatalf("probe_log: %s", out)
	}
	out, isErr = call(t, cs, "probe_monitor", map[string]any{"target": "nrf-01", "command": "halt"})
	if isErr || !strings.Contains(out, "Target halted") {
		t.Fatalf("probe_monitor halt: %s", out)
	}
	if st := tg.Status().Probe; st.Run != "halted" {
		t.Fatalf("monitor halt not reflected: %+v", st)
	}
	call(t, cs, "probe_monitor", map[string]any{"target": "nrf-01", "command": "go"})
	if log := b.json("GET", "/api/v1/targets/nrf-01/probe/log", viewer, nil, 200); !strings.Contains(log["log"].(string), "-LocalhostOnly 1") {
		t.Fatalf("REST log: %v", log)
	}
	b.json("POST", "/api/v1/targets/nrf-01/probe/monitor", viewer, map[string]any{"command": "go"}, 403)

	// Large images go over HTTP first, then flash by id.
	upload := func(secret, name string, body []byte) (int, map[string]any) {
		req, _ := http.NewRequest("POST", b.srv.URL+"/api/v1/targets/nrf-01/probe/files?name="+name, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		m := map[string]any{}
		_ = json.Unmarshal(data, &m)
		return resp.StatusCode, m
	}
	if status, _ := upload(viewer, "app.bin", []byte("x")); status != http.StatusForbidden {
		t.Fatalf("viewer upload: %d", status)
	}
	status, f := upload(agent, "app2.bin", []byte("FIRMWARE-V2"))
	if status != http.StatusCreated {
		t.Fatalf("upload: %d %v", status, f)
	}
	flash := b.json("POST", "/api/v1/targets/nrf-01/probe/flash", agent, map[string]any{"file_id": f["id"], "address": "0x2000"}, 200)
	if flash["ok"] != true {
		t.Fatalf("REST flash: %v", flash)
	}
	mem := b.json("GET", "/api/v1/targets/nrf-01/probe/memory?address=0x2000&length=11", viewer, nil, 200)
	if mem["hex"] != "4649524d574152452d5632" {
		t.Fatalf("memory after REST flash: %v", mem)
	}
	b.json("POST", "/api/v1/targets/nrf-01/probe/erase", viewer, nil, 403)

	// The timeline records what the agent did to the chip.
	_, ev := b.call("GET", "/api/v1/targets/nrf-01/events", viewer, nil)
	for _, want := range []string{"flashed app.bin", "flashed app2.bin", "halted the CPU", "set r3 = 0xcafe"} {
		if !strings.Contains(string(ev), want) {
			t.Errorf("timeline lacks %q: %s", want, ev)
		}
	}

	// A human taking control back stops the agent's probe access too.
	b.json("POST", "/api/v1/targets/nrf-01/control/acquire", "", nil, 200)
	if out, isErr := call(t, cs, "probe_reset", map[string]any{"target": "nrf-01"}); !isErr || !strings.Contains(out, "held") {
		t.Fatalf("reset while a human holds control: %s", out)
	}

	// Editing the device restarts the probe with the new settings.
	b.json("PUT", "/api/v1/admin/targets/nrf-01", "", map[string]any{"name": "nrf-01", "consoles": []any{},
		"probe": map[string]any{"device": "nRF54L10_M33", "tools_dir": tools, "speed": 2000, "rtt": false}}, 200)
	tg, _ = b.app.Registry.Get("nrf-01")
	waitProbe(t, tg, "ready")
	if cs := tg.Status().Consoles; len(cs) != 0 {
		t.Fatalf("RTT console still there after turning RTT off: %+v", cs)
	}
	log, _ := os.ReadFile(fakejlink.LogPath())
	if !strings.Contains(string(log), "speed=2000") {
		t.Fatalf("new speed not used: %s", log)
	}

	// Nordic chips are flashed with nrfutil once it is set (or on PATH).
	b.json("POST", "/api/v1/targets/nrf-01/control/release", "", nil, 200)
	b.json("PUT", "/api/v1/admin/targets/nrf-01", "", map[string]any{"name": "nrf-01", "consoles": []any{},
		"probe": map[string]any{"device": "nRF54L10_M33", "tools_dir": tools, "nrfutil": tools}}, 200)
	tg, _ = b.app.Registry.Get("nrf-01")
	if st := waitProbe(t, tg, "ready"); !strings.HasPrefix(st.Flasher, "nrfutil (") {
		t.Fatalf("flasher: %+v", st)
	}
	call(t, cs, "acquire_control", map[string]any{"target": "nrf-01"})
	fw3 := base64.StdEncoding.EncodeToString([]byte("FIRMWARE-V3"))
	out, isErr = call(t, cs, "probe_flash", map[string]any{"target": "nrf-01", "content_base64": fw3, "file_name": "app3.bin", "address": "0x2000"})
	if isErr || !strings.Contains(out, "flashed app3.bin") || !strings.Contains(out, "Programmed") {
		t.Fatalf("flash with nrfutil: %s", out)
	}
	if log, _ := os.ReadFile(fakejlink.LogPath()); !strings.Contains(string(log), "nrfutil program") {
		t.Fatalf("nrfutil not used: %s", log)
	}
	if out, _ := call(t, cs, "probe_read_memory", map[string]any{"target": "nrf-01", "address": "0x2000", "length": 11}); !strings.Contains(out, "|FIRMWARE-V3|") {
		t.Fatalf("memory after nrfutil flash: %s", out)
	}

	// Disconnecting stops the GDB Server, so other programs can use the
	// probe; connecting starts it again.
	starts := func() int {
		log, _ := os.ReadFile(fakejlink.LogPath())
		return strings.Count(string(log), "gdbserver start")
	}
	before := starts()
	if out, isErr := call(t, cs, "disconnect", map[string]any{"target": "nrf-01"}); isErr || !strings.Contains(out, `"connected": false`) {
		t.Fatalf("disconnect: %s", out)
	}
	waitProbe(t, tg, "disconnected")
	if out, isErr := call(t, cs, "probe_read_memory", map[string]any{"target": "nrf-01", "address": "0x2000", "length": 4}); !isErr || !strings.Contains(out, "[disconnected]") {
		t.Fatalf("read while disconnected: %v %s", isErr, out)
	}
	time.Sleep(300 * time.Millisecond)
	if starts() != before {
		t.Fatal("the GDB Server was started again while disconnected")
	}
	if out, isErr := call(t, cs, "connect", map[string]any{"target": "nrf-01"}); isErr {
		t.Fatalf("connect: %s", out)
	}
	waitProbe(t, tg, "ready")
	if starts() != before+1 {
		t.Fatalf("GDB Server starts: %d, want %d", starts(), before+1)
	}
	if out, _ := call(t, cs, "probe_read_memory", map[string]any{"target": "nrf-01", "address": "0x2000", "length": 11}); !strings.Contains(out, "|FIRMWARE-V3|") {
		t.Fatalf("memory after reconnecting: %s", out)
	}
}

func TestProbeConfigValidation(t *testing.T) {
	b := newEmptyBench(t)
	for _, bad := range []map[string]any{
		{"name": "x", "probe": map[string]any{"device": ""}},
		{"name": "x", "probe": map[string]any{"device": "nRF54L10_M33", "interface": "SPI"}},
		{"name": "x", "probe": map[string]any{"device": "nRF54L10_M33", "rtt_address": "here"}},
		{"name": "x", "probe": map[string]any{"device": "nRF54L10_M33", "flasher": "openocd"}},
		{"name": "x", "probe": map[string]any{"device": "nRF54L10_M33"},
			"consoles": []any{map[string]any{"name": "rtt", "driver": "serial", "port": "COM1"}}},
	} {
		if status, body := b.call("POST", "/api/v1/admin/targets", "", bad); status != 400 {
			t.Errorf("%v accepted: %d %s", bad, status, body)
		}
	}
}

// A board with another probe than a J-Link (ST-Link, CMSIS-DAP, an ESP32's
// built-in JTAG) goes through OpenOCD, with the same tools for the agent.
func TestOpenOCDBoardFromTheWebUIToTheAgent(t *testing.T) {
	tools := fakeJLink(t)
	b := newEmptyBench(t)
	settings := b.json("GET", "/api/v1/admin/settings", "", nil, 200)
	agent, viewer := settings["agent_token"].(string), settings["viewer_token"].(string)
	b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"mcp_tools_on": []string{"flash"}}, 200)
	probe := map[string]any{"driver": "openocd", "adapter": "interface/stlink.cfg", "target": "target/stm32f4x.cfg", "openocd": tools, "reset_on_connect": true}
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "stm-01", "consoles": []any{}, "probe": probe}, 201)
	saved := b.savedTargets()[0].Probe
	if saved.Driver != "openocd" || saved.Target != "target/stm32f4x.cfg" || saved.Device != "" || saved.Interface != "" || !saved.ResetOnConnect {
		t.Fatalf("saved probe: %+v", saved)
	}
	b.json("POST", "/api/v1/targets/stm-01/connect", "", nil, 200)
	b.json("POST", "/api/v1/targets/stm-01/control/release", "", nil, 200)
	tg, _ := b.app.Registry.Get("stm-01")
	st := waitProbe(t, tg, "ready")
	if st.Driver != "openocd" || st.Device != "stm32f4x" || st.Run != "running" || !strings.Contains(st.Software, "Open On-Chip Debugger") {
		t.Fatalf("probe status: %+v", st)
	}
	if log, _ := os.ReadFile(fakejlink.LogPath()); !strings.Contains(string(log), "openocd reset run") {
		t.Fatalf("the chip was not reset after connecting:\n%s", log)
	}
	if cs := tg.Status().Consoles; len(cs) != 1 || cs[0].Name != "rtt" || cs[0].Port != "RTT (stm32f4x)" {
		t.Fatalf("RTT console: %+v", cs)
	}
	cs := (&bench{t: t, srv: b.srv, app: b.app}).mcp(agent)
	if out, isErr := call(t, cs, "console_read", map[string]any{"target": "stm-01", "console": "rtt", "wait_ms": 3000}); isErr || !strings.Contains(out, "app: tick") {
		t.Fatalf("RTT read: %s", out)
	}
	image := bytes.Repeat([]byte{0xDE, 0xAD, 0xBE, 0xEF}, 32)
	flash := map[string]any{"target": "stm-01", "file_name": "app.bin", "address": "0x8000", "content_base64": base64.StdEncoding.EncodeToString(image)}
	if out, isErr := call(t, cs, "probe_flash", flash); !isErr || !strings.Contains(out, "not_holder") {
		t.Fatalf("flash without control: %s", out)
	}
	b.json("POST", "/api/v1/targets/stm-01/probe/erase", viewer, nil, 403)
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": "stm-01"}); isErr {
		t.Fatal(out)
	}
	// A .bin has no address of its own. Without one it would be written
	// at 0x0, which on an ESP32 is the bootloader.
	noAddr := map[string]any{"target": "stm-01", "file_name": "app.bin", "content_base64": flash["content_base64"]}
	if out, isErr := call(t, cs, "probe_flash", noAddr); !isErr || !strings.Contains(out, "address") {
		t.Fatalf("a .bin without its address: %s", out)
	}
	// Registers belong to a halted CPU; a running one is refused, not
	// written behind the firmware's back.
	for _, tool := range []string{"probe_registers", "probe_write_register"} {
		args := map[string]any{"target": "stm-01", "name": "r0", "value": "0x1"}
		if tool == "probe_registers" {
			args = map[string]any{"target": "stm-01"}
		}
		if out, isErr := call(t, cs, tool, args); !isErr || !strings.Contains(out, "target_running") {
			t.Fatalf("%s on a running CPU: %s", tool, out)
		}
	}
	if out, isErr := call(t, cs, "probe_flash", flash); isErr || !strings.Contains(out, "Verified OK") {
		t.Fatalf("flash: %s", out)
	}
	if out, isErr := call(t, cs, "probe_read_memory", map[string]any{"target": "stm-01", "address": "0x8000", "length": 8}); isErr || !strings.Contains(out, "de ad be ef de ad be ef") {
		t.Fatalf("flashed memory: %s", out)
	}
	// Memory writes do not reach flash: OpenOCD would say OK and the chip
	// would ignore it. The refusal says so instead of "wrote 4 bytes".
	if out, isErr := call(t, cs, "probe_write_memory", map[string]any{"target": "stm-01", "address": "0x8000", "data": "00000000"}); !isErr || !strings.Contains(out, "this is flash") {
		t.Fatalf("a memory write to flash: %v %s", isErr, out)
	}
	if out, isErr := call(t, cs, "probe_reset", map[string]any{"target": "stm-01", "halt": true}); isErr {
		t.Fatal(out)
	}
	if out, isErr := call(t, cs, "probe_registers", map[string]any{"target": "stm-01"}); isErr || !strings.Contains(out, "pc") {
		t.Fatalf("registers: %s", out)
	}
	if out, isErr := call(t, cs, "probe_go", map[string]any{"target": "stm-01"}); isErr {
		t.Fatal(out)
	}
	if out, isErr := call(t, cs, "probe_monitor", map[string]any{"target": "stm-01", "command": "frobnicate"}); !isErr || !strings.Contains(out, "invalid command name") {
		t.Fatalf("a command OpenOCD refuses: %s", out)
	}
	if out, isErr := call(t, cs, "probe_log", map[string]any{"target": "stm-01"}); isErr || !strings.Contains(out, "Listening on port") {
		t.Fatalf("probe_log: %s", out)
	}
	// A person's own GDB attaches here too.
	if st := tg.Status().Probe; st.GDBPort == 0 {
		t.Fatalf("no GDB port: %+v", st)
	}

	// What the settings must and must not accept.
	bad := []map[string]any{
		{"driver": "openocd", "adapter": "interface/stlink.cfg"},
		{"driver": "openocd", "target": "target/x.cfg", "commands": []string{"init\nshutdown"}},
		{"driver": "probe-rs", "target": "x"},
	}
	for _, p := range bad {
		if code, body := b.call("POST", "/api/v1/admin/targets", "", map[string]any{"name": "bad", "consoles": []any{}, "probe": p}); code != 400 {
			t.Errorf("probe %v was accepted: %d %s", p, code, body)
		}
	}
	// An ESP32 has no RTT unless asked for.
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "esp-01", "consoles": []any{},
		"probe": map[string]any{"driver": "openocd", "target": "board/esp32c3-builtin.cfg", "openocd": tools}}, 201)
	esp, _ := b.app.Registry.Get("esp-01")
	if st := esp.Status(); len(st.Consoles) != 0 || st.Probe.Device != "esp32c3-builtin" {
		t.Fatalf("ESP32 device: %+v %+v", st.Consoles, st.Probe)
	}
}

// Programming and erasing a chip is not undone by a reset, so an agent
// gets those tools only after the bench's owner turned them on. Hiding
// the MCP tools is not enough: the REST API must refuse the agent too.
func TestAgentsFlashOnlyWhenTheOwnerAllows(t *testing.T) {
	tools := fakeJLink(t)
	b := newEmptyBench(t)
	const settingsPath = "/api/v1/admin/settings"
	settings := b.json("GET", settingsPath, "", nil, 200)
	agent, share := settings["agent_token"].(string), settings["share_token"].(string)
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "nrf-01", "consoles": []any{},
		"probe": map[string]any{"device": "nRF54L10_M33", "tools_dir": tools}}, 201)
	b.json("POST", "/api/v1/targets/nrf-01/connect", "", nil, 200)
	b.json("POST", "/api/v1/targets/nrf-01/control/release", "", nil, 200)
	tg, _ := b.app.Registry.Get("nrf-01")
	waitProbe(t, tg, "ready")
	mb := &bench{t: t, srv: b.srv, app: b.app}
	group := func() map[string]any {
		for _, g := range b.json("GET", settingsPath, "", nil, 200)["mcp_tools"].([]any) {
			if m := g.(map[string]any); m["name"] == "flash" {
				return m
			}
		}
		t.Fatal("no flash group in the settings")
		return nil
	}
	upload := func(secret string) string {
		req, _ := http.NewRequest("POST", b.srv.URL+"/api/v1/targets/nrf-01/probe/files?name=app.bin", strings.NewReader("FIRMWARE"))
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

	// As installed: off.
	if g := group(); g["on"] != false || g["default_off"] != true || g["available"] != true {
		t.Fatalf("flash group as installed: %v", g)
	}
	names, instructions := mb.toolNamesAs(agent)
	if has(names, "probe_flash") || has(names, "probe_erase") {
		t.Fatalf("flash tools are offered before the owner turned them on: %v", names)
	}
	if !has(names, "probe_halt") || !has(names, "probe_read_memory") {
		t.Fatalf("the other probe tools are gone: %v", names)
	}
	if !strings.Contains(instructions, "turned off for agents") || strings.Contains(instructions, "call probe_flash") {
		t.Errorf("the instructions do not say that flashing is off")
	}
	cs := mb.mcp(agent)
	if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "probe_erase", Arguments: map[string]any{"target": "nrf-01"}}); err == nil {
		t.Error("probe_erase could be called while it is off")
	}
	call(t, cs, "acquire_control", map[string]any{"target": "nrf-01"})
	id := upload(agent)
	if got := b.json("POST", "/api/v1/targets/nrf-01/probe/flash", agent, map[string]any{"file_id": id, "address": "0x2000"}, 403); got["code"] != "tool_off" {
		t.Fatalf("agent flash over REST: %v", got)
	}
	if got := b.json("POST", "/api/v1/targets/nrf-01/probe/erase", agent, nil, 403); got["code"] != "tool_off" {
		t.Fatalf("agent erase over REST: %v", got)
	}
	mem := b.json("GET", "/api/v1/targets/nrf-01/probe/memory?address=0x2000&length=8", agent, nil, 200)
	if mem["hex"] == "4649524d57415245" {
		t.Fatal("the refused flash reached the chip")
	}
	// The rest of the probe still works for the agent.
	if out, isErr := call(t, cs, "probe_halt", map[string]any{"target": "nrf-01"}); isErr {
		t.Fatalf("halt: %s", out)
	}
	call(t, cs, "probe_go", map[string]any{"target": "nrf-01"})
	call(t, cs, "release_control", map[string]any{"target": "nrf-01"})

	// People are not held back.
	b.json("POST", "/api/v1/targets/nrf-01/control/acquire", share, nil, 200)
	if got := b.json("POST", "/api/v1/targets/nrf-01/probe/flash", share, map[string]any{"file_id": upload(share), "address": "0x2000"}, 200); got["ok"] != true {
		t.Fatalf("a person's flash: %v", got)
	}
	b.json("POST", "/api/v1/targets/nrf-01/control/release", share, nil, 200)

	// Only the owner turns it on, and only groups that are off by default.
	on := map[string]any{"mcp_tools_on": []string{"flash"}}
	b.json("PATCH", settingsPath, agent, on, 403)
	b.json("PATCH", settingsPath, share, on, 403)
	b.json("PATCH", settingsPath, "", map[string]any{"mcp_tools_on": []string{"power"}}, 400)
	b.json("PATCH", settingsPath, "", on, 200)
	if g := group(); g["on"] != true {
		t.Fatalf("flash group after turning it on: %v", g)
	}
	if saved, err := config.Load(b.path); err != nil || strings.Join(saved.MCPToolsOn, ",") != "flash" {
		t.Fatalf("saved %v, %v", saved.MCPToolsOn, err)
	}
	names, instructions = mb.toolNamesAs(agent)
	if !has(names, "probe_flash") || !has(names, "probe_erase") || !strings.Contains(instructions, "call probe_flash") {
		t.Fatalf("flash tools after turning them on: %v", names)
	}
	call(t, cs, "acquire_control", map[string]any{"target": "nrf-01"})
	if got := b.json("POST", "/api/v1/targets/nrf-01/probe/flash", agent, map[string]any{"file_id": id, "address": "0x2000"}, 200); got["ok"] != true {
		t.Fatalf("agent flash once allowed: %v", got)
	}
	// Listing it among the groups to turn off does not turn it on.
	b.json("PATCH", settingsPath, "", map[string]any{"mcp_tools_on": []string{}, "mcp_tools_off": []string{"flash"}}, 200)
	if names, _ := mb.toolNamesAs(agent); has(names, "probe_flash") {
		t.Fatalf("flash tools after turning them off again: %v", names)
	}
	b.json("POST", "/api/v1/targets/nrf-01/probe/erase", agent, nil, 403)
}
