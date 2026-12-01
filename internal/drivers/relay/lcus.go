package relay

import (
	"fmt"
	"time"

	bug "go.bug.st/serial"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
)

// LCUSChannels is the largest LCUS board.
const LCUSChannels = 8

// LCUS is a relay board of the LCUS family (LCUS-1, -2, -4, -8): a USB
// serial adapter and a small controller that takes four-byte commands at
// 9600 baud. It cannot be read back.
//
// The port is opened for each command and closed again: commands are rare,
// and a board that was unplugged and plugged in again needs no care.
type LCUS struct {
	// Port is the serial port, for example COM7 or /dev/ttyUSB1.
	Port string
	// ListPorts lists the serial ports when Port is not there, to say
	// where the board may be; nil uses serial.List.
	ListPorts func() ([]serial.PortInfo, error)
}

// String returns the port name.
func (b *LCUS) String() string { return b.Port }

// Set energises or releases a relay.
func (b *LCUS) Set(channel int, energized bool) error {
	if channel < 1 || channel > LCUSChannels {
		return fmt.Errorf("relay %d: an LCUS board has relays 1 to %d", channel, LCUSChannels)
	}
	state := byte(0)
	if energized {
		state = 1
	}
	frame := []byte{0xA0, byte(channel), state, 0}
	frame[3] = frame[0] + frame[1] + frame[2]
	port, err := bug.Open(b.Port, &bug.Mode{BaudRate: 9600, DataBits: 8, Parity: bug.NoParity, StopBits: bug.OneStopBit})
	if err != nil {
		err = fmt.Errorf("relay on %s: %w", b.Port, err)
		if serial.NotThere(err) {
			list := b.ListPorts
			if list == nil {
				list = serial.List
			}
			if ports, lerr := list(); lerr == nil {
				err = fmt.Errorf("%w%s", err, serial.WhereNow(b.Port, nil, ports))
			}
		}
		return err
	}
	defer port.Close()
	if _, err := port.Write(frame); err != nil {
		return fmt.Errorf("relay on %s: %w", b.Port, err)
	}
	// Closing a port can drop bytes that are still in the adapter.
	_ = port.Drain()
	time.Sleep(20 * time.Millisecond)
	return nil
}

// Get reports that the board cannot be read.
func (b *LCUS) Get(int) (energized, ok bool, err error) { return false, false, nil }
