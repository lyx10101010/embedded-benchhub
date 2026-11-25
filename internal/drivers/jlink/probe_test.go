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
	for _, name := range []string{gdb, cmd} {
		if err := os.Symlink(exe, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(fakejlink.EnvMode, "1")
	t.Setenv(fakejlink.EnvState, t.TempDir())
	return dir
}

func startProbe(t *testing.T, device string) (*Probe, context.Context) {
	t.Helper()
	p, err := New(Config{ToolsDir: fakeTools(t), Device: device, Serial: "000000123"})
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

func TestRSPHelpers(t *testing.T) {
	if got := expandRLE([]byte("0* ")); got != "0000" {
		t.Fatalf("expandRLE = %q", got)
	}
	if v := decodeLE("78563412"); v != 0x12345678 {
		t.Fatalf("decodeLE = %x", v)
	}
	if s := encodeLE(0x12345678, 4); s != "78563412" {
		t.Fatalf("encodeLE = %s", s)
	}
}
