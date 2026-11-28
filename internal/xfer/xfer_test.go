package xfer

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"sync"
	"testing"
	"time"
)

// wire is one direction of a serial line. hook may change or drop what is
// written.
type wire struct {
	ch   chan byte
	mu   sync.Mutex
	hook func(p []byte) []byte
}

func newWire() *wire { return &wire{ch: make(chan byte, 1<<16)} }

func (w *wire) write(p []byte) {
	w.mu.Lock()
	if w.hook != nil {
		p = w.hook(append([]byte(nil), p...))
	}
	w.mu.Unlock()
	for _, b := range p {
		w.ch <- b
	}
}

// end is one end of a line.
type end struct{ tx, rx *wire }

func (e end) Write(p []byte) (int, error) { e.tx.write(p); return len(p), nil }

func (e end) Next(ctx context.Context, d time.Duration) (byte, error) {
	select {
	case b := <-e.rx.ch:
		return b, nil
	default:
	}
	select {
	case b := <-e.rx.ch:
		return b, nil
	case <-time.After(d):
		return 0, ErrTimeout
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func line() (sender, receiver end, toReceiver, toSender *wire) {
	a, b := newWire(), newWire()
	return end{tx: a, rx: b}, end{tx: b, rx: a}, a, b
}

// receivers counts the receiving sides still running.
var receivers sync.WaitGroup

func fast(t *testing.T) {
	oldReply, oldStart, oldByte := replyTimeout, StartTimeout, byteTimeout
	replyTimeout, StartTimeout, byteTimeout = 100*time.Millisecond, 500*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() {
		// A receiver that outlives its test would still read the timeouts.
		receivers.Wait()
		replyTimeout, StartTimeout, byteTimeout = oldReply, oldStart, oldByte
	})
}

// firmware is a file with every byte value, runs of control characters and
// a length that fills no block exactly.
func firmware(n int) []byte {
	r := rand.New(rand.NewSource(1))
	b := make([]byte, n)
	r.Read(b)
	copy(b, []byte{0x00, 0x01, 0x0D, 0x0A, 0x11, 0x13, 0x1A, '#', '#', 0x7F, 0x80, 0x8D, 0xA3, 0xFF, 0x18, 0x18})
	return b
}

type received struct {
	name string
	data []byte
	err  error
}

func receive(ctx context.Context, protocol string, l Link, long bool) <-chan received {
	out := make(chan received, 1)
	receivers.Add(1)
	go func() {
		defer receivers.Done()
		var r received
		if protocol == Kermit {
			r.name, r.data, r.err = ReceiveKermit(ctx, l, long)
		} else {
			r.name, r.data, r.err = ReceiveYmodem(ctx, l)
		}
		out <- r
	}()
	return out
}

func TestSendArrivesIntact(t *testing.T) {
	fast(t)
	for _, c := range []struct {
		name, protocol string
		long           bool
		size           int
	}{
		{"kermit short packets", Kermit, false, 5000},
		{"kermit long packets", Kermit, true, 20000},
		{"kermit one byte", Kermit, false, 1},
		{"kermit empty file", Kermit, false, 0},
		{"ymodem", Ymodem, false, 5000},
		{"ymodem exact blocks", Ymodem, false, 2048},
		{"ymodem one byte", Ymodem, false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			s, r, toReceiver, _ := line()
			packets := 0
			toReceiver.hook = func(p []byte) []byte { packets++; return p }
			got := receive(ctx, c.protocol, r, c.long)
			file := firmware(c.size)
			var last, total int64 = -1, 0
			err := Send(ctx, c.protocol, s, "uImage.bin", file, func(sent, all int64) {
				if sent < last {
					t.Errorf("progress went back: %d after %d", sent, last)
				}
				last, total = sent, all
			})
			if err != nil {
				t.Fatal(err)
			}
			res := <-got
			if res.err != nil {
				t.Fatal(res.err)
			}
			if res.name != "uImage.bin" || !bytes.Equal(res.data, file) {
				t.Fatalf("got %q with %d bytes, want %d bytes (equal: %v)", res.name, len(res.data), len(file), bytes.Equal(res.data, file))
			}
			if last != int64(len(file)) || total != int64(len(file)) {
				t.Fatalf("progress ended at %d of %d", last, total)
			}
			if c.protocol == Kermit && c.size > 1000 {
				// Long packets are what makes Kermit bearable at 57600 baud.
				if long := packets < c.size/500; long != c.long {
					t.Fatalf("%d packets for %d bytes; long packets offered: %v", packets, c.size, c.long)
				}
			}
		})
	}
}

// A serial line next to a switching power supply loses and flips bytes.
func TestSendSurvivesANoisyLine(t *testing.T) {
	fast(t)
	for _, protocol := range []string{Kermit, Ymodem} {
		t.Run(protocol, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			s, r, toReceiver, toSender := line()
			n := 0
			toReceiver.hook = func(p []byte) []byte {
				n++
				switch {
				case n%7 == 3 && len(p) > 10:
					p[len(p)/2] ^= 0x20 // a flipped bit
				case n%11 == 5:
					return nil // the whole packet lost
				case n%13 == 6 && len(p) > 10:
					return p[:len(p)-3] // cut short
				}
				return p
			}
			m := 0
			toSender.hook = func(p []byte) []byte {
				if m++; m%9 == 4 {
					return nil // a lost acknowledgement
				}
				return p
			}
			got := receive(ctx, protocol, r, true)
			file := firmware(9000)
			if err := Send(ctx, protocol, s, "fw.bin", file, nil); err != nil {
				t.Fatal(err)
			}
			res := <-got
			if res.err != nil || !bytes.Equal(res.data, file) {
				t.Fatalf("err %v, %d bytes, equal %v", res.err, len(res.data), bytes.Equal(res.data, file))
			}
		})
	}
}

func TestSendFailsClearly(t *testing.T) {
	fast(t)
	ctx, stopAll := context.WithCancel(context.Background())
	defer stopAll()
	for _, protocol := range []string{Kermit, Ymodem} {
		// Nobody is listening: the receive command was not started.
		s, _, _, _ := line()
		if err := Send(ctx, protocol, s, "f", firmware(100), nil); !errors.Is(err, ErrNoReceiver) {
			t.Errorf("%s without a receiver: %v", protocol, err)
		}
		// The receiver goes away halfway.
		s, r, toReceiver, _ := line()
		rctx, stop := context.WithCancel(ctx)
		n := 0
		toReceiver.hook = func(p []byte) []byte {
			if n++; n == 6 {
				stop()
			}
			return p
		}
		receive(rctx, protocol, r, false)
		if err := Send(ctx, protocol, s, "f", firmware(20000), nil); !errors.Is(err, ErrTooManyRetries) {
			t.Errorf("%s with a receiver that left: %v", protocol, err)
		}
		// Control is taken back: the context ends.
		s, r, _, _ = line()
		cctx, cancel := context.WithCancelCause(ctx)
		receive(ctx, protocol, r, false)
		why := errors.New("control revoked")
		go func() { time.Sleep(30 * time.Millisecond); cancel(why) }()
		if err := Send(cctx, protocol, slow{s}, "f", firmware(200000), nil); !errors.Is(err, why) {
			t.Errorf("%s cancelled: %v", protocol, err)
		}
	}
	if err := Send(context.Background(), "zmodem", nil, "f", nil, nil); err == nil {
		t.Error("an unknown protocol was accepted")
	}
}

// slow is a line at a serial port's pace.
type slow struct{ end }

func (s slow) Write(p []byte) (int, error) {
	time.Sleep(2 * time.Millisecond)
	return s.end.Write(p)
}

func TestYmodemReceiverCancels(t *testing.T) {
	fast(t)
	s, r, _, _ := line()
	go func() { _, _ = r.Write([]byte{'C', yCAN, yCAN}) }()
	if err := Send(context.Background(), Ymodem, s, "f", firmware(100), nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("got %v", err)
	}
}

func TestKermitPacketsCarryNoControlCharacters(t *testing.T) {
	// U-Boot drops a packet with any byte below 0x20 in it.
	var enc []byte
	for b := 0; b < 256; b++ {
		enc = kEncode(enc, byte(b))
	}
	for _, p := range [][]byte{kPacket(5, 'D', enc[:80]), kPacket(63, 'D', enc)} {
		for i, b := range p[1 : len(p)-1] {
			if b&0xE0 == 0 {
				t.Fatalf("control character %#x at %d", b, i+1)
			}
		}
	}
	// And the quoting is what U-Boot undoes.
	var dec []byte
	for i := 0; i < len(enc); i++ {
		if enc[i] == kQuote {
			i++
			dec = append(dec, kDecode(enc[i]))
		} else {
			dec = append(dec, enc[i])
		}
	}
	for b := 0; b < 256; b++ {
		if dec[b] != byte(b) {
			t.Fatalf("byte %#x came back as %#x", b, dec[b])
		}
	}
}

func TestCRC16(t *testing.T) {
	if got := crc16([]byte("123456789")); got != 0x31C3 {
		t.Fatalf("crc16 = %#x, want 0x31c3", got)
	}
}
