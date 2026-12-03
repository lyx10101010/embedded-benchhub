// Package openocd drives debug probes through OpenOCD: ST-Link, CMSIS-DAP,
// the USB-JTAG built into ESP32 chips and whatever else OpenOCD has an
// interface script for. benchhub ships no OpenOCD; it runs the one that is
// installed, as a GDB server, and talks the GDB remote protocol to it.
package openocd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/gdbrsp"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/proc"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Config describes one probe and its target.
type Config struct {
	// Program is the OpenOCD program or its folder; empty searches PATH.
	// ESP32 chips need Espressif's build (openocd-esp32).
	Program string
	// Interface is the adapter's script, for example "interface/stlink.cfg".
	Interface string
	// Target is the chip's script, for example "target/stm32f4x.cfg". A
	// board script ("board/esp32c3-builtin.cfg") names both; then
	// Interface is empty.
	Target string
	// Serial selects an adapter by serial number when several are
	// attached.
	Serial string
	// Speed is the adapter speed in kHz; 0 leaves the script's default.
	Speed int
	// Commands are extra OpenOCD commands, run before "init".
	Commands []string
	// ResetOnConnect resets and runs the chip each time OpenOCD has
	// started, instead of letting the CPU it halted run on. Some chips'
	// firmware does not survive OpenOCD connecting: on an RP2350,
	// OpenOCD's flash probe turns off the coprocessors the firmware uses.
	ResetOnConnect bool
	// RTT turns on the RTT server for channel 0.
	RTT bool
	// RTTAddress and RTTSize say where to look for the RTT control block
	// (default: 64 KiB from 0x20000000).
	RTTAddress string
	RTTSize    string
	// ESP uses the commands of Espressif's OpenOCD for flashing.
	ESP bool
	// Logger receives start/stop messages; may be nil.
	Logger *slog.Logger
}

// Probe states and CPU run states, as in the J-Link driver.
const (
	StateDisconnected = "disconnected"
	StateStarting     = "starting"
	StateReady        = "ready"
	StateBusy         = "busy"
	StateError        = "error"

	RunRunning = "running"
	RunHalted  = "halted"
	RunUnknown = "unknown"
)

// Status is a snapshot of a probe.
type Status struct {
	Interface string
	Target    string
	Serial    string
	State     string
	Run       string
	Busy      string
	LastError string
	// Software is the OpenOCD in use: its version line and program.
	Software string
}

// Register is one CPU register.
type Register = gdbrsp.Register

// Errors returned by probe operations.
var (
	ErrNotReady = errors.New("the debug probe is not connected")
	// ErrDebugger means a person's debugger has the GDB server.
	ErrDebugger = errors.New("a debugger is attached to the probe; it has the chip until it disconnects")
	// ErrRunning means the operation needs a halted CPU.
	ErrRunning = errors.New("the CPU is running; halt it first")
	// ErrNotFound means no OpenOCD program was found.
	ErrNotFound = errors.New("OpenOCD not found: install it and make sure \"openocd\" runs from a new command prompt, or set its path in the device's settings")
)

// Probe keeps an OpenOCD running for one probe and performs operations
// through it.
type Probe struct {
	cfg     Config
	gdbPort int
	rttPort int

	opMu sync.Mutex // serializes operations

	mu       sync.Mutex
	state    string
	run      string
	busy     string
	lastErr  string
	sw       string
	log      *proc.Tail
	client   *gdbrsp.Client
	debugger bool
	stop     chan struct{}
	// rttOn is set once "rtt start" found the firmware's control block.
	rttOn bool
	// rttKick asks for the control block to be looked for again.
	rttKick chan struct{}
}

// New prepares a probe; call Run to start it.
func New(cfg Config) (*Probe, error) {
	cfg.Interface, cfg.Target = strings.TrimSpace(cfg.Interface), strings.TrimSpace(cfg.Target)
	if cfg.Target == "" {
		return nil, errors.New("openocd: the target script is required, for example target/stm32f4x.cfg")
	}
	for _, c := range append([]string{cfg.Interface, cfg.Target, cfg.Serial}, cfg.Commands...) {
		if strings.ContainsAny(c, "\r\n") {
			return nil, errors.New("openocd: a setting contains a line break")
		}
	}
	ports, err := proc.FreePorts(2)
	if err != nil {
		return nil, err
	}
	return &Probe{cfg: cfg, gdbPort: ports[0], rttPort: ports[1], state: StateDisconnected, run: RunUnknown,
		log: &proc.Tail{Max: 64 << 10}, stop: make(chan struct{}, 1), rttKick: make(chan struct{}, 1)}, nil
}

// Status returns a snapshot of the probe.
func (p *Probe) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Status{Interface: p.cfg.Interface, Target: p.cfg.Target, Serial: p.cfg.Serial,
		State: p.state, Run: p.run, Busy: p.busy, LastError: p.lastErr, Software: p.sw}
}

// Log returns OpenOCD's recent output.
func (p *Probe) Log() string { return p.log.String() }

func (p *Probe) logInfo(msg string, args ...any) {
	if p.cfg.Logger != nil {
		p.cfg.Logger.Info(msg, append([]any{"target", p.cfg.Target}, args...)...)
	}
}

// find returns the OpenOCD program to run.
func (p *Probe) find() (string, error) {
	names := []string{"openocd", "openocd.exe"}
	if dir := strings.TrimSpace(p.cfg.Program); dir != "" {
		if path, err := exec.LookPath(dir); err == nil {
			return path, nil
		}
		for _, sub := range []string{"", "bin"} {
			for _, n := range names {
				if path, err := exec.LookPath(filepath.Join(dir, sub, n)); err == nil {
					return path, nil
				}
			}
		}
		return "", fmt.Errorf("%w (looked at %s)", ErrNotFound, dir)
	}
	if path, err := exec.LookPath("openocd"); err == nil {
		return path, nil
	}
	return "", ErrNotFound
}

// args builds OpenOCD's command line. Everything that could open the probe
// to the network is turned off: OpenOCD's ports have no login.
func (p *Probe) args() []string {
	var a []string
	script := func(s string) {
		if s != "" {
			a = append(a, "-f", filepath.ToSlash(s))
		}
	}
	cmd := func(c string) { a = append(a, "-c", c) }
	cmd("bindto 127.0.0.1")
	cmd("gdb_port " + strconv.Itoa(p.gdbPort))
	cmd("telnet_port disabled")
	cmd("tcl_port disabled")
	// Without it OpenOCD answers a memory read that failed with zeros,
	// which look like memory. The old name works in every OpenOCD.
	cmd("gdb_report_data_abort enable")
	script(p.cfg.Interface)
	if p.cfg.Serial != "" {
		cmd("adapter serial " + p.cfg.Serial)
	}
	script(p.cfg.Target)
	if p.cfg.Speed > 0 {
		cmd("adapter speed " + strconv.Itoa(p.cfg.Speed))
	}
	for _, c := range p.cfg.Commands {
		if c = strings.TrimSpace(c); c != "" {
			cmd(c)
		}
	}
	cmd("init")
	if p.cfg.RTT {
		// "rtt start" is not given here: without a control block, as on a
		// new board, it fails and OpenOCD exits, and then no firmware
		// could be flashed. findRTT runs it once OpenOCD is up.
		cmd(p.rttSetup())
		cmd(fmt.Sprintf("rtt server start %d 0", p.rttPort))
	}
	return a
}

// rttSetup is the command that says where to look for the RTT control
// block. Running it again makes the next "rtt start" search anew.
func (p *Probe) rttSetup() string {
	addr, size := p.cfg.RTTAddress, p.cfg.RTTSize
	if addr == "" {
		addr = "0x20000000"
	}
	if size == "" {
		size = "0x10000"
	}
	return fmt.Sprintf(`rtt setup %s %s "SEGGER RTT"`, addr, size)
}

// rttWaits are the pauses between searches for the control block after a
// connection, a flash or a reset: firmware sets it up soon after it starts.
var rttWaits = []time.Duration{0, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

// findRTT starts RTT whenever asked to, trying a few times, until done.
func (p *Probe) findRTT(done <-chan struct{}) {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	left := 0
	for {
		select {
		case <-done:
			return
		case <-p.rttKick:
			left = len(rttWaits)
			timer.Reset(rttWaits[0])
		case <-timer.C:
			if p.startRTT() {
				left = 0
				continue
			}
			if left--; left > 0 {
				timer.Reset(rttWaits[len(rttWaits)-left])
			}
		}
	}
}

// kickRTT asks findRTT to look for the control block, unless RTT runs.
func (p *Probe) kickRTT() {
	if !p.cfg.RTT {
		return
	}
	p.mu.Lock()
	on := p.rttOn
	p.mu.Unlock()
	if on {
		return
	}
	select {
	case p.rttKick <- struct{}{}:
	default:
	}
}

// startRTT runs "rtt start" and reports whether RTT runs. A busy probe
// counts as a miss: the operation keeping it busy asks again after.
func (p *Probe) startRTT() bool {
	p.mu.Lock()
	on := p.rttOn
	p.mu.Unlock()
	if on {
		return true
	}
	if !p.opMu.TryLock() {
		return false
	}
	defer p.opMu.Unlock()
	out, err := p.command("rtt start", "")
	if err != nil {
		return false
	}
	p.mu.Lock()
	p.rttOn = true
	p.mu.Unlock()
	p.logInfo("RTT started", "openocd", strings.TrimSpace(out))
	return true
}

// restartRTT makes OpenOCD forget the control block after the firmware
// changed, as the new one may keep it elsewhere. The caller holds opMu.
func (p *Probe) restartRTT() {
	if !p.cfg.RTT {
		return
	}
	p.mu.Lock()
	on := p.rttOn
	p.rttOn = false
	p.mu.Unlock()
	if on {
		_, _ = p.command("rtt stop", "")
	}
	_, _ = p.command(p.rttSetup(), "")
}

// Run keeps OpenOCD running until ctx is cancelled, restarting it after
// failures.
func (p *Probe) Run(ctx context.Context) {
	p.mu.Lock()
	p.state, p.lastErr = StateStarting, ""
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.state, p.lastErr, p.run, p.client = StateDisconnected, "", RunUnknown, nil
		p.mu.Unlock()
	}()
	for ctx.Err() == nil {
		err := p.serveOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			p.mu.Lock()
			p.state, p.lastErr = StateError, err.Error()
			p.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// explain turns OpenOCD's last output into the reason it gave up.
func explain(out string) string {
	if errs := errorLines(out); errs != "" {
		return errs
	}
	return proc.LastLines(out, 3)
}

// errorLines returns the last three of OpenOCD's "Error:" lines in out, on
// one line.
func errorLines(out string) string {
	var errs []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "Error:") {
			errs = append(errs, strings.TrimSpace(strings.TrimPrefix(l, "Error:")))
		}
	}
	if len(errs) > 3 {
		errs = errs[len(errs)-3:]
	}
	return strings.Join(errs, " / ")
}

// errorsSince returns OpenOCD's error messages printed after mark (from
// p.log.Mark). OpenOCD prints them before it answers, but its output comes
// through a pipe and may arrive a moment after the answer.
func (p *Probe) errorsSince(mark int64) string {
	for try := 0; ; try++ {
		if why := errorLines(p.log.Since(mark)); why != "" || try == 10 {
			return why
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// failed adds OpenOCD's own reason to err, an error from client c, and
// notices a lost connection. OpenOCD drops the GDB connection after some
// errors ("gdb sent 32 bits for a 1-bit register"); every later request on
// c would fail, so c is taken out of use and OpenOCD is started over, which
// connects anew. Until then the status says why the probe is not ready.
func (p *Probe) failed(c *gdbrsp.Client, mark int64, err error) error {
	why := p.errorsSince(mark)
	if !errors.Is(err, gdbrsp.ErrConnection) {
		if why != "" {
			return fmt.Errorf("%w: %s", err, why)
		}
		return err
	}
	msg := "lost the connection to OpenOCD"
	if why != "" {
		msg += " after: " + why
	}
	msg += "; starting it again"
	p.mu.Lock()
	mine := p.client == c
	if mine {
		p.client, p.state, p.lastErr, p.run = nil, StateStarting, msg, RunUnknown
	}
	p.mu.Unlock()
	if mine {
		_ = c.Close()
		p.logInfo("lost the GDB connection to OpenOCD", "error", err)
		select {
		case p.stop <- struct{}{}:
		default:
		}
	}
	return fmt.Errorf("%w: %s", ErrNotReady, msg)
}

// serveOnce starts OpenOCD, connects to it and waits until it exits or ctx
// ends.
func (p *Probe) serveOnce(ctx context.Context) error {
	prog, err := p.find()
	if err != nil {
		return err
	}
	out := &proc.Tail{Max: 8 << 10} // this run's output, to explain failures
	cmd := exec.Command(prog, p.args()...)
	w := io.MultiWriter(out, p.log)
	cmd.Stdout, cmd.Stderr = w, w
	proc.HideWindow(cmd)
	p.mu.Lock()
	p.state = StateStarting
	p.mu.Unlock()
	if err := proc.Start(cmd); err != nil {
		return fmt.Errorf("start OpenOCD: %w", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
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
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.gdbPort))
	var client *gdbrsp.Client
	for deadline := time.Now().Add(20 * time.Second); client == nil; {
		select {
		case <-exited:
			return fmt.Errorf("OpenOCD stopped: %s", explain(out.String()))
		case <-ctx.Done():
			stopServer()
			return ctx.Err()
		default:
		}
		if client, err = gdbrsp.Dial(addr, time.Second); err != nil {
			client = nil
			if time.Now().After(deadline) {
				stopServer()
				return fmt.Errorf("OpenOCD did not start: %s", explain(out.String()))
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	first, _, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	// OpenOCD halts the CPU when a debugger attaches. Let it run again, as
	// it did before benchhub connected, or start it over.
	if p.cfg.ResetOnConnect {
		if _, err := client.Monitor("reset run"); err != nil {
			p.logInfo("could not reset the target", "error", err)
		}
	} else if _, err := client.Monitor("resume"); err != nil {
		p.logInfo("could not resume the target", "error", err)
	}
	p.mu.Lock()
	p.client, p.state, p.lastErr, p.run = client, StateReady, "", RunRunning
	p.sw = strings.TrimSpace(first) + ", " + prog
	p.rttOn = false // a new OpenOCD has not started RTT
	p.mu.Unlock()
	p.logInfo("OpenOCD connected", "interface", p.cfg.Interface)
	done := make(chan struct{})
	defer close(done)
	go p.watchRun(done)
	if p.cfg.RTT {
		go p.findRTT(done)
		p.kickRTT()
	}

	var result error
	select {
	case <-exited:
		result = fmt.Errorf("OpenOCD stopped: %s", explain(out.String()))
	case <-ctx.Done():
		stopServer()
	case <-p.stop:
		stopServer()
	}
	p.mu.Lock()
	client = p.client // it may have been replaced after a debugger left
	p.client = nil
	if p.state == StateReady {
		p.state = StateStarting
	}
	p.mu.Unlock()
	if client != nil {
		_ = client.Close()
	}
	return result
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

// command runs one OpenOCD command and sets the CPU state on success. A
// failed command's own words are the error.
func (p *Probe) command(cmd, run string) (string, error) {
	c, err := p.ready()
	if err != nil {
		return "", err
	}
	mark := p.log.Mark()
	out, err := c.Monitor(cmd)
	if errors.Is(err, gdbrsp.ErrConnection) {
		return out, p.failed(c, mark, err)
	}
	if err != nil {
		if msg := strings.TrimSpace(out); msg != "" {
			return out, fmt.Errorf("OpenOCD: %s", proc.LastLines(msg, 3))
		}
		return out, err
	}
	if run != "" {
		p.setRun(run)
	}
	return out, nil
}

// Halt stops the CPU.
func (p *Probe) Halt(ctx context.Context) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	_, err := p.command("halt", RunHalted)
	return err
}

// Go resumes the CPU.
func (p *Probe) Go(ctx context.Context) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	_, err := p.command("resume", RunRunning)
	return err
}

// Reset resets the CPU and leaves it halted at the reset vector when halt
// is set, otherwise running.
func (p *Probe) Reset(ctx context.Context, halt bool) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	if halt {
		_, err := p.command("reset halt", RunHalted)
		return err
	}
	_, err := p.command("reset run", RunRunning)
	if err == nil {
		p.kickRTT()
	}
	return err
}

// ReadMemory reads n bytes at addr.
func (p *Probe) ReadMemory(ctx context.Context, addr uint64, n int) ([]byte, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return nil, err
	}
	mark := p.log.Mark()
	b, err := c.ReadMemory(addr, n)
	if err != nil {
		err = p.failed(c, mark, err)
	}
	if err != nil && !errors.Is(err, ErrNotReady) && p.cfg.ESP && p.Status().Run == RunRunning {
		return b, fmt.Errorf("%w; Espressif's OpenOCD reads an ESP32's memory only while the CPU is halted: halt it first", err)
	}
	return b, err
}

// WriteMemory writes data at addr (RAM or peripherals). A write that
// reaches flash fails with gdbrsp.ErrFlashWrite: Flash programs it.
func (p *Probe) WriteMemory(ctx context.Context, addr uint64, data []byte) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return err
	}
	mark := p.log.Mark()
	if err := c.WriteMemory(addr, data); err != nil {
		if errors.Is(err, gdbrsp.ErrFlashWrite) {
			return err
		}
		return p.failed(c, mark, err)
	}
	return nil
}

// Registers reads the CPU registers; the CPU must be halted.
func (p *Probe) Registers(ctx context.Context) ([]Register, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return nil, err
	}
	if p.Status().Run == RunRunning {
		return nil, ErrRunning
	}
	mark := p.log.Mark()
	regs, err := c.Registers()
	if errors.Is(err, gdbrsp.ErrNoRegisterLayout) {
		return p.listedRegisters()
	}
	if err != nil {
		return regs, p.failed(c, mark, err)
	}
	return regs, nil
}

// regLine is one register in the listing of OpenOCD's "reg" command:
// "(81) a0 (/32): 0x820276bd", perhaps followed by "(dirty)".
var regLine = regexp.MustCompile(`(?m)^\(\d+\) (\S+) \(/(\d+)\): 0x([0-9a-fA-F]+)`)

// regName is what a register name may hold, so that it cannot carry other
// Tcl commands.
var regName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]*$`)

// listedRegisters reads the registers from OpenOCD's "reg" command, for a
// core whose GDB description names none (Xtensa). Registers wider than 64
// bits, the vector registers, are left out.
func (p *Probe) listedRegisters() ([]Register, error) {
	out, err := p.command("reg", "")
	if err != nil {
		return nil, err
	}
	var regs []Register
	for _, m := range regLine.FindAllStringSubmatch(out, -1) {
		bits, _ := strconv.Atoi(m[2])
		if bits > 64 {
			continue
		}
		v, err := strconv.ParseUint(m[3], 16, 64)
		if err != nil {
			continue
		}
		regs = append(regs, Register{Name: m[1], Bits: bits, Value: v})
	}
	if len(regs) == 0 {
		return nil, fmt.Errorf("OpenOCD listed no registers: %s", proc.LastLines(strings.TrimSpace(out), 3))
	}
	return regs, nil
}

// WriteRegister sets a CPU register; the CPU must be halted.
func (p *Probe) WriteRegister(ctx context.Context, name string, value uint64) error {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return err
	}
	if p.Status().Run == RunRunning {
		return ErrRunning
	}
	mark := p.log.Mark()
	err = c.WriteRegister(name, value)
	if err != nil && !errors.Is(err, gdbrsp.ErrNoRegisterLayout) {
		return p.failed(c, mark, err)
	}
	if errors.Is(err, gdbrsp.ErrNoRegisterLayout) {
		if !regName.MatchString(name) {
			return fmt.Errorf("unknown register %q", name)
		}
		_, err = p.command(fmt.Sprintf("reg %s 0x%x", name, value), "")
	}
	return err
}

// long runs a command that may take minutes, showing what the probe is
// busy with.
func (p *Probe) long(what, cmd, run string) (string, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	return p.longLocked(what, cmd, run)
}

// longLocked is long for a caller that holds opMu.
func (p *Probe) longLocked(what, cmd, run string) (string, error) {
	c, err := p.ready()
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	p.busy = what
	p.mu.Unlock()
	c.SetReplyTimeout(10 * time.Minute)
	defer func() {
		c.SetReplyTimeout(0)
		p.mu.Lock()
		p.busy = ""
		p.mu.Unlock()
	}()
	out, err := p.command(cmd, run)
	if err != nil {
		return out, fmt.Errorf("%s failed: %w", what, err)
	}
	return out, nil
}

// Flash programs a firmware file, verifies it and starts it. addr is where
// a raw .bin file goes.
func (p *Probe) Flash(ctx context.Context, file string, addr uint64) (string, error) {
	// Tcl takes a braced word as it is; forward slashes also on Windows.
	path := "{" + filepath.ToSlash(file) + "}"
	cmd := "program " + path + " verify reset"
	if p.cfg.ESP && !strings.EqualFold(filepath.Ext(file), ".bin") {
		// program_esp would write an ELF or HEX at the addresses inside
		// it, which on an ESP32 are not flash offsets.
		return "", fmt.Errorf("an ESP32 is flashed with the .bin files of its build (bootloader, partition table, application), each at its offset; %s is not one", filepath.Base(file))
	}
	if p.cfg.ESP {
		cmd = "program_esp " + path + fmt.Sprintf(" 0x%x verify reset", addr)
	} else if strings.EqualFold(filepath.Ext(file), ".bin") {
		cmd += fmt.Sprintf(" 0x%x", addr)
	}
	p.opMu.Lock()
	defer p.opMu.Unlock()
	restore := p.beforeFlashLocked(true)
	out, err := p.longLocked("flashing", cmd, RunRunning)
	restore()
	return out, err
}

// beforeFlashLocked readies OpenOCD for rewriting the chip and returns
// what undoes it. RTT stops: its control block is about to go, and its
// polling would read the chip while it is rewritten. OpenOCD's backup of
// the RAM its flash algorithm uses is turned off: flashing ends with a
// reset that throws that RAM away, and writing it back (62 KB on an
// RP2350) is slow and failed on a CMSIS-DAP probe's HID transport.
// Afterwards RTT is looked for again when new firmware runs. The caller
// holds opMu.
func (p *Probe) beforeFlashLocked(newFirmware bool) (restore func()) {
	p.restartRTT()
	backup, err := p.command("[target current] cget -work-area-backup", "")
	backup = strings.TrimSpace(backup)
	if err != nil || (backup != "0" && backup != "1") {
		backup = ""
	} else if _, err := p.command("[target current] configure -work-area-backup 0", ""); err != nil {
		backup = ""
	}
	return func() {
		if backup != "" {
			_, _ = p.command("[target current] configure -work-area-backup "+backup, "")
		}
		p.restartRTT()
		if newFirmware {
			p.kickRTT()
		}
	}
}

// watchRun keeps the run state in step with the chip, which may stop by
// itself (a breakpoint instruction in a fault handler, a watchpoint), until
// done.
func (p *Probe) watchRun(done <-chan struct{}) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			p.pollRun()
		}
	}
}

// pollRun asks OpenOCD whether the CPU runs, unless an operation is under
// way: that one sets the state itself.
func (p *Probe) pollRun() {
	if !p.opMu.TryLock() {
		return
	}
	defer p.opMu.Unlock()
	out, err := p.command("[target current] curstate", "")
	if err != nil {
		return
	}
	switch strings.TrimSpace(out) {
	case "halted":
		p.setRun(RunHalted)
	case "running":
		p.setRun(RunRunning)
	}
}

// Erase erases the first flash bank. The CPU is halted for it and stays
// halted: there is nothing left to run.
func (p *Probe) Erase(ctx context.Context) (string, error) {
	p.opMu.Lock()
	_, err := p.command("reset halt", RunHalted)
	p.opMu.Unlock()
	if err != nil {
		return "", fmt.Errorf("erasing failed: %w", err)
	}
	p.opMu.Lock()
	defer p.opMu.Unlock()
	restore := p.beforeFlashLocked(false)
	out, err := p.longLocked("erasing", "flash erase_sector 0 0 last", RunHalted)
	restore()
	return out, err
}

// Monitor runs an OpenOCD command and returns its output.
func (p *Probe) Monitor(ctx context.Context, command string) (string, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	run := ""
	f := strings.Fields(strings.ToLower(command))
	switch {
	case len(f) == 0:
	case f[0] == "halt", f[0] == "step", len(f) > 1 && f[0] == "reset" && f[1] != "run":
		run = RunHalted
	case f[0] == "resume", f[0] == "reset":
		run = RunRunning
	}
	if len(f) > 0 && (f[0] == "program" || f[0] == "program_esp") {
		// New firmware: as Flash.
		restore := p.beforeFlashLocked(true)
		defer restore()
	}
	out, err := p.command(command, run)
	if err == nil && len(f) > 0 && f[0] == "reset" {
		// The firmware starts over: look for RTT again.
		p.kickRTT()
	}
	return out, err
}

// Attach gives the GDB server to a person's debugger; see the J-Link
// driver's Attach, which works the same way.
func (p *Probe) Attach(ctx context.Context) (conn net.Conn, release func(), err error) {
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
		var mine *gdbrsp.Client
		for try := 0; try < 50; try++ {
			if mine, err = gdbrsp.Dial(addr, time.Second); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		p.mu.Lock()
		p.debugger = false
		if p.state == StateReady {
			p.client, p.run = mine, RunUnknown
		} else if mine != nil {
			_ = mine.Close()
		}
		p.mu.Unlock()
		if mine == nil {
			select {
			case p.stop <- struct{}{}:
			default:
			}
		}
	}
	for try := 0; ; try++ {
		if conn, err = net.DialTimeout("tcp", addr, time.Second); err == nil {
			break
		}
		if try == 20 || ctx.Err() != nil {
			back()
			return nil, nil, fmt.Errorf("OpenOCD did not take the debugger: %w", err)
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

// RTTOpener opens the RTT console (channel 0) of the running OpenOCD.
func (p *Probe) RTTOpener() stream.Opener {
	return func() (stream.Port, error) {
		if _, err := p.ready(); err != nil && !errors.Is(err, ErrDebugger) {
			return nil, err
		}
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p.rttPort)), 3*time.Second)
		if err != nil {
			return nil, fmt.Errorf("RTT: %w", err)
		}
		return &rttPort{Conn: conn}, nil
	}
}

// rttPort sends input in pieces that fit the firmware's RTT down buffer
// (16 bytes by default), as the J-Link driver does.
type rttPort struct {
	net.Conn
	mu   sync.Mutex
	next time.Time
}

func (r *rttPort) Write(b []byte) (int, error) {
	const chunk, pause = 8, 30 * time.Millisecond
	r.mu.Lock()
	defer r.mu.Unlock()
	for sent := 0; sent < len(b); {
		if wait := time.Until(r.next); wait > 0 {
			time.Sleep(wait)
		}
		n := min(chunk, len(b)-sent)
		if _, err := r.Conn.Write(b[sent : sent+n]); err != nil {
			return sent, err
		}
		sent += n
		r.next = time.Now().Add(pause * time.Duration(n) / chunk)
	}
	return len(b), nil
}
