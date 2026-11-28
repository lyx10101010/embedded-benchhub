package relay

import (
	"errors"
	"strings"
	"testing"
)

// fakeHID is one HID relay board in memory, speaking the real reports.
type fakeHID struct {
	serial string
	state  byte
	closed bool
	sent   [][]byte
}

func (f *fakeHID) GetFeature(buf []byte) error {
	if len(buf) != 9 || buf[0] != 0 {
		return errors.New("bad report buffer")
	}
	copy(buf[1:6], f.serial)
	buf[8] = f.state
	return nil
}

func (f *fakeHID) SetFeature(buf []byte) error {
	if len(buf) != 9 || buf[0] != 0 {
		return errors.New("bad report buffer")
	}
	f.sent = append(f.sent, append([]byte(nil), buf...))
	bit := byte(1) << (buf[2] - 1)
	switch buf[1] {
	case 0xFF:
		f.state |= bit
	case 0xFD:
		f.state &^= bit
	default:
		return errors.New("unknown command")
	}
	return nil
}

func (f *fakeHID) Close() error { f.closed = true; return nil }

func plug(devs ...*fakeHID) func() ([]hidDevice, error) {
	return func() ([]hidDevice, error) {
		out := make([]hidDevice, len(devs))
		for i, d := range devs {
			d.closed = false
			out[i] = d
		}
		return out, nil
	}
}

func TestHIDSetAndReadBack(t *testing.T) {
	dev := &fakeHID{serial: "AB12C"}
	b := &HID{open: plug(dev)}
	if err := b.Set(2, true); err != nil {
		t.Fatal(err)
	}
	want := []byte{0, 0xFF, 2, 0, 0, 0, 0, 0, 0}
	if string(dev.sent[0]) != string(want) {
		t.Fatalf("sent % X, want % X", dev.sent[0], want)
	}
	if on, ok, err := b.Get(2); !on || !ok || err != nil {
		t.Fatalf("relay 2: on=%v ok=%v err=%v", on, ok, err)
	}
	if on, _, _ := b.Get(1); on {
		t.Fatal("relay 1 reads as energised")
	}
	if err := b.Set(2, false); err != nil {
		t.Fatal(err)
	}
	if dev.sent[1][1] != 0xFD || dev.sent[1][2] != 2 {
		t.Fatalf("sent % X", dev.sent[1])
	}
	if on, _, _ := b.Get(2); on {
		t.Fatal("relay 2 still energised")
	}
	if !dev.closed {
		t.Fatal("the device was left open")
	}
	if err := b.Set(9, true); err == nil {
		t.Fatal("relay 9 was accepted")
	}
}

func TestHIDPicksTheBoardBySerial(t *testing.T) {
	a, c := &fakeHID{serial: "AAAAA"}, &fakeHID{serial: "CCCCC"}
	b := &HID{Serial: "ccccc", open: plug(a, c)}
	if err := b.Set(1, true); err != nil {
		t.Fatal(err)
	}
	if len(a.sent) != 0 || len(c.sent) != 1 {
		t.Fatal("the command went to the wrong board")
	}
	if !a.closed || !c.closed {
		t.Fatal("a device was left open")
	}

	// Without a serial number, two boards are one too many: guessing
	// would cut the power of the wrong device.
	b = &HID{open: plug(a, c)}
	err := b.Set(1, true)
	if err == nil || !strings.Contains(err.Error(), "AAAAA") || !strings.Contains(err.Error(), "CCCCC") {
		t.Fatalf("two boards, no serial: %v", err)
	}
	if len(a.sent) != 0 {
		t.Fatal("a command was sent anyway")
	}

	b = &HID{Serial: "ZZZZZ", open: plug(a, c)}
	if err := b.Set(1, true); err == nil || !strings.Contains(err.Error(), "not plugged in") {
		t.Fatalf("missing board: %v", err)
	}
	b = &HID{open: plug()}
	if err := b.Set(1, true); err == nil || !strings.Contains(err.Error(), "no USB HID relay") {
		t.Fatalf("no board: %v", err)
	}
}

func TestListHID(t *testing.T) {
	got, err := listHID(plug(&fakeHID{serial: "AAAAA"}, &fakeHID{serial: "CCCCC", state: 1}))
	if err != nil || len(got) != 2 || got[0].Serial != "AAAAA" || got[1].Serial != "CCCCC" {
		t.Fatalf("%+v, %v", got, err)
	}
}
