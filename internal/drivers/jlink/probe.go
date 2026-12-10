package jlink

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/gdbrsp"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/proc"
	"github.com/lyx10101010/embedded-benchhub/internal/firmware"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Config describes one probe and its target.
type Config struct {
	// ToolsDir is the J-Link software folder; empty searches for it.
	ToolsDir string
	// Device is the J-Link device name, for example "nRF54L10_M33".
	Device string
	// Interface is SWD (default) or JTAG.
	Interface string
	// Speed is the interface speed in kHz (default 4000).
	Speed int
	// Serial selects a probe by USB serial number when several are
	// attached.
	Serial string
	// RTTAddress pins the RTT control block address ("0x20000000") when the
	// automatic search does not find it.
	RTTAddress string
	// Flasher is the program that flashes and erases: FlasherJLink (J-Link
	// Commander), FlasherNrfutil (Nordic's nrfutil), or empty to use
	// nrfutil for Nordic chips when it is installed and J-Link Commander
	// otherwise.
	Flasher string
	// Nrfutil is the nrfutil program (or its folder); empty searches PATH.
	Nrfutil string
	// Logger receives start/stop messages; may be nil.
	Logger *slog.Logger
}

// Flashers.
const (
	FlasherJLink   = "jlink"
	FlasherNrfutil = "nrfutil"
)

// Probe states.
const (
	// StateDisconnected means Run is not running: the GDB Server is not
	// started and other programs may use the probe.
	StateDisconnected = "disconnected"
	StateStarting     = "starting"
	StateReady        = "ready"
	StateBusy         = "busy"
	StateError        = "error"
	// StateStandby is another core's session while the probe works on
	// the main core: no server runs for it, and the first operation on it
	// starts one (see NewCores).
	StateStandby = "standby"
)

// Run states of the target CPU, as far as benchhub knows.
const (
	RunRunning = "running"
	RunHalted  = "halted"
	RunUnknown = "unknown"
)

// Register is one CPU register.
type Register = gdbrsp.Register

// Status is a snapshot of a probe.
type Status struct {
	Driver    string `json:"driver"`
	Device    string `json:"device"`
	Interface string `json:"interface"`
	Serial    string `json:"serial,omitempty"`
	State     string `json:"state"`
	Run       string `json:"run"`
	Busy      string `json:"busy,omitempty"`
	LastError string `json:"last_error,omitempty"`
	// Software is the J-Link software in use, for example
	// "J-Link V8.58, C:\Program Files\SEGGER\JLink_V858".
	Software string `json:"software,omitempty"`
	// Flasher is the program that flashes and erases, for example
	// "nrfutil (C:\nordic\nrfutil.exe)".
	Flasher string `json:"flasher,omitempty"`
}

// Errors returned by probe operations.
var (
	ErrNotReady = errors.New("the J-Link is not connected")
	ErrRunning  = errors.New("the target is running; halt it first")
	// ErrDebugger means a person's debugger has the GDB Server.
	ErrDebugger = errors.New("a debugger is attached to the probe; it has the chip until it disconnects")
	// ErrHeldOff means the core is held off by the firmware of the main
	// core, so no session can reach it.
	ErrHeldOff = errors.New("the core is held off")
	// ErrCoreHalted means another core of the chip is halted: it keeps the
	// J-Link until it runs again, so that its halt is not lost.
	ErrCoreHalted = errors.New("the J-Link stays with a halted core")
	// ErrOtherCore means an operation marked Passive found the J-Link on
	// another core of the chip.
	ErrOtherCore = errors.New("the J-Link is working on another core")
	// ErrNoFirmware means benchhub erased the core and it has not been
	// flashed since, so no session may connect to it.
	ErrNoFirmware = errors.New("the core has no firmware")
	// ErrNoNrfutil means nrfutil was asked for but not found.
	ErrNoNrfutil = errors.New("nrfutil not found: install it from nordicsemi.com and run \"nrfutil install device\", or set its path in the device settings")
)

// Probe keeps a J-Link GDB Server running for one core of the chip behind
// a probe and performs operations through it. The sessions of one chip's
// cores share their link (see NewCores).
type Probe struct {
	cfg      Config
	core     string // "" for the main core
	link     *link
	gdbPort  int
	rttPort  int
	auxPorts [2]int

	opMu sync.Mutex // serializes operations, so flashing never overlaps them

	mu      sync.Mutex
	state   string
	run     string
	busy    string
	lastErr string
	sw      string     // see Status.Software
	flasher string     // see Status.Flasher
	log     *proc.Tail // the output of the GDB Server and the flasher over all their runs
	client  *gdbrsp.Client
	// debugger is set while a person's debugger has the GDB Server
	// instead of client.
	debugger bool
	paused   bool
	// noFirmware says why the core has no firmware, when benchhub erased
	// it and has not flashed it since; "" otherwise.
	noFirmware string
	idle       chan struct{} // closed while no server is running
	stop       chan struct{}
	wake       chan struct{}
}

// New prepares a probe for a single core; call Run to start it.
func New(cfg Config) (*Probe, error) {
	ps, err := NewCores(cfg, nil)
	if err != nil {
		return nil, err
	}
	return ps[0], nil
}

// newSession prepares the session of one core.
func newSession(cfg Config, core string, l *link) (*Probe, error) {
	if strings.TrimSpace(cfg.Device) == "" {
		return nil, errors.New("jlink: the device name is required, for example nRF54L10_M33")
	}
	if cfg.Interface == "" {
		cfg.Interface = "SWD"
	}
	if cfg.Speed <= 0 {
		cfg.Speed = 4000
	}
	switch cfg.Flasher {
	case "", FlasherJLink, FlasherNrfutil:
	default:
		return nil, fmt.Errorf("jlink: unknown flasher %q (use %s or %s)", cfg.Flasher, FlasherJLink, FlasherNrfutil)
	}
	ports, err := proc.FreePorts(4)
	if err != nil {
		return nil, err
	}
	idle := make(chan struct{})
	close(idle)
	return &Probe{
		cfg: cfg, core: core, link: l, gdbPort: ports[0], rttPort: ports[1], auxPorts: [2]int{ports[2], ports[3]},
		state: StateDisconnected, run: RunUnknown, log: &proc.Tail{Max: 64 << 10},
		idle: idle, stop: make(chan struct{}, 1), wake: make(chan struct{}, 1),
	}, nil
}

// Status returns a snapshot of the probe.
func (p *Probe) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Status{Driver: "jlink", Device: p.cfg.Device, Interface: p.cfg.Interface, Serial: p.cfg.Serial,
		State: p.state, Run: p.run, Busy: p.busy, LastError: p.lastErr, Software: p.sw, Flasher: p.flasher}
}

func (p *Probe) logInfo(msg string, args ...any) {
	if p.cfg.Logger != nil {
		p.cfg.Logger.Info(msg, append([]any{"device", p.cfg.Device, "core", p.name()}, args...)...)
	}
}

// Run keeps the GDB server running until ctx is cancelled, restarting it
// after failures and while flashing is not in progress.
func (p *Probe) Run(ctx context.Context) {
	l := p.link
	if p.core == "" {
		// A new connection starts with the main core, whichever core had
		// the probe before, and learns the probe's serial number again:
		// it may be another probe now.
		l.mu.Lock()
		l.active = p
		if p.cfg.Serial == "" && l.serial != "" {
			l.serial, l.serialKnown = "", make(chan struct{})
		}
		l.mu.Unlock()
	}
	p.mu.Lock()
	// Another core's session stands by until it gets the probe.
	p.state, p.lastErr, p.busy, p.paused = StateStarting, "", "", p.core != ""
	if p.paused {
		p.state = StateStandby
	}
	p.mu.Unlock()
	if p.core == "" && len(l.members) > 1 {
		gave := make(chan struct{})
		go func() {
			l.giveBack(ctx)
			close(gave)
		}()
		defer func() { <-gave }()
	}
	defer func() {
		p.mu.Lock()
		p.state, p.lastErr, p.busy, p.run, p.client = StateDisconnected, "", "", RunUnknown, nil
		p.mu.Unlock()
	}()
	for ctx.Err() == nil {
		// One hold of p.mu for both, so that pause either finds the new
		// idle channel or makes this loop wait: a server must never
		// start while a flasher has the probe.
		p.mu.Lock()
		paused := p.paused
		var idle chan struct{}
		if !paused {
			idle = make(chan struct{})
			p.idle = idle
		}
		p.mu.Unlock()
		if paused {
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
				continue
			}
		}
		wasReady, err := p.serveOnce(ctx)
		close(idle)
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		paused = p.paused
		if err != nil && !paused {
			p.state, p.lastErr = StateError, err.Error()
		}
		p.mu.Unlock()
		if paused {
			continue
		}
		if p.core != "" && wasReady {
			// Another core's server ended by itself, or its debugger left
			// and it could not be reached again. No new one starts without
			// an operation asking for it: the core may have just reset, and
			// J-Link would find it locked.
			l.endTurn(p)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		case <-time.After(3 * time.Second):
		}
	}
}

func (p *Probe) serverArgs() []string {
	args := []string{
		"-device", p.cfg.Device, "-if", p.cfg.Interface, "-speed", strconv.Itoa(p.cfg.Speed),
		"-port", strconv.Itoa(p.gdbPort), "-swoport", strconv.Itoa(p.auxPorts[0]),
		"-telnetport", strconv.Itoa(p.auxPorts[1]), "-RTTTelnetPort", strconv.Itoa(p.rttPort),
		"-nogui", "-noir", "-nohalt", "-LocalhostOnly", "1",
	}
	sn := p.cfg.Serial
	if p.core != "" {
		// The probe the main core's server found.
		sn = p.probeSerial()
	}
	if sn != "" {
		args = append(args, "-select", "USB="+sn)
	}
	return args
}

// serveOnce starts the GDB server, connects to it and waits until it exits,
// ctx ends or a pause is requested. wasReady tells whether the server got
// ready.
func (p *Probe) serveOnce(ctx context.Context) (wasReady bool, err error) {
	tools, err := FindTools(p.cfg.ToolsDir)
	if err != nil {
		return false, err
	}
	p.noteFlasher()
	if err := p.waitSerial(ctx); err != nil {
		return false, nil // stopped or cancelled; nothing failed
	}
	out := &proc.Tail{Max: 8 << 10} // this run's output, to explain failures
	args := p.serverArgs()
	fmt.Fprintf(p.log, "\n--- %s %s %s\n", time.Now().Format("2006-01-02 15:04:05"), tools.GDBServer, strings.Join(args, " "))
	cmd := exec.Command(tools.GDBServer, args...)
	w := io.MultiWriter(out, p.log)
	cmd.Stdout, cmd.Stderr = w, w
	proc.HideWindow(cmd)
	p.mu.Lock()
	p.state = StateStarting
	p.mu.Unlock()
	if err := proc.Start(cmd); err != nil {
		return false, fmt.Errorf("start J-Link GDB Server: %w", err)
	}
	// exited is closed when the server exits; waitErr holds why. A closed
	// channel can be waited on any number of times.
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	stopServer := func() {
		proc.Interrupt(cmd)
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	}

	client, err := p.connect(ctx, exited, func() error { return waitErr }, out)
	sw := p.noteSoftware(tools, out.String())
	// The server reports the probe's serial number before it connects to
	// the target, so a core that cannot be reached still tells it.
	p.noteSerial(out.String())
	if err != nil {
		stopServer()
		if errors.Is(err, errStopped) {
			return false, nil
		}
		if unknownDevice(out.String()) {
			return false, p.unknownDeviceErr(sw)
		}
		return false, err
	}
	if p.cfg.RTTAddress != "" {
		if _, err := client.Monitor("exec SetRTTAddr " + p.cfg.RTTAddress); err != nil {
			p.logInfo("could not set the RTT address", "error", err)
		}
	}
	// Leave the target running, as it was before benchhub connected.
	if _, err := client.Monitor("go"); err != nil {
		_ = client.Close()
		stopServer()
		return false, fmt.Errorf("resume target: %w", err)
	}
	p.mu.Lock()
	p.client, p.state, p.lastErr = client, StateReady, ""
	if p.run == RunUnknown || p.busy == "" {
		p.run = RunRunning
	}
	p.mu.Unlock()
	p.logInfo("J-Link connected", "serial", p.probeSerial())

	var result error
	select {
	case <-exited:
		result = fmt.Errorf("J-Link GDB Server stopped (%v): %s", waitErr, out.LastLines(3))
	case <-ctx.Done():
		p.letGo()
		stopServer()
	case <-p.stop:
		p.letGo()
		stopServer()
	}
	p.mu.Lock()
	// The client may have been replaced after a debugger left.
	client = p.client
	p.client = nil
	if p.state == StateReady {
		p.state = StateStarting
	}
	p.mu.Unlock()
	if client != nil {
		_ = client.Close()
	}
	return true, result
}

// letGo leaves the target the way it would be without a debugger before
// the GDB Server is stopped. On Windows the server can only be killed,
// which skips its own clean-up: the target stayed halted, with benchhub's
// breakpoints and watchpoints still set, and once one hit, nothing would
// let it run again. Resuming and detaching make the server take them out.
// Nothing is done while an operation, such as a flash, still runs.
func (p *Probe) letGo() {
	if !p.opMu.TryLock() {
		return
	}
	defer p.opMu.Unlock()
	p.mu.Lock()
	c := p.client
	p.client = nil
	p.mu.Unlock()
	if c == nil {
		return // a person's debugger has it, or it never connected
	}
	if _, err := c.Monitor("go"); err != nil {
		p.logInfo("could not resume the target before stopping", "error", err)
	}
	if err := c.Detach(); err != nil {
		p.logInfo("could not detach before stopping", "error", err)
	}
	_ = c.Close()
}

// Attach gives the GDB Server to a person's debugger. benchhub's own
// connection closes, since the server takes one debugger at a time, and
// every other operation fails with ErrDebugger until release is called.
// The returned connection speaks the GDB remote protocol.
func (p *Probe) Attach(ctx context.Context) (conn net.Conn, release func(), err error) {
	done, err := p.use(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer done()
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return nil, nil, err
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.gdbPort))
	p.mu.Lock()
	p.client, p.debugger = nil, true
	p.mu.Unlock()
	_ = c.Close()
	back := func() {
		// The server may need a moment to notice that the debugger left.
		var mine *gdbrsp.Client
		for try := 0; try < 50; try++ {
			if mine, err = gdbrsp.Dial(addr, time.Second); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		// The core keeps the probe for coreIdle after its debugger left.
		p.link.used()
		p.mu.Lock()
		p.debugger = false
		if p.state == StateReady {
			p.client = mine
			// The debugger left the CPU as its user chose.
			p.run = RunUnknown
		} else if mine != nil {
			_ = mine.Close()
		}
		p.mu.Unlock()
		if mine == nil {
			// Start over: the Run loop brings the server up again.
			select {
			case p.stop <- struct{}{}:
			default:
			}
		}
	}
	// The server listens again as soon as our connection is gone.
	for try := 0; ; try++ {
		if conn, err = net.DialTimeout("tcp", addr, time.Second); err == nil {
			break
		}
		if try == 20 || ctx.Err() != nil {
			back()
			return nil, nil, fmt.Errorf("the GDB Server did not take the debugger: %w", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var once sync.Once
	return conn, func() {
		once.Do(func() {
			_ = conn.Close()
			back()
		})
	}, nil
}

// connect waits for the server's GDB port and attaches to it.
func (p *Probe) connect(ctx context.Context, exited <-chan struct{}, waitErr func() error, out *proc.Tail) (*gdbrsp.Client, error) {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.gdbPort))
	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case <-exited:
			return nil, fmt.Errorf("J-Link GDB Server exited (%v): %s", waitErr(), out.LastLines(3))
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.stop:
			// Paused while the server still connects to the target, which
			// can take long on a core that does not answer.
			return nil, errStopped
		default:
		}
		c, err := gdbrsp.Dial(addr, time.Second)
		if err == nil {
			return c, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("J-Link GDB Server did not start: %s", out.LastLines(3))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// pause stops the server (for flashing, or for another core's turn) and
// waits until it is gone: two programs must never have the J-Link at once.
// Every step of stopping a server is bounded, the last one by killing it.
func (p *Probe) pause() {
	p.mu.Lock()
	p.paused = true
	idle := p.idle
	p.mu.Unlock()
	select {
	case p.stop <- struct{}{}:
	default:
	}
	select {
	case <-idle:
	case <-time.After(10 * time.Second):
		p.logInfo("still waiting for the J-Link GDB Server to stop")
		<-idle
	}
}

// unpause lets Run start the server again.
func (p *Probe) unpause() {
	p.mu.Lock()
	p.paused = false
	p.mu.Unlock()
	select {
	case <-p.stop:
	default:
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// turnWait is how long resume waits for a server to be ready.
var turnWait = 25 * time.Second

// resume lets Run start the server again and waits until it is ready. A
// server that fails once may just have found the J-Link still taken by the
// program before it, so Run's next try is waited for; a second failure is
// reported.
func (p *Probe) resume(ctx context.Context) error {
	p.unpause()
	deadline := time.Now().Add(turnWait)
	failed, inError := 0, false
	for {
		st := p.Status()
		if st.State == StateReady {
			return nil
		}
		if st.State == StateError && st.LastError != "" {
			if !inError {
				failed++
				inError = true
			}
			if failed >= 2 {
				return errors.New(st.LastError)
			}
		} else {
			inError = false
		}
		if st.State == StateDisconnected {
			return errors.New("the device was disconnected")
		}
		if time.Now().After(deadline) {
			return errors.New("the J-Link did not reconnect")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (p *Probe) ready() (*gdbrsp.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.debugger {
		return nil, ErrDebugger
	}
	if p.client == nil {
		if p.lastErr != "" {
			return nil, fmt.Errorf("%w: %s", ErrNotReady, p.lastErr)
		}
		return nil, ErrNotReady
	}
	return p.client, nil
}

func (p *Probe) setRun(r string) {
	p.mu.Lock()
	p.run = r
	p.mu.Unlock()
}

// Halt stops the CPU.
func (p *Probe) Halt(ctx context.Context) error {
	done, err := p.use(ctx)
	if err != nil {
		return err
	}
	defer done()
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return err
	}
	if _, err := c.Monitor("halt"); err != nil {
		return err
	}
	p.setRun(RunHalted)
	return nil
}

// Go resumes the CPU.
func (p *Probe) Go(ctx context.Context) error {
	done, err := p.use(ctx)
	if err != nil {
		return err
	}
	defer done()
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return err
	}
	if _, err := c.Monitor("go"); err != nil {
		return err
	}
	p.setRun(RunRunning)
	return nil
}

// Reset resets the CPU and leaves it halted at the reset vector when halt is
// set, otherwise running.
func (p *Probe) Reset(ctx context.Context, halt bool) error {
	done, err := p.use(ctx)
	if err != nil {
		return err
	}
	defer done()
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return err
	}
	if _, err := c.Monitor("reset"); err != nil {
		return err
	}
	if halt {
		p.setRun(RunHalted)
		return nil
	}
	if _, err := c.Monitor("go"); err != nil {
		return err
	}
	p.setRun(RunRunning)
	return nil
}

// ReadMemory reads n bytes at addr. On Cortex-M, J-Link reads memory in the
// background, so the CPU keeps running.
func (p *Probe) ReadMemory(ctx context.Context, addr uint64, n int) ([]byte, error) {
	done, err := p.use(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return nil, err
	}
	return c.ReadMemory(addr, n)
}

// WriteMemory writes data at addr (RAM or peripherals; flash is written by
// Flash).
func (p *Probe) WriteMemory(ctx context.Context, addr uint64, data []byte) error {
	done, err := p.use(ctx)
	if err != nil {
		return err
	}
	defer done()
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return err
	}
	return c.WriteMemory(addr, data)
}

// Registers reads the CPU registers; the target must be halted.
func (p *Probe) Registers(ctx context.Context) ([]Register, error) {
	done, err := p.use(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return nil, err
	}
	if p.Status().Run != RunHalted {
		return nil, ErrRunning
	}
	return c.Registers()
}

// WriteRegister sets a CPU register; the target must be halted.
func (p *Probe) WriteRegister(ctx context.Context, name string, value uint64) error {
	done, err := p.use(ctx)
	if err != nil {
		return err
	}
	defer done()
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return err
	}
	if p.Status().Run != RunHalted {
		return ErrRunning
	}
	return c.WriteRegister(name, value)
}

// Flash programs a .hex, .elf, .srec or .bin file (addr is used for .bin
// only), resets the target and starts it. It returns the flasher's output.
func (p *Probe) Flash(ctx context.Context, file string, addr uint64) (string, error) {
	kind, prog, err := p.pickFlasher()
	if err != nil {
		return "", err
	}
	if kind == FlasherNrfutil {
		// nrfutil takes Intel HEX; other formats are converted.
		hexFile, remove, err := firmware.HexFile(file, addr)
		if err != nil {
			return "", err
		}
		defer remove()
		args := append([]string{"device", "program", "--firmware", hexFile,
			"--options", "chip_erase_mode=ERASE_RANGES_TOUCHED_BY_FIRMWARE,reset=RESET_SYSTEM"}, p.nrfutilSelect()...)
		core := nrfutilCore(p.cfg.Device)
		job := flasherJob{prog: prog, args: append(append(args, core...), "--json"), format: nrfutilLog, again: noFamily, ran: p.flashed}
		if len(core) > 0 {
			// The application's firmware talks to this core (on the
			// nRF5340 its Bluetooth host to the controller here), and
			// would stay connected to the core's old run: restart it
			// too, the way west flash ends with a reset of the chip.
			job.then = [][]string{append(append([]string{"device", "reset"}, p.nrfutilSelect()...), "--json")}
			job.thenWhat = "restarting the application core"
		}
		log, err := p.offline(ctx, "flashing", RunRunning, job)
		if err != nil && protectedRE.MatchString(log) {
			// Flashing never recovers on its own: on the nRF5340 that
			// would erase the other core too.
			if len(nrfutilCore(p.cfg.Device)) > 0 {
				err = fmt.Errorf("%w; the core is read-back protected (APPROTECT): erasing the core recovers it (for the nRF5340's network core that erases both cores)", err)
			} else {
				err = fmt.Errorf("%w; the core is read-back protected (APPROTECT): erasing the core recovers it", err)
			}
		}
		return log, err
	}
	load := fmt.Sprintf("loadfile \"%s\"", file)
	if strings.EqualFold(filepath.Ext(file), ".bin") {
		load += fmt.Sprintf(" 0x%x", addr)
	}
	return p.commander(ctx, prog, "flashing", []string{"r", "h", load, "r", "g", "exit"}, RunRunning, p.flashed)
}

// flashed notes, after a flash that worked, that the core has firmware.
func (p *Probe) flashed(ok bool) {
	if ok {
		p.mu.Lock()
		p.noFirmware = ""
		p.mu.Unlock()
	}
}

// Erase erases the whole chip.
func (p *Probe) Erase(ctx context.Context) (string, error) {
	kind, prog, err := p.pickFlasher()
	if err != nil {
		return "", err
	}
	if kind == FlasherNrfutil {
		args := append([]string{"device", "erase", "--all"}, p.nrfutilSelect()...)
		args = append(args, nrfutilCore(p.cfg.Device)...)
		// Even an erase that failed may have erased some of it.
		return p.offline(ctx, "erasing", RunUnknown, flasherJob{prog: prog, args: append(args, "--json"), format: nrfutilLog,
			again: noFamily, instead: p.recoverProtected, ran: func(bool) { p.erased() }})
	}
	return p.commander(ctx, prog, "erasing", []string{"erase", "exit"}, RunUnknown, func(bool) { p.erased() })
}

// protectedRE matches nrfutil refusing a core whose access port is
// read-back protected (APPROTECT).
var protectedRE = regexp.MustCompile(`NotAvailableBecauseProtection|access port is protected`)

// recoverProtected turns an erase that nrfutil refused because the core is
// read-back protected into a recover, which erases the core and opens its
// access port. Recovering the nRF5340's network core erases both cores, so
// the application core is recovered after it, the order Nordic gives;
// otherwise its server could meet a locked core and J-Link would unlock it
// by erasing the whole chip again.
func (p *Probe) recoverProtected(log string) (note string, runs [][]string) {
	if !protectedRE.MatchString(log) {
		return "", nil
	}
	recoverCore := func(core []string) []string {
		args := append([]string{"device", "recover"}, p.nrfutilSelect()...)
		return append(append(args, core...), "--json")
	}
	core := nrfutilCore(p.cfg.Device)
	if len(core) == 0 {
		return "The core is read-back protected (APPROTECT), so it was recovered instead: erased, with its debug port opened.",
			[][]string{recoverCore(nil)}
	}
	return "The core is read-back protected (APPROTECT), so it was recovered instead. Recovering the network core erases both cores, so the application core was recovered after it.",
		[][]string{recoverCore(core), recoverCore(nil)}
}

// pickFlasher returns the flasher to use and its program.
func (p *Probe) pickFlasher() (kind, prog string, err error) {
	switch p.cfg.Flasher {
	case FlasherNrfutil:
		prog, err := findNrfutil(p.cfg.Nrfutil)
		return FlasherNrfutil, prog, err
	case "":
		if isNordic(p.cfg.Device) {
			if prog, err := findNrfutil(p.cfg.Nrfutil); err == nil {
				return FlasherNrfutil, prog, nil
			}
		}
	}
	tools, err := FindTools(p.cfg.ToolsDir)
	return FlasherJLink, tools.Commander, err
}

// noteFlasher records the flasher for Status.
func (p *Probe) noteFlasher() {
	var desc string
	switch kind, prog, err := p.pickFlasher(); {
	case err != nil:
		desc = "none: " + err.Error()
	case kind == FlasherNrfutil:
		desc = "nrfutil (" + prog + ")"
	default:
		desc = "J-Link Commander"
	}
	p.mu.Lock()
	p.flasher = desc
	p.mu.Unlock()
}

// isNordic tells whether a J-Link device name is a Nordic nRF chip.
func isNordic(device string) bool { return strings.HasPrefix(strings.ToLower(device), "nrf") }

// findNrfutil finds the nrfutil program: path (the program or its folder),
// otherwise on PATH.
func findNrfutil(path string) (string, error) {
	name := "nrfutil"
	if runtime.GOOS == "windows" {
		name = "nrfutil.exe"
	}
	if path != "" {
		for _, c := range []string{path, filepath.Join(path, name)} {
			if isFile(c) {
				return c, nil
			}
		}
		return "", fmt.Errorf("%w (looked for %s)", ErrNoNrfutil, path)
	}
	prog, err := proc.LookPath("nrfutil")
	if err != nil {
		return "", ErrNoNrfutil
	}
	return prog, nil
}

// nrfutilSelect picks the probe by serial number when one is known.
func (p *Probe) nrfutilSelect() []string {
	sn := p.probeSerial()
	if sn == "" {
		return nil
	}
	return []string{"--serial-number", sn}
}

// nrfutilCore picks the core nrfutil works on. Without --core it takes the
// application core of a multi-core chip, so a profile for the nRF5340's
// network core (J-Link device "nRF5340_xxAA_NET") would program and erase
// the wrong core; J-Link Commander gets the core from the device name.
func nrfutilCore(device string) []string {
	if strings.HasSuffix(strings.ToUpper(device), "_NET") {
		return []string{"--core", "Network"}
	}
	return nil
}

// commander runs a J-Link Commander script with the GDB server stopped.
func (p *Probe) commander(ctx context.Context, prog, what string, script []string, after string, ran func(ok bool)) (string, error) {
	f, err := os.CreateTemp("", "benchhub-*.jlink")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, _ = f.WriteString(strings.Join(script, "\n") + "\n")
	_ = f.Close()
	args := []string{"-device", p.cfg.Device, "-if", p.cfg.Interface, "-speed", strconv.Itoa(p.cfg.Speed),
		"-autoconnect", "1", "-ExitOnError", "1", "-NoGui", "1"}
	if sn := p.probeSerial(); sn != "" {
		args = append(args, "-USB", sn)
	}
	args = append(args, "-CommandFile", f.Name())
	log, err := p.offline(ctx, what, after, flasherJob{prog: prog, args: args, format: cleanLog, ran: ran})
	if err != nil && unknownDevice(log) {
		return log, p.unknownDeviceErr(p.Status().Software)
	}
	return log, err
}

// flasherRetryWait is how long offline waits before it runs a flasher a
// second time.
var flasherRetryWait = 2 * time.Second

var noFamilyRE = regexp.MustCompile(`(?i)unable to recognize the device|unknown device family`)

// noFamily tells whether nrfutil could not identify the chip. That happens
// now and then on its first contact after the GDB server let go of the
// probe, and the same run succeeds seconds later; a wrong chip or a dead
// board fails the second time too.
func noFamily(log string) bool { return noFamilyRE.MatchString(log) }

// flasherJob is what offline runs: prog, first with args.
type flasherJob struct {
	prog string
	args []string
	// format turns prog's output into the log.
	format func(string) string
	// again tells from the log of a failed run that it is worth one more
	// try after a short wait; nil for never.
	again func(log string) bool
	// instead gives, for a run that still failed, other runs to make in
	// its place, in order until one fails, and a note for the log.
	instead func(log string) (note string, runs [][]string)
	// ran, if set, is told whether the run (and those instead of it)
	// worked, before the runs in then.
	ran func(ok bool)
	// then are runs after a run that worked, in order until one fails;
	// thenWhat names them in an error.
	then     [][]string
	thenWhat string
}

// offline stops the GDB server of every core on the probe, runs the job
// and gives the probe back to the main core; it waits for the main core's
// server. The output, every run's, is kept for Log.
func (p *Probe) offline(ctx context.Context, what, after string, job flasherJob) (string, error) {
	prog, args, format, again, instead := job.prog, job.args, job.format, job.again, job.instead
	l := p.link
	l.turnMu.Lock()
	defer l.turnMu.Unlock()
	l.flashMu.Lock()
	defer l.flashMu.Unlock()
	// The only place that holds more than one opMu; always in the same
	// order, under flashMu.
	for _, m := range l.members {
		m.opMu.Lock()
	}
	defer func() {
		for _, m := range l.members {
			m.opMu.Unlock()
		}
	}()
	for _, m := range l.members {
		m.mu.Lock()
		dbg := m.debugger
		m.mu.Unlock()
		if dbg {
			// Pausing would cut the person's debugger off.
			return "", ErrDebugger
		}
	}
	for _, m := range l.members {
		busy := what
		if m != p {
			busy = what + " (core " + p.name() + ")"
		}
		m.mu.Lock()
		m.busy, m.state = busy, StateBusy
		m.mu.Unlock()
	}
	defer func() {
		for _, m := range l.members {
			m.mu.Lock()
			m.busy = ""
			m.mu.Unlock()
		}
	}()
	var paused sync.WaitGroup
	for _, m := range l.members {
		paused.Go(m.pause)
	}
	paused.Wait()

	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	run := func() (string, error) {
		cmd := exec.CommandContext(cctx, prog, args...)
		proc.HideWindow(cmd)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := proc.Run(cmd)
		log := format(out.String())
		fmt.Fprintf(p.log, "\n--- %s %s %s\n%s\n", time.Now().Format("2006-01-02 15:04:05"), prog, strings.Join(args, " "), log)
		p.logInfo("flasher finished", "program", filepath.Base(prog), "task", what, "error", err)
		return log, err
	}
	log, runErr := run()
	attempts := "" // set when prog ran twice
	if runErr != nil && again != nil && again(log) && cctx.Err() == nil {
		select {
		case <-time.After(flasherRetryWait):
		case <-cctx.Done():
		}
		first := log
		log, runErr = run()
		attempts = " on both attempts"
		log = fmt.Sprintf("First attempt:\n%s\n\nSecond attempt, %s later:\n%s", first, flasherRetryWait, log)
		if runErr == nil {
			log += "\n\nNote: " + what + " worked on the second attempt only. If this keeps happening, check the probe's cable and the board's supply."
			fmt.Fprintf(p.log, "%s worked on the second attempt only\n", what)
		}
	}
	if runErr != nil && instead != nil && cctx.Err() == nil {
		if note, runs := instead(log); len(runs) > 0 {
			attempts = ""
			for _, a := range runs {
				args = a // run reads args
				var out string
				out, runErr = run()
				log += "\n\n" + out
				if runErr != nil {
					break
				}
			}
			// Last, where a caller showing the output's tail sees it.
			log += "\n\n" + note
		}
	}
	if job.ran != nil {
		job.ran(runErr == nil)
	}
	var thenErr error
	if runErr == nil {
		for _, a := range job.then {
			args = a
			var out string
			out, thenErr = run()
			if out != "" {
				log += "\n\n" + out
			}
			if thenErr != nil {
				break
			}
		}
	}
	p.setRun(after)
	// The main core gets the probe back; the others stand by until they
	// are used. No server connects to them now, right after the flasher
	// reset the chip: a core whose firmware has not opened its debug port
	// yet, or that has none, would make J-Link unlock it by erasing the
	// chip.
	main := l.members[0]
	for _, m := range l.members[1:] {
		m.park()
	}
	if p != main {
		main.setRun(RunUnknown)
	}
	l.mu.Lock()
	l.active, l.lastUse = main, time.Now()
	l.mu.Unlock()
	resumeErr := main.resume(ctx)
	if runErr != nil {
		return log, fmt.Errorf("%s failed%s (%v): %s", what, attempts, runErr, proc.LastLines(log, 4))
	}
	if thenErr != nil {
		return log, fmt.Errorf("%s done, but %s failed (%v): %s", what, job.thenWhat, thenErr, proc.LastLines(log, 4))
	}
	if resumeErr != nil {
		return log, fmt.Errorf("%s done, but the J-Link did not reconnect: %w", what, resumeErr)
	}
	return log, nil
}

// cleanLog keeps the final state of lines redrawn with carriage returns
// (progress bars) and removes terminal escape sequences.
func cleanLog(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		parts := strings.Split(l, "\r")
		last := ""
		for j := len(parts) - 1; j >= 0; j-- {
			if strings.TrimSpace(parts[j]) != "" {
				last = parts[j]
				break
			}
		}
		lines[i] = stream.StripANSI([]byte(last))
	}
	return strings.Join(lines, "\n")
}

// nrfutilLog turns what nrfutil prints with --json into one line per
// finished task, such as "<probe serial number>: Programmed" (nrfutil names
// a task after the probe it runs on). Without --json nrfutil
// shows its progress only on a terminal and prints nothing through a pipe.
// Lines that are not nrfutil's JSON stay as they are.
func nrfutilLog(raw string) string {
	var out []string
	for _, line := range strings.Split(cleanLog(raw), "\n") {
		var msg struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &msg) != nil || msg.Type == "" {
			out = append(out, line)
			continue
		}
		if msg.Type != "task_end" {
			continue // task_begin and task_progress draw progress bars
		}
		var end struct {
			Task struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"task"`
			Message string `json:"message"`
			Result  string `json:"result"`
			Error   *struct {
				Code        json.RawMessage `json:"code"`
				Description string          `json:"description"`
			} `json:"error"`
		}
		if json.Unmarshal(msg.Data, &end) != nil {
			out = append(out, line)
			continue
		}
		what := cmp.Or(end.Task.Description, end.Task.Name, "nrfutil")
		if end.Result != "fail" && end.Error == nil {
			out = append(out, what+": "+cmp.Or(end.Message, end.Result, "done"))
			continue
		}
		s := what + " failed"
		if end.Message != "" {
			s += ": " + end.Message
		}
		if e := end.Error; e != nil {
			if e.Description != "" && e.Description != end.Message {
				s += ": " + e.Description
			}
			if len(e.Code) > 0 {
				s += " (error " + strings.Trim(string(e.Code), `"`) + ")"
			}
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

// Monitor runs a J-Link GDB Server monitor command, such as "regs" or
// "memU32 0x20000000", and returns its output.
func (p *Probe) Monitor(ctx context.Context, command string) (string, error) {
	done, err := p.use(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return "", err
	}
	out, err := c.Monitor(command)
	if err != nil {
		return out, err
	}
	if f := strings.Fields(strings.ToLower(command)); len(f) > 0 {
		switch f[0] {
		case "halt", "reset", "step", "si":
			p.setRun(RunHalted)
		case "go":
			p.setRun(RunRunning)
		}
	}
	return out, nil
}

// Log returns the recent output of the J-Link GDB Server, which logs what
// it does for each request, and of the flasher's runs; useful when an
// operation fails.
func (p *Probe) Log() string { return p.log.String() }

// RTTOpener opens the RTT console (channel 0) of the running server.
func (p *Probe) RTTOpener() stream.Opener {
	return func() (stream.Port, error) {
		if _, err := p.ready(); err != nil {
			return nil, err
		}
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p.rttPort)), 3*time.Second)
		if err != nil {
			return nil, fmt.Errorf("RTT: %w", err)
		}
		// Writing waits until the J-Link has had time to find the
		// firmware's control block; see rttSettle.
		return &rttPort{Conn: conn, nextSend: time.Now().Add(rttSettle)}, nil
	}
}

// rttPort is the RTT telnet connection; it drops the banner J-Link prints
// on every connection.
type rttPort struct {
	net.Conn
	wmu      sync.Mutex
	nextSend time.Time // when the firmware's buffer has room again
	head     []byte    // an incomplete line held back while filtering
	pending  []byte    // filtered output that did not fit the caller's buffer
	until    time.Time // the banner is filtered until then
	started  bool      // the banner is over
}

// The firmware's RTT down buffer is small: SEGGER's default, which Zephyr
// keeps, is 16 bytes, of which 15 can be used. The J-Link software drops
// what does not fit, so a command line written in one go arrived cut after
// 15 characters, without its Enter. Writes are therefore sent a few bytes
// at a time, with time for the firmware to take them (it polls about every
// 10 ms). That is about 250 bytes a second: slow for a file, fine for
// commands.
//
// The J-Link software accepts a connection to its RTT port before it has
// found the firmware's control block, and drops what is written until it
// has: a command sent as soon as the console opened never arrived. For an
// nRF54L10 the search took up to about 0.3 s, so a new connection takes
// input only after rttSettle.
const (
	rttChunk  = 8
	rttPause  = 30 * time.Millisecond
	rttSettle = time.Second
)

// Write sends p to the firmware in pieces that fit its RTT buffer.
func (r *rttPort) Write(p []byte) (int, error) {
	r.wmu.Lock()
	defer r.wmu.Unlock()
	for sent := 0; sent < len(p); {
		// The pause also separates one Write from the next: two quick
		// writes fill the buffer like one long one.
		if wait := time.Until(r.nextSend); wait > 0 {
			time.Sleep(wait)
		}
		n := min(rttChunk, len(p)-sent)
		if _, err := r.Conn.Write(p[sent : sent+n]); err != nil {
			return sent, err
		}
		sent += n
		// A single key waits only its share, so typing stays immediate.
		r.nextSend = time.Now().Add(rttPause * time.Duration(n) / rttChunk)
	}
	return len(p), nil
}

var bannerPrefixes = []string{"SEGGER J-Link", "J-Link ", "Process:"}

func isBanner(line string) bool {
	l := strings.TrimLeft(line, "\r")
	if strings.TrimSpace(l) == "" {
		return true // blank lines around the banner
	}
	for _, pre := range bannerPrefixes {
		if strings.HasPrefix(l, pre) {
			return true
		}
	}
	return false
}

// Read drops J-Link's greeting lines, which may arrive in several pieces,
// until the first other line or for at most 3 seconds.
func (r *rttPort) Read(b []byte) (int, error) {
	if len(r.pending) > 0 {
		n := copy(b, r.pending)
		r.pending = r.pending[n:]
		return n, nil
	}
	if r.started {
		return r.Conn.Read(b)
	}
	if r.until.IsZero() {
		r.until = time.Now().Add(3 * time.Second)
	}
	_ = r.Conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, 4096)
	n, err := r.Conn.Read(buf)
	_ = r.Conn.SetReadDeadline(time.Time{})
	var ne net.Error
	if err != nil && !(errors.As(err, &ne) && ne.Timeout()) {
		return 0, err
	}
	r.head = append(r.head, buf[:n]...)
	expired := time.Now().After(r.until)
	lines := strings.SplitAfter(string(r.head), "\n")
	r.head = nil
	var keep strings.Builder
	for i, l := range lines {
		if r.started || expired {
			keep.WriteString(l)
			continue
		}
		if i == len(lines)-1 && !strings.HasSuffix(l, "\n") {
			if len(l) < 512 {
				r.head = []byte(l) // wait for the rest of a possible banner line
				break
			}
		} else if isBanner(l) {
			continue
		}
		r.started = true
		keep.WriteString(l)
	}
	if expired {
		r.started = true
	}
	out := keep.String()
	n = copy(b, out)
	r.pending = []byte(out[n:])
	return n, nil
}

// tail keeps the last bytes written to it.
// serverVersionRE finds the version in the GDB Server's banner, such as
// "SEGGER J-Link GDB Server V8.58 Command Line Version".
var serverVersionRE = regexp.MustCompile(`J-Link GDB Server (V\d+\.\d+[a-z]?)`)

// noteSoftware records which J-Link software the server came from and
// returns it as Status.Software shows it.
func (p *Probe) noteSoftware(t Tools, output string) string {
	sw := t.Dir()
	if m := serverVersionRE.FindStringSubmatch(output); m != nil {
		sw = "J-Link " + m[1] + ", " + sw
	}
	p.mu.Lock()
	p.sw = sw
	p.mu.Unlock()
	return sw
}

var unknownDeviceRE = regexp.MustCompile(`(?i)unknown device|device .{0,80}is unknown`)

// unknownDevice tells whether the SEGGER output says the device name is not
// in its device list, which usually means the J-Link software is too old.
func unknownDevice(output string) bool { return unknownDeviceRE.MatchString(output) }

func (p *Probe) unknownDeviceErr(sw string) error {
	if sw == "" {
		sw = "the J-Link software"
	}
	return fmt.Errorf("%s does not know the device %q: install the latest J-Link software from segger.com, or check the name in J-Link Commander's device list",
		sw, p.cfg.Device)
}
