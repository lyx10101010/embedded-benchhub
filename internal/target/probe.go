package target

import (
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
}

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

// probeSession needs the whole board, because it acts on the whole chip:
// agents must hold it, people take it on the fly when nobody else holds
// any of it.
func (t *Target) probeSession(ctx context.Context, a Actor) (Probe, context.Context, context.CancelFunc, error) {
	p, err := t.Probe()
	if err != nil {
		return nil, nil, nil, err
	}
	if err := t.live(); err != nil {
		return nil, nil, nil, err
	}
	sctx, done, err := t.Session(ctx, a, "", a.Kind == KindHuman)
	if err != nil {
		return nil, nil, nil, err
	}
	// esptool has the chip in its loader; a halt or reset now breaks it.
	t.mu.Lock()
	f := t.flash
	t.mu.Unlock()
	if f.serial {
		done()
		return nil, nil, nil, fmt.Errorf("%w (%s); wait until it is done", ErrFlashing, f.what)
	}
	t.touch(a)
	return p, sctx, done, nil
}

func (t *Target) probeEvent(a Actor, format string, args ...any) {
	t.events.Add(Event{Kind: "probe", Actor: &a, Detail: fmt.Sprintf(format, args...)})
}

// ProbeHalt halts the CPU.
func (t *Target) ProbeHalt(ctx context.Context, a Actor) error {
	p, sctx, done, err := t.probeSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	if err := p.Halt(sctx); err != nil {
		return err
	}
	t.probeEvent(a, "halted the CPU")
	return nil
}

// ProbeGo resumes the CPU.
func (t *Target) ProbeGo(ctx context.Context, a Actor) error {
	p, sctx, done, err := t.probeSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	if err := p.Go(sctx); err != nil {
		return err
	}
	t.probeEvent(a, "resumed the CPU")
	return nil
}

// ProbeReset resets the CPU, leaving it halted if halt is set.
func (t *Target) ProbeReset(ctx context.Context, a Actor, halt bool) error {
	p, sctx, done, err := t.probeSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	if err := p.Reset(sctx, halt); err != nil {
		return err
	}
	if halt {
		t.probeEvent(a, "reset the CPU and halted it")
	} else {
		t.probeEvent(a, "reset the CPU")
	}
	return nil
}

// ProbeReadMemory reads memory. a needs view access to the whole board.
func (t *Target) ProbeReadMemory(ctx context.Context, a Actor, addr uint64, n int) ([]byte, error) {
	if err := t.MayRead(a, ""); err != nil {
		return nil, err
	}
	p, err := t.Probe()
	if err != nil {
		return nil, err
	}
	if n <= 0 || n > MaxMemoryRead {
		return nil, fmt.Errorf("length must be 1 to %d bytes", MaxMemoryRead)
	}
	if err := t.live(); err != nil {
		return nil, err
	}
	return p.ReadMemory(ctx, addr, n)
}

// ProbeWriteMemory writes memory.
func (t *Target) ProbeWriteMemory(ctx context.Context, a Actor, addr uint64, data []byte) error {
	if len(data) == 0 || len(data) > MaxMemoryRead {
		return fmt.Errorf("data must be 1 to %d bytes", MaxMemoryRead)
	}
	p, sctx, done, err := t.probeSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	if err := p.WriteMemory(sctx, addr, data); err != nil {
		return err
	}
	t.probeEvent(a, "wrote %d bytes at 0x%08x", len(data), addr)
	return nil
}

// ProbeRegisters reads the CPU registers (the CPU must be halted). a
// needs view access to the whole board.
func (t *Target) ProbeRegisters(ctx context.Context, a Actor) ([]Register, error) {
	if err := t.MayRead(a, ""); err != nil {
		return nil, err
	}
	p, err := t.Probe()
	if err != nil {
		return nil, err
	}
	if err := t.live(); err != nil {
		return nil, err
	}
	return p.Registers(ctx)
}

// ProbeWriteRegister sets a CPU register (the CPU must be halted).
func (t *Target) ProbeWriteRegister(ctx context.Context, a Actor, name string, value uint64) error {
	p, sctx, done, err := t.probeSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	if err := p.WriteRegister(sctx, name, value); err != nil {
		return err
	}
	t.probeEvent(a, "set %s = 0x%x", strings.ToLower(name), value)
	return nil
}

// ProbeMonitor runs a probe command. It needs control: monitor commands can
// change the target.
func (t *Target) ProbeMonitor(ctx context.Context, a Actor, command string) (string, error) {
	p, sctx, done, err := t.probeSession(ctx, a)
	if err != nil {
		return "", err
	}
	defer done()
	out, err := p.Monitor(sctx, command)
	if err != nil {
		t.probeEvent(a, "monitor %s failed: %v", command, err)
		return out, err
	}
	t.probeEvent(a, "monitor %s", command)
	return out, nil
}

// ProbeLog returns the probe software's recent output. a needs view
// access to the whole board.
func (t *Target) ProbeLog(a Actor) (string, error) {
	if err := t.MayRead(a, ""); err != nil {
		return "", err
	}
	p, err := t.Probe()
	if err != nil {
		return "", err
	}
	return p.Log(), nil
}

// ProbeFlash programs a firmware file. label names it in the timeline. The
// operation is not cancelled if control is taken back meanwhile: stopping a
// flash halfway would leave the chip half-written.
func (t *Target) ProbeFlash(ctx context.Context, a Actor, file string, addr *uint64, label string) (string, error) {
	var at uint64
	switch {
	case addr != nil:
		at = *addr
	case strings.EqualFold(filepath.Ext(file), ".bin"):
		return "", ErrNoAddress
	}
	p, _, done, err := t.probeSession(ctx, a)
	if err != nil {
		return "", err
	}
	defer done()
	if label == "" {
		label = filepath.Base(file)
	}
	end, err := t.beginFlash("flashing "+label+" through the debug probe", false)
	if err != nil {
		return "", err
	}
	defer end()
	t.probeEvent(a, "flashing %s", label)
	start := time.Now()
	out, err := p.Flash(context.WithoutCancel(ctx), file, at)
	if err != nil {
		t.probeEvent(a, "flashing %s failed: %v", label, err)
		return out, err
	}
	t.probeEvent(a, "flashed %s in %s", label, time.Since(start).Round(100*time.Millisecond))
	return out, nil
}

// ProbeErase erases the chip.
func (t *Target) ProbeErase(ctx context.Context, a Actor) (string, error) {
	p, _, done, err := t.probeSession(ctx, a)
	if err != nil {
		return "", err
	}
	defer done()
	end, err := t.beginFlash("erasing it through the debug probe", false)
	if err != nil {
		return "", err
	}
	defer end()
	out, err := p.Erase(context.WithoutCancel(ctx))
	if err != nil {
		t.probeEvent(a, "erase failed: %v", err)
		return out, err
	}
	t.probeEvent(a, "erased the chip")
	return out, nil
}

// SetDebugPort tells the status which port on this machine a person's GDB
// can attach to; 0 means none.
func (t *Target) SetDebugPort(port int) {
	t.mu.Lock()
	t.debugPort = port
	t.mu.Unlock()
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
func (t *Target) AttachDebugger(ctx context.Context, a Actor) (conn io.ReadWriteCloser, sctx context.Context, release func(), err error) {
	return t.attachDebugger(ctx, a, false, "")
}

// attachDebugger is AttachDebugger. With mustHold, a must hold the whole
// board already instead of taking it on the fly. where, when set, says in
// the timeline where the debugger came from.
func (t *Target) attachDebugger(ctx context.Context, a Actor, mustHold bool, where string) (conn io.ReadWriteCloser, sctx context.Context, release func(), err error) {
	if a.Kind != KindHuman {
		// Only people debug: an agent has the probe tools.
		return nil, nil, nil, fmt.Errorf("%w: only people attach a debugger; agents use the probe tools", ErrForbidden)
	}
	if err := t.mayOperate(a, ""); err != nil {
		return nil, nil, nil, err
	}
	p, err := t.Probe()
	if err != nil {
		return nil, nil, nil, err
	}
	if err := t.live(); err != nil {
		return nil, nil, nil, err
	}
	t.mu.Lock()
	busy := t.debugger != ""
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
	t.debugger = a.String()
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
			t.debugger = ""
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
func (t *Target) ServeDebugger(ctx context.Context, a Actor, client io.ReadWriteCloser) error {
	return t.serveDebugger(ctx, a, false, "", client)
}

// ServeLocalDebugger is ServeDebugger for the GDB port on this machine,
// which cannot tell who connects. The debugger attaches as the board's
// holder only when that is a person of this hub who holds the whole
// board, so that taking the board in the page and then starting GDB
// works. In every other case it attaches as local, which takes the board
// on the fly and so is refused while anyone else holds any of it: a
// program on this machine must not act in the name of an agent, of a
// user of another hub, or of someone who holds only a console.
func (t *Target) ServeLocalDebugger(ctx context.Context, local Actor, client io.ReadWriteCloser) error {
	const where = " on this machine's GDB port"
	if h, ok := t.localDebugHolder(); ok {
		return t.serveDebugger(ctx, h, true, where, client)
	}
	return t.serveDebugger(ctx, local, false, where, client)
}

// localDebugHolder returns the holder of the whole board when it is a
// person of this hub.
func (t *Target) localDebugHolder() (Actor, bool) {
	c := t.Control()
	if c.Holder == nil || c.Holder.Kind != KindHuman || c.Holder.Origin != "" {
		return Actor{}, false
	}
	return *c.Holder, true
}

func (t *Target) serveDebugger(ctx context.Context, a Actor, mustHold bool, where string, client io.ReadWriteCloser) error {
	defer client.Close()
	server, sctx, release, err := t.attachDebugger(ctx, a, mustHold, where)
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
