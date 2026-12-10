package target

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ProbeStatus is a snapshot of a debug probe.
type ProbeStatus struct {
	Driver    string `json:"driver"`
	Device    string `json:"device"`
	Interface string `json:"interface"`
	Serial    string `json:"serial,omitempty"`
	// State is starting, ready, busy or error.
	State string `json:"state"`
	// Run is the target CPU's state as far as benchhub knows: running,
	// halted or unknown.
	Run       string `json:"run"`
	Busy      string `json:"busy,omitempty"`
	LastError string `json:"last_error,omitempty"`
	// Software is the J-Link software in use: its version and folder.
	Software string `json:"software,omitempty"`
	// Flasher is the program that flashes and erases.
	Flasher string `json:"flasher,omitempty"`
	// GDBPort is the port on this machine where a person's GDB can attach
	// while the device is connected; 0 when there is none.
	GDBPort int `json:"gdb_port,omitempty"`
	// Debugger names who has a debugger attached, if anyone.
	Debugger string `json:"debugger,omitempty"`
	// Cores lists every core of a probe that reaches more than one, the
	// main core first; the fields above are the main core's. Absent for a
	// probe with one core.
	Cores []CoreStatus `json:"cores,omitempty"`
}

// MainCore names the probe's own core where a core name is needed. An
// empty core name means it too.
const MainCore = "main"

// CoreStatus is a snapshot of one core of a probe: the fields of
// ProbeStatus that differ between cores.
type CoreStatus struct {
	Name      string `json:"name"`
	Device    string `json:"device"`
	State     string `json:"state"`
	Run       string `json:"run"`
	Busy      string `json:"busy,omitempty"`
	LastError string `json:"last_error,omitempty"`
	Debugger  string `json:"debugger,omitempty"`
	GDBPort   int    `json:"gdb_port,omitempty"`
	// RTT names the console of the core's RTT channel, if it has one.
	RTT string `json:"rtt,omitempty"`
}

// MultiCore is a Probe that reaches more cores than its main one, such as
// a J-Link on an nRF5340. Probe's own methods act on the main core.
type MultiCore interface {
	// Core returns the probe of a core other than the main one; false
	// for an unknown name.
	Core(name string) (Probe, bool)
	// CoreNames lists the cores, MainCore first.
	CoreNames() []string
}

// NoSuchCoreError means a probe operation named a core the probe does not
// reach.
type NoSuchCoreError struct {
	Core  string
	Cores []string
}

func (e *NoSuchCoreError) Error() string {
	return fmt.Sprintf("no core %q on this probe; its cores are: %s", e.Core, strings.Join(e.Cores, ", "))
}

func (e *NoSuchCoreError) Unwrap() error { return ErrNoSuchCore }

// Register is one CPU register.
type Register struct {
	Name  string `json:"name"`
	Bits  int    `json:"bits"`
	Value uint64 `json:"value"`
}

// Probe is a debug probe resource: run control, memory, registers and
// flashing. Drivers implement it (see internal/drivers/jlink).
type Probe interface {
	Status() ProbeStatus
	Halt(ctx context.Context) error
	Go(ctx context.Context) error
	Reset(ctx context.Context, halt bool) error
	ReadMemory(ctx context.Context, addr uint64, n int) ([]byte, error)
	WriteMemory(ctx context.Context, addr uint64, data []byte) error
	Registers(ctx context.Context) ([]Register, error)
	WriteRegister(ctx context.Context, name string, value uint64) error
	// Flash programs a firmware file (addr is used for raw .bin files) and
	// starts it; Erase erases the chip. Both return the tool's output.
	Flash(ctx context.Context, file string, addr uint64) (string, error)
	Erase(ctx context.Context) (string, error)
	// Monitor passes a command to the probe's own command interpreter (for
	// J-Link, the GDB Server's monitor commands) and returns its output.
	Monitor(ctx context.Context, command string) (string, error)
	// Log returns the probe software's recent output.
	Log() string
	// Attach gives the probe's GDB server to a person's debugger and
	// returns the connection to it. Until release is called, every other
	// operation fails with ErrDebugger.
	Attach(ctx context.Context) (conn io.ReadWriteCloser, release func(), err error)
}

// Probe errors. Drivers wrap their errors with these so transports can
// report them consistently.
var (
	// ErrNoProbe means the target has no debug probe.
	ErrNoProbe = errors.New("this device has no debug probe")
	// ErrProbeNotReady means the probe is not connected (yet).
	ErrProbeNotReady = errors.New("the debug probe is not connected")
	// ErrDebugger means a person's debugger has the probe.
	ErrDebugger = errors.New("a debugger is attached to the probe; it has the chip until it disconnects")
	// ErrTargetRunning means the operation needs a halted CPU.
	ErrTargetRunning = errors.New("the CPU is running; halt it first")
	// ErrCoreHalted means another core of the chip is halted and keeps the
	// probe until it runs again.
	ErrCoreHalted = errors.New("the probe stays with a halted core")
	// ErrOtherCore means a Passive operation found the probe working on
	// another core of the chip.
	ErrOtherCore = errors.New("the probe is working on another core")
	// ErrNoSuchCore means a probe operation named a core the probe does
	// not reach; the error is a *NoSuchCoreError, which lists the cores.
	ErrNoSuchCore = errors.New("the probe has no such core")
	// ErrNoAddress means a raw .bin file came without the flash address
	// it goes to. Writing it at 0 would overwrite what is there, such as
	// an ESP32's bootloader.
	ErrNoAddress = errors.New("a .bin file holds no address: give the flash address it goes to, like \"0x10000\"")
)

// MaxMemoryRead caps one memory read.
const MaxMemoryRead = 64 << 10

// SetProbe attaches a probe to the target.
func (t *Target) SetProbe(p Probe) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.probe = p
}

// Probe returns the target's probe or ErrNoProbe.
func (t *Target) Probe() (Probe, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.probe == nil {
		return nil, ErrNoProbe
	}
	return t.probe, nil
}

// probeCore returns the probe of a core and its name for events: "" for
// the main core, which "" and MainCore both name.
func (t *Target) probeCore(core string) (Probe, string, error) {
	p, err := t.Probe()
	if err != nil {
		return nil, "", err
	}
	if core == "" || core == MainCore {
		return p, "", nil
	}
	mc, ok := p.(MultiCore)
	if !ok {
		return nil, "", &NoSuchCoreError{Core: core, Cores: []string{MainCore}}
	}
	if cp, ok := mc.Core(core); ok {
		return cp, core, nil
	}
	return nil, "", &NoSuchCoreError{Core: core, Cores: mc.CoreNames()}
}

// CheckProbeCore fails with a *NoSuchCoreError when the probe does not
// reach core, and with ErrNoProbe without a probe.
func (t *Target) CheckProbeCore(core string) error {
	_, _, err := t.probeCore(core)
	return err
}

// onCore is what an event adds for a core other than the main one.
func onCore(core string) string {
	if core == "" {
		return ""
	}
	return " on core " + core
}

// probeSession needs the whole board, because it acts on the whole chip:
// agents must hold it, people take it on the fly when nobody else holds
// any of it. It returns the core's probe and its name for events.
func (t *Target) probeSession(ctx context.Context, a Actor, core string) (Probe, string, context.Context, context.CancelFunc, error) {
	p, name, err := t.probeCore(core)
	if err != nil {
		return nil, "", nil, nil, err
	}
	if err := t.live(); err != nil {
		return nil, "", nil, nil, err
	}
	sctx, done, err := t.Session(ctx, a, "", a.Kind == KindHuman)
	if err != nil {
		return nil, "", nil, nil, err
	}
	// esptool has the chip in its loader; a halt or reset now breaks it.
	t.mu.Lock()
	f := t.flash
	t.mu.Unlock()
	if f.serial {
		done()
		return nil, "", nil, nil, fmt.Errorf("%w (%s); wait until it is done", ErrFlashing, f.what)
	}
	t.touch(a)
	return p, name, sctx, done, nil
}

func (t *Target) probeEvent(a Actor, format string, args ...any) {
	t.events.Add(Event{Kind: "probe", Actor: &a, Detail: fmt.Sprintf(format, args...)})
}

// ProbeHalt halts the CPU.
func (t *Target) ProbeHalt(ctx context.Context, a Actor, core string) error {
	p, name, sctx, done, err := t.probeSession(ctx, a, core)
	if err != nil {
		return err
	}
	defer done()
	if err := p.Halt(sctx); err != nil {
		return err
	}
	t.probeEvent(a, "halted the CPU%s", onCore(name))
	return nil
}

// ProbeGo resumes the CPU.
func (t *Target) ProbeGo(ctx context.Context, a Actor, core string) error {
	p, name, sctx, done, err := t.probeSession(ctx, a, core)
	if err != nil {
		return err
	}
	defer done()
	if err := p.Go(sctx); err != nil {
		return err
	}
	t.probeEvent(a, "resumed the CPU%s", onCore(name))
	return nil
}

// ProbeReset resets the CPU, leaving it halted if halt is set.
func (t *Target) ProbeReset(ctx context.Context, a Actor, core string, halt bool) error {
	p, name, sctx, done, err := t.probeSession(ctx, a, core)
	if err != nil {
		return err
	}
	defer done()
	if err := p.Reset(sctx, halt); err != nil {
		return err
	}
	if halt {
		t.probeEvent(a, "reset the CPU and halted it%s", onCore(name))
	} else {
		t.probeEvent(a, "reset the CPU%s", onCore(name))
	}
	return nil
}

type passiveKey struct{}

// Passive marks ctx for a probe operation that must not change what the
// probe works on: on a chip whose cores take turns on the probe, it fails
// with ErrOtherCore on a core that does not have the probe now.
func Passive(ctx context.Context) context.Context {
	return context.WithValue(ctx, passiveKey{}, true)
}

// IsPassive tells whether ctx was marked by Passive.
func IsPassive(ctx context.Context) bool { return ctx.Value(passiveKey{}) != nil }

// probeRead runs a read on a core. It needs view access to the whole
// board, unless the read would move the probe to that core from another:
// that pauses the other core's session (and the main core's RTT), so it
// needs the board, like an operation.
func probeRead[T any](t *Target, ctx context.Context, a Actor, core string, read func(Probe, context.Context) (T, error)) (T, error) {
	var none T
	if err := t.MayRead(a, ""); err != nil {
		return none, err
	}
	p, _, err := t.probeCore(core)
	if err != nil {
		return none, err
	}
	if err := t.live(); err != nil {
		return none, err
	}
	v, err := read(p, Passive(ctx))
	if !errors.Is(err, ErrOtherCore) {
		return v, err
	}
	p, _, sctx, done, serr := t.probeSession(ctx, a, core)
	if serr != nil {
		return none, fmt.Errorf("%w, since reading the core moves the J-Link: %v", serr, err)
	}
	defer done()
	return read(p, sctx)
}

// ProbeReadMemory reads memory (see probeRead for who may).
func (t *Target) ProbeReadMemory(ctx context.Context, a Actor, core string, addr uint64, n int) ([]byte, error) {
	return probeRead(t, ctx, a, core, func(p Probe, ctx context.Context) ([]byte, error) {
		if n <= 0 || n > MaxMemoryRead {
			return nil, fmt.Errorf("length must be 1 to %d bytes", MaxMemoryRead)
		}
		return p.ReadMemory(ctx, addr, n)
	})
}

// ProbeWriteMemory writes memory.
func (t *Target) ProbeWriteMemory(ctx context.Context, a Actor, core string, addr uint64, data []byte) error {
	if len(data) == 0 || len(data) > MaxMemoryRead {
		return fmt.Errorf("data must be 1 to %d bytes", MaxMemoryRead)
	}
	p, name, sctx, done, err := t.probeSession(ctx, a, core)
	if err != nil {
		return err
	}
	defer done()
	if err := p.WriteMemory(sctx, addr, data); err != nil {
		return err
	}
	t.probeEvent(a, "wrote %d bytes at 0x%08x%s", len(data), addr, onCore(name))
	return nil
}

// ProbeRegisters reads the CPU registers (the CPU must be halted; see
// probeRead for who may).
func (t *Target) ProbeRegisters(ctx context.Context, a Actor, core string) ([]Register, error) {
	return probeRead(t, ctx, a, core, func(p Probe, ctx context.Context) ([]Register, error) {
		return p.Registers(ctx)
	})
}

// ProbeWriteRegister sets a CPU register (the CPU must be halted).
func (t *Target) ProbeWriteRegister(ctx context.Context, a Actor, core, name string, value uint64) error {
	p, coreName, sctx, done, err := t.probeSession(ctx, a, core)
	if err != nil {
		return err
	}
	defer done()
	if err := p.WriteRegister(sctx, name, value); err != nil {
		return err
	}
	t.probeEvent(a, "set %s = 0x%x%s", strings.ToLower(name), value, onCore(coreName))
	return nil
}

// ProbeMonitor runs a probe command. It needs control: monitor commands can
// change the target.
func (t *Target) ProbeMonitor(ctx context.Context, a Actor, core, command string) (string, error) {
	p, name, sctx, done, err := t.probeSession(ctx, a, core)
	if err != nil {
		return "", err
	}
	defer done()
	out, err := p.Monitor(sctx, command)
	if err != nil {
		t.probeEvent(a, "monitor %s%s failed: %v", command, onCore(name), err)
		return out, err
	}
	t.probeEvent(a, "monitor %s%s", command, onCore(name))
	return out, nil
}

// ProbeLog returns the probe software's recent output. a needs view
// access to the whole board.
func (t *Target) ProbeLog(a Actor, core string) (string, error) {
	if err := t.MayRead(a, ""); err != nil {
		return "", err
	}
	p, _, err := t.probeCore(core)
	if err != nil {
		return "", err
	}
	return p.Log(), nil
}

// ProbeFlash programs a firmware file. label names it in the timeline. The
// operation is not cancelled if control is taken back meanwhile: stopping a
// flash halfway would leave the chip half-written.
func (t *Target) ProbeFlash(ctx context.Context, a Actor, core, file string, addr *uint64, label string) (string, error) {
	var at uint64
	switch {
	case addr != nil:
		at = *addr
	case strings.EqualFold(filepath.Ext(file), ".bin"):
		return "", ErrNoAddress
	}
	p, name, _, done, err := t.probeSession(ctx, a, core)
	if err != nil {
		return "", err
	}
	defer done()
	if label == "" {
		label = filepath.Base(file)
	}
	end, err := t.beginFlash("flashing "+label+onCore(name)+" through the debug probe", false)
	if err != nil {
		return "", err
	}
	defer end()
	t.probeEvent(a, "flashing %s%s", label, onCore(name))
	start := time.Now()
	out, err := p.Flash(context.WithoutCancel(ctx), file, at)
	if err != nil {
		t.probeEvent(a, "flashing %s%s failed: %v", label, onCore(name), err)
		return out, err
	}
	t.probeEvent(a, "flashed %s in %s%s", label, time.Since(start).Round(100*time.Millisecond), onCore(name))
	return out, nil
}

// ProbeErase erases the chip, or the flash of one of its cores.
func (t *Target) ProbeErase(ctx context.Context, a Actor, core string) (string, error) {
	p, name, _, done, err := t.probeSession(ctx, a, core)
	if err != nil {
		return "", err
	}
	defer done()
	end, err := t.beginFlash("erasing it"+onCore(name)+" through the debug probe", false)
	if err != nil {
		return "", err
	}
	defer end()
	out, err := p.Erase(context.WithoutCancel(ctx))
	if err != nil {
		t.probeEvent(a, "erase%s failed: %v", onCore(name), err)
		return out, err
	}
	if name != "" {
		t.probeEvent(a, "erased core %s", name)
	} else {
		t.probeEvent(a, "erased the chip")
	}
	return out, nil
}

// ProbeCoreStatus returns the status of one core of the probe. a needs
// view access to the whole board.
func (t *Target) ProbeCoreStatus(a Actor, core string) (CoreStatus, error) {
	if err := t.MayRead(a, ""); err != nil {
		return CoreStatus{}, err
	}
	_, name, err := t.probeCore(core)
	if err != nil {
		return CoreStatus{}, err
	}
	ps := t.Status().Probe
	if ps == nil {
		return CoreStatus{}, ErrNoProbe
	}
	want := cmp.Or(name, MainCore)
	for _, c := range ps.Cores {
		if c.Name == want {
			return c, nil
		}
	}
	// A probe with one core lists none; its status is the main core's.
	cs := CoreStatus{Name: MainCore, Device: ps.Device, State: ps.State, Run: ps.Run, Busy: ps.Busy,
		LastError: ps.LastError, Debugger: ps.Debugger, GDBPort: ps.GDBPort}
	if spec, ok := t.consoles[rttConsole]; ok && spec.Driver == rttConsole {
		cs.RTT = rttConsole
	}
	return cs, nil
}

// rttConsole is the name and the driver of a probe's RTT console.
const rttConsole = "rtt"

// SetDebugPort tells the status which port on this machine a person's GDB
// can attach to for a core ("" or MainCore for the main one); 0 means
// none.
func (t *Target) SetDebugPort(core string, port int) {
	if core == MainCore {
		core = ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if port == 0 {
		delete(t.debugPorts, core)
		return
	}
	if t.debugPorts == nil {
		t.debugPorts = map[string]int{}
	}
	t.debugPorts[core] = port
}

// AttachDebugger gives the probe to a person's own debugger, such as GDB:
// it returns the connection to the probe's GDB server. Attaching takes the
// whole board on the fly: only when nobody else holds any of it, even for
// someone who manages the board, who must take the whole board with
// Acquire first. While the debugger is attached the probe operations of
// everyone else fail with ErrDebugger.
//
// The returned context ends when the person loses control; the caller
// must then close the connection. release gives the probe back.
func (t *Target) AttachDebugger(ctx context.Context, a Actor, core string) (conn io.ReadWriteCloser, sctx context.Context, release func(), err error) {
	return t.attachDebugger(ctx, a, core, false, "")
}

// attachDebugger is AttachDebugger. With mustHold, a must hold the whole
// board already instead of taking it on the fly. where, when set, says in
// the timeline where the debugger came from. Each core takes its own
// debugger.
func (t *Target) attachDebugger(ctx context.Context, a Actor, core string, mustHold bool, where string) (conn io.ReadWriteCloser, sctx context.Context, release func(), err error) {
	if a.Kind != KindHuman {
		// Only people debug: an agent has the probe tools.
		return nil, nil, nil, fmt.Errorf("%w: only people attach a debugger; agents use the probe tools", ErrForbidden)
	}
	if err := t.mayOperate(a, ""); err != nil {
		return nil, nil, nil, err
	}
	p, name, err := t.probeCore(core)
	if err != nil {
		return nil, nil, nil, err
	}
	where += onCore(name)
	if err := t.live(); err != nil {
		return nil, nil, nil, err
	}
	t.mu.Lock()
	busy := t.debuggers[name] != ""
	t.mu.Unlock()
	if busy {
		return nil, nil, nil, ErrDebugger
	}
	if mustHold {
		if !t.Holds(a, "") {
			return nil, nil, nil, fmt.Errorf("%w of the whole board any more", ErrNotHolder)
		}
	} else if _, err := t.acquire(a, nil, false); err != nil {
		// On the fly: the whole board, only when nobody else holds any of it.
		return nil, nil, nil, err
	}
	sctx, done, err := t.Session(ctx, a, "", false)
	if err != nil {
		return nil, nil, nil, err
	}
	conn, give, err := p.Attach(sctx)
	if err != nil {
		done()
		return nil, nil, nil, err
	}
	t.mu.Lock()
	if t.debuggers == nil {
		t.debuggers = map[string]string{}
	}
	t.debuggers[name] = a.String()
	t.mu.Unlock()
	t.probeEvent(a, "attached a debugger%s", where)
	// A debug session is not an idle person.
	stop := make(chan struct{})
	go func() {
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				t.touch(a)
			case <-stop:
				return
			}
		}
	}()
	var once sync.Once
	return conn, sctx, func() {
		once.Do(func() {
			close(stop)
			give()
			done()
			t.mu.Lock()
			delete(t.debuggers, name)
			t.mu.Unlock()
			t.probeEvent(a, "detached the debugger%s", where)
		})
	}, nil
}

// ServeDebugger attaches a person's debugger, whose connection is client,
// to the probe and carries bytes both ways until either side closes, the
// person loses control or ctx ends. It closes client. A debugger turned
// away only sees its connection closed, so the refusal goes in the
// timeline, where the page's Activity shows it; when it names who holds
// a console, only those who may watch that console see it.
func (t *Target) ServeDebugger(ctx context.Context, a Actor, core string, client io.ReadWriteCloser) error {
	return t.serveDebugger(ctx, a, core, false, "", client)
}

// ServeLocalDebugger is ServeDebugger for the GDB port on this machine,
// which cannot tell who connects. The debugger attaches as the board's
// holder only when that is a person of this hub who holds the whole
// board, so that taking the board in the page and then starting GDB
// works. In every other case it attaches as local, which takes the board
// on the fly and so is refused while anyone else holds any of it: a
// program on this machine must not act in the name of an agent, of a
// user of another hub, or of someone who holds only a console.
func (t *Target) ServeLocalDebugger(ctx context.Context, local Actor, core string, client io.ReadWriteCloser) error {
	const where = " on this machine's GDB port"
	if h, ok := t.localDebugHolder(); ok {
		return t.serveDebugger(ctx, h, core, true, where, client)
	}
	return t.serveDebugger(ctx, local, core, false, where, client)
}

// localDebugHolder returns the holder of the whole board when it is a
// person of this hub.
func (t *Target) localDebugHolder() (Actor, bool) {
	c := t.Control()
	if c.Holder == nil || !c.Holder.IsOwner() {
		return Actor{}, false
	}
	return *c.Holder, true
}

func (t *Target) serveDebugger(ctx context.Context, a Actor, core string, mustHold bool, where string, client io.ReadWriteCloser) error {
	defer client.Close()
	server, sctx, release, err := t.attachDebugger(ctx, a, core, mustHold, where)
	if err != nil {
		e := Event{Kind: "probe", Actor: &a, Detail: "debugger refused: " + err.Error()}
		var held *HeldError
		if errors.As(err, &held) {
			e.Resources = []string{held.Resource}
		}
		t.events.Add(e)
		return err
	}
	defer release()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(server, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, server); done <- struct{}{} }()
	select {
	case <-done:
	case <-sctx.Done():
	}
	// Closing both ends stops the other copy.
	_ = client.Close()
	_ = server.Close()
	return nil
}
