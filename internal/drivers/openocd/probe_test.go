//go:build !windows

package openocd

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

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/gdbrsp"
	"github.com/lyx10101010/embedded-benchhub/internal/fakejlink"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// TestMain lets this test binary stand in for OpenOCD: started under that
// name with the fake mode set, it runs the simulated one.
func TestMain(m *testing.M) {
	if os.Getenv(fakejlink.EnvMode) != "" {
		os.Exit(fakejlink.Main(os.Args))
	}
	os.Exit(m.Run())
}

// start runs a probe against the simulated OpenOCD.
func start(t *testing.T, change func(*Config)) (*Probe, context.Context) {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, "openocd")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir()) // a real OpenOCD on this machine stays out
	t.Setenv(fakejlink.EnvMode, "1")
	t.Setenv(fakejlink.EnvState, t.TempDir())
	cfg := Config{Program: dir, Interface: "interface/stlink.cfg", Target: "target/stm32f4x.cfg", RTT: true}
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

func wait(t *testing.T, p *Probe, state string) Status {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := p.Status()
		if st.State == state {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("the probe never reached %q: %+v\n%s", state, st, p.Log())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunControlMemoryAndRegisters(t *testing.T) {
	p, ctx := start(t, func(c *Config) { c.Serial, c.Speed = "066DFF123", 1000 })
	st := wait(t, p, StateReady)
	// OpenOCD halts the CPU when a debugger attaches; benchhub must not
	// leave a board stopped just because it connected.
	if st.Run != RunRunning || !strings.Contains(st.Software, "Open On-Chip Debugger") {
		t.Fatalf("after connecting: %+v", st)
	}
	if _, err := p.Registers(ctx); err == nil {
		t.Fatal("registers were read from a CPU that should be running")
	}
	if err := p.WriteMemory(ctx, 0x20000010, []byte{1, 2, 3, 4}); err != nil {
		t.Fatal(err)
	}
	if got, err := p.ReadMemory(ctx, 0x20000010, 4); err != nil || !bytes.Equal(got, []byte{1, 2, 3, 4}) {
		t.Fatalf("memory: %v %v", got, err)
	}
	if err := p.Halt(ctx); err != nil || p.Status().Run != RunHalted {
		t.Fatalf("halt: %v %+v", err, p.Status())
	}
	regs, err := p.Registers(ctx)
	if err != nil || len(regs) < 16 {
		t.Fatalf("registers: %v %v", regs, err)
	}
	if err := p.WriteRegister(ctx, "r3", 0xcafe); err != nil {
		t.Fatal(err)
	}
	if err := p.Go(ctx); err != nil || p.Status().Run != RunRunning {
		t.Fatalf("go: %v %+v", err, p.Status())
	}
	if err := p.Reset(ctx, true); err != nil || p.Status().Run != RunHalted {
		t.Fatalf("reset halt: %v %+v", err, p.Status())
	}
	if err := p.Reset(ctx, false); err != nil || p.Status().Run != RunRunning {
		t.Fatalf("reset run: %v %+v", err, p.Status())
	}
	// A command OpenOCD refuses comes back in OpenOCD's words.
	if _, err := p.Monitor(ctx, "frobnicate"); err == nil || !strings.Contains(err.Error(), "invalid command name") {
		t.Fatalf("unknown command: %v", err)
	}
	// Nothing of OpenOCD listens beyond this machine, and the adapter is
	// the one asked for.
	log, _ := os.ReadFile(fakejlink.LogPath())
	for _, want := range []string{"bindto 127.0.0.1", "telnet_port disabled", "tcl_port disabled", "adapter serial 066DFF123", "adapter speed 1000",
		"interface/stlink.cfg,target/stm32f4x.cfg", "openocd halt", "openocd reset halt"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("OpenOCD was not given %q:\n%s", want, log)
		}
	}
}

func TestFlashAndErase(t *testing.T) {
	p, ctx := start(t, nil)
	wait(t, p, StateReady)
	fw := filepath.Join(t.TempDir(), "my app.bin")
	image := bytes.Repeat([]byte{0xA5, 0x5A, 0x01, 0x02}, 64)
	if err := os.WriteFile(fw, image, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := p.Flash(ctx, fw, 0x8000)
	if err != nil || !strings.Contains(out, "Verified OK") {
		t.Fatalf("flash: %v\n%s", err, out)
	}
	if st := p.Status(); st.Run != RunRunning || st.Busy != "" {
		t.Fatalf("after flashing: %+v", st)
	}
	if got, err := p.ReadMemory(ctx, 0x8000, len(image)); err != nil || !bytes.Equal(got, image) {
		t.Fatalf("flash content: %v", err)
	}
	if _, err := p.Flash(ctx, filepath.Join(t.TempDir(), "missing.bin"), 0); err == nil || !strings.Contains(err.Error(), "couldn't open") {
		t.Fatalf("a missing file: %v", err)
	}
	if _, err := p.Erase(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.ReadMemory(ctx, 0x8000, 4); !bytes.Equal(got, []byte{0xff, 0xff, 0xff, 0xff}) {
		t.Fatalf("after erase: %x", got)
	}
	if st := p.Status(); st.Run != RunHalted {
		t.Fatalf("after erase the CPU should stay halted: %+v", st)
	}
}

func TestRTTAndDebugger(t *testing.T) {
	p, ctx := start(t, nil)
	wait(t, p, StateReady)
	c := stream.NewConsole(stream.ConsoleOptions{Name: "rtt", Open: p.RTTOpener(), RetryInterval: 100 * time.Millisecond})
	go c.Run(ctx)
	ectx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := stream.Expect(ectx, c.Ring(), 0, regexp.MustCompile(`app: tick \d+`)); err != nil {
		t.Fatalf("no RTT output: %v", err)
	}
	long := "a command line that is longer than the RTT buffer"
	_, end := c.Ring().Bounds()
	if err := c.Write([]byte(long + "\r")); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Expect(ectx, c.Ring(), end, regexp.MustCompile(`rtt echo: `+regexp.QuoteMeta(long)+`\n`)); err != nil {
		t.Fatalf("RTT input was cut: %v", err)
	}

	conn, release, err := p.Attach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ReadMemory(ctx, 0x20000000, 4); !errors.Is(err, ErrDebugger) {
		t.Fatalf("read while a debugger is attached: %v", err)
	}
	if _, err := p.Flash(ctx, "x.bin", 0); !errors.Is(err, ErrDebugger) {
		t.Fatalf("flash while a debugger is attached: %v", err)
	}
	_ = conn.Close()
	release()
	if _, err := p.ReadMemory(ctx, 0x20000000, 4); err != nil {
		t.Fatalf("after the debugger left: %v", err)
	}
}

// A new board has no firmware with an RTT control block. The probe must
// still come up, so that such firmware can be flashed, and RTT must start
// once it runs, also when the next firmware keeps the block elsewhere.
func TestRTTWaitsForFirmware(t *testing.T) {
	p, ctx := start(t, func(*Config) {
		if err := fakejlink.BlankChip(); err != nil {
			t.Fatal(err)
		}
	})
	wait(t, p, StateReady)
	c := stream.NewConsole(stream.ConsoleOptions{Name: "rtt", Open: p.RTTOpener(), RetryInterval: 100 * time.Millisecond})
	go c.Run(ctx)
	tick := regexp.MustCompile(`app: tick \d+`)
	quiet, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := stream.Expect(quiet, c.Ring(), 0, tick); err == nil {
		t.Fatal("RTT output from a chip without a control block")
	}

	// The third firmware comes through an OpenOCD command of the agent's.
	for i, at := range []int{0x40, 0x200, 0x300} {
		image := bytes.Repeat([]byte{0xA5}, 0x400)
		copy(image[at:], "SEGGER RTT")
		fw := filepath.Join(t.TempDir(), "app.bin")
		if err := os.WriteFile(fw, image, 0o644); err != nil {
			t.Fatal(err)
		}
		_, end := c.Ring().Bounds()
		var err error
		if i < 2 {
			_, err = p.Flash(ctx, fw, 0x8000)
		} else {
			_, err = p.Monitor(ctx, "program {"+filepath.ToSlash(fw)+"} verify reset 0x8000")
		}
		if err != nil {
			t.Fatal(err)
		}
		ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err = stream.Expect(ectx, c.Ring(), end, tick)
		cancel()
		if err != nil {
			t.Fatalf("no RTT output after flashing firmware %d: %v\n%s", i+1, err, p.Log())
		}
	}
}

// OpenOCD halts the CPU when benchhub connects. Usually it just runs on;
// with ResetOnConnect it starts over, for chips whose running firmware
// OpenOCD upsets when it connects (an RP2350).
func TestResetOnConnect(t *testing.T) {
	for _, reset := range []bool{false, true} {
		p, _ := start(t, func(c *Config) { c.ResetOnConnect = reset })
		if st := wait(t, p, StateReady); st.Run != RunRunning {
			t.Fatalf("reset=%v: the CPU does not run: %+v", reset, st)
		}
		log, _ := os.ReadFile(fakejlink.LogPath())
		if got := strings.Contains(string(log), "openocd reset run"); got != reset {
			t.Errorf("reset=%v: the chip was reset: %v\n%s", reset, got, log)
		}
		if got := strings.Contains(string(log), "openocd resume"); got == reset {
			t.Errorf("reset=%v: the CPU was resumed: %v\n%s", reset, got, log)
		}
	}
}

// The chip may stop by itself: a HardFault handler's breakpoint
// instruction, a watchpoint. The run state must follow without being asked.
func TestRunStateFollowsTheChip(t *testing.T) {
	p, ctx := start(t, nil)
	wait(t, p, StateReady)
	if _, err := p.Monitor(ctx, "fake_halt_by_itself"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for p.Status().Run != RunHalted {
		if time.Now().After(deadline) {
			t.Fatalf("the halted chip still shows as %q", p.Status().Run)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := p.Registers(ctx); err != nil {
		t.Fatalf("registers of the halted chip: %v", err)
	}
}

// Flashing resets the chip, so OpenOCD need not save the RAM its flash
// algorithm uses, and RTT must not read the chip while it is rewritten.
func TestFlashingStopsRTTAndRAMBackup(t *testing.T) {
	p, ctx := start(t, nil)
	wait(t, p, StateReady)
	c := stream.NewConsole(stream.ConsoleOptions{Name: "rtt", Open: p.RTTOpener(), RetryInterval: 100 * time.Millisecond})
	go c.Run(ctx)
	tick := regexp.MustCompile(`app: tick \d+`)
	ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := stream.Expect(ectx, c.Ring(), 0, tick); err != nil {
		t.Fatalf("no RTT output before flashing: %v", err)
	}
	image := bytes.Repeat([]byte{0xA5}, 0x400)
	copy(image[0x80:], "SEGGER RTT")
	fw := filepath.Join(t.TempDir(), "app.bin")
	if err := os.WriteFile(fw, image, 0o644); err != nil {
		t.Fatal(err)
	}
	_, end := c.Ring().Bounds()
	if _, err := p.Flash(ctx, fw, 0x8000); err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(fakejlink.LogPath())
	if !strings.Contains(string(log), "app.bin at 0x8000 (1024 bytes) backup=0 rtt=false") {
		t.Errorf("flashed with RAM backup or RTT on:\n%s", log)
	}
	if i, j := strings.Index(string(log), "openocd program"), strings.LastIndex(string(log), "openocd work-area-backup 1"); i < 0 || j < i {
		t.Errorf("the RAM backup setting was not put back:\n%s", log)
	}
	if _, err := stream.Expect(ectx, c.Ring(), end, tick); err != nil {
		t.Fatalf("no RTT output after flashing: %v", err)
	}
}

func TestStartFailuresAreExplained(t *testing.T) {
	if _, err := New(Config{Interface: "interface/stlink.cfg"}); err == nil {
		t.Error("a probe without a target script was accepted")
	}
	if _, err := New(Config{Target: "target/x.cfg", Commands: []string{"init\nshutdown"}}); err == nil {
		t.Error("a command with a line break was accepted")
	}
	p, _ := start(t, func(c *Config) { c.Target = "target/no_such_chip.cfg" })
	if st := wait(t, p, StateError); !strings.Contains(st.LastError, "Can't find target/no_such_chip.cfg") {
		t.Errorf("unknown target script: %+v", st)
	}
	p, _ = start(t, func(c *Config) { c.Interface = "interface/unplugged.cfg" })
	if st := wait(t, p, StateError); !strings.Contains(st.LastError, "open failed") {
		t.Errorf("adapter not plugged in: %+v", st)
	}
	p, _ = start(t, func(c *Config) { c.Program = t.TempDir() })
	if st := wait(t, p, StateError); !strings.Contains(st.LastError, "OpenOCD not found") {
		t.Errorf("no OpenOCD: %+v", st)
	}
	// ESP32 chips are flashed with Espressif's command.
	esp, ctx := start(t, func(c *Config) { c.ESP = true })
	wait(t, esp, StateReady)
	if _, err := esp.Flash(ctx, "app.bin", 0x10000); err == nil || !strings.Contains(err.Error(), `invalid command name "program_esp"`) {
		t.Errorf("the ESP flash command was not program_esp: %v", err)
	}
	// program_esp writes an ELF or HEX at the addresses inside it, which on
	// an ESP32 are not flash offsets. ESP32 images are the build's .bin
	// files, each at its offset.
	for _, f := range []string{"app.elf", "app.hex"} {
		if _, err := esp.Flash(ctx, f, 0); err == nil || !strings.Contains(err.Error(), ".bin") {
			t.Errorf("flashing %s to an ESP32: %v", f, err)
		}
	}
}

// Espressif's OpenOCD names no registers in its target description for an
// Xtensa core (ESP32, -S2, -S3). The registers then come from its "reg"
// command, by their own names, not under the Arm names.
func TestXtensaRegistersComeFromOpenOCD(t *testing.T) {
	p, ctx := start(t, func(c *Config) {
		c.Interface, c.Target, c.ESP, c.RTT = "", "board/esp32s3-builtin.cfg", true, false
	})
	wait(t, p, StateReady)
	if _, err := p.Registers(ctx); err == nil {
		t.Fatal("registers were read from a running CPU")
	}
	if err := p.Halt(ctx); err != nil {
		t.Fatal(err)
	}
	regs, err := p.Registers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]uint64{}
	for _, r := range regs {
		got[r.Name] = r.Value
	}
	if _, ok := got["xpsr"]; ok {
		t.Errorf("Arm register names on an Xtensa core: %v", regs)
	}
	if _, ok := got["q0"]; ok {
		t.Errorf("a 128-bit register does not fit a value: %v", regs)
	}
	if got["pc"] != 0x1000 || got["a1"] != 1 || got["ps"] != 25 {
		t.Errorf("registers = %v", regs)
	}
	if err := p.WriteRegister(ctx, "a1", 0x3fc9e000); err != nil {
		t.Fatal(err)
	}
	regs, _ = p.Registers(ctx)
	for _, r := range regs {
		if r.Name == "a1" && r.Value != 0x3fc9e000 {
			t.Errorf("a1 = %#x after writing it", r.Value)
		}
	}
	for _, bad := range []string{"nosuch", "a1; shutdown", "[shutdown]"} {
		if err := p.WriteRegister(ctx, bad, 1); err == nil {
			t.Errorf("WriteRegister(%q) succeeded", bad)
		}
	}
	if s := p.Status(); s.State != StateReady {
		t.Errorf("after bad register names the probe is %s: %s", s.State, s.LastError)
	}
}

// OpenOCD answers a memory read that failed with zeros unless told to
// report it. A failed read must be an error, not memory full of zeros.
func TestAFailedReadIsAnError(t *testing.T) {
	p, ctx := start(t, nil)
	wait(t, p, StateReady)
	// The error says why, in OpenOCD's words, not only "E0E".
	if got, err := p.ReadMemory(ctx, 0x60000000, 4); err == nil || !strings.Contains(err.Error(), "Failed to read memory at 0x60000000") {
		t.Errorf("an address the chip cannot read gave %x, %v; want an error with OpenOCD's reason", got, err)
	}
	if _, err := p.ReadMemory(ctx, 0x20000010, 4); err != nil {
		t.Errorf("RAM of a running Arm chip: %v", err)
	}

	// An Xtensa core's memory is read only while it is halted.
	esp, ctx := start(t, func(c *Config) {
		c.Interface, c.Target, c.ESP, c.RTT = "", "board/esp32s3-builtin.cfg", true, false
	})
	wait(t, esp, StateReady)
	got, err := esp.ReadMemory(ctx, 0x20000010, 4)
	if err == nil || !strings.Contains(err.Error(), "halt") {
		t.Errorf("reading a running ESP32 = %x, %v; want an error that says to halt it", got, err)
	}
	if err := esp.Halt(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := esp.ReadMemory(ctx, 0x20000010, 4); err != nil {
		t.Errorf("reading a halted ESP32: %v", err)
	}
}

// OpenOCD describes primask and faultmask as 1 bit wide and control as 3
// bits. They are listed, and writing one keeps the connection: OpenOCD
// drops it when a register write has the wrong size.
func TestNarrowRegisters(t *testing.T) {
	p, ctx := start(t, nil)
	wait(t, p, StateReady)
	if err := p.Halt(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteRegister(ctx, "primask", 1); err != nil {
		t.Fatalf("write primask: %v\n%s", err, p.Log())
	}
	regs, err := p.Registers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]uint64{}
	for _, r := range regs {
		got[r.Name] = r.Value
	}
	for name, want := range map[string]uint64{"primask": 1, "control": 0, "faultmask": 0, "msp": 0x20040000} {
		if v, ok := got[name]; !ok || v != want {
			t.Errorf("%s = %#x (listed: %v), want %#x", name, v, ok, want)
		}
	}
	if st := p.Status(); st.State != StateReady {
		t.Errorf("after the writes: %+v\n%s", st, p.Log())
	}
}

// When OpenOCD drops benchhub's GDB connection, the probe does not stay
// "ready" with every operation failing on a dead socket: it says what
// happened, starts OpenOCD over, and then works again.
func TestALostConnectionIsNoticed(t *testing.T) {
	p, ctx := start(t, nil)
	wait(t, p, StateReady)
	_, err := p.Monitor(ctx, "fake_drop_gdb")
	if !errors.Is(err, ErrNotReady) || !strings.Contains(err.Error(), "lost the connection to OpenOCD") {
		t.Fatalf("the operation that lost the connection: %v", err)
	}
	if st := p.Status(); st.State == StateReady || !strings.Contains(st.LastError, "lost the connection") {
		t.Fatalf("after losing the connection: %+v", st)
	}
	if _, err := p.ReadMemory(ctx, 0x20000010, 4); !errors.Is(err, ErrNotReady) {
		t.Fatalf("the next operation: %v; want ErrNotReady", err)
	}
	wait(t, p, StateReady)
	if _, err := p.ReadMemory(ctx, 0x20000010, 4); err != nil {
		t.Fatalf("after OpenOCD started again: %v\n%s", err, p.Log())
	}
}

// Flash is programmed by Flash, not by memory writes: OpenOCD would answer
// OK while the chip ignored the write.
func TestFlashIsNotWrittenAsMemory(t *testing.T) {
	p, ctx := start(t, nil)
	wait(t, p, StateReady)
	if err := p.WriteMemory(ctx, 0x100, []byte{1, 2, 3, 4}); !errors.Is(err, gdbrsp.ErrFlashWrite) {
		t.Fatalf("a write to flash: %v; want ErrFlashWrite", err)
	}
	if err := p.WriteMemory(ctx, 0x20000100, []byte{1, 2, 3, 4}); err != nil {
		t.Fatalf("a write to RAM: %v", err)
	}
}
