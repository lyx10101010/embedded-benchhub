package target

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// linePort is a port that can be opened again and records its modem lines.
type linePort struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	lines  *[]string
	mu     *sync.Mutex
	noLine bool
}

func (p *linePort) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *linePort) Write(b []byte) (int, error) { return len(b), nil }
func (p *linePort) Close() error                { return p.r.Close() }
func (p *linePort) set(s string) error {
	if p.noLine {
		return stream.ErrUnsupported
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	*p.lines = append(*p.lines, s)
	return nil
}
func (p *linePort) SetDTR(on bool) error {
	return p.set(map[bool]string{true: "DTR", false: "dtr"}[on])
}
func (p *linePort) SetRTS(on bool) error {
	return p.set(map[bool]string{true: "RTS", false: "rts"}[on])
}

// fakeFlasher records what it was asked and checks that it has the port
// to itself.
type fakeFlasher struct {
	console *stream.Console
	mu      sync.Mutex
	calls   []string
	fail    error
	wait    time.Duration
	hadPort bool
	missing error
	readies atomic.Int64
	// port is the port and the adapter it was told last (MovePort).
	port string
}

func (f *fakeFlasher) Tool() string { return "faketool" }

func (f *fakeFlasher) Ready() error {
	f.readies.Add(1)
	return f.missing
}

func (f *fakeFlasher) Flash(ctx context.Context, parts []FlashPart, eraseAll bool) (string, error) {
	f.mu.Lock()
	f.hadPort = f.hadPort || f.console.Status().Connected
	f.calls = append(f.calls, describeParts(parts, eraseAll))
	f.mu.Unlock()
	select {
	case <-time.After(f.wait):
	case <-ctx.Done():
		return "stopped", context.Cause(ctx)
	}
	if f.fail != nil {
		return "A fatal error occurred", f.fail
	}
	return "Hash of data verified.", nil
}

func (f *fakeFlasher) Reset(set func(dtr, rts *bool) error) error {
	on, off := true, false
	if err := set(&off, &on); err != nil {
		return err
	}
	return set(&off, &off)
}

func (f *fakeFlasher) did() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "|")
}

// flashTarget is a board whose first console has a flashing tool and
// whose second has none.
func flashTarget(t *testing.T, noLine bool) (*Target, *fakeFlasher, func() string) {
	t.Helper()
	var (
		mu    sync.Mutex
		lines []string
	)
	open := func() (stream.Port, error) {
		pr, pw := io.Pipe()
		return &linePort{r: pr, w: pw, lines: &lines, mu: &mu, noLine: noLine}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var specs []ConsoleSpec
	f := &fakeFlasher{}
	for _, name := range []string{"uart0", "shell"} {
		c := stream.NewConsole(stream.ConsoleOptions{Name: name, Open: open, RetryInterval: 10 * time.Millisecond})
		go c.Run(ctx)
		specs = append(specs, ConsoleSpec{Console: c})
	}
	f.console = specs[0].Console
	specs[0].Flasher = f
	deadline := time.Now().Add(time.Second)
	for !(specs[0].Console.Status().Connected && specs[1].Console.Status().Connected) && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	tg := New("board", "", specs, NewEventLog(0))
	tg.SetAccess(benchAccess)
	return tg, f, func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(lines, ",")
	}
}

var app = []FlashPart{{File: "/tmp/app.bin", Name: "app.bin", Address: 0x10000}}

func TestSerialFlashNeedsControl(t *testing.T) {
	tg, f, _ := flashTarget(t, false)
	ctx := context.Background()
	if _, err := tg.SerialFlash(ctx, viewer, "uart0", app, false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if _, err := tg.SerialFlash(ctx, claude, "uart0", app, false); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("agent without control: %v", err)
	}
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if _, err := tg.SerialFlash(ctx, claude, "uart0", app, false); !errors.As(err, &held) {
		t.Fatalf("agent while a person holds the board: %v", err)
	}
	if _, err := tg.SerialFlash(ctx, bob, "uart0", app, false); !errors.As(err, &held) {
		t.Fatalf("another person: %v", err)
	}
	if _, err := tg.SerialFlash(ctx, alice, "shell", app, false); !errors.Is(err, ErrNoFlasher) {
		t.Fatalf("a console without a tool: %v", err)
	}
	if _, err := tg.SerialFlash(ctx, alice, "nope", app, false); !errors.Is(err, ErrUnknown) {
		t.Fatalf("an unknown console: %v", err)
	}
	if _, err := tg.SerialFlash(ctx, alice, "uart0", nil, false); err == nil {
		t.Fatal("a flash without files was accepted")
	}
	if got := f.did(); got != "" {
		t.Fatalf("refused calls reached the tool: %s", got)
	}
}

func TestSerialFlashLendsThePortAndResets(t *testing.T) {
	tg, f, lines := flashTarget(t, false)
	f.wait = 100 * time.Millisecond
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var (
		res SerialFlashResult
		err error
	)
	go func() {
		res, err = tg.SerialFlash(context.Background(), claude, "uart0", app, true)
		close(done)
	}()
	// While the tool runs the console shows it and takes no keys.
	deadline := time.Now().Add(time.Second)
	for f.did() == "" && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	st := tg.Status().Consoles[0]
	if st.Connected || st.Transfer == nil || st.Transfer.Protocol != "faketool" || st.Flasher != "faketool" {
		t.Fatalf("console while flashing: %+v", st)
	}
	if err := tg.Write(context.Background(), claude, "uart0", []byte("x"), WriteOptions{}); !errors.Is(err, ErrTransfer) {
		t.Fatalf("typing while flashing: %v", err)
	}
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if f.hadPort {
		t.Fatal("the tool ran while the console still had the port")
	}
	if got := f.did(); got != "app.bin at 0x10000 (after erasing the whole flash)" {
		t.Fatalf("tool saw %q", got)
	}
	if !res.Reset || res.Log != "Hash of data verified." || lines() != "dtr,RTS,dtr,rts" {
		t.Fatalf("result %+v, lines %s", res, lines())
	}
	if st := tg.Status().Consoles[0]; !st.Connected || st.Transfer != nil {
		t.Fatalf("console afterwards: %+v", st)
	}
	var seen []string
	evs, _ := tg.Events().Since(0)
	for _, e := range evs {
		if e.Kind == "flash" {
			seen = append(seen, e.Detail)
		}
	}
	if len(seen) != 2 || !strings.Contains(seen[0], "app.bin at 0x10000") || !strings.Contains(seen[1], "done") {
		t.Fatalf("timeline: %q", seen)
	}
}

// A tool that is not installed is found out before the port is given up:
// closing and reopening a USB serial port can reset the chip, which must
// not happen for a flash that never starts.
func TestSerialFlashWithoutTheToolLeavesThePort(t *testing.T) {
	tg, f, lines := flashTarget(t, false)
	f.missing = errors.New("faketool not found")
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	_, err := tg.SerialFlash(context.Background(), claude, "uart0", app, false)
	var missing *ToolMissingError
	if !errors.As(err, &missing) || err.Error() != "faketool not found" {
		t.Fatalf("err = %v", err)
	}
	if f.did() != "" || lines() != "" {
		t.Fatalf("tool ran %q, lines %q", f.did(), lines())
	}
	if st := tg.Status().Consoles[0]; !st.Connected || st.Transfer != nil {
		t.Fatalf("console afterwards: %+v", st)
	}
	evs, _ := tg.Events().Since(0)
	for _, e := range evs {
		if e.Kind == "flash" {
			t.Fatalf("timeline has a flash: %+v", e)
		}
	}
	if what, _ := tg.Flashing(); what != "" {
		t.Fatalf("board still marked as flashing: %s", what)
	}
}

// Access and control are checked before the tool is looked for: a
// caller who may not flash learns nothing about the tool, and does not
// make the bench look for it.
func TestSerialFlashChecksControlBeforeTheTool(t *testing.T) {
	tg, f, _ := flashTarget(t, false)
	f.missing = errors.New("faketool not found")
	ctx := context.Background()
	if _, err := tg.SerialFlash(ctx, viewer, "uart0", app, false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if _, err := tg.SerialFlash(ctx, claude, "uart0", app, false); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("agent without control: %v", err)
	}
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if _, err := tg.SerialFlash(ctx, bob, "uart0", app, false); !errors.As(err, &held) {
		t.Fatalf("another person: %v", err)
	}
	if f.readies.Load() != 0 {
		t.Fatalf("the tool was looked for %d times for callers who may not flash", f.readies.Load())
	}
	var missing *ToolMissingError
	if _, err := tg.SerialFlash(ctx, alice, "uart0", app, false); !errors.As(err, &missing) {
		t.Fatalf("the holder: %v", err)
	}
}

// A failed flash must give the port back.
func TestSerialFlashGivesThePortBack(t *testing.T) {
	tg, f, lines := flashTarget(t, false)
	f.fail = errors.New("exit status 2")
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	res, err := tg.SerialFlash(context.Background(), claude, "uart0", app, false)
	if err == nil || res.Log != "A fatal error occurred" || res.Reset {
		t.Fatalf("failed flash: %+v, %v", res, err)
	}
	if st := tg.Status().Consoles[0]; !st.Connected || st.Transfer != nil {
		t.Fatalf("console after a failed flash: %+v", st)
	}
	if lines() != "" {
		t.Fatalf("a chip that was not flashed was reset: %s", lines())
	}
}

// A flash runs to completion when a person takes control halfway, or when
// the caller goes away (a dropped HTTP request or mesh link): stopping the
// tool would leave the chip half-written. The port comes back and the
// chip is reset afterwards.
func TestSerialFlashFinishesWhenControlOrCallerGoes(t *testing.T) {
	for _, how := range []string{"take over", "caller gone"} {
		t.Run(how, func(t *testing.T) {
			tg, f, lines := flashTarget(t, false)
			if _, err := tg.Acquire(claude, nil); err != nil {
				t.Fatal(err)
			}
			f.wait = 300 * time.Millisecond
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type result struct {
				res SerialFlashResult
				err error
			}
			done := make(chan result, 1)
			go func() {
				res, err := tg.SerialFlash(ctx, claude, "uart0", app, false)
				done <- result{res, err}
			}()
			deadline := time.Now().Add(time.Second)
			for f.did() == "" && time.Now().Before(deadline) {
				time.Sleep(2 * time.Millisecond)
			}
			if how == "take over" {
				if _, err := tg.Acquire(alice, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			select {
			case r := <-done:
				if r.err != nil || r.res.Log != "Hash of data verified." {
					t.Fatalf("flash: %+v, %v", r.res, r.err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the flash did not finish")
			}
			if st := tg.Status().Consoles[0]; !st.Connected || st.Transfer != nil {
				t.Fatalf("console after the flash: %+v", st)
			}
			if lines() == "" {
				t.Fatal("the flashed chip was not reset")
			}
		})
	}
}

// A port without modem lines (a pseudo terminal, some adapters) cannot
// reset the chip; the flash still succeeded and says so.
func TestSerialFlashWithoutModemLines(t *testing.T) {
	tg, _, _ := flashTarget(t, true)
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	res, err := tg.SerialFlash(context.Background(), alice, "uart0", app, false)
	if err != nil || res.Reset || !strings.Contains(res.ResetNote, "reset it another way") {
		t.Fatalf("%+v, %v", res, err)
	}
}
