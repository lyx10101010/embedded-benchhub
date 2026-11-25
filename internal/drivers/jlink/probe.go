package jlink

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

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
	// Logger receives start/stop messages; may be nil.
	Logger *slog.Logger
}

// Probe states.
const (
	StateStarting = "starting"
	StateReady    = "ready"
	StateBusy     = "busy"
	StateError    = "error"
)

// Run states of the target CPU, as far as benchhub knows.
const (
	RunRunning = "running"
	RunHalted  = "halted"
	RunUnknown = "unknown"
)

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
}

// Errors returned by probe operations.
var (
	ErrNotReady = errors.New("the J-Link is not connected")
	ErrRunning  = errors.New("the target is running; halt it first")
)

// Probe keeps a J-Link GDB Server running for one probe and performs
// operations through it.
type Probe struct {
	cfg      Config
	gdbPort  int
	rttPort  int
	auxPorts [2]int

	opMu sync.Mutex // serializes operations, so flashing never overlaps them

	mu      sync.Mutex
	state   string
	run     string
	busy    string
	lastErr string
	sw      string // see Status.Software
	client  *rsp
	paused  bool
	idle    chan struct{} // closed while no server is running
	stop    chan struct{}
	wake    chan struct{}
}

// New prepares a probe; call Run to start it.
func New(cfg Config) (*Probe, error) {
	if strings.TrimSpace(cfg.Device) == "" {
		return nil, errors.New("jlink: the device name is required, for example nRF54L10_M33")
	}
	if cfg.Interface == "" {
		cfg.Interface = "SWD"
	}
	if cfg.Speed <= 0 {
		cfg.Speed = 4000
	}
	ports, err := freePorts(4)
	if err != nil {
		return nil, err
	}
	idle := make(chan struct{})
	close(idle)
	return &Probe{
		cfg: cfg, gdbPort: ports[0], rttPort: ports[1], auxPorts: [2]int{ports[2], ports[3]},
		state: StateStarting, run: RunUnknown,
		idle: idle, stop: make(chan struct{}, 1), wake: make(chan struct{}, 1),
	}, nil
}

func freePorts(n int) ([]int, error) {
	var out []int
	var lns []net.Listener
	defer func() {
		for _, l := range lns {
			_ = l.Close()
		}
	}()
	for i := 0; i < n; i++ {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		lns = append(lns, l)
		out = append(out, l.Addr().(*net.TCPAddr).Port)
	}
	return out, nil
}

// Status returns a snapshot of the probe.
func (p *Probe) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Status{Driver: "jlink", Device: p.cfg.Device, Interface: p.cfg.Interface, Serial: p.cfg.Serial,
		State: p.state, Run: p.run, Busy: p.busy, LastError: p.lastErr, Software: p.sw}
}

func (p *Probe) logInfo(msg string, args ...any) {
	if p.cfg.Logger != nil {
		p.cfg.Logger.Info(msg, append([]any{"device", p.cfg.Device}, args...)...)
	}
}

// Run keeps the GDB server running until ctx is cancelled, restarting it
// after failures and while flashing is not in progress.
func (p *Probe) Run(ctx context.Context) {
	for ctx.Err() == nil {
		p.mu.Lock()
		paused := p.paused
		p.mu.Unlock()
		if paused {
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
				continue
			}
		}
		p.mu.Lock()
		idle := make(chan struct{})
		p.idle = idle
		p.mu.Unlock()
		err := p.serveOnce(ctx)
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
	if p.cfg.Serial != "" {
		args = append(args, "-select", "USB="+p.cfg.Serial)
	}
	return args
}

// serveOnce starts the GDB server, connects to it and waits until it exits,
// ctx ends or a pause is requested.
func (p *Probe) serveOnce(ctx context.Context) error {
	tools, err := FindTools(p.cfg.ToolsDir)
	if err != nil {
		return err
	}
	out := &tail{max: 8 << 10}
	cmd := exec.Command(tools.GDBServer, p.serverArgs()...)
	cmd.Stdout, cmd.Stderr = out, out
	hideWindow(cmd)
	p.mu.Lock()
	p.state = StateStarting
	p.mu.Unlock()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start J-Link GDB Server: %w", err)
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
		interrupt(cmd)
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	}

	client, err := p.connect(ctx, exited, func() error { return waitErr }, out)
	sw := p.noteSoftware(tools, out.String())
	if err != nil {
		stopServer()
		if unknownDevice(out.String()) {
			return p.unknownDeviceErr(sw)
		}
		return err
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
		return fmt.Errorf("resume target: %w", err)
	}
	p.mu.Lock()
	p.client, p.state, p.lastErr = client, StateReady, ""
	if p.run == RunUnknown || p.busy == "" {
		p.run = RunRunning
	}
	p.mu.Unlock()
	p.logInfo("J-Link connected", "serial", p.cfg.Serial)

	var result error
	select {
	case <-exited:
		result = fmt.Errorf("J-Link GDB Server stopped (%v): %s", waitErr, out.lastLines(3))
	case <-ctx.Done():
		stopServer()
	case <-p.stop:
		stopServer()
	}
	p.mu.Lock()
	p.client = nil
	if p.state == StateReady {
		p.state = StateStarting
	}
	p.mu.Unlock()
	_ = client.Close()
	return result
}

// connect waits for the server's GDB port and attaches to it.
func (p *Probe) connect(ctx context.Context, exited <-chan struct{}, waitErr func() error, out *tail) (*rsp, error) {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.gdbPort))
	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case <-exited:
			return nil, fmt.Errorf("J-Link GDB Server exited (%v): %s", waitErr(), out.lastLines(3))
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		c, err := dialRSP(addr, time.Second)
		if err == nil {
			return c, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("J-Link GDB Server did not start: %s", out.lastLines(3))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// pause stops the server (for flashing) and waits until it is gone.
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
	}
}

// resume lets Run start the server again and waits until it is ready.
func (p *Probe) resume(ctx context.Context) error {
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
	deadline := time.Now().Add(25 * time.Second)
	for {
		st := p.Status()
		if st.State == StateReady {
			return nil
		}
		if st.State == StateError && st.LastError != "" {
			return errors.New(st.LastError)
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

func (p *Probe) ready() (*rsp, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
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
// only), resets the target and starts it. It returns J-Link Commander's
// output.
func (p *Probe) Flash(ctx context.Context, file string, addr uint64) (string, error) {
	load := fmt.Sprintf("loadfile \"%s\"", file)
	if strings.EqualFold(filepath.Ext(file), ".bin") {
		load += fmt.Sprintf(" 0x%x", addr)
	}
	return p.commander(ctx, "flashing", []string{"r", "h", load, "r", "g", "exit"}, RunRunning)
}

// Erase erases the whole chip.
func (p *Probe) Erase(ctx context.Context) (string, error) {
	return p.commander(ctx, "erasing", []string{"erase", "exit"}, RunUnknown)
}

// commander stops the GDB server, runs a J-Link Commander script and starts
// the server again.
func (p *Probe) commander(ctx context.Context, what string, script []string, after string) (string, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	tools, err := FindTools(p.cfg.ToolsDir)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	p.busy, p.state = what, StateBusy
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.busy = ""
		p.mu.Unlock()
	}()
	p.pause()

	f, err := os.CreateTemp("", "benchhub-*.jlink")
	if err != nil {
		_ = p.resume(ctx)
		return "", err
	}
	defer os.Remove(f.Name())
	_, _ = f.WriteString(strings.Join(script, "\n") + "\n")
	_ = f.Close()
	args := []string{"-device", p.cfg.Device, "-if", p.cfg.Interface, "-speed", strconv.Itoa(p.cfg.Speed),
		"-autoconnect", "1", "-ExitOnError", "1", "-NoGui", "1"}
	if p.cfg.Serial != "" {
		args = append(args, "-USB", p.cfg.Serial)
	}
	args = append(args, "-CommandFile", f.Name())
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, tools.Commander, args...)
	hideWindow(cmd)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	runErr := cmd.Run()
	p.logInfo("J-Link Commander finished", "task", what, "error", runErr)
	p.setRun(after)
	resumeErr := p.resume(ctx)
	log := out.String()
	if runErr != nil {
		if unknownDevice(log) {
			return log, p.unknownDeviceErr(p.Status().Software)
		}
		return log, fmt.Errorf("%s failed (%v): %s", what, runErr, lastLines(log, 4))
	}
	if resumeErr != nil {
		return log, fmt.Errorf("%s done, but the J-Link did not reconnect: %w", what, resumeErr)
	}
	return log, nil
}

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
		return &rttPort{Conn: conn}, nil
	}
}

// rttPort is the RTT telnet connection; it drops the banner J-Link prints
// on every connection.
type rttPort struct {
	net.Conn
	head    []byte    // an incomplete line held back while filtering
	pending []byte    // filtered output that did not fit the caller's buffer
	until   time.Time // the banner is filtered until then
	started bool      // the banner is over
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

type tail struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

func (t *tail) lastLines(n int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return lastLines(string(t.buf), n)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r", "")), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}
