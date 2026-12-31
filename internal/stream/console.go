package stream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
)

// Port is the device side of a console, as opened by a driver.
//
// Read may return (0, nil) on a read timeout; the console simply reads again.
// Any error makes the console close the port and reopen it later.
type Port interface {
	io.ReadWriteCloser
}

// Breaker is implemented by ports that can send a line break.
type Breaker interface {
	Break(d time.Duration) error
}

// LineSetter is implemented by ports with DTR and RTS control lines.
type LineSetter interface {
	SetDTR(on bool) error
	SetRTS(on bool) error
}

// BaudSetter is implemented by ports whose speed can change while open.
type BaudSetter interface {
	SetBaud(baud int) error
}

// Resizer is implemented by ports with a terminal of their own, as an SSH
// session has: it starts with the port and ends with it.
type Resizer interface {
	// Resize tells the terminal, and the program in it, its size.
	Resize(cols, rows int) error
}

// Commander is implemented by ports that can run a command on a channel
// of their own beside the console, as an SSH connection can: stdin and
// stdout go over that channel and never through the console.
type Commander interface {
	// Command runs cmd until it ends or ctx is done. A nil stdin is empty.
	// A command that ends with a status other than 0 is an error that
	// says what it printed on stderr.
	Command(ctx context.Context, cmd string, stdin io.Reader, stdout io.Writer) error
}

// Opener opens the device. It is called again after every failure.
type Opener func() (Port, error)

// ErrNotConnected is returned when writing to a console whose port is closed.
var ErrNotConnected = errors.New("console is not connected")

// ErrNotTakingInput is returned when the device does not accept what is
// written to it, for example a USB serial port whose firmware never reads.
var ErrNotTakingInput = errors.New("the device is not taking input")

// OutputPurger is implemented by ports that can abort pending writes.
type OutputPurger interface {
	ResetOutputBuffer() error
}

// writeStall is how long a write may make no progress before it is given
// up. A chunk of writeChunk bytes takes 0.3 s at 9600 baud.
var writeStall = 5 * time.Second

// writeChunk is the most a single port write sends, so that a slow line
// still makes progress within writeStall.
const writeChunk = 256

// ErrUnsupported is returned when the port lacks a requested capability.
var ErrUnsupported = errors.New("operation not supported by this port")

// ConsoleOptions configure a Console.
type ConsoleOptions struct {
	// Name identifies the console within its target.
	Name string
	// Open opens the device.
	Open Opener
	// BufferSize is the ring size in bytes (default 4 MiB).
	BufferSize int
	// RetryInterval is the pause between failed opens (default 1s).
	RetryInterval time.Duration
	// ConnectTimeout is how long opening the port may fail before the
	// console counts as failed (default 10s). It keeps trying after that.
	ConnectTimeout time.Duration
	// OnRX, if set, receives a copy of every chunk read from the device.
	OnRX func(p []byte)
	// OnState, if set, is called after the port opens or closes.
	OnState func(st ConsoleStatus)
	// Ring, if set, is used instead of a new buffer, so a console that is
	// reconfigured keeps its history and offsets.
	Ring *Ring
}

// Console states, as ConsoleStatus.State shows them.
const (
	// StateClosed: the console does not run (its device is disconnected).
	StateClosed = "closed"
	// StateConnecting: the port is being opened. Failed attempts count as
	// connecting until ConnectTimeout has passed.
	StateConnecting = "connecting"
	// StateOpen: the port is open.
	StateOpen = "open"
	// StateReconnecting: the open port was lost and is being opened again.
	StateReconnecting = "reconnecting"
	// StateFailed: the port did not open within ConnectTimeout. The
	// console keeps trying; LastError says why it fails.
	StateFailed = "failed"
	// StatePaused: the port is lent to another program, such as a
	// flashing tool; LastError names it.
	StatePaused = "paused"
)

// ConsoleStatus is a snapshot of a console.
type ConsoleStatus struct {
	Name string `json:"name"`
	// State is one of the State constants.
	State     string `json:"state"`
	Connected bool   `json:"connected"`
	LastError string `json:"last_error,omitempty"`
	Start     int64  `json:"start"`
	End       int64  `json:"end"`
	RXBytes   int64  `json:"rx_bytes"`
	TXBytes   int64  `json:"tx_bytes"`
}

// Console owns one device port, feeds everything it reads into a ring, and
// writes on behalf of callers. It does not decide who may write; that is the
// target's job.
type Console struct {
	opts ConsoleOptions
	ring *Ring

	mu        sync.Mutex
	src       *source
	port      Port
	lastErr   string
	rx, tx    int64
	writeLock sync.Mutex

	// login is the start of the port's own shell session, if it has one.
	login login
	// screen is what the output so far made of the terminal showing it.
	screen screen
	// sizeLock keeps changes of the size in order. cols and rows are the
	// size asked for last, 0 before the first port with a terminal; they
	// change under both sizeLock and mu.
	sizeLock   sync.Mutex
	cols, rows int
	// pause is set while the port is lent to another program.
	pause *pause
	// running is set while Run runs. trying is when the current series of
	// opens began, and lost says that it began with losing an open port.
	running bool
	trying  time.Time
	lost    bool
}

// login is where and when a port's own shell session began: the offset of
// its first output, and how much had been sent by then. began is zero for a
// port without such a session.
type login struct {
	at, tx int64
	began  time.Time
}

// loginWait is how long after a session began its shell may take to show
// the first prompt. A shell with a prompt that the pattern does not match is
// typed at after that.
var loginWait = 10 * time.Second

// AwaitLogin waits until the shell of a session that has just begun, as one
// does with every SSH connection, shows its first prompt. The port is open
// before that, and a command typed then would take the banner for its output
// and the first prompt for its end. known is the prompt seen last, as in
// ExecState. It returns at once for a port without a session of its own, and
// when something was typed into the session already. When ctx ends first,
// nothing was sent, and the text is what the session printed so far.
func (c *Console) AwaitLogin(ctx context.Context, prompt *regexp.Regexp, known string) (string, error) {
	c.mu.Lock()
	l, typed := c.login, c.tx != c.login.tx
	c.mu.Unlock()
	left := loginWait - time.Since(l.began)
	if l.began.IsZero() || typed || left <= 0 {
		return "", nil
	}
	wctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	m, err := expectMatch(wctx, c.ring, l.at, promptMatcher(prompt, known))
	if err == nil || ctx.Err() == nil {
		return "", nil
	}
	if err = ctxErr(ctx); errors.Is(err, ErrTimeout) {
		err = fmt.Errorf("%w: the shell has only just been opened and shows no prompt yet, so nothing was sent. Try again", err)
	}
	return m.Before, err
}

// pause is one Suspend: Run closes parked when it has let go of the port,
// and waits for resume.
type pause struct {
	reason string
	parked chan struct{}
	resume chan struct{}
}

// source is one way to open the port, until Reopen puts another in its place
// and closes replaced. first gets the outcome of its first attempt, once.
type source struct {
	open     Opener
	replaced chan struct{}
	first    chan Opened
	once     sync.Once
}

func newSource(open Opener) *source {
	return &source{open: open, replaced: make(chan struct{}), first: make(chan Opened, 1)}
}

func (s *source) isReplaced() bool {
	select {
	case <-s.replaced:
		return true
	default:
		return false
	}
}

// try opens the port. ok is false when the source was replaced meanwhile: an
// attempt to reach a device that is no longer there can take long, so it is
// left behind, and the port it may still get is closed.
func (s *source) try() (port Port, ok bool, err error) {
	type result struct {
		port Port
		err  error
	}
	done := make(chan result, 1)
	go func() {
		port, err := s.open()
		done <- result{port, err}
	}()
	select {
	case r := <-done:
		return r.port, true, r.err
	case <-s.replaced:
		go func() {
			if r := <-done; r.err == nil {
				_ = r.port.Close()
			}
		}()
		return nil, false, nil
	}
}

// report tells how the first attempt went. Later calls change nothing.
func (s *source) report(o Opened) {
	s.once.Do(func() { s.first <- o })
}

// ErrReopened is the outcome of an attempt that Reopen gave up.
var ErrReopened = errors.New("the console was moved again before this attempt ended")

// Opened is the outcome of an attempt to open the port.
type Opened struct {
	// Err says why it failed; nil means the port is open.
	Err error
	// At is the offset at which the port's output starts.
	At int64
}

// Reopen replaces how the console opens its port, for a device that is
// reached another way now: the port that is open is closed and the new one
// opened at once. An attempt under way with the old opener is given up. The
// history and its offsets stay. The channel gets the outcome of the first
// attempt with the new opener: ErrReopened when Reopen is called again
// before it ended, and nothing while the console does not run.
func (c *Console) Reopen(open Opener) <-chan Opened {
	src := newSource(open)
	c.mu.Lock()
	old, port := c.src, c.port
	c.src, c.port = src, nil
	if c.pause == nil {
		c.lastErr = ""
	}
	c.trying, c.lost = time.Now(), false
	c.mu.Unlock()
	close(old.replaced)
	old.report(Opened{Err: ErrReopened})
	if port != nil {
		_ = port.Close() // wakes Run's read
	}
	return src.first
}

// source returns the current way to open the port.
func (c *Console) source() *source {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.src
}

// NewConsole creates a console. Call Run to start talking to the device.
func NewConsole(opts ConsoleOptions) *Console {
	if opts.RetryInterval <= 0 {
		opts.RetryInterval = time.Second
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = 10 * time.Second
	}
	ring := opts.Ring
	if ring == nil {
		ring = NewRing(opts.BufferSize)
	}
	return &Console{opts: opts, ring: ring, src: newSource(opts.Open)}
}

// Name returns the console name.
func (c *Console) Name() string { return c.opts.Name }

// Ring returns the console's receive ring.
func (c *Console) Ring() *Ring { return c.ring }

// Status returns a snapshot of the console.
func (c *Console) Status() ConsoleStatus {
	start, end := c.ring.Bounds()
	c.mu.Lock()
	defer c.mu.Unlock()
	return ConsoleStatus{
		Name:      c.opts.Name,
		State:     c.state(),
		Connected: c.port != nil,
		LastError: c.lastErr,
		Start:     start,
		End:       end,
		RXBytes:   c.rx,
		TXBytes:   c.tx,
	}
}

// state works out Status.State; c.mu is held.
func (c *Console) state() string {
	switch {
	case c.port != nil:
		return StateOpen
	case !c.running:
		return StateClosed
	case c.pause != nil:
		return StatePaused
	case time.Since(c.trying) >= c.opts.ConnectTimeout:
		return StateFailed
	case c.lost:
		return StateReconnecting
	default:
		return StateConnecting
	}
}

// startTrying begins a series of opens: the console counts as connecting
// (or reconnecting, after losing the port) until ConnectTimeout passes.
func (c *Console) startTrying(lost bool) {
	c.mu.Lock()
	c.trying, c.lost = time.Now(), lost
	c.mu.Unlock()
}

// Suspend closes the port and keeps Run from opening it again until the
// returned function is called, so another program can use the device: a
// flashing tool needs the serial port to itself. It returns when the port
// is closed. The reason shows as the console's last error meanwhile.
func (c *Console) Suspend(ctx context.Context, reason string) (resume func(), err error) {
	p := &pause{reason: reason, parked: make(chan struct{}), resume: make(chan struct{})}
	c.mu.Lock()
	if c.pause != nil {
		c.mu.Unlock()
		return nil, errors.New("the port is already lent to another program")
	}
	c.pause = p
	port := c.port
	c.mu.Unlock()
	if port != nil {
		_ = port.Close() // wakes Run's read
	}
	var once sync.Once
	resume = func() {
		once.Do(func() {
			c.mu.Lock()
			c.pause = nil
			c.mu.Unlock()
			close(p.resume)
		})
	}
	select {
	case <-p.parked:
		return resume, nil
	case <-ctx.Done():
		resume()
		return nil, fmt.Errorf("the port was not released: %w", context.Cause(ctx))
	}
}

// park waits out a Suspend, if there is one. It reports whether ctx is
// still alive.
func (c *Console) park(ctx context.Context) bool {
	c.mu.Lock()
	p := c.pause
	c.mu.Unlock()
	if p == nil {
		return ctx.Err() == nil
	}
	c.setState(nil, nil, errors.New(p.reason))
	select {
	case <-p.parked:
	default:
		close(p.parked)
	}
	select {
	case <-p.resume:
		c.startTrying(false)
		return true
	case <-ctx.Done():
		return false
	}
}

// paused reports whether the port is lent out right now.
func (c *Console) paused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pause != nil
}

// Starting marks the console as connecting before Run's goroutine is
// under way, so that a status read in between does not show the port
// closed. Run does the same when it starts.
func (c *Console) Starting() {
	c.mu.Lock()
	if !c.running {
		c.running, c.trying, c.lost = true, time.Now(), false
	}
	c.mu.Unlock()
}

// Run keeps the port open until ctx is done, reopening it after errors.
func (c *Console) Run(ctx context.Context) {
	c.mu.Lock()
	c.running, c.trying, c.lost = true, time.Now(), false
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
		if c.opts.OnState != nil {
			c.opts.OnState(c.Status())
		}
	}()
	for ctx.Err() == nil {
		if !c.park(ctx) {
			return
		}
		src := c.source()
		port, ok, err := src.try()
		if !ok {
			continue
		}
		if err == nil && c.paused() {
			// Suspended while opening: give the port back at once.
			_ = port.Close()
			continue
		}
		if err != nil {
			if !c.setState(src, nil, err) {
				continue
			}
			src.report(Opened{Err: err})
			if !sleep(ctx, src.replaced, c.opts.RetryInterval) {
				return
			}
			continue
		}
		_, at := c.ring.Bounds()
		if !c.setState(src, port, nil) {
			_ = port.Close()
			continue
		}
		c.sizeNewPort(port)
		src.report(Opened{At: at})
		err = c.pump(ctx, port)
		_ = port.Close()
		if _, ok := port.(Resizer); ok {
			// The terminal went with the port, maybe under tmux: whoever
			// watches must not be left with its screen and its mouse.
			c.ring.Write(c.screen.end())
		}
		if ctx.Err() != nil {
			c.setState(nil, nil, nil)
			return
		}
		if c.paused() {
			// Closed on purpose: no error, and no pause before the port
			// is opened again.
			continue
		}
		if src.isReplaced() {
			// Closed by Reopen: likewise.
			c.setState(nil, nil, nil)
			continue
		}
		c.startTrying(true)
		c.setState(src, nil, err)
		if !sleep(ctx, src.replaced, c.opts.RetryInterval) {
			return
		}
	}
}

// pump copies from the port into the ring until an error or cancellation.
func (c *Console) pump(ctx context.Context, port Port) error {
	stop := context.AfterFunc(ctx, func() { _ = port.Close() })
	defer stop()
	buf := make([]byte, 4096)
	for {
		n, err := port.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			// The screen first: whoever has the output can tell what it did.
			_, at := c.ring.Bounds()
			c.screen.feed(chunk, at)
			c.ring.Write(chunk)
			c.mu.Lock()
			c.rx += int64(n)
			c.mu.Unlock()
			if c.opts.OnRX != nil {
				c.opts.OnRX(chunk)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("port closed by device")
			}
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// setState records the open port, or why there is none. With src, what
// became of that source: nothing is recorded, and false returned, when
// Reopen has replaced it meanwhile.
func (c *Console) setState(src *source, port Port, err error) bool {
	_, end := c.ring.Bounds()
	c.mu.Lock()
	if src != nil && src != c.src {
		c.mu.Unlock()
		return false
	}
	c.port, c.login = port, login{}
	if _, ok := port.(Resizer); ok {
		c.login = login{at: end, tx: c.tx, began: time.Now()}
	}
	switch {
	case err != nil:
		c.lastErr = err.Error()
	case port != nil:
		c.lastErr = ""
	}
	c.mu.Unlock()
	if c.opts.OnState != nil {
		c.opts.OnState(c.Status())
	}
	return true
}

func (c *Console) currentPort() (Port, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.port == nil {
		return nil, ErrNotConnected
	}
	return c.port, nil
}

// Write sends p to the device. Writes from different callers never
// interleave.
//
// A device may never take what is written: a USB serial port whose firmware
// does not read it holds the write forever, and the port stays open in the
// operating system while it waits. So a write that makes no progress for
// writeStall is aborted, and the caller hears why.
func (c *Console) Write(p []byte) error {
	port, err := c.currentPort()
	if err != nil {
		return err
	}
	if !c.lockWrite() {
		return fmt.Errorf("%w: an earlier write to it is still waiting", ErrNotTakingInput)
	}
	var sent atomic.Int64
	done := make(chan error, 1)
	go func() {
		defer c.writeLock.Unlock()
		done <- c.writeAll(port, p, &sent)
	}()
	stall := time.NewTimer(writeStall)
	defer stall.Stop()
	var last int64
	for {
		select {
		case err := <-done:
			return err
		case <-stall.C:
			if n := sent.Load(); n != last {
				last = n
				stall.Reset(writeStall)
				continue
			}
			if pp, ok := port.(OutputPurger); ok {
				_ = pp.ResetOutputBuffer()
			}
			select { // the aborted write returns and lets go of the lock
			case <-done:
			case <-time.After(time.Second):
			}
			return fmt.Errorf("%w: it took nothing for %s (does its firmware read this port?)", ErrNotTakingInput, writeStall)
		}
	}
}

// lockWrite takes the write lock, waiting at most writeStall for a write
// that is still under way.
func (c *Console) lockWrite() bool {
	deadline := time.Now().Add(writeStall)
	for !c.writeLock.TryLock() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

func (c *Console) writeAll(port Port, p []byte, sent *atomic.Int64) error {
	for len(p) > 0 {
		n, err := port.Write(p[:min(len(p), writeChunk)])
		c.mu.Lock()
		c.tx += int64(n)
		c.mu.Unlock()
		sent.Add(int64(n))
		if err != nil {
			return err
		}
		if n == 0 {
			// The driver gave up the write itself (a serial port's write
			// timeout): the device took nothing.
			return fmt.Errorf("%w: it took nothing written to it (does its firmware read this port?)", ErrNotTakingInput)
		}
		p = p[n:]
	}
	return nil
}

// Break sends a line break of duration d.
func (c *Console) Break(d time.Duration) error {
	port, err := c.currentPort()
	if err != nil {
		return err
	}
	b, ok := port.(Breaker)
	if !ok {
		return ErrUnsupported
	}
	if !c.lockWrite() {
		return fmt.Errorf("%w: an earlier write to it is still waiting", ErrNotTakingInput)
	}
	defer c.writeLock.Unlock()
	return b.Break(d)
}

// DefaultCols and DefaultRows are the size that a terminal opens with until
// somebody says how large it is shown.
const DefaultCols, DefaultRows = 160, 48

// redrawPause is how long a program has to see that its terminal shrank
// before the terminal grows back (see Resize).
const redrawPause = 80 * time.Millisecond

// Resize makes the device's terminal cols by rows, now and whenever the
// port opens again. With redraw, a program that has the whole screen draws
// it afresh even if that is its size already, for somebody who joined:
// their history may begin in the middle of it. A port without a terminal
// of its own returns ErrUnsupported.
func (c *Console) Resize(cols, rows int, redraw bool) error {
	c.sizeLock.Lock()
	defer c.sizeLock.Unlock()
	return c.resizeLocked(cols, rows, redraw)
}

// Widen makes a terminal of fewer columns than cols that wide.
func (c *Console) Widen(cols int) error {
	c.sizeLock.Lock()
	defer c.sizeLock.Unlock()
	if c.cols == 0 || c.cols >= cols {
		return nil
	}
	return c.resizeLocked(cols, c.rows, false)
}

// Redraw has a program on the whole screen draw it afresh, in the size it
// has, for somebody who joined.
func (c *Console) Redraw() {
	c.sizeLock.Lock()
	defer c.sizeLock.Unlock()
	if c.cols > 0 {
		_ = c.resizeLocked(c.cols, c.rows, true)
	}
}

// Terminal is the terminal of a port that has one of its own, as an SSH
// session has.
type Terminal struct {
	Cols, Rows int
	// Full says that a program has the whole screen, as tmux and vi do. It
	// draws for exactly Cols by Rows: shown in another size, its lines wrap
	// or land in the wrong place.
	Full bool
}

// Terminal returns the terminal as it is now; it is zero while no port with
// one is open. After reading output, it is no older than what made that
// output.
func (c *Console) Terminal() Terminal {
	c.mu.Lock()
	_, ok := c.port.(Resizer)
	t := Terminal{Cols: c.cols, Rows: c.rows}
	c.mu.Unlock()
	if !ok || t.Cols == 0 {
		return Terminal{}
	}
	t.Full = c.screen.full()
	return t
}

// setSize notes the size; the caller holds sizeLock.
func (c *Console) setSize(cols, rows int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cols, c.rows = cols, rows
}

func (c *Console) resizeLocked(cols, rows int, redraw bool) error {
	same := cols == c.cols && rows == c.rows
	redraw = redraw && same && rows > 1 && c.screen.full()
	if same && !redraw {
		return nil
	}
	// Before the program hears of it, so that nobody has what it draws for
	// the new size and still believes in the old one.
	c.setSize(cols, rows)
	port, err := c.currentPort()
	if err != nil {
		return nil // the next port gets it
	}
	r, ok := port.(Resizer)
	if !ok {
		return ErrUnsupported
	}
	if redraw {
		// Programs draw when the size changes, so it does, for a moment.
		if err := r.Resize(cols, rows-1); err != nil {
			return err
		}
		time.Sleep(redrawPause)
	}
	return r.Resize(cols, rows)
}

// sizeNewPort gives a port that just opened the size asked for last.
func (c *Console) sizeNewPort(port Port) {
	c.sizeLock.Lock()
	defer c.sizeLock.Unlock()
	r, ok := port.(Resizer)
	if !ok {
		return
	}
	if c.cols == 0 {
		c.setSize(DefaultCols, DefaultRows)
	} else {
		// A port that fails here fails to read as well, which is handled.
		_ = r.Resize(c.cols, c.rows)
	}
}

// ScreenBefore returns the escape sequences that a terminal needs before
// it shows the output from offset off on, for what a program set up
// earlier and still counts on: the alternate screen, the mouse.
func (c *Console) ScreenBefore(off int64) []byte { return c.screen.before(off) }

// Command runs cmd on a channel of the port's own (see Commander). It
// takes no write lock: nothing of it passes through the console, so it
// neither waits for typing nor shows in the output.
func (c *Console) Command(ctx context.Context, cmd string, stdin io.Reader, stdout io.Writer) error {
	port, err := c.currentPort()
	if err != nil {
		return err
	}
	r, ok := port.(Commander)
	if !ok {
		return ErrUnsupported
	}
	return r.Command(ctx, cmd, stdin, stdout)
}

// SetLines changes DTR and/or RTS. A nil pointer leaves that line alone.
func (c *Console) SetLines(dtr, rts *bool) error {
	port, err := c.currentPort()
	if err != nil {
		return err
	}
	ls, ok := port.(LineSetter)
	if !ok {
		return ErrUnsupported
	}
	if dtr != nil {
		if err := ls.SetDTR(*dtr); err != nil {
			return err
		}
	}
	if rts != nil {
		if err := ls.SetRTS(*rts); err != nil {
			return err
		}
	}
	return nil
}

// SetBaud changes the port speed.
func (c *Console) SetBaud(baud int) error {
	port, err := c.currentPort()
	if err != nil {
		return err
	}
	bs, ok := port.(BaudSetter)
	if !ok {
		return ErrUnsupported
	}
	return bs.SetBaud(baud)
}

// sleep waits for d, or until wake is closed or ctx is done. It reports
// whether ctx is still alive.
func sleep(ctx context.Context, wake <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-wake:
		return true
	case <-ctx.Done():
		return false
	}
}
