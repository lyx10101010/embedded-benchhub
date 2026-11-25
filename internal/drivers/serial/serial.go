// Package serial is the console driver for local serial ports (COM ports on
// Windows, /dev/tty* elsewhere), built on go.bug.st/serial.
package serial

import (
	"fmt"
	"strings"
	"time"

	bug "go.bug.st/serial"
	"go.bug.st/serial/enumerator"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Config describes how to open a serial port.
type Config struct {
	Port     string // COM5, /dev/ttyUSB0, ...
	Baud     int    // default 115200
	DataBits int    // default 8
	Parity   string // none (default), odd, even, mark, space
	StopBits string // 1 (default), 1.5, 2
}

// readTimeout lets the read loop notice cancellation even when the device is
// silent.
const readTimeout = 200 * time.Millisecond

// Opener returns a function that opens the port described by cfg.
func Opener(cfg Config) (stream.Opener, error) {
	mode, err := toMode(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Port == "" {
		return nil, fmt.Errorf("serial: port is required")
	}
	return func() (stream.Port, error) {
		p, err := bug.Open(cfg.Port, mode)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", cfg.Port, err)
		}
		if err := p.SetReadTimeout(readTimeout); err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("set read timeout on %s: %w", cfg.Port, err)
		}
		m := *mode
		return &port{p: p, mode: m}, nil
	}, nil
}

func toMode(cfg Config) (*bug.Mode, error) {
	m := &bug.Mode{BaudRate: cfg.Baud, DataBits: cfg.DataBits}
	if m.BaudRate == 0 {
		m.BaudRate = 115200
	}
	if m.DataBits == 0 {
		m.DataBits = 8
	}
	switch strings.ToLower(cfg.Parity) {
	case "", "none", "n":
		m.Parity = bug.NoParity
	case "odd", "o":
		m.Parity = bug.OddParity
	case "even", "e":
		m.Parity = bug.EvenParity
	case "mark", "m":
		m.Parity = bug.MarkParity
	case "space", "s":
		m.Parity = bug.SpaceParity
	default:
		return nil, fmt.Errorf("serial: unknown parity %q", cfg.Parity)
	}
	switch cfg.StopBits {
	case "", "1":
		m.StopBits = bug.OneStopBit
	case "1.5":
		m.StopBits = bug.OnePointFiveStopBits
	case "2":
		m.StopBits = bug.TwoStopBits
	default:
		return nil, fmt.Errorf("serial: unknown stop bits %q", cfg.StopBits)
	}
	return m, nil
}

// port adapts a go.bug.st port to the stream capability interfaces.
type port struct {
	p    bug.Port
	mode bug.Mode
}

func (p *port) Read(b []byte) (int, error)  { return p.p.Read(b) }
func (p *port) Write(b []byte) (int, error) { return p.p.Write(b) }
func (p *port) Close() error                { return p.p.Close() }

// Break holds the TX line low for d, which many bootloaders and kernels
// treat as a special key (for example the Linux magic SysRq on serial).
func (p *port) Break(d time.Duration) error { return p.p.Break(d) }

// SetDTR drives the DTR line; some adapters wire it to the board's reset.
func (p *port) SetDTR(on bool) error { return p.p.SetDTR(on) }

// SetRTS drives the RTS line.
func (p *port) SetRTS(on bool) error { return p.p.SetRTS(on) }

// SetBaud changes the speed without reopening the port.
func (p *port) SetBaud(baud int) error {
	m := p.mode
	m.BaudRate = baud
	if err := p.p.SetMode(&m); err != nil {
		return err
	}
	p.mode = m
	return nil
}

// PortInfo describes a serial port found on this machine.
type PortInfo struct {
	Name         string `json:"name"`
	IsUSB        bool   `json:"is_usb"`
	VID          string `json:"vid,omitempty"`
	PID          string `json:"pid,omitempty"`
	SerialNumber string `json:"serial_number,omitempty"`
	Product      string `json:"product,omitempty"`
}

// List returns the serial ports present on this machine.
func List() ([]PortInfo, error) {
	details, err := enumerator.GetDetailedPortsList()
	if err != nil {
		return nil, err
	}
	out := make([]PortInfo, 0, len(details))
	for _, d := range details {
		out = append(out, PortInfo{
			Name:         d.Name,
			IsUSB:        d.IsUSB,
			VID:          d.VID,
			PID:          d.PID,
			SerialNumber: d.SerialNumber,
			Product:      d.Product,
		})
	}
	return out, nil
}
