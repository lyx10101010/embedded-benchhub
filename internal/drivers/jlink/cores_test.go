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
	// Whatever a test does, the cores of one J-Link take turns: no two
	// servers, and no server during a flash.
	t.Cleanup(func() {
		if log := fakeLog(t); strings.Contains(log, fakejlink.OverlapMark) {
			t.Errorf("two programs had the J-Link at once:\n%s", log)
		}
	})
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

// quickTurns makes an idle core give the probe back to the main core
// after a moment, instead of coreIdle.
func quickTurns(t *testing.T) {
	t.Helper()
	old := coreIdle
	coreIdle = 300 * time.Millisecond
	t.Cleanup(func() { coreIdle = old })
}

// serverStarts counts the GDB servers started for device.
func serverStarts(t *testing.T, device string) int {
	t.Helper()
	return strings.Count(fakeLog(t), "gdbserver start device="+device+" ")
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

func TestOnlyTheMainCoreStarts(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	expectRTT(t, ctx, ps[0], `app: tick \d+`)
	if st := ps[1].Status(); st.State != StateStandby || st.Device != netDevice {
		t.Fatalf("the network core before anyone used it: %+v", st)
	}
	if n := serverStarts(t, netDevice); n != 0 {
		t.Fatalf("%d servers started for the network core", n)
	}
	if !strings.Contains(fakeLog(t), "gdbserver start device="+appDevice+" if=SWD speed=4000 usb=000000123") {
		t.Fatalf("fake log:\n%s", fakeLog(t))
	}
}

func TestACoreTakesTheProbeInTurn(t *testing.T) {
	quickTurns(t)
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	if _, err := ps[1].ReadMemory(ctx, 0x01000000, 4); err != nil {
		t.Fatalf("read the network core: %v", err)
	}
	if st := ps[1].Status(); st.State != StateReady {
		t.Fatalf("the network core during its turn: %+v", st)
	}
	if st := ps[0].Status(); st.State != StateBusy || !strings.Contains(st.Busy, "core net") {
		t.Fatalf("the main core during the network core's turn: %+v", st)
	}
	// Idle, the probe goes back to the main core.
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateStandby)
	expectRTT(t, ctx, ps[0], `app: tick \d+`)
	// The main core takes it back at once when it needs it.
	if err := ps[1].Halt(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ps[0].ReadMemory(ctx, 0, 4); err != nil {
		t.Fatalf("read the main core while the network core had the probe: %v", err)
	}
	if st := ps[1].Status(); st.State != StateStandby {
		t.Fatalf("the network core after the main core took the probe back: %+v", st)
	}
}

func TestHeldOffCoreIsRefused(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", func(*Config) {
		if err := fakejlink.HoldOff(netDevice, true); err != nil {
			t.Fatal(err)
		}
	}, netCore)
	waitState(t, ps[0], StateReady)
	_, err := ps[1].ReadMemory(ctx, 0x01000000, 4)
	if !errors.Is(err, ErrHeldOff) || !strings.Contains(err.Error(), "FORCEOFF") {
		t.Fatalf("read a held-off network core: %v", err)
	}
	if n := serverStarts(t, netDevice); n != 0 {
		t.Fatalf("a server started for the held-off network core")
	}
	if st := ps[0].Status(); st.State != StateReady || serverStarts(t, appDevice) != 1 {
		t.Fatalf("the main core was disturbed: %+v\n%s", st, fakeLog(t))
	}
	if err := fakejlink.HoldOff(netDevice, false); err != nil {
		t.Fatal(err)
	}
	if _, err := ps[1].ReadMemory(ctx, 0x01000000, 4); err != nil {
		t.Fatalf("read the network core once released: %v", err)
	}
}

func TestFlashingACoreLeavesItInStandby(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	before, err := ps[0].ReadMemory(ctx, 0, 16)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ps[1].Flash(ctx, writeFile(t, "net.bin", "NET-FW"), 0x01000000)
	if err != nil || out != "000000123: Programmed" {
		t.Fatalf("flash the network core: %v\n%q", err, out)
	}
	if !strings.Contains(fakeLog(t), "core=Network") {
		t.Fatalf("flashing the network core:\n%s", fakeLog(t))
	}
	// No server connects to the freshly reset network core on its own.
	if st := ps[1].Status(); st.State != StateStandby || serverStarts(t, netDevice) != 0 {
		t.Fatalf("the network core after its flash: %+v\n%s", st, fakeLog(t))
	}
	waitState(t, ps[0], StateReady)
	if b, err := ps[1].ReadMemory(ctx, 0x01000000, 6); err != nil || string(b) != "NET-FW" {
		t.Fatalf("the network core's flash: %q %v", b, err)
	}
	if b, err := ps[0].ReadMemory(ctx, 0, 16); err != nil || string(b) != string(before) {
		t.Fatalf("the application core's flash changed: %q %v", b, err)
	}
}

func TestFlashingTheMainCoreLeavesTheOthersAlone(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", func(c *Config) { c.Flasher = FlasherJLink }, netCore)
	waitState(t, ps[0], StateReady)
	if _, err := ps[0].Erase(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fakeLog(t), "commander device="+appDevice+" usb=000000123") {
		t.Fatalf("erasing with J-Link Commander:\n%s", fakeLog(t))
	}
	waitState(t, ps[0], StateReady)
	if st := ps[1].Status(); st.State != StateStandby || serverStarts(t, netDevice) != 0 {
		t.Fatalf("the network core after the main core's erase: %+v", st)
	}
}

func TestDebuggerKeepsTheTurn(t *testing.T) {
	quickTurns(t)
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	conn, release, err := ps[1].Attach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	time.Sleep(4 * coreIdle)
	if st := ps[1].Status(); st.State != StateReady {
		t.Fatalf("the network core lost its debugger's turn: %+v", st)
	}
	if _, err := ps[0].ReadMemory(ctx, 0, 4); !errors.Is(err, ErrDebugger) || !strings.Contains(err.Error(), "core net") {
		t.Fatalf("the main core while a debugger has the network core: %v", err)
	}
	fw := writeFile(t, "app.bin", "APP-FW")
	if _, err := ps[0].Flash(ctx, fw, 0x2000); !errors.Is(err, ErrDebugger) {
		t.Fatalf("flash while a debugger has the other core: %v", err)
	}
	release()
	waitState(t, ps[0], StateReady)
	waitState(t, ps[1], StateStandby)
	if _, err := ps[0].Flash(ctx, fw, 0x2000); err != nil {
		t.Fatalf("flash after the debugger left: %v", err)
	}
}

func TestExtraCoresUseTheReportedSerial(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "", nil, netCore)
	waitState(t, ps[0], StateReady)
	if _, err := ps[1].ReadMemory(ctx, 0x01000000, 4); err != nil {
		t.Fatal(err)
	}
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

func TestEraseWithTheNetworkCoreHeldOff(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", func(*Config) {
		_ = fakejlink.HoldOff(netDevice, true)
	}, netCore)
	waitState(t, ps[0], StateReady)
	start := time.Now()
	if _, err := ps[0].Erase(ctx); err != nil {
		t.Fatalf("erase with the network core held off: %v", err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("erase took %v", d)
	}
	waitState(t, ps[0], StateReady)
}

// On the bench the server sometimes cannot open the J-Link right after a
// flasher let it go; the session tries again, and the flash reports
// success, not a J-Link that "did not reconnect".
func TestFlashOutlastsAFailedServerStart(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	if err := fakejlink.FailServers(1); err != nil {
		t.Fatal(err)
	}
	if _, err := ps[0].Erase(ctx); err != nil {
		t.Fatalf("erase with one failed server start after it: %v", err)
	}
	if st := ps[0].Status(); st.State != StateReady {
		t.Fatalf("after the erase: %+v", st)
	}
}

func TestExtraCoresWaitForTheSerialAndStillStop(t *testing.T) {
	// An unknown device fails before the server reports the probe's
	// serial number.
	ps, ctx, cancel, done := startCores(t, "", func(c *Config) { c.Device = "UNKNOWN_CHIP" }, netCore)
	waitState(t, ps[0], StateError)
	if _, err := ps[1].ReadMemory(ctx, 0x01000000, 4); err == nil {
		t.Fatal("the network core was read while the main core cannot start")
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

// A board disconnected during another core's turn starts with the main
// core when it connects again, and never with two servers.
func TestReconnectStartsWithTheMainCore(t *testing.T) {
	dir := fakeTools(t)
	ps, err := NewCores(Config{ToolsDir: dir, Device: appDevice, Serial: "000000123", Nrfutil: dir}, []Core{netCore})
	if err != nil {
		t.Fatal(err)
	}
	run := func() (context.Context, func()) {
		ctx, cancel := context.WithCancel(context.Background())
		left := make(chan struct{}, len(ps))
		for _, p := range ps {
			go func() { p.Run(ctx); left <- struct{}{} }()
		}
		return ctx, func() {
			cancel()
			for range ps {
				<-left
			}
		}
	}
	ctx, stop := run()
	waitState(t, ps[0], StateReady)
	if _, err := ps[1].ReadMemory(ctx, 0x01000000, 4); err != nil {
		t.Fatal(err)
	}
	stop()
	_, stop = run()
	defer stop()
	waitState(t, ps[0], StateReady)
	time.Sleep(500 * time.Millisecond)
	if st := ps[1].Status(); st.State != StateStandby {
		t.Fatalf("the network core after reconnecting: %+v", st)
	}
	if log := fakeLog(t); strings.Contains(log, fakejlink.OverlapMark) {
		t.Fatalf("two servers after reconnecting:\n%s", log)
	}
}

// A read-back protected core cannot be erased or flashed; erasing it
// recovers it. Recovering the nRF5340's network core erases both cores,
// so the application core is recovered after it, the order Nordic gives.
func TestEraseRecoversAProtectedCore(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	if err := fakejlink.Protect(netDevice, true); err != nil {
		t.Fatal(err)
	}
	log, err := ps[1].Erase(ctx)
	if err != nil {
		t.Fatalf("erase the protected network core: %v", err)
	}
	if !strings.Contains(log, "read-back protected") || !strings.Contains(log, "both cores") {
		t.Fatalf("the erase does not say what it did:\n%s", log)
	}
	fl := fakeLog(t)
	net, app := strings.Index(fl, "nrfutil recover sn=000000123 json=true core=Network"), strings.LastIndex(fl, "nrfutil recover sn=000000123 json=true\n")
	if net < 0 || app < net {
		t.Fatalf("recover the network core, then the application core:\n%s", fl)
	}
	waitState(t, ps[0], StateReady)
	if _, err := ps[1].Flash(ctx, writeBin(t, "NET"), 0x01000000); err != nil {
		t.Fatalf("flash the network core after recovering it: %v", err)
	}
}

func TestEraseRecoversTheMainCoreAlone(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	if err := fakejlink.Protect(appDevice, true); err != nil {
		t.Fatal(err)
	}
	if _, err := ps[0].Erase(ctx); err != nil {
		t.Fatalf("erase the protected application core: %v", err)
	}
	if fl := fakeLog(t); strings.Count(fl, "nrfutil recover") != 1 || strings.Contains(fl, "recover sn=000000123 json=true core=Network") {
		t.Fatalf("recover only the application core:\n%s", fl)
	}
}

// Flashing never recovers on its own: that would erase the other core.
func TestFlashOnAProtectedCoreSaysHowToRecover(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	if err := fakejlink.Protect(netDevice, true); err != nil {
		t.Fatal(err)
	}
	_, err := ps[1].Flash(ctx, writeBin(t, "NET"), 0x01000000)
	if err == nil || !strings.Contains(err.Error(), "read-back protected") || !strings.Contains(err.Error(), "erasing the core recovers it") {
		t.Fatalf("flash the protected network core: %v", err)
	}
	if strings.Contains(fakeLog(t), "nrfutil recover") {
		t.Fatal("the flash recovered the core")
	}
}

func writeBin(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fw.bin")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The main core's firmware talks to the other cores (on the nRF5340 the
// Bluetooth host to the controller on the network core): flashing another
// core restarts the main core after it, the way west flash ends with a
// reset of the whole chip. Flashing the main core restarts only it; its
// firmware starts the others.
func TestFlashingACoreRestartsTheMainOne(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	if _, err := ps[1].Flash(ctx, writeBin(t, "NET"), 0x01000000); err != nil {
		t.Fatal(err)
	}
	fl := fakeLog(t)
	prog, reset := strings.Index(fl, "nrfutil program"), strings.Index(fl, "nrfutil reset sn=000000123\n")
	if prog < 0 || reset < prog || !strings.Contains(fl[prog:reset], "core=Network") {
		t.Fatalf("program the network core, then reset the application core:\n%s", fl)
	}
	waitState(t, ps[0], StateReady)
	before := strings.Count(fakeLog(t), "nrfutil reset")
	if _, err := ps[0].Flash(ctx, writeBin(t, "APP"), 0); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(fakeLog(t), "nrfutil reset"); n != before {
		t.Fatalf("flashing the main core ran %d more resets", n-before)
	}
}

func TestFlashingACoreReportsAFailedRestart(t *testing.T) {
	ps, ctx, _, _ := startCores(t, "000000123", nil, netCore)
	waitState(t, ps[0], StateReady)
	if err := fakejlink.FailReset(); err != nil {
		t.Fatal(err)
	}
	_, err := ps[1].Flash(ctx, writeBin(t, "NET"), 0x01000000)
	if err == nil || !strings.Contains(err.Error(), "flashing done, but restarting the application core failed") {
		t.Fatalf("flash with a failed restart: %v", err)
	}
	waitState(t, ps[0], StateReady)
}
