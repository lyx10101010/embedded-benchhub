package relay

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
)

// The board understands exactly these four bytes per command; a wrong
// checksum is ignored without any sign.
func TestLCUSFramesOnARealPort(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	defer master.Close()
	defer slave.Close()
	b := &LCUS{Port: slave.Name()}
	read := func() []byte {
		buf := make([]byte, 4)
		_ = master.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(master, buf); err != nil {
			t.Fatal(err)
		}
		return buf
	}
	for _, c := range []struct {
		ch   int
		on   bool
		want []byte
	}{
		{1, true, []byte{0xA0, 0x01, 0x01, 0xA2}},
		{1, false, []byte{0xA0, 0x01, 0x00, 0xA1}},
		{2, true, []byte{0xA0, 0x02, 0x01, 0xA3}},
		{8, false, []byte{0xA0, 0x08, 0x00, 0xA8}},
	} {
		if err := b.Set(c.ch, c.on); err != nil {
			t.Fatal(err)
		}
		if got := read(); string(got) != string(c.want) {
			t.Fatalf("relay %d on=%v: sent % X, want % X", c.ch, c.on, got, c.want)
		}
	}
	if _, ok, err := b.Get(1); ok || err != nil {
		t.Fatalf("an LCUS board cannot be read back: ok=%v err=%v", ok, err)
	}
}

func TestLCUSErrors(t *testing.T) {
	b := &LCUS{Port: "/nonexistent/port", ListPorts: func() ([]serial.PortInfo, error) {
		return []serial.PortInfo{{Name: "COM18", IsUSB: true, VID: "1A86", PID: "7523", Product: "USB-SERIAL CH340 (COM18)"}}, nil
	}}
	// The board's adapter is named after its USB socket on Windows: say
	// which ports there are.
	if err := b.Set(1, true); err == nil || !strings.Contains(err.Error(), "USB serial ports now: COM18 (USB-SERIAL CH340)") {
		t.Fatalf("a missing port: %v", err)
	}
	if err := (&LCUS{Port: "x"}).Set(0, true); err == nil {
		t.Fatal("relay 0 was accepted")
	}
	if err := (&LCUS{Port: "x"}).Set(9, true); err == nil {
		t.Fatal("relay 9 was accepted")
	}
}

// fakeBoard is a relay board in memory.
type fakeBoard struct {
	energized map[int]bool
	readable  bool
	fail      error
}

func (f *fakeBoard) Set(ch int, on bool) error {
	if f.fail != nil {
		return f.fail
	}
	if f.energized == nil {
		f.energized = map[int]bool{}
	}
	f.energized[ch] = on
	return nil
}

func (f *fakeBoard) Get(ch int) (bool, bool, error) {
	if !f.readable {
		return false, false, nil
	}
	return f.energized[ch], true, f.fail
}

func (f *fakeBoard) String() string { return "fake relay" }

func TestSwitchContact(t *testing.T) {
	// Wired through the normally-closed contact, the board has power
	// while the relay is released.
	nc := &fakeBoard{}
	s := &Switch{Board: nc, Channel: 2, NormallyClosed: true}
	if st, _ := s.State(); st != Unknown {
		t.Fatalf("state before the first command: %q", st)
	}
	if err := s.Set(false); err != nil {
		t.Fatal(err)
	}
	if !nc.energized[2] {
		t.Fatal("power off must energise a normally-closed relay")
	}
	if st, _ := s.State(); st != Off {
		t.Fatalf("state %q", st)
	}
	if err := s.Set(true); err != nil {
		t.Fatal(err)
	}
	if nc.energized[2] {
		t.Fatal("power on must release a normally-closed relay")
	}

	no := &fakeBoard{}
	s = &Switch{Board: no, Channel: 1}
	if err := s.Set(true); err != nil {
		t.Fatal(err)
	}
	if !no.energized[1] {
		t.Fatal("power on must energise a normally-open relay")
	}
	if st, _ := s.State(); st != On {
		t.Fatalf("state %q", st)
	}
}

func TestSwitchReadsBackWhenTheBoardCan(t *testing.T) {
	// Someone pressed the relay with another tool: a readable board says so.
	b := &fakeBoard{readable: true, energized: map[int]bool{1: true}}
	s := &Switch{Board: b, Channel: 1, NormallyClosed: true}
	if st, err := s.State(); st != Off || err != nil {
		t.Fatalf("state %q, %v", st, err)
	}
	b.energized[1] = false
	if st, _ := s.State(); st != On {
		t.Fatalf("state %q", st)
	}
}

func TestSwitchKeepsTheErrorOfAFailedCommand(t *testing.T) {
	b := &fakeBoard{fail: errors.New("unplugged")}
	s := &Switch{Board: b, Channel: 1}
	if err := s.Set(true); err == nil {
		t.Fatal("no error")
	}
	if st, _ := s.State(); st != Unknown {
		t.Fatalf("state after a failed command: %q", st)
	}
	if s.LastError() == "" {
		t.Fatal("the error was forgotten")
	}
	b.fail = nil
	if err := s.Set(true); err != nil {
		t.Fatal(err)
	}
	if s.LastError() != "" {
		t.Fatal("the error outlived a good command")
	}
}
