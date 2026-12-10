//go:build !windows

package jlink

import (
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

const (
	appDevice = "nRF5340_xxAA_APP"
	netDevice = "nRF5340_xxAA_NET"
)

var netCore = Core{Name: "net", Device: netDevice}

// startCores starts a session per core on one fake J-Link: the main core
// is the nRF5340's application core, nrfutil is the fake one. change may
// alter the configuration before the sessions are made.
func startCores(t *testing.T, serial string, change func(cfg *Config), cores ...Core) ([]*Probe, context.Context, context.CancelFunc, chan struct{}) {
	t.Helper()
	dir := fakeTools(t)
	cfg := Config{ToolsDir: dir, Device: appDevice, Serial: serial, Nrfutil: dir}
	if change != nil {
		change(&cfg)
	}
	ps, err := NewCores(cfg, cores)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1+len(cores) {
		t.Fatalf("NewCores made %d sessions for %d cores", len(ps), 1+len(cores))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	left := make(chan struct{}, len(ps))
	for _, p := range ps {
		go func() { p.Run(ctx); left <- struct{}{} }()
	}
	go func() {
		for range ps {
			<-left
		}
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return ps, ctx, cancel, done
}

func fakeLog(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(fakejlink.LogPath())
	return string(b)
}

func expectRTT(t *testing.T, ctx context.Context, p *Probe, re string) {
	t.Helper()
	c := stream.NewConsole(stream.ConsoleOptions{Name: "rtt", Open: p.RTTOpener(), RetryInterval: 100 * time.Millisecond})
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go c.Run(cctx)
	ectx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if _, err := stream.Expect(ectx, c.Ring(), 0, regexp.MustCompile(re)); err != nil {
		t.Fatalf("no %q on RTT: %v", re, err)
	}
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCoresRunTogether(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateReady)
	expectRTT(t, ctx, ps[0], `app: tick \d+`)
	expectRTT(t, ctx, ps[1], `net: tick \d+`)
	log := fakeLog(t)
	for _, want := range []string{
		"gdbserver start device=" + appDevice + " if=SWD speed=4000 usb=000000123",
		"gdbserver start device=" + netDevice + " if=SWD speed=4000 usb=000000123",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("fake log lacks %q:\n%s", want, log)
		}
	}
	if st := ps[1].Status(); st.Device != netDevice {
		t.Fatalf("the net session's status: %+v", st)
	}
}

func TestHeldOffCoreFailsAlone(t *testing.T) {
	// change runs once startCores has set up the fake's state folder.
	ps, ctx, _, _ := startCores(t, "000000123", func(*Config) {
		if err := fakejlink.HoldOff(netDevice, true); err != nil {
			t.Fatal(err)
		}
	}, netCore)
	waitState(t, ps[0], StateReady)
	st := waitState(t, ps[1], StateError)
	if !strings.Contains(st.LastError, "Could not connect to target") {
		t.Fatalf("the held-off core's error: %+v", st)
	}
	time.Sleep(5 * time.Second)
	if st := ps[0].Status(); st.State != StateReady {
		t.Fatalf("the main core suffered from the held-off one: %+v", st)
	}
	expectRTT(t, ctx, ps[0], `app: tick \d+`)
	if err := fakejlink.HoldOff(netDevice, false); err != nil {
		t.Fatal(err)
	}
	waitState(t, ps[1], StateReady)
}

func TestFlashingOneCorePausesAll(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateReady)
	before, err := ps[0].ReadMemory(ctx, 0, 16)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ps[1].Flash(ctx, writeFile(t, "net.bin", "NET-FW"), 0x01000000)
	if err != nil || out != "000000123: Programmed" {
		t.Fatalf("flash the network core: %v\n%q", err, out)
	}
	log := fakeLog(t)
	if !strings.Contains(log, "core=Network") || strings.Contains(log, fakejlink.OverlapMark) {
		t.Fatalf("flashing the network core:\n%s", log)
	}
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateReady)
	if b, err := ps[1].ReadMemory(ctx, 0x01000000, 6); err != nil || string(b) != "NET-FW" {
		t.Fatalf("the network core's flash: %q %v", b, err)
	}
	if b, err := ps[0].ReadMemory(ctx, 0, 16); err != nil || string(b) != string(before) {
		t.Fatalf("the application core's flash changed: %q %v", b, err)
	}
}

func TestEraseWithCommanderPausesAll(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", func(c *Config) { c.Flasher = FlasherJLink }, netCore)
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateReady)
	if _, err := ps[0].Erase(ctx); err != nil {
		t.Fatal(err)
	}
	log := fakeLog(t)
	if strings.Contains(log, fakejlink.OverlapMark) || !strings.Contains(log, "commander device="+appDevice+" usb=000000123") {
		t.Fatalf("erasing with J-Link Commander:\n%s", log)
	}
	waitState(t, ps[1], StateReady)
}

func TestDebuggerOnAnyCoreRefusesFlash(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateReady)
	conn, release, err := ps[1].Attach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fw := writeFile(t, "app.bin", "APP-FW")
	if _, err := ps[0].Flash(ctx, fw, 0x2000); !errors.Is(err, ErrDebugger) {
		t.Fatalf("flash while a debugger has the other core: %v", err)
	}
	if _, err := ps[1].Erase(ctx); !errors.Is(err, ErrDebugger) {
		t.Fatalf("erase while a debugger has this core: %v", err)
	}
	release()
	waitState(t, ps[1], StateReady)
	if _, err := ps[0].Flash(ctx, fw, 0x2000); err != nil {
		t.Fatalf("flash after the debugger left: %v", err)
	}
}

func TestExtraCoresUseTheReportedSerial(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "", nil, netCore)
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateReady)
	if log := fakeLog(t); !strings.Contains(log, "device="+netDevice+" if=SWD speed=4000 usb="+fakejlink.Serial) {
		t.Fatalf("the network core's server did not select the probe:\n%s", log)
	}
	if _, err := ps[1].Flash(ctx, writeFile(t, "net.bin", "NET-FW"), 0x01000000); err != nil {
		t.Fatal(err)
	}
	if log := fakeLog(t); !strings.Contains(log, "sn="+fakejlink.Serial+" json=true core=Network") {
		t.Fatalf("nrfutil did not select the probe:\n%s", log)
	}
}

func TestFlashWaitsOnlyForTheFlashedCore(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", func(*Config) {
		_ = fakejlink.HoldOff(netDevice, true)
	}, netCore)
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateError)
	start := time.Now()
	if _, err := ps[0].Erase(ctx); err != nil {
		t.Fatalf("erase with the network core held off: %v", err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("erase took %v", d)
	}
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateError)
}

func TestFlashWhileACoreRetries(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", func(*Config) {
		_ = fakejlink.HoldOff(netDevice, true)
	}, netCore)
	waitState(t, ps[0], StateReady)
	for i := 0; i < 5; i++ {
		if _, err := ps[0].Erase(ctx); err != nil {
			t.Fatalf("erase %d: %v", i, err)
		}
	}
	if log := fakeLog(t); strings.Contains(log, fakejlink.OverlapMark) {
		t.Fatalf("a GDB server ran during a flash:\n%s", log)
	}
}

func TestExtraCoresWaitForTheSerialAndStillStop(t *testing.T) {
	// An unknown device fails before the server reports the probe's
	// serial number; a core held off would still report it.
	ps, _, cancel, done := startCores(t, "", func(c *Config) { c.Device = "UNKNOWN_CHIP" }, netCore)
	waitState(t, ps[0], StateError)
	time.Sleep(time.Second)
	if st := ps[1].Status(); st.State != StateStarting {
		t.Fatalf("the network core without a serial number: %+v", st)
	}
	if log := fakeLog(t); strings.Contains(log, "device="+netDevice) {
		t.Fatalf("the network core's server started without the probe's serial number:\n%s", log)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the sessions did not stop")
	}
}
