package target

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Limits applied to calls coming from the network.
const (
	// MaxWait caps how long a single call may block on the device.
	MaxWait = 120 * time.Second
	// DefaultWait is used when a caller does not give a timeout.
	DefaultWait = 10 * time.Second
	// MaxBreak caps the length of a line break.
	MaxBreak = 5 * time.Second
)

// ClampWait turns a caller-supplied timeout in milliseconds into a duration
// within [1ms, MaxWait], using DefaultWait for zero or negative values.
func ClampWait(ms int) time.Duration {
	if ms <= 0 {
		return DefaultWait
	}
	d := time.Duration(ms) * time.Millisecond
	if d > MaxWait {
		return MaxWait
	}
	return d
}

// WriteOptions tune Write.
type WriteOptions struct {
	// AutoAcquire takes control first when allowed (used by the browser).
	AutoAcquire bool
	// Quiet skips the timeline entry, for keystrokes typed by a human.
	Quiet bool
}

// Write sends data to a console on behalf of a.
func (t *Target) Write(ctx context.Context, a Actor, console string, data []byte, opt WriteOptions) error {
	spec, err := t.liveSpec(console)
	if err != nil {
		return err
	}
	sctx, done, err := t.Session(ctx, a, spec.Console.Name(), opt.AutoAcquire)
	if err != nil {
		return err
	}
	defer done()
	if err := sctx.Err(); err != nil {
		return context.Cause(sctx)
	}
	if err := t.writer(spec, a)(data); err != nil {
		return err
	}
	if !opt.Quiet {
		t.events.Add(Event{Kind: "write", Console: spec.Console.Name(), Actor: &a, Detail: Printable(data, 200)})
	}
	return nil
}

// Break sends a line break.
func (t *Target) Break(ctx context.Context, a Actor, console string, d time.Duration) error {
	spec, err := t.liveSpec(console)
	if err != nil {
		return err
	}
	if d <= 0 {
		d = 250 * time.Millisecond
	}
	if d > MaxBreak {
		d = MaxBreak
	}
	_, done, err := t.Session(ctx, a, spec.Console.Name(), a.Kind == KindHuman)
	if err != nil {
		return err
	}
	defer done()
	if err := spec.Console.Break(d); err != nil {
		return err
	}
	t.touch(a)
	t.events.Add(Event{Kind: "break", Console: spec.Console.Name(), Actor: &a, Detail: d.String()})
	return nil
}

// agentCols is how wide an agent's terminal is at least: programs such as
// ps cut their lines at its edge, and an agent has no window to widen.
const agentCols = 160

// Sizes a terminal may have; a window that is being laid out may claim
// anything.
const (
	minCols, maxCols = 10, 1000
	minRows, maxRows = 3, 500
)

// Resize makes the terminal of console as large as the window a sees it
// in (see stream.Console.Resize). One terminal has one size, so whoever
// works on the console decides: while another person holds it, a does not.
// An agent that holds it has no window, so a's counts, but keeps
// agentCols. With redraw, for somebody who joins, a program on the whole
// screen draws it afresh, also when a's window does not count.
// ErrUnsupported means a console without a size, such as a serial line.
func (t *Target) Resize(a Actor, console string, cols, rows int, redraw bool) error {
	spec, err := t.liveSpec(console)
	if err != nil {
		return err
	}
	name := spec.Console.Name()
	if err := t.mayOperate(a, name); err != nil {
		return err
	}
	if cols < minCols || cols > maxCols || rows < minRows || rows > maxRows {
		return fmt.Errorf("a terminal of %d columns and %d rows is not possible", cols, rows)
	}
	t.mu.Lock()
	h := t.holders[name]
	t.mu.Unlock()
	if h != nil && !h.actor.Same(a) {
		if h.actor.Kind != KindAgent {
			if redraw {
				spec.Console.Redraw()
			}
			return &HeldError{Resource: name, Holder: h.actor, Since: h.since}
		}
		cols = max(cols, agentCols)
	}
	return spec.Console.Resize(cols, rows, redraw)
}

// SetLines changes DTR and/or RTS.
func (t *Target) SetLines(ctx context.Context, a Actor, console string, dtr, rts *bool) error {
	spec, err := t.liveSpec(console)
	if err != nil {
		return err
	}
	_, done, err := t.Session(ctx, a, spec.Console.Name(), a.Kind == KindHuman)
	if err != nil {
		return err
	}
	defer done()
	if err := spec.Console.SetLines(dtr, rts); err != nil {
		return err
	}
	t.touch(a)
	detail := ""
	if dtr != nil {
		detail += "dtr=" + strconv.FormatBool(*dtr) + " "
	}
	if rts != nil {
		detail += "rts=" + strconv.FormatBool(*rts)
	}
	t.events.Add(Event{Kind: "lines", Console: spec.Console.Name(), Actor: &a, Detail: detail})
	return nil
}

// SetBaud changes the console speed.
func (t *Target) SetBaud(ctx context.Context, a Actor, console string, baud int) error {
	spec, err := t.liveSpec(console)
	if err != nil {
		return err
	}
	if baud <= 0 {
		return fmt.Errorf("invalid baud rate %d", baud)
	}
	_, done, err := t.Session(ctx, a, spec.Console.Name(), a.Kind == KindHuman)
	if err != nil {
		return err
	}
	defer done()
	if err := spec.Console.SetBaud(baud); err != nil {
		return err
	}
	t.events.Add(Event{Kind: "config", Console: spec.Console.Name(), Actor: &a, Detail: fmt.Sprintf("baud=%d", baud)})
	return nil
}

// Expect waits for a pattern. It never writes; a needs view access to
// the console.
func (t *Target) Expect(ctx context.Context, a Actor, console string, since int64, re *regexp.Regexp, timeout time.Duration) (stream.Match, error) {
	spec, err := t.liveSpec(console)
	if err != nil {
		return stream.Match{}, err
	}
	if err := t.MayRead(a, spec.Console.Name()); err != nil {
		return stream.Match{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return stream.Expect(ctx, spec.Console.Ring(), since, re)
}

// ExpectSend waits for a pattern and replies inside the server the moment it
// matches. The caller must hold control for the whole wait.
func (t *Target) ExpectSend(ctx context.Context, a Actor, console string, since int64, re *regexp.Regexp, reply []byte, timeout time.Duration) (stream.Match, error) {
	spec, err := t.liveSpec(console)
	if err != nil {
		return stream.Match{}, err
	}
	sctx, done, err := t.Session(ctx, a, spec.Console.Name(), false)
	if err != nil {
		return stream.Match{}, err
	}
	defer done()
	wctx, cancel := context.WithTimeout(sctx, timeout)
	defer cancel()
	m, err := stream.ExpectSend(wctx, spec.Console.Ring(), since, re, reply, t.writer(spec, a))
	if err == nil {
		t.events.Add(Event{Kind: "expect_send", Console: spec.Console.Name(), Actor: &a,
			Detail: fmt.Sprintf("matched %q, sent %s", truncate(m.Text, 80), Printable(reply, 80))})
	}
	return m, err
}

// Exec runs one command line and returns its output. prompt may be nil to
// use the console's configured prompt. It fails without writing when an
// earlier command has not returned to the prompt or the shell waits for the
// rest of a line; interrupt sends Ctrl-C first in those cases.
func (t *Target) Exec(ctx context.Context, a Actor, console, cmd string, prompt *regexp.Regexp, timeout time.Duration, interrupt bool) (stream.ExecResult, error) {
	spec, err := t.liveSpec(console)
	if err != nil {
		return stream.ExecResult{}, err
	}
	if prompt == nil {
		prompt = spec.Prompt
	}
	if prompt == nil {
		return stream.ExecResult{}, fmt.Errorf("console %q has no prompt configured; pass a prompt pattern", spec.Console.Name())
	}
	sctx, done, err := t.Session(ctx, a, spec.Console.Name(), false)
	if err != nil {
		return stream.ExecResult{}, err
	}
	defer done()
	wctx, cancel := context.WithTimeout(sctx, timeout)
	defer cancel()
	// Work on a copy: the wait must not hold the lock.
	t.mu.Lock()
	st := spec.exec
	t.mu.Unlock()
	if printed, err := spec.Console.AwaitLogin(wctx, prompt, st.Prompt); err != nil {
		return stream.ExecResult{Output: printed}, err
	}
	t.events.Add(Event{Kind: "exec", Console: spec.Console.Name(), Actor: &a, Detail: truncate(cmd, 200)})
	res, err := stream.ExecWith(wctx, spec.Console.Ring(), cmd, spec.Newline, prompt, &st, interrupt, t.writer(spec, a))
	t.mu.Lock()
	spec.exec = st
	t.mu.Unlock()
	return res, err
}

// Printable renders bytes for humans: printable ASCII as is, everything else
// as C-style escapes, cut to max characters.
func Printable(p []byte, max int) string {
	out := make([]byte, 0, len(p))
	for _, b := range p {
		switch {
		case b == '\r':
			out = append(out, `\r`...)
		case b == '\n':
			out = append(out, `\n`...)
		case b == '\t':
			out = append(out, `\t`...)
		case b == '\\':
			out = append(out, `\\`...)
		case b < 0x20 || b >= 0x7f:
			out = append(out, fmt.Sprintf(`\x%02x`, b)...)
		default:
			out = append(out, b)
		}
	}
	return truncate(string(out), max)
}

func truncate(s string, max int) string {
	if max > 0 && len(s) > max {
		return s[:max] + "…"
	}
	return s
}

// Read limits.
const (
	// DefaultReadBytes is returned when the caller does not ask for a size.
	DefaultReadBytes = 16 << 10
	// MaxReadBytes caps a single read.
	MaxReadBytes = 256 << 10
)

// ReadResult is a slice of console output.
type ReadResult struct {
	// Data is the output. Escape sequences are removed unless raw output
	// was requested, in which case control bytes are shown as \xHH escapes.
	Data string `json:"data"`
	// From is the offset the data starts at; Next is where to continue.
	From int64 `json:"from"`
	Next int64 `json:"next"`
	// Lost counts bytes that were overwritten before they could be read.
	Lost int64 `json:"lost,omitempty"`
	// More reports that output beyond Next is already available.
	More bool `json:"more,omitempty"`
}

// Read returns console output. With since == nil it returns the most recent
// maxBytes of output (a "what is on screen" view). If nothing new is
// available it waits up to wait for output to arrive. a needs view access
// to the console.
func (t *Target) Read(ctx context.Context, a Actor, console string, since *int64, maxBytes int, wait time.Duration, raw bool) (ReadResult, error) {
	spec, err := t.spec(console)
	if err != nil {
		return ReadResult{}, err
	}
	if err := t.MayRead(a, spec.Console.Name()); err != nil {
		return ReadResult{}, err
	}
	if maxBytes <= 0 {
		maxBytes = DefaultReadBytes
	}
	if maxBytes > MaxReadBytes {
		maxBytes = MaxReadBytes
	}
	if wait > MaxWait {
		wait = MaxWait
	}
	ring := spec.Console.Ring()
	start, end := ring.Bounds()
	var from int64
	switch {
	case since == nil:
		from = max(start, end-int64(maxBytes))
	case *since < 0:
		return ReadResult{}, fmt.Errorf("since must be an offset of 0 or more, such as the next value of an earlier read; got %d", *since)
	default:
		from = *since
	}
	if from >= end && wait > 0 {
		wctx, cancel := context.WithTimeout(ctx, wait)
		_ = ring.WaitBeyond(wctx, from)
		cancel()
	}
	data, next, lost := ring.ReadFrom(from, maxBytes)
	_, end = ring.Bounds()
	res := ReadResult{From: next - int64(len(data)), Next: next, Lost: lost, More: next < end}
	if raw {
		res.Data = Printable(data, 0)
	} else {
		res.Data = stream.StripANSI(data)
	}
	return res, nil
}
