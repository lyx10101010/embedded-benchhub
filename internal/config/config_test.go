package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoadOrCreateMakesAUsableDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "benchhub.yaml")
	c, created, err := LoadOrCreate(path)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	if c.Listen != DefaultListen || len(c.Targets) != 0 {
		t.Fatalf("unexpected default %+v", c)
	}
	if len(c.Agents) != 0 || c.HasOwnerPassword() || len(c.Owner.Token) < MinTokenLength {
		t.Fatalf("a first start made agents, a password or no owner token: %+v %+v", c.Agents, c.Owner)
	}
	// Windows has no such modes: there the folder's permissions decide.
	if st, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("config file mode: %v %v", st.Mode(), err)
	}
	again, created, err := LoadOrCreate(path)
	if err != nil || created {
		t.Fatalf("reload changed the file: created=%v err=%v", created, err)
	}
	if d, _ := again.IdleReleaseDuration(); d != DefaultIdleRelease {
		t.Fatalf("idle release default = %v", d)
	}
	if again.ResolvedLogDir() != filepath.Join(dir, "sub", "logs") {
		t.Fatalf("log dir = %q", again.ResolvedLogDir())
	}
}

func TestSaveRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	c := Default()
	c.Path = path
	c.IdleRelease = "0"
	c.Targets = []Target{{Name: "router-01", Consoles: []Console{{Port: "COM8", Baud: 57600}}}}
	if err := NormalizeTarget(&c.Targets[0]); err != nil {
		t.Fatal(err)
	}
	c.Agents = []Agent{{ID: NewAgentID(), Name: "bot", Token: NewToken()}}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	con := got.Targets[0].Consoles[0]
	if con.Port != "COM8" || con.Baud != 57600 || con.Driver != "serial" || con.Newline != `\r` {
		t.Fatalf("console %+v", con)
	}
	if d, _ := got.IdleReleaseDuration(); d != 0 {
		t.Fatalf("idle release = %v", d)
	}
	if len(got.Agents) != 1 || got.Agents[0] != c.Agents[0] || got.Owner.Token != c.Owner.Token {
		t.Fatalf("owner or agents not saved: %+v %+v", got.Owner, got.Agents)
	}
	raw, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(raw), "# benchhub configuration") {
		t.Fatal("header comment missing")
	}
	// Clone is deep.
	cl := got.Clone()
	cl.Targets[0].Consoles[0].Port = "COM9"
	if got.Targets[0].Consoles[0].Port != "COM8" {
		t.Fatal("Clone shares console slices")
	}
}

func TestNormalizeTarget(t *testing.T) {
	bad := []Target{
		{Name: "", Consoles: []Console{{Port: "x"}}},
		{Name: "has space", Consoles: []Console{{Port: "x"}}},
		{Name: "ok"},
		{Name: "ok", Consoles: []Console{{Port: ""}}},
		{Name: "ok", Consoles: []Console{{Port: "x", Driver: "jlink"}}},
		{Name: "ok", Consoles: []Console{{Port: "x", Prompt: "("}}},
		{Name: "ok", Consoles: []Console{{Port: "x", Baud: -1}}},
		{Name: "ok", Consoles: []Console{{Driver: DriverSSH, Address: "10.0.0.1"}}},
	}
	for i, tc := range bad {
		if err := NormalizeTarget(&tc); err == nil {
			t.Errorf("case %d: expected an error for %+v", i, tc)
		}
	}
	good := Target{Name: " router-01 ", Consoles: []Console{{Port: " COM8 "}}}
	if err := NormalizeTarget(&good); err != nil || good.Name != "router-01" || good.Consoles[0].Port != "COM8" || good.Consoles[0].Name != "console0" {
		t.Fatalf("normalized %+v, %v", good, err)
	}
	// Some boards let root in without a password; the web UI warns instead.
	open := Target{Name: "board", Consoles: []Console{{Driver: DriverSSH, Address: "10.0.0.1", User: "root"}}}
	if err := NormalizeTarget(&open); err != nil {
		t.Fatalf("SSH without a password: %v", err)
	}
}

// Notes are kept with plain line ends and without blank edges, and are
// limited: an agent reads them each time it takes control.
func TestNormalizeNotes(t *testing.T) {
	board := func(notes string) Target {
		return Target{Name: "board", Notes: notes, Consoles: []Console{{Port: "COM8"}}}
	}
	tc := board("\r\n  Never burn eFuses.\r\n\r\n- one\rtwo\n \n")
	if err := NormalizeTarget(&tc); err != nil || tc.Notes != "Never burn eFuses.\n\n- one\ntwo" {
		t.Fatalf("notes %q, %v", tc.Notes, err)
	}
	// Characters count, not bytes.
	tc = board(strings.Repeat("板", MaxNotes))
	if err := NormalizeTarget(&tc); err != nil {
		t.Fatalf("notes of the full length: %v", err)
	}
	tc = board(strings.Repeat("板", MaxNotes+1))
	if err := NormalizeTarget(&tc); err == nil || !strings.Contains(err.Error(), "the notes have 2001 characters; the most is 2000") {
		t.Fatalf("notes that are too long: %v", err)
	}

	// They come back from the file as they were.
	c := Default()
	c.Path = filepath.Join(t.TempDir(), "benchhub.yaml")
	want := "# Boot\n- prompt: `=> `\n\n\t绝不能烧 eFuse"
	c.Targets = []Target{board(want)}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	back, err := Load(c.Path)
	if err != nil || back.Targets[0].Notes != want {
		t.Fatalf("loaded %+v, %v", back, err)
	}
}

func TestValidation(t *testing.T) {
	cases := map[string]string{
		"bad agent name":      "agents: [{id: 0123456789abcdef0123456789abcdef, name: A, token: 0123456789abcdef}]",
		"bad agent id":        "agents: [{id: 12, name: a, token: 0123456789abcdef}]",
		"short token":         "agents: [{id: 0123456789abcdef0123456789abcdef, name: a, token: short}]",
		"short owner token":   "owner: {token: short}",
		"dup agent name":      "agents: [{id: 0123456789abcdef0123456789abcdef, name: a, token: 0123456789abcdef}, {id: 0123456789abcdef0123456789abcde0, name: a, token: 0123456789abcdeg}]",
		"dup agent id":        "agents: [{id: 0123456789abcdef0123456789abcdef, name: a, token: 0123456789abcdef}, {id: 0123456789abcdef0123456789abcdef, name: b, token: 0123456789abcdeg}]",
		"not bcrypt":          "owner: {password_hash: secret}",
		"bad prompt":          "targets: [{name: a, consoles: [{port: x, prompt: '('}]}]",
		"unknown driver":      "targets: [{name: a, consoles: [{port: x, driver: jlink}]}]",
		"unknown field":       "targets: [{name: a, consoles: [{port: x, speed: 9}]}]",
		"dup token":           "owner: {token: 0123456789abcdef}\nagents: [{id: 0123456789abcdef0123456789abcdef, name: a, token: 0123456789abcdef}]",
		"bad idle":            "idle_release: soon",
		"bad listen":          "listen: 7300",
		"bad ssh port":        "ssh_listen: 0.0.0.0:99999",
		"same ports":          "listen: 0.0.0.0:7300\nssh_listen: 127.0.0.1:7300",
		"bad ssh key":         "owner: {ssh_keys: [ssh-ed25519 notbase64 me]}",
		"agents manage":       "targets: [{name: a, agents: manage, consoles: [{port: x}]}]",
		"bad share level":     "targets: [{name: a, share: {others: owner}, consoles: [{port: x}]}]",
		"bad share hub":       "targets: [{name: a, share: {hubs: [{hub: lab-b, level: view}]}, consoles: [{port: x}]}]",
		"console named board": "targets: [{name: a, consoles: [{name: board, port: x}]}]",
	}
	// messages are the errors whose wording matters.
	messages := map[string]string{
		"console named board": `the console name "board" is reserved`,
	}
	for name, body := range cases {
		path := filepath.Join(t.TempDir(), "c.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if err == nil {
			t.Errorf("%s: expected an error", name)
		} else if want := messages[name]; want != "" && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	path := filepath.Join(t.TempDir(), "empty.yaml")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(path); err != nil || len(c.Agents) != 0 {
		t.Fatalf("empty file: %v", err)
	}
	c := &Config{IdleRelease: "90s"}
	if d, err := c.IdleReleaseDuration(); err != nil || d != 90*time.Second {
		t.Fatalf("90s → %v %v", d, err)
	}
}

func TestSSHIsOffUntilTurnedOn(t *testing.T) {
	for in, want := range map[string]string{"": "", "off": "", "0": "", "0.0.0.0:2222": "0.0.0.0:2222"} {
		c := &Config{SSHListen: in}
		if got := c.SSHAddress(); got != want {
			t.Errorf("ssh_listen %q: address %q, want %q", in, got, want)
		}
	}
	if p := (&Config{}).SSHPort(); p != DefaultSSHPort {
		t.Fatalf("port of an SSH server that is off = %d", p)
	}
	if p := (&Config{SSHListen: ":2222"}).SSHPort(); p != 2222 {
		t.Fatalf("port = %d", p)
	}
	if Default().SSHAddress() != "" {
		t.Fatal("a new configuration turns SSH on")
	}
}

func TestWriteStarter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	if err := WriteStarter(path, "/dev/ttyUSB0"); err != nil {
		t.Fatal(err)
	}
	if err := WriteStarter(path, ""); err == nil {
		t.Fatal("WriteStarter overwrote an existing file")
	}
	c, err := Load(path)
	if err != nil || len(c.Targets) != 1 || c.Targets[0].Consoles[0].Port != "/dev/ttyUSB0" {
		t.Fatalf("%+v %v", c, err)
	}
}

// TestExamplesParse keeps the example configurations valid. Placeholder
// secrets are long enough to pass validation on purpose.
func TestExamplesParse(t *testing.T) {
	paths, err := filepath.Glob("../../examples/targets/*.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no examples found: %v", err)
	}
	for _, p := range paths {
		if _, err := Load(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestFlashToolOfAConsole(t *testing.T) {
	bad := []Console{
		{Driver: DriverSSH, Address: "10.0.0.1", User: "root", Flash: &Flash{Tool: "esptool"}},
		{Port: "x", Flash: &Flash{Tool: "avrdude"}},
		{Port: "x", Flash: &Flash{Tool: "esptool", Chip: "esp32 c3"}},
		{Port: "x", Flash: &Flash{Tool: "esptool", Baud: -1}},
	}
	for i, c := range bad {
		tc := Target{Name: "ok", Consoles: []Console{c}}
		if err := NormalizeTarget(&tc); err == nil {
			t.Errorf("case %d: expected an error for %+v", i, c.Flash)
		}
	}
	good := Target{Name: "ok", Consoles: []Console{
		{Name: "a", Port: "x", Flash: &Flash{Tool: " ESPTOOL ", Chip: "Auto"}},
		{Name: "b", Port: "y", Flash: &Flash{Tool: "none", Chip: "esp32"}},
	}}
	if err := NormalizeTarget(&good); err != nil {
		t.Fatal(err)
	}
	if f := good.Consoles[0].Flash; f == nil || f.Tool != FlashEsptool || f.Chip != "" {
		t.Fatalf("normalized %+v", f)
	}
	if good.Consoles[1].Flash != nil {
		t.Fatal("a console without a tool kept its flash settings")
	}
}

// A device's Bluetooth setting from v0.1.0 still loads; it is dropped,
// saved without, and the owner is told.
func TestOldBluetoothSettingIsDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	body := `listen: 127.0.0.1:7300
targets:
  - name: board
    consoles: [{port: /dev/ttyUSB0}]
    ble: {name: SimSensor, address: "C0:11:22:33:44:55"}
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Targets[0].OldBLE != nil || len(c.Notes) != 1 || !strings.Contains(c.Notes[0], `device "board"`) {
		t.Fatalf("old setting %+v, notes %q", c.Targets[0].OldBLE, c.Notes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "ble") {
		t.Fatalf("saved with the old setting:\n%s", data)
	}
	again, err := Load(path)
	if err != nil || len(again.Notes) != 0 {
		t.Fatalf("loading again: %q %v", again.Notes, err)
	}
}

// TestDailyUpdateCheck checks that the daily check for a new release is on
// unless the file turns it off.
func TestDailyUpdateCheck(t *testing.T) {
	for v, want := range map[string]bool{"": true, "daily": true, "off": false, " Off ": false, "never": false, "false": false} {
		c := Config{UpdateCheck: v}
		if got := c.DailyUpdateCheck(); got != want {
			t.Errorf("update_check %q: DailyUpdateCheck() = %v, want %v", v, got, want)
		}
	}
}

// Resetting after connecting is OpenOCD's setting; a J-Link probe drops it.
func TestResetOnConnectIsOpenOCDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	body := `listen: 127.0.0.1:7300
targets:
  - name: pico
    consoles: [{port: /dev/ttyUSB0}]
    probe: {driver: openocd, adapter: interface/cmsis-dap.cfg, target: target/rp2350.cfg, reset_on_connect: true}
  - name: nrf
    consoles: [{port: /dev/ttyUSB1}]
    probe: {driver: jlink, device: nRF52840_xxAA, reset_on_connect: true}
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Targets[0].Probe.ResetOnConnect || c.Targets[1].Probe.ResetOnConnect {
		t.Fatalf("reset_on_connect: openocd %v, jlink %v", c.Targets[0].Probe.ResetOnConnect, c.Targets[1].Probe.ResetOnConnect)
	}
}

func TestAnESP32HasNoRTT(t *testing.T) {
	on, off := true, false
	for _, c := range []struct {
		probe Probe
		want  bool
	}{
		{Probe{Driver: ProbeOpenOCD, Target: "board/esp32s3-builtin.cfg"}, false},
		// The web form saves the checkbox, which is ticked by default.
		{Probe{Driver: ProbeOpenOCD, Target: "board/esp32s3-builtin.cfg", RTT: &on}, false},
		{Probe{Driver: ProbeOpenOCD, Target: "target/rp2350.cfg"}, true},
		{Probe{Driver: ProbeOpenOCD, Target: "target/rp2350.cfg", RTT: &off}, false},
		{Probe{Driver: ProbeJLink, Device: "ESP32-C3", RTT: &on}, true},
	} {
		if got := c.probe.RTTEnabled(); got != c.want {
			t.Errorf("%s %s%s, rtt %v: RTTEnabled %v, want %v", c.probe.Driver, c.probe.Target, c.probe.Device, c.probe.RTT != nil, got, c.want)
		}
	}
}

// TestAutoConnectIsSavedOnlyWhenOn checks that auto_connect survives a save
// and that a device without it is saved without the field.
func TestAutoConnectIsSavedOnlyWhenOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	body := `listen: 127.0.0.1:7300
targets:
  - name: a
    auto_connect: true
    consoles: [{port: /dev/ttyUSB0}]
  - name: b
    consoles: [{port: /dev/ttyUSB1}]
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Targets[0].AutoConnect || c.Targets[1].AutoConnect {
		t.Fatalf("auto_connect read as %v, %v", c.Targets[0].AutoConnect, c.Targets[1].AutoConnect)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "auto_connect"); n != 1 {
		t.Fatalf("auto_connect saved %d times:\n%s", n, data)
	}
	again, err := Load(path)
	if err != nil || !again.Targets[0].AutoConnect || again.Targets[1].AutoConnect {
		t.Fatalf("loading again: %+v %v", again.Targets, err)
	}
}

func nrf5340(cores ...ProbeCore) Target {
	return Target{Name: "dk", Probe: &Probe{Device: "nRF5340_xxAA_APP", Cores: cores}}
}

func TestProbeCoresAccepted(t *testing.T) {
	tg := nrf5340(ProbeCore{Name: "net", Device: " nRF5340_xxAA_NET "})
	if err := NormalizeTarget(&tg); err != nil {
		t.Fatal(err)
	}
	c := tg.Probe.Cores[0]
	if c.Device != "nRF5340_xxAA_NET" {
		t.Fatalf("core after normalizing: %+v", c)
	}
	cfg := &Config{Targets: []Target{tg}}
	cl := cfg.Clone()
	cl.Targets[0].Probe.Cores[0].Name = "other"
	if c := cfg.Targets[0].Probe.Cores[0]; c.Name != "net" {
		t.Fatalf("Clone shares the cores: %+v", c)
	}
}

// A J-Link carries RTT for one session, and the cores take turns: only the
// main core has an RTT console, so a core has no RTT settings, and its
// name leaves every console name free.
func TestProbeCoresHaveNoRTT(t *testing.T) {
	tg := nrf5340(ProbeCore{Name: "net", Device: "x"})
	tg.Consoles = []Console{{Name: "rtt-net", Port: "COM3"}}
	if err := NormalizeTarget(&tg); err != nil {
		t.Fatalf("a console named rtt-net next to core net: %v", err)
	}
	for _, field := range []string{"rtt: true", `rtt_address: "0x20000000"`} {
		body := "targets:\n  - name: dk\n    probe:\n      device: nRF5340_xxAA_APP\n      cores:\n        - name: net\n          device: nRF5340_xxAA_NET\n          " + field + "\n"
		path := filepath.Join(t.TempDir(), "c.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), strings.SplitN(field, ":", 2)[0]) {
			t.Errorf("a core with %s: %v", field, err)
		}
	}
}

func TestProbeCoresRefused(t *testing.T) {
	net := func(c ProbeCore) ProbeCore {
		if c.Name == "" {
			c.Name = "net"
		}
		return c
	}
	cases := []struct {
		name   string
		target Target
		want   string
	}{
		{"openocd", Target{Name: "dk", Probe: &Probe{Driver: ProbeOpenOCD, Target: "target/rp2040.cfg",
			Cores: []ProbeCore{{Name: "net", Device: "x"}}}}, "cores need the J-Link driver"},
		{"upper case", nrf5340(ProbeCore{Name: "Net", Device: "x"}), "use 1-16 lower-case letters, digits or '-', starting with a letter"},
		{"digit first", nrf5340(ProbeCore{Name: "1net", Device: "x"}), "use 1-16 lower-case letters, digits or '-', starting with a letter"},
		{"too long", nrf5340(ProbeCore{Name: "abcdefghijklmnopq", Device: "x"}), "use 1-16 lower-case letters, digits or '-', starting with a letter"},
		{"main", nrf5340(ProbeCore{Name: "main", Device: "x"}), `the core name "main" is reserved for the probe's own device`},
		{"duplicate", nrf5340(ProbeCore{Name: "net", Device: "x"}, ProbeCore{Name: "net", Device: "y"}), `duplicate core "net"`},
		{"no device", nrf5340(net(ProbeCore{Device: " "})), `core "net": the J-Link device name is required`},
		{"gdb port", nrf5340(net(ProbeCore{Device: "x", GDBPort: 80})), "the GDB port must be 1024 to 65535"},
	}
	for _, c := range cases {
		err := NormalizeTarget(&c.target)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error containing %q", c.name, err, c.want)
		}
	}
}

// TestProbeWithoutCoresRoundTrips guards the promise that a configuration
// without cores is written as before.
func TestProbeWithoutCoresRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	c := Default()
	c.Path = path
	c.Targets = []Target{{Name: "nrf", Probe: &Probe{Device: "nRF54L10_M33", Serial: "000000123"}}}
	if err := NormalizeTarget(&c.Targets[0]); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(path)
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := got.Save(); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(path)
	if string(first) != string(second) || strings.Contains(string(second), "cores") {
		t.Fatalf("saved again:\n%s\nfirst:\n%s", second, first)
	}
}
