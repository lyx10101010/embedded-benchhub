package target

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/xfer"
)

// ErrTransfer means a file transfer owns the console's input.
var ErrTransfer = errors.New("a file is being sent on this console; wait for it to finish, or take control to stop it")

// MaxTransfer caps a file sent over a console. At 115200 baud this much
// already takes about an hour.
const MaxTransfer = 64 << 20

// TransferStatus is the progress of a file transfer.
type TransferStatus struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Sent     int64  `json:"sent"`
	Total    int64  `json:"total"`
}

// SendFileOptions describe a file to send over a console.
type SendFileOptions struct {
	// Protocol is xfer.Kermit or xfer.Ymodem.
	Protocol string
	// Name is the file name told to the receiver.
	Name string
	Data []byte
	// Command is typed first, followed by the console's newline: the
	// receive command of the bootloader, for example "loadb". It may be
	// empty when the receiver already waits.
	Command string
}

// SendFileResult says how a transfer went.
type SendFileResult struct {
	Bytes    int64         `json:"bytes"`
	Duration time.Duration `json:"-"`
	// Seconds is Duration for JSON.
	Seconds float64 `json:"seconds"`
	// Next is the console offset after the transfer: what the receiver
	// printed about it starts here.
	Next int64 `json:"next"`
}

// ringLink is a console seen as an xfer.Link: bytes from the device come
// out of the ring buffer, from the offset the transfer started at.
type ringLink struct {
	console *stream.Console
	off     int64
	buf     []byte
}

func (l *ringLink) Write(p []byte) (int, error) {
	if err := l.console.Write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (l *ringLink) Next(ctx context.Context, wait time.Duration) (byte, error) {
	for len(l.buf) == 0 {
		l.buf, l.off, _ = l.console.Ring().ReadFrom(l.off, 4096)
		if len(l.buf) > 0 {
			break
		}
		if wait <= 0 {
			return 0, xfer.ErrTimeout
		}
		wctx, cancel := context.WithTimeout(ctx, wait)
		err := l.console.Ring().WaitBeyond(wctx, l.off)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return 0, context.Cause(ctx)
			}
			return 0, xfer.ErrTimeout
		}
	}
	b := l.buf[0]
	l.buf = l.buf[1:]
	return b, nil
}

// How long settle waits for the device to answer a command, and how long
// the line must then be silent.
const (
	settleMax   = 2 * time.Second
	settleQuiet = 200 * time.Millisecond
)

// settle waits until the device has answered a command typed at offset off
// and has been silent for a moment, and returns the offset reached. It
// gives up after settleMax: a device that prints nothing, or never stops,
// still gets its file.
func settle(ctx context.Context, ring *stream.Ring, off int64) int64 {
	ctx, cancel := context.WithTimeout(ctx, settleMax)
	defer cancel()
	for wait := settleMax; ; wait = settleQuiet {
		wctx, stop := context.WithTimeout(ctx, wait)
		err := ring.WaitBeyond(wctx, off)
		stop()
		_, off = ring.Bounds()
		if err != nil {
			return off
		}
	}
}

// SendFile sends a file to the device over a console with a serial
// transfer protocol, for a bootloader without network. The caller needs
// control, as for typing; while the transfer runs, nothing else can be
// typed on the console. Taking control back stops it.
//
// The file's bytes are not written to the session log: megabytes of
// packets would bury everything else. The timeline says what was sent.
func (t *Target) SendFile(ctx context.Context, a Actor, console string, opt SendFileOptions) (SendFileResult, error) {
	spec, err := t.liveSpec(console)
	if err != nil {
		return SendFileResult{}, err
	}
	if opt.Protocol != xfer.Kermit && opt.Protocol != xfer.Ymodem {
		return SendFileResult{}, fmt.Errorf("unknown protocol %q: use %s (U-Boot loadb) or %s (U-Boot loady)", opt.Protocol, xfer.Kermit, xfer.Ymodem)
	}
	if len(opt.Data) == 0 {
		return SendFileResult{}, errors.New("the file is empty")
	}
	if len(opt.Data) > MaxTransfer {
		return SendFileResult{}, fmt.Errorf("the file is larger than %d MiB", MaxTransfer>>20)
	}
	sctx, done, err := t.Session(ctx, a, spec.Console.Name(), a.Kind == KindHuman)
	if err != nil {
		return SendFileResult{}, err
	}
	defer done()
	name := spec.Console.Name()
	// cmdOff is where the device's answer to the command starts.
	var cmdOff int64
	if opt.Command != "" {
		nl := spec.Newline
		if nl == "" {
			nl = "\r"
		}
		_, cmdOff = spec.Console.Ring().Bounds()
		if err := t.writer(spec, a)([]byte(opt.Command + nl)); err != nil {
			return SendFileResult{}, err
		}
		t.events.Add(Event{Kind: "write", Console: name, Actor: &a, Detail: Printable([]byte(opt.Command+nl), 80)})
	}
	total := int64(len(opt.Data))
	t.mu.Lock()
	if spec.transfer != nil {
		t.mu.Unlock()
		return SendFileResult{}, ErrTransfer
	}
	spec.transfer = &TransferStatus{Name: opt.Name, Protocol: opt.Protocol, Total: total}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		spec.transfer = nil
		t.mu.Unlock()
	}()
	t.events.Add(Event{Kind: "transfer", Console: name, Actor: &a,
		Detail: fmt.Sprintf("sending %s (%d bytes) with %s", opt.Name, total, opt.Protocol)})

	start := time.Now()
	_, end := spec.Console.Ring().Bounds()
	if opt.Command != "" && opt.Protocol == xfer.Kermit {
		// U-Boot does not read its UART while it prints "Ready for
		// binary download": a first packet sent now would be lost and
		// cost a retry timeout. A YMODEM receiver speaks first, so there
		// the sender waits anyway.
		end = settle(sctx, spec.Console.Ring(), cmdOff)
	}
	link := &ringLink{console: spec.Console, off: end}
	err = xfer.Send(sctx, opt.Protocol, link, opt.Name, opt.Data, func(sent, _ int64) {
		t.mu.Lock()
		spec.transfer.Sent = sent
		t.mu.Unlock()
		// A long transfer is not an idle person.
		t.touch(a)
	})
	took := time.Since(start)
	_, next := spec.Console.Ring().Bounds()
	if err != nil {
		if !errors.Is(err, xfer.ErrNoReceiver) {
			// Tell the receiver to give up: Ctrl-C for U-Boot's Kermit,
			// CAN for YMODEM. The Ctrl-C after the CANs clears them from
			// the command line if no receiver was running.
			stop := []byte{0x03, 0x03}
			if opt.Protocol == xfer.Ymodem {
				stop = []byte{0x18, 0x18, 0x18, 0x18, 0x18, 0x03}
			}
			_ = spec.Console.Write(stop)
		}
		t.mu.Lock()
		sent := spec.transfer.Sent
		t.mu.Unlock()
		t.events.Add(Event{Kind: "transfer", Console: name, Actor: &a,
			Detail: fmt.Sprintf("sending %s stopped after %d of %d bytes: %v", opt.Name, sent, total, err)})
		return SendFileResult{Bytes: sent, Duration: took, Seconds: took.Seconds(), Next: next}, err
	}
	// The receiver now prints what it got and does not read meanwhile: a
	// command typed at once would be lost, and its prompt would be taken
	// for the answer. Return when the line is silent again.
	settle(sctx, spec.Console.Ring(), next)
	rate := float64(total) / max(took.Seconds(), 0.001)
	t.events.Add(Event{Kind: "transfer", Console: name, Actor: &a,
		Detail: fmt.Sprintf("sent %s (%d bytes) in %s, %.0f bytes/s", opt.Name, total, took.Round(100*time.Millisecond), rate)})
	return SendFileResult{Bytes: total, Duration: took, Seconds: took.Seconds(), Next: next}, nil
}
