package relay

import (
	"fmt"
	"strings"
)

// HID relay boards (sold as "USB relay module", 1 to 8 relays) are USB HID
// devices with this ID. They need no driver, can be read back, and each
// carries a five-character name of its own.
const (
	hidVendor  = 0x16C0
	hidProduct = 0x05DF
	// HIDChannels is the largest HID board.
	HIDChannels = 8
)

// hidDevice is an open HID relay board. Both calls take the nine-byte
// buffer of the board's only report: the report number 0, then eight
// bytes of data.
type hidDevice interface {
	GetFeature(buf []byte) error
	SetFeature(buf []byte) error
	Close() error
}

// HID is a USB HID relay board. Like LCUS, it is opened for each command.
type HID struct {
	// Serial is the board's own name, for example "AB12C". It may be
	// empty while only one board is plugged in.
	Serial string

	// open opens every HID relay board; tests replace it.
	open func() ([]hidDevice, error)
}

// HIDInfo describes a HID relay board that is plugged in.
type HIDInfo struct {
	Serial string `json:"serial"`
}

// String names the board.
func (b *HID) String() string {
	if b.Serial == "" {
		return "USB HID relay"
	}
	return "USB HID relay " + b.Serial
}

func hidSerial(d hidDevice) (serial string, state byte, err error) {
	buf := make([]byte, 9)
	if err := d.GetFeature(buf); err != nil {
		return "", 0, err
	}
	return strings.TrimRight(string(buf[1:6]), "\x00 "), buf[8], nil
}

// with runs f on the board this HID names and closes every device again.
func (b *HID) with(f func(d hidDevice, state byte) error) error {
	open := b.open
	if open == nil {
		open = openHID
	}
	devs, err := open()
	defer func() {
		for _, d := range devs {
			_ = d.Close()
		}
	}()
	if err != nil {
		return err
	}
	if len(devs) == 0 {
		return fmt.Errorf("no USB HID relay is plugged in")
	}
	var (
		found   hidDevice
		state   byte
		serials []string
	)
	for _, d := range devs {
		s, st, err := hidSerial(d)
		if err != nil {
			return fmt.Errorf("USB HID relay: %w", err)
		}
		serials = append(serials, s)
		if b.Serial == "" || strings.EqualFold(s, b.Serial) {
			found, state = d, st
		}
	}
	switch {
	case b.Serial == "" && len(devs) > 1:
		return fmt.Errorf("several USB HID relays are plugged in (%s); set the serial number of the one to use", strings.Join(serials, ", "))
	case found == nil:
		return fmt.Errorf("the USB HID relay %s is not plugged in (found: %s)", b.Serial, strings.Join(serials, ", "))
	}
	return f(found, state)
}

func checkHIDChannel(channel int) error {
	if channel < 1 || channel > HIDChannels {
		return fmt.Errorf("relay %d: a USB HID relay has relays 1 to %d", channel, HIDChannels)
	}
	return nil
}

// Set energises or releases a relay.
func (b *HID) Set(channel int, energized bool) error {
	if err := checkHIDChannel(channel); err != nil {
		return err
	}
	return b.with(func(d hidDevice, _ byte) error {
		buf := make([]byte, 9)
		buf[1] = 0xFD
		if energized {
			buf[1] = 0xFF
		}
		buf[2] = byte(channel)
		if err := d.SetFeature(buf); err != nil {
			return fmt.Errorf("%s: %w", b, err)
		}
		return nil
	})
}

// Get reads a relay back.
func (b *HID) Get(channel int) (energized, ok bool, err error) {
	if err := checkHIDChannel(channel); err != nil {
		return false, false, err
	}
	err = b.with(func(_ hidDevice, state byte) error {
		energized = state&(1<<(channel-1)) != 0
		return nil
	})
	return energized, err == nil, err
}

// ListHID returns the HID relay boards that are plugged in.
func ListHID() ([]HIDInfo, error) { return listHID(openHID) }

func listHID(open func() ([]hidDevice, error)) ([]HIDInfo, error) {
	devs, err := open()
	defer func() {
		for _, d := range devs {
			_ = d.Close()
		}
	}()
	if err != nil {
		return nil, err
	}
	out := []HIDInfo{}
	for _, d := range devs {
		s, _, err := hidSerial(d)
		if err != nil {
			continue
		}
		out = append(out, HIDInfo{Serial: s})
	}
	return out, nil
}
