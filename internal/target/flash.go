package target

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// ErrNoFlasher means the console has no flashing tool configured.
var ErrNoFlasher = errors.New("this console has no flashing tool: set one in the device's settings (serial consoles only)")

// ErrFlashing means the chip is being flashed already. A chip takes one
// flash at a time: esptool resets it into its loader, which breaks a flash
// through the probe and the other way round, and a board's serial ports
// may all lead to the same chip.
var ErrFlashing = errors.New("the chip is being flashed")

// ErrUpdating means benchhub is installing an update: it restarts soon,
// which would stop a flash halfway.
var ErrUpdating = errors.New("benchhub is installing an update and restarts soon; flash after the restart")

// flashRun is a flash in progress: what it writes, and whether it is a
// serial flash, during which the probe keeps off the chip as well.
type flashRun struct {
	what   string
	serial bool
}

// beginFlash marks the chip as being flashed, or says what flashes it.
// end clears the mark. It fails with ErrDisconnected when the device is
// disconnected once the mark is set: a disconnect that began and ended
// after the caller's own check would otherwise leave a serial flash
// waiting on a console that no longer runs.
func (t *Target) beginFlash(what string, serial bool) (end func(), err error) {
	t.mu.Lock()
	if err := t.mayBeginFlashLocked(); err != nil {
		t.mu.Unlock()
		return nil, err
	}
	t.flash = flashRun{what: what, serial: serial}
	t.mu.Unlock()
	end = func() {
		t.mu.Lock()
		t.flash = flashRun{}
		t.mu.Unlock()
	}
	// Checked once the mark keeps a disconnect from beginning (see
	// beginDisconnect), and without t.mu: the connector takes the app's
	// lock, which is taken before t.mu.
	if err := t.live(); err != nil {
		end()
		return nil, err
	}
	return end, nil
}

// mayBeginFlashLocked says why no flash may start now. t.mu is held.
func (t *Target) mayBeginFlashLocked() error {
	if t.flash.what != "" {
		return fmt.Errorf("%w (%s); wait until it is done", ErrFlashing, t.flash.what)
	}
	if t.closing > 0 || t.closed {
		return ErrRemoved
	}
	if t.disconnecting > 0 {
		return fmt.Errorf("%w: the device is being disconnected", stream.ErrNotConnected)
	}
	if t.flashGate != nil {
		return t.flashGate()
	}
	return nil
}

// Flashing says what flashes the chip, and whether it is a serial flash;
// what is empty when nothing does.
func (t *Target) Flashing() (what string, serial bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.flash.what, t.flash.serial
}

// beginDisconnect fails with ErrFlashing while a serial flash runs.
// Nothing stops that flash's tool but its end or benchhub's, so its port
// must not be closed, reopened or handed to another device meanwhile: a
// console reading the port would take the chip's replies away from the
// tool. Otherwise it keeps new flashes off until end is called, so none
// starts between this check and the disconnect.
func (t *Target) beginDisconnect() (end func(), err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.flash.serial {
		return nil, fmt.Errorf("%w (%s); wait until it is done", ErrFlashing, t.flash.what)
	}
	t.disconnecting++
	return func() {
		t.mu.Lock()
		t.disconnecting--
		t.mu.Unlock()
	}, nil
}

// SetFlashGate makes every new flash ask gate first, under the target's
// lock: a non-nil error refuses the flash. gate must not block or call the
// target. benchhub uses it to keep flashes off while an update installs.
func (t *Target) SetFlashGate(gate func() error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.flashGate = gate
}

// BeginClose prepares the target to be reconfigured or removed. It fails
// with ErrFlashing while a serial flash runs (see beginDisconnect) and
// otherwise keeps new flashes from starting; undo lets them start again
// when the change does not go ahead. Overlapping changes each keep them
// off until their own undo, or for good once the target closes.
func (t *Target) BeginClose() (undo func(), err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.flash.serial {
		return nil, fmt.Errorf("%w (%s); wait until it is done", ErrFlashing, t.flash.what)
	}
	t.closing++
	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			t.closing--
			t.mu.Unlock()
		})
	}, nil
}

// SetLifetime gives the target a context that ends when benchhub stops.
// A serial flash runs on when its caller goes away or loses control, but
// not past benchhub's end: its tool is stopped then, rather than left
// writing the chip with no benchhub to watch it.
func (t *Target) SetLifetime(ctx context.Context) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lifetime = ctx
}

func (t *Target) lifetimeCtx() context.Context {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.lifetime == nil {
		return context.Background()
	}
	return t.lifetime
}

// SerialFlashLimit bounds a serial flash, which nobody stops otherwise:
// 16 MiB written at 115200 baud takes about 25 minutes.
const SerialFlashLimit = 30 * time.Minute

// MaxFlashParts caps the files of one serial flash.
const MaxFlashParts = 16

// FlashPart is one file to program and the flash offset it goes to.
type FlashPart struct {
	// File is the path on this machine; Name is what people call it.
	File    string
	Name    string
	Address uint64
}

// Flasher programs a chip through the serial port of its console with an
// external tool, such as Espressif's esptool. The tool needs the port to
// itself, so the console lets go of it while Flash runs.
type Flasher interface {
	// Tool names the program, for messages and the timeline.
	Tool() string
	// Ready fails when the tool cannot run, for example when it is not
	// installed. It is asked before the port is given up, since closing
	// and reopening a USB serial port can reset the chip.
	Ready() error
	// Flash writes the parts, after erasing the whole flash when
	// eraseAll is set; without parts it only erases. It returns the
	// tool's output and leaves the chip waiting for Reset.
	Flash(ctx context.Context, parts []FlashPart, eraseAll bool) (string, error)
	// Reset starts the new firmware through the modem lines of the
	// reopened port.
	Reset(set func(dtr, rts *bool) error) error
}

// ToolMissingError means the flashing tool cannot run on this hub; the
// port and the chip were left alone.
type ToolMissingError struct{ Err error }

func (e *ToolMissingError) Error() string { return e.Err.Error() }
func (e *ToolMissingError) Unwrap() error { return e.Err }

// SerialFlashResult says how a serial flash went.
type SerialFlashResult struct {
	// Log is what the tool printed.
	Log string `json:"log"`
	// Reset says benchhub restarted the chip; ResetNote says why not.
	Reset     bool   `json:"reset"`
	ResetNote string `json:"reset_note,omitempty"`
	// Next is the console offset where the output of the new firmware
	// starts.
	Next int64 `json:"next"`
}

// reopenWait is how long SerialFlash waits for the console's port to open
// again once the tool is done.
var reopenWait = 10 * time.Second

// SerialFlash programs the chip behind a serial console with the
// console's flashing tool. The caller needs control. The console's port
// is closed while the tool runs, and nothing can be typed; afterwards the
// port is opened again and the chip is reset, so the new firmware's
// output is read from the console like any other. Like a flash through
// the probe, the tool runs to completion when control is taken back or
// the caller goes away (a dropped request or mesh link): stopping it
// halfway would leave the chip half-written. SerialFlashLimit bounds it,
// and benchhub stopping (SetLifetime) ends it.
func (t *Target) SerialFlash(ctx context.Context, a Actor, console string, parts []FlashPart, eraseAll bool) (SerialFlashResult, error) {
	spec, err := t.liveSpec(console)
	if err != nil {
		return SerialFlashResult{}, err
	}
	if spec.Flasher == nil {
		return SerialFlashResult{}, ErrNoFlasher
	}
	if len(parts) == 0 && !eraseAll {
		return SerialFlashResult{}, errors.New("nothing to flash: give at least one file")
	}
	if len(parts) > MaxFlashParts {
		return SerialFlashResult{}, fmt.Errorf("more than %d files", MaxFlashParts)
	}
	// Who may flash is checked first, without acquiring anything: a
	// caller who may not learns nothing of the tool, nor makes the bench
	// look for it. The tool is then looked for before Session acquires
	// control or the port is touched.
	if err := t.mayStartSession(a, a.Kind == KindHuman); err != nil {
		return SerialFlashResult{}, err
	}
	if err := spec.Flasher.Ready(); err != nil {
		return SerialFlashResult{}, &ToolMissingError{Err: err}
	}
	sctx, done, err := t.Session(ctx, a, "", a.Kind == KindHuman)
	if err != nil {
		return SerialFlashResult{}, err
	}
	defer done()
	name, tool := spec.Console.Name(), spec.Flasher.Tool()
	what := describeParts(parts, eraseAll)
	end, err := t.beginFlash(fmt.Sprintf("%s on %s: %s", tool, name, what), true)
	if err != nil {
		return SerialFlashResult{}, err
	}
	defer end()

	// The tool owns the line like a file transfer does: keys typed now
	// would go nowhere.
	t.mu.Lock()
	if spec.transfer != nil {
		t.mu.Unlock()
		return SerialFlashResult{}, ErrTransfer
	}
	spec.transfer = &TransferStatus{Name: what, Protocol: tool}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		spec.transfer = nil
		t.mu.Unlock()
	}()

	resume, err := spec.Console.Suspend(sctx, "the port is with "+tool)
	if err != nil {
		return SerialFlashResult{}, err
	}
	t.events.Add(Event{Kind: "flash", Console: name, Actor: &a, Detail: fmt.Sprintf("%s: %s", tool, what)})
	// A long flash is not an idle person.
	stop := make(chan struct{})
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				t.touch(a)
			}
		}
	}()
	start := time.Now()
	life := t.lifetimeCtx()
	fctx, stopTool := context.WithTimeout(context.WithoutCancel(sctx), SerialFlashLimit)
	unhook := context.AfterFunc(life, stopTool)
	log, ferr := spec.Flasher.Flash(fctx, parts, eraseAll)
	unhook()
	stopTool()
	close(stop)
	resume()
	res := SerialFlashResult{Log: log}
	if ferr != nil && life.Err() != nil {
		// Nobody is left to reopen the port or reset the chip.
		ferr = fmt.Errorf("%s was stopped because benchhub is stopping: the chip may be half-written; flash it again", tool)
		t.events.Add(Event{Kind: "flash", Console: name, Actor: &a, Detail: ferr.Error()})
		return res, ferr
	}

	// The port comes back whether the tool worked or not, also when the
	// caller is gone: nothing may be left half done.
	deadline := time.Now().Add(reopenWait)
	for !spec.Console.Status().Connected && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	_, res.Next = spec.Console.Ring().Bounds()
	if ferr != nil {
		t.events.Add(Event{Kind: "flash", Console: name, Actor: &a, Detail: fmt.Sprintf("%s failed: %v", tool, ferr)})
		return res, ferr
	}
	switch {
	case !spec.Console.Status().Connected:
		res.ResetNote = "the serial port did not open again: " + spec.Console.Status().LastError
	default:
		if err := spec.Flasher.Reset(spec.Console.SetLines); err != nil {
			res.ResetNote = fmt.Sprintf("the chip could not be reset through DTR/RTS (%v): reset it another way", err)
		} else {
			res.Reset = true
		}
	}
	detail := fmt.Sprintf("%s done in %s", tool, time.Since(start).Round(100*time.Millisecond))
	if !res.Reset {
		detail += "; " + res.ResetNote
	}
	t.events.Add(Event{Kind: "flash", Console: name, Actor: &a, Detail: detail})
	return res, nil
}

func describeParts(parts []FlashPart, eraseAll bool) string {
	if len(parts) == 0 {
		return "erase the whole flash"
	}
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s at 0x%x", p.Name, p.Address)
	}
	if eraseAll {
		b.WriteString(" (after erasing the whole flash)")
	}
	return b.String()
}
