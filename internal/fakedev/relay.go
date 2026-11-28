//go:build !windows

package fakedev

import (
	"os"

	"github.com/creack/pty"
	"golang.org/x/term"
)

// Relay is a simulated LCUS relay board on a pseudo terminal. It obeys the
// four-byte commands of the real board and ignores a frame with a wrong
// checksum, as the real one does.
type Relay struct {
	master *os.File
	slave  *os.File
	// Path is the serial device to open.
	Path string
}

// NewRelay opens the board. set is called for each valid command, with the
// relay number and whether it is energised.
func NewRelay(set func(channel int, energized bool)) (*Relay, error) {
	master, slave, err := pty.Open()
	if err != nil {
		return nil, err
	}
	if _, err := term.MakeRaw(int(slave.Fd())); err != nil {
		_ = master.Close()
		_ = slave.Close()
		return nil, err
	}
	r := &Relay{master: master, slave: slave, Path: slave.Name()}
	go r.run(set)
	return r, nil
}

// WireTo puts relay 1 into d's supply line through the normally-closed
// contact: the board has power while the relay is released.
func WireTo(d *Device) (*Relay, error) {
	return NewRelay(func(channel int, energized bool) {
		if channel == 1 {
			d.SetPower(!energized)
		}
	})
}

func (r *Relay) run(set func(int, bool)) {
	var frame []byte
	buf := make([]byte, 64)
	for {
		n, err := r.master.Read(buf)
		for _, b := range buf[:n] {
			// A frame starts with 0xA0; anything else between frames
			// is noise.
			if len(frame) == 0 && b != 0xA0 {
				continue
			}
			frame = append(frame, b)
			if len(frame) < 4 {
				continue
			}
			if frame[3] == frame[0]+frame[1]+frame[2] && frame[2] <= 1 {
				set(int(frame[1]), frame[2] == 1)
			}
			frame = frame[:0]
		}
		if err != nil {
			return
		}
	}
}

// Close unplugs the board.
func (r *Relay) Close() error {
	_ = r.slave.Close()
	return r.master.Close()
}
