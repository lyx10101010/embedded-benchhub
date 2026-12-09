//go:build !windows

package jlink

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/fakejlink"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// TestMain lets this test binary stand in for the SEGGER programs: started
// under their names with the fake mode set, it runs the fake tool instead.
func TestMain(m *testing.M) {
	if os.Getenv(fakejlink.EnvMode) != "" {
		os.Exit(fakejlink.Main(os.Args))
	}
	os.Exit(m.Run())
}

// fakeTools makes a folder that looks like a J-Link installation.
func fakeTools(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gdb, cmd := toolNames()
	for _, name := range []string{gdb, cmd, "nrfutil"} {
		if err := os.Symlink(exe, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// Keep a real nrfutil on this machine out of reach; tests that want the
	// fake one point Config.Nrfutil or PATH at dir.
	t.Setenv("PATH", t.TempDir())
	t.Setenv(fakejlink.EnvMode, "1")
	t.Setenv(fakejlink.EnvState, t.TempDir())
	return dir
}

func startProbe(t *testing.T, device string) (*Probe, context.Context) {
	t.Helper()
	return startProbeWith(t, device, nil)
}

// startProbeWith is startProbe with a hook to change the configuration;
// cfg.ToolsDir is the fake J-Link folder, which also holds a fake nrfutil.
func startProbeWith(t *testing.T, device string, change func(cfg *Config)) (*Probe, context.Context) {
	t.Helper()
	cfg := Config{ToolsDir: fakeTools(t), Device: device, Serial: "000000123"}
	if change != nil {
		change(&cfg)
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return p, ctx
}

func waitState(t *testing.T, p *Probe, state string) Status {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := p.Status()
		if st.State == state {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe never reached %q: %+v", state, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestProbeRunControlMemoryAndRegisters(t *testing.T) {
	p, ctx := startProbe(t, "nRF54L10_M33")
	st := waitState(t, p, StateReady)
	if st.Run != RunRunning || st.Device != "nRF54L10_M33" || !strings.HasPrefix(st.Software, "J-Link V8.00, ") {
		t.Fatalf("status after start: %+v", st)
	}
	log, _ := os.ReadFile(fakejlink.LogPath())
	if !strings.Contains(string(log), "device=nRF54L10_M33 if=SWD speed=4000 usb=000000123") {
		t.Fatalf("GDB server started with the wrong options: %s", log)
	}

	if _, err := p.Registers(ctx); !errors.Is(err, ErrRunning) {
		t.Fatalf("registers while running: %v", err)
	}
	if err := p.Halt(ctx); err != nil {
		t.Fatal(err)
	}
	regs, err := p.Registers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]uint64{}
	for _, r := range regs {
		byName[r.Name] = r.Value
	}
	if byName["pc"] != 0x1000 || byName["xpsr"] != 25 || len(regs) != 17 {
		t.Fatalf("registers: %+v", regs)
	}
	// All at once, the way GDB reads them.
	if log, _ := os.ReadFile(fakejlink.LogPath()); !strings.Contains(string(log), "gdbserver g") {
		t.Fatalf("registers were not read with the g packet: %s", log)
	}
	if err := p.WriteRegister(ctx, "R0", 0xdeadbeef); err != nil {
		t.Fatal(err)
	}
	regs, _ = p.Registers(ctx)
	if regs[0].Name != "r0" || regs[0].Value != 0xdeadbeef {
		t.Fatalf("r0 after write: %+v", regs[0])
	}
	if err := p.WriteRegister(ctx, "nosuch", 1); err == nil {
		t.Fatal("unknown register accepted")
	}

	if err := p.WriteMemory(ctx, 0x20000010, []byte("benchhub")); err != nil {
		t.Fatal(err)
	}
	b, err := p.ReadMemory(ctx, 0x20000010, 8)
	if err != nil || string(b) != "benchhub" {
		t.Fatalf("memory round trip: %q %v", b, err)
	}
	big, err := p.ReadMemory(ctx, 0x20000000, 3000) // several packets
	if err != nil || len(big) != 3000 {
		t.Fatalf("large read: %d %v", len(big), err)
	}
	if _, err := p.ReadMemory(ctx, 0x90000000, 4); err == nil {
		t.Fatal("read of unmapped memory succeeded")
	}

	if err := p.Reset(ctx, true); err != nil || p.Status().Run != RunHalted {
		t.Fatalf("reset and halt: %v %+v", err, p.Status())
	}
	if err := p.Go(ctx); err != nil || p.Status().Run != RunRunning {
		t.Fatalf("go: %v %+v", err, p.Status())
	}
}

func TestRTTConsole(t *testing.T) {
	p, ctx := startProbe(t, "nRF54L10_M33")
	waitState(t, p, StateReady)
	c := stream.NewConsole(stream.ConsoleOptions{Name: "rtt", Open: p.RTTOpener(), RetryInterval: 100 * time.Millisecond})
	go c.Run(ctx)
	ectx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := stream.Expect(ectx, c.Ring(), 0, regexp.MustCompile(`app: tick \d+`)); err != nil {
		t.Fatalf("no RTT output: %v", err)
	}
	data, _, _ := c.Ring().ReadFrom(0, 0)
	if bytes.Contains(data, []byte("SEGGER J-Link")) || bytes.Contains(data, []byte("Process:")) {
		t.Fatalf("J-Link banner was not removed: %q", data)
	}
	_, end := c.Ring().Bounds()
	if err := c.Write([]byte("hello\r")); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Expect(ectx, c.Ring(), end, regexp.MustCompile(`rtt echo: hello`)); err != nil {
		t.Fatalf("RTT input not delivered: %v", err)
	} // The firmware's RTT down buffer takes 15 bytes at a time. A command
	// line longer than that, written in one go, must still arrive whole.
	long := "lw join --devaddr 26011BDA --datarate 5 --confirmed"
	_, end = c.Ring().Bounds()
	if err := c.Write([]byte(long + "\r")); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Expect(ectx, c.Ring(), end, regexp.MustCompile(`rtt echo: `+regexp.QuoteMeta(long)+`\n`)); err != nil {
		data, _, _ := c.Ring().ReadFrom(end, 0)
		t.Fatalf("a long line over RTT was cut: got %q", data)
	}
	// Two writes in a row are one burst to the buffer, too.
	_, end = c.Ring().Bounds()
	for _, part := range []string{"node info --verbose ", "--format json\r"} {
		if err := c.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := stream.Expect(ectx, c.Ring(), end, regexp.MustCompile(`rtt echo: node info --verbose --format json\n`)); err != nil {
		data, _, _ := c.Ring().ReadFrom(end, 0)
		t.Fatalf("two writes in a row over RTT were cut: got %q", data)
	}
}

// The J-Link software drops RTT input until it has found the firmware's
// control block, a moment after the connection opens. A command written as
// soon as the console is open must still arrive.
func TestRTTInputRightAfterTheConsoleOpens(t *testing.T) {
	p, ctx := startProbe(t, "nRF54L10_M33")
	waitState(t, p, StateReady)
	c := stream.NewConsole(stream.ConsoleOptions{Name: "rtt", Open: p.RTTOpener(), RetryInterval: 10 * time.Millisecond})
	go c.Run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for c.Status().State != stream.StateOpen {
		if time.Now().After(deadline) {
			t.Fatalf("the RTT console did not open: %+v", c.Status())
		}
		time.Sleep(time.Millisecond)
	}
	if err := c.Write([]byte("help\r")); err != nil {
		t.Fatal(err)
	}
	ectx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := stream.Expect(ectx, c.Ring(), 0, regexp.MustCompile(`rtt echo: help`)); err != nil {
		data, _, _ := c.Ring().ReadFrom(0, 0)
		t.Fatalf("input written as the RTT console opened was lost: got %q", data)
	}
}

func TestFlashAndErase(t *testing.T) {
	p, ctx := startProbe(t, "nRF54L10_M33")
	waitState(t, p, StateReady)
	fw := filepath.Join(t.TempDir(), "app.bin")
	if err := os.WriteFile(fw, []byte("BENCHHUB-FW"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := p.Flash(ctx, fw, 0x100)
	if err != nil {
		t.Fatalf("flash: %v\n%s", err, out)
	}
	if !strings.Contains(out, "O.K.") {
		t.Fatalf("commander output: %s", out)
	}
	st := p.Status()
	if st.State != StateReady || st.Run != RunRunning || st.Busy != "" {
		t.Fatalf("status after flash: %+v", st)
	}
	b, err := p.ReadMemory(ctx, 0x100, 11)
	if err != nil || string(b) != "BENCHHUB-FW" {
		t.Fatalf("flash content: %q %v", b, err)
	}
	log, _ := os.ReadFile(fakejlink.LogPath())
	if !strings.Contains(string(log), "loadfile app.bin at 0x100") || strings.Count(string(log), "gdbserver start") < 2 {
		t.Fatalf("flash did not go through the commander and restart the server: %s", log)
	}

	if out, err := p.Erase(ctx); err != nil {
		t.Fatalf("erase: %v\n%s", err, out)
	}
	b, _ = p.ReadMemory(ctx, 0x100, 4)
	if !bytes.Equal(b, []byte{0xff, 0xff, 0xff, 0xff}) {
		t.Fatalf("after erase: %x", b)
	}

	if _, err := p.Flash(ctx, filepath.Join(t.TempDir(), "missing.hex"), 0); err == nil {
		t.Fatal("flashing a missing file succeeded")
	}
	waitState(t, p, StateReady) // the server comes back after a failed flash
}

func TestProbeErrors(t *testing.T) {
	p, _ := startProbe(t, "NO_TARGET")
	st := waitState(t, p, StateError)
	if !strings.Contains(st.LastError, "Could not connect to target") {
		t.Fatalf("error not reported: %+v", st)
	}
	if err := p.Halt(context.Background()); !errors.Is(err, ErrNotReady) {
		t.Fatalf("halt without a connection: %v", err)
	}
	// An old J-Link that lacks the chip says so, and names its version.
	old, _ := startProbe(t, "UNKNOWN_CHIP")
	st = waitState(t, old, StateError)
	if !strings.Contains(st.LastError, `J-Link V8.00`) || !strings.Contains(st.LastError, `does not know the device "UNKNOWN_CHIP"`) {
		t.Fatalf("unknown device: %+v", st)
	}
	if _, err := New(Config{}); err == nil {
		t.Fatal("a probe without a device name was accepted")
	}
}

func TestFlashWithNrfutil(t *testing.T) {
	p, ctx := startProbeWith(t, "nRF54L10_M33", func(c *Config) { c.Nrfutil = c.ToolsDir })
	st := waitState(t, p, StateReady)
	if !strings.HasPrefix(st.Flasher, "nrfutil (") {
		t.Fatalf("a Nordic chip with nrfutil installed should use it: %+v", st)
	}
	// A .bin is converted to Intel HEX, which is all nrfutil takes.
	fw := filepath.Join(t.TempDir(), "app.bin")
	if err := os.WriteFile(fw, []byte("NRFUTIL-FW"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := p.Flash(ctx, fw, 0x3000)
	if err != nil {
		t.Fatalf("flash: %v\n%s", err, out)
	}
	if out != "000000123: Programmed" {
		t.Fatalf("flash output %q", out)
	}
	if b, err := p.ReadMemory(ctx, 0x3000, 10); err != nil || string(b) != "NRFUTIL-FW" {
		t.Fatalf("flash content: %q %v", b, err)
	}
	log, _ := os.ReadFile(fakejlink.LogPath())
	want := "nrfutil program 1 segments options=chip_erase_mode=ERASE_RANGES_TOUCHED_BY_FIRMWARE,reset=RESET_SYSTEM sn=000000123 json=true"
	if !strings.Contains(string(log), want) || strings.Contains(string(log), "commander") {
		t.Fatalf("flash did not go through nrfutil: %s", log)
	}
	if st := p.Status(); st.State != StateReady || st.Run != RunRunning {
		t.Fatalf("status after flash: %+v", st)
	}

	if out, err := p.Erase(ctx); err != nil || out != "000000123: Erased" {
		t.Fatalf("erase: %v\n%q", err, out)
	}
	if b, _ := p.ReadMemory(ctx, 0x3000, 2); !bytes.Equal(b, []byte{0xff, 0xff}) {
		t.Fatalf("after erase: %x", b)
	}
	if log, _ := os.ReadFile(fakejlink.LogPath()); !strings.Contains(string(log), "nrfutil erase all=true sn=000000123 json=true") {
		t.Fatalf("erase did not go through nrfutil: %s", log)
	}

	// A failure says what failed, in words.
	out, err = p.Flash(ctx, fw, 2<<20)
	if err == nil || !strings.Contains(err.Error(), "000000123 failed: data does not fit into flash (error 1)") {
		t.Fatalf("flash past the end: %v\n%q", err, out)
	}
}

// A profile for the nRF5340's network core flashes and erases that core:
// nrfutil works on the application core unless it is told otherwise.
func TestNrfutilNetworkCore(t *testing.T) {
	fw := filepath.Join(t.TempDir(), "net.bin")
	if err := os.WriteFile(fw, []byte("NET-CORE"), 0o644); err != nil {
		t.Fatal(err)
	}
	net, ctx := startProbeWith(t, "nRF5340_xxAA_NET", func(c *Config) { c.Nrfutil = c.ToolsDir })
	waitState(t, net, StateReady)
	out, err := net.Flash(ctx, fw, 0x01000000)
	if err != nil || out != "000000123: Programmed" {
		t.Fatalf("flash the network core: %v\n%q", err, out)
	}
	if out, err := net.Erase(ctx); err != nil || out != "000000123: Erased" {
		t.Fatalf("erase the network core: %v\n%q", err, out)
	}
	log, _ := os.ReadFile(fakejlink.LogPath())
	for _, want := range []string{
		"nrfutil program 1 segments options=chip_erase_mode=ERASE_RANGES_TOUCHED_BY_FIRMWARE,reset=RESET_SYSTEM sn=000000123 json=true core=Network",
		"nrfutil erase all=true sn=000000123 json=true core=Network",
	} {
		if !strings.Contains(string(log), want) {
			t.Fatalf("fake log lacks %q:\n%s", want, log)
		}
	}

	// The application core's profile leaves the choice to nrfutil, as
	// before, so the network core's image is refused there.
	app, ctx := startProbeWith(t, "nRF5340_xxAA_APP", func(c *Config) { c.Nrfutil = c.ToolsDir })
	waitState(t, app, StateReady)
	out, err = app.Flash(ctx, fw, 0x01000000)
	if err == nil || !strings.Contains(err.Error(), "through the Application core") {
		t.Fatalf("network-core image through the application core: %v\n%q", err, out)
	}
	if out, err := app.Flash(ctx, fw, 0x3000); err != nil || out != "000000123: Programmed" {
		t.Fatalf("flash the application core: %v\n%q", err, out)
	}
	log, _ = os.ReadFile(fakejlink.LogPath())
	if !strings.Contains(string(log), "sn=000000123 json=true\n") || strings.Contains(string(log), "core=") {
		t.Fatalf("the application core's profile passed --core:\n%s", log)
	}
}

// nrfutil sometimes cannot identify the chip on its first contact, right
// after the GDB server let go of the probe; the same run succeeds seconds
// later.
func TestNrfutilRetriesWhenItCannotIdentifyTheChip(t *testing.T) {
	old := flasherRetryWait
	flasherRetryWait = 10 * time.Millisecond
	t.Cleanup(func() { flasherRetryWait = old })
	p, ctx := startProbeWith(t, "nRF54L10_M33", func(c *Config) { c.Nrfutil = c.ToolsDir })
	waitState(t, p, StateReady)
	fw := filepath.Join(t.TempDir(), "app.bin")
	if err := os.WriteFile(fw, []byte("SECOND-TRY"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := fakejlink.FailNrfutil(1); err != nil {
		t.Fatal(err)
	}
	out, err := p.Flash(ctx, fw, 0x3000)
	if err != nil {
		t.Fatalf("flash: %v\n%s", err, out)
	}
	// The result says that it took two attempts, and why.
	for _, want := range []string{"Unknown device family", "second attempt", "000000123: Programmed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("flash output lacks %q:\n%s", want, out)
		}
	}
	if b, err := p.ReadMemory(ctx, 0x3000, 10); err != nil || string(b) != "SECOND-TRY" {
		t.Fatalf("flash content: %q %v", b, err)
	}
	// The probe log keeps the flasher's output of both attempts.
	log := p.Log()
	if strings.Count(log, "nrfutil device program") != 2 || !strings.Contains(log, "Unknown device family") ||
		!strings.Contains(log, "000000123: Programmed") {
		t.Fatalf("probe log:\n%s", log)
	}

	// A chip that stays unknown fails after the second attempt, not later.
	if err := fakejlink.FailNrfutil(5); err != nil {
		t.Fatal(err)
	}
	out, err = p.Flash(ctx, fw, 0x3000)
	if err == nil || !strings.Contains(err.Error(), "Unknown device family") || !strings.Contains(err.Error(), "both attempts") {
		t.Fatalf("flash of an unknown chip: %v\n%s", err, out)
	}
	fake, _ := os.ReadFile(fakejlink.LogPath())
	if n := strings.Count(string(fake), "could not recognize the device"); n != 3 {
		t.Fatalf("nrfutil ran %d times in all, want 3:\n%s", n, fake)
	}
	if st := waitState(t, p, StateReady); st.Busy != "" {
		t.Fatalf("status after the failure: %+v", st)
	}

	// Other failures are not tried again.
	_ = fakejlink.FailNrfutil(0)
	if _, err := p.Flash(ctx, fw, 2<<20); err == nil || strings.Contains(err.Error(), "both attempts") {
		t.Fatalf("flash past the end: %v", err)
	}
	fake, _ = os.ReadFile(fakejlink.LogPath())
	if n := strings.Count(string(fake), "nrfutil program 1 segments"); n != 1 {
		t.Fatalf("%d successful program runs, want 1:\n%s", n, fake)
	}
}

func TestNrfutilLog(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"nothing", "", ""},
		{"tasks", `{"type":"task_begin","data":{"task":{"id":"1","name":"program","description":"000000001","data":{"serialNumber":"000000001"}}}}
{"type":"task_progress","data":{"task":{"id":"1","name":"program","description":"000000001"},"progress":{"progressPercentage":40}}}
{"type":"task_end","data":{"task":{"id":"1","name":"program","description":"000000001"},"message":"Programmed","result":"success"}}
{"type":"task_end","data":{"task":{"id":"2","name":"reset","description":""},"result":"success"}}
`, "000000001: Programmed\nreset: success"},
		{"failure", `{"type":"task_end","data":{"task":{"name":"program","description":"000000001"},"result":"fail","error":{"code":31,"description":"Cannot write to a protected region"}}}`,
			"000000001 failed: Cannot write to a protected region (error 31)"},
		{"info and other text", "{\"type\":\"info\",\"data\":[1,2]}\r\nError: no probe found\n{not json\n", "Error: no probe found\n{not json"},
	}
	for _, c := range cases {
		if got := nrfutilLog(c.raw); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestFlasherChoice(t *testing.T) {
	cases := []struct {
		device, flasher string
		nrfutil         bool // nrfutil is configured
		want            string
	}{
		{"nRF54L10_M33", "", false, "J-Link Commander"}, // not installed
		{"STM32F407VG", "", true, "J-Link Commander"},   // not a Nordic chip
		{"STM32F407VG", FlasherNrfutil, true, "nrfutil ("},
		{"nRF54L10_M33", FlasherJLink, true, "J-Link Commander"},
		{"nRF54L10_M33", FlasherNrfutil, false, "none: nrfutil not found"},
	}
	for _, c := range cases {
		dir := fakeTools(t)
		cfg := Config{ToolsDir: dir, Device: c.device, Flasher: c.flasher}
		if c.nrfutil {
			cfg.Nrfutil = filepath.Join(dir, "nrfutil")
		}
		p, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		p.noteFlasher()
		if got := p.Status().Flasher; !strings.HasPrefix(got, c.want) {
			t.Errorf("%+v: flasher %q, want %q", c, got, c.want)
		}
	}
	// nrfutil found on PATH.
	dir := fakeTools(t)
	t.Setenv("PATH", dir)
	p, _ := New(Config{ToolsDir: dir, Device: "nrf52840_xxAA"})
	p.noteFlasher()
	if got := p.Status().Flasher; got != "nrfutil ("+filepath.Join(dir, "nrfutil")+")" {
		t.Errorf("nrfutil on PATH: %q", got)
	}
	if _, err := New(Config{Device: "x", Flasher: "openocd"}); err == nil {
		t.Error("unknown flasher accepted")
	}
}

func TestMonitorAndServerLog(t *testing.T) {
	p, ctx := startProbe(t, "nRF54L10_M33")
	waitState(t, p, StateReady)
	out, err := p.Monitor(ctx, "halt")
	if err != nil || !strings.Contains(out, "Target halted") || p.Status().Run != RunHalted {
		t.Fatalf("monitor halt: %q %v %+v", out, err, p.Status())
	}
	if _, err := p.Monitor(ctx, "go"); err != nil || p.Status().Run != RunRunning {
		t.Fatalf("monitor go: %v %+v", err, p.Status())
	}
	log := p.Log()
	for _, want := range []string{"-device nRF54L10_M33", "-LocalhostOnly 1", "-select USB=000000123", "J-Link GDB Server V8.00"} {
		if !strings.Contains(log, want) {
			t.Errorf("server log lacks %q:\n%s", want, log)
		}
	}
}

// On Windows the GDB Server can only be killed, which leaves the target as
// it was: halted, perhaps with breakpoints and watchpoints set, and with
// its debug logic on. Before stopping it, benchhub lets the target run and
// detaches, so that the server takes its breakpoints out and lets go.
func TestStoppingLetsTheTargetRunAndDetaches(t *testing.T) {
	p, err := New(Config{ToolsDir: fakeTools(t), Device: "nRF54L10_M33"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	waitState(t, p, StateReady)
	if err := p.Halt(ctx); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(fakejlink.LogPath())
	cancel()
	<-done
	log, _ := os.ReadFile(fakejlink.LogPath())
	after := string(log[len(before):])
	g, d := strings.Index(after, "gdbserver go"), strings.Index(after, "gdbserver detach")
	if g < 0 || d < 0 || g > d {
		t.Fatalf("stopping did not resume and then detach: %q", after)
	}
}
