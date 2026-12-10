package target

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
)

// coreLog records which core each probe operation reached.
type coreLog struct {
	mu  sync.Mutex
	ops []string
}

func (l *coreLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ops = append(l.ops, s)
}

func (l *coreLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.ops, ", ")
}

// coreProbe is one core of fakeCores.
type coreProbe struct {
	name string
	log  *coreLog
}

func (p *coreProbe) Status() ProbeStatus { return ProbeStatus{State: "ready", Run: "running"} }
func (p *coreProbe) Halt(context.Context) error {
	p.log.add(p.name + " halt")
	return nil
}
func (p *coreProbe) Go(context.Context) error          { p.log.add(p.name + " go"); return nil }
func (p *coreProbe) Reset(context.Context, bool) error { p.log.add(p.name + " reset"); return nil }
func (p *coreProbe) ReadMemory(_ context.Context, _ uint64, n int) ([]byte, error) {
	p.log.add(p.name + " read")
	return make([]byte, n), nil
}
func (p *coreProbe) WriteMemory(context.Context, uint64, []byte) error   { return nil }
func (p *coreProbe) Registers(context.Context) ([]Register, error)       { return nil, nil }
func (p *coreProbe) WriteRegister(context.Context, string, uint64) error { return nil }
func (p *coreProbe) Monitor(context.Context, string) (string, error)     { return "", nil }
func (p *coreProbe) Log() string                                         { return p.name + " log" }
func (p *coreProbe) Flash(context.Context, string, uint64) (string, error) {
	p.log.add(p.name + " flash")
	return "ok", nil
}
func (p *coreProbe) Erase(context.Context) (string, error) {
	p.log.add(p.name + " erase")
	return "ok", nil
}
func (p *coreProbe) Attach(context.Context) (io.ReadWriteCloser, func(), error) {
	a, b := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, b) }()
	return a, func() { _ = b.Close() }, nil
}

// fakeCores is a probe with the cores main and net.
type fakeCores struct {
	coreProbe
	net *coreProbe
}

func newFakeCores() *fakeCores {
	l := &coreLog{}
	return &fakeCores{coreProbe: coreProbe{name: "main", log: l}, net: &coreProbe{name: "net", log: l}}
}

func (p *fakeCores) Status() ProbeStatus {
	return ProbeStatus{State: "ready", Run: "running", Cores: []CoreStatus{
		{Name: "main", State: "ready", Run: "running", RTT: "rtt"},
		{Name: "net", State: "ready", Run: "running", RTT: "rtt-net"},
	}}
}

func (p *fakeCores) Core(name string) (Probe, bool) {
	if name == "net" {
		return p.net, true
	}
	return nil, false
}

func (p *fakeCores) CoreNames() []string { return []string{MainCore, "net"} }

func TestProbeCoreLookup(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate})
	p := newFakeCores()
	tg.SetProbe(p)
	ctx := context.Background()
	mustAcquire(t, tg, owner)
	for _, core := range []string{"", "main", "net"} {
		if err := tg.ProbeHalt(ctx, owner, core); err != nil {
			t.Fatalf("halt %q: %v", core, err)
		}
	}
	if got := p.log.String(); got != "main halt, main halt, net halt" {
		t.Fatalf("operations reached %s", got)
	}
	err := tg.ProbeHalt(ctx, owner, "NET")
	if !errors.Is(err, ErrNoSuchCore) || !strings.Contains(err.Error(), "its cores are: main, net") {
		t.Fatalf("unknown core: %v", err)
	}
	if _, err := tg.ProbeLog(owner, "net"); err != nil {
		t.Fatal(err)
	}
	if log, _ := tg.ProbeLog(owner, "net"); log != "net log" {
		t.Fatalf("log of net: %q", log)
	}

	single := twoConsoleTarget(t, Access{})
	single.SetProbe(newSlowProbe())
	mustAcquire(t, single, owner)
	err = single.ProbeHalt(ctx, owner, "net")
	var nsc *NoSuchCoreError
	if !errors.As(err, &nsc) || !strings.Contains(err.Error(), "its cores are: main") {
		t.Fatalf("a core of a single-core probe: %v", err)
	}
	if err := single.CheckProbeCore("main"); err != nil {
		t.Fatalf("main of a single-core probe: %v", err)
	}
}

func TestProbeCoreDenials(t *testing.T) {
	ctx := context.Background()
	viewing := twoConsoleTarget(t, Access{Agents: LevelView})
	viewing.SetProbe(newFakeCores())
	if err := viewing.ProbeHalt(ctx, agentX, "net"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a viewer halted the net core: %v", err)
	}
	if _, err := viewing.ProbeReadMemory(ctx, agentX, "net", 0x1000, 4); err != nil {
		t.Fatalf("a viewer may read: %v", err)
	}
	if st, err := viewing.ProbeCoreStatus(agentX, "net"); err != nil || st.Name != "net" || st.RTT != "rtt-net" {
		t.Fatalf("a viewer's core status: %+v %v", st, err)
	}

	operating := twoConsoleTarget(t, Access{Agents: LevelOperate})
	p := newFakeCores()
	operating.SetProbe(p)
	mustAcquire(t, operating, agentX, "shell")
	addr := uint64(0x01000000)
	if _, err := operating.ProbeFlash(ctx, agentX, "net", "/tmp/net.bin", &addr, "net.bin"); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("flash on net while holding one console: %v", err)
	}
	if got := p.log.String(); got != "" {
		t.Fatalf("the probe was used: %s", got)
	}
}

func TestProbeEventsNameTheCore(t *testing.T) {
	tg := twoConsoleTarget(t, Access{})
	tg.SetProbe(newFakeCores())
	ctx := context.Background()
	mustAcquire(t, tg, owner)
	addr := uint64(0x01000000)
	if _, err := tg.ProbeFlash(ctx, owner, "net", "/tmp/app.hex", &addr, "app.hex"); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.ProbeErase(ctx, owner, "net"); err != nil {
		t.Fatal(err)
	}
	if err := tg.ProbeHalt(ctx, owner, "net"); err != nil {
		t.Fatal(err)
	}
	if err := tg.ProbeHalt(ctx, owner, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.ProbeErase(ctx, owner, "main"); err != nil {
		t.Fatal(err)
	}
	evs, _ := tg.Events().Since(0)
	var got []string
	for _, e := range evs {
		if e.Kind == "probe" {
			got = append(got, e.Detail)
		}
	}
	all := strings.Join(got, "\n")
	for _, want := range []string{"flashing app.hex on core net", "erased core net", "halted the CPU on core net", "halted the CPU\n", "erased the chip"} {
		if !strings.Contains(all+"\n", want) {
			t.Errorf("timeline lacks %q:\n%s", want, all)
		}
	}
	if !strings.Contains(all, "flashed app.hex in ") || !strings.Contains(all, " on core net") {
		t.Errorf("the flash's end does not name the core:\n%s", all)
	}
}

func TestDebuggerPerCore(t *testing.T) {
	tg := twoConsoleTarget(t, Access{})
	tg.SetProbe(newFakeCores())
	ctx := context.Background()
	tg.SetDebugPort("", 3331)
	tg.SetDebugPort("net", 4000)
	_, _, releaseMain, err := tg.AttachDebugger(ctx, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseMain()
	_, _, releaseNet, err := tg.AttachDebugger(ctx, owner, "net")
	if err != nil {
		t.Fatalf("a debugger on net while main has one: %v", err)
	}
	defer releaseNet()
	if _, _, _, err := tg.AttachDebugger(ctx, owner, "net"); !errors.Is(err, ErrDebugger) {
		t.Fatalf("a second debugger on net: %v", err)
	}
	st := tg.Status().Probe
	if st.GDBPort != 3331 || st.Debugger == "" {
		t.Fatalf("main's port and debugger: %+v", st)
	}
	if len(st.Cores) != 2 || st.Cores[1].GDBPort != 4000 || st.Cores[1].Debugger == "" || st.Cores[0].GDBPort != 3331 {
		t.Fatalf("the cores' ports and debuggers: %+v", st.Cores)
	}
	releaseNet()
	if st := tg.Status().Probe; st.Cores[1].Debugger != "" || st.Debugger == "" {
		t.Fatalf("after net's debugger left: %+v", st)
	}
}
