// Package serial is the console driver for local serial ports (COM ports on
// Windows, /dev/tty* elsewhere), built on go.bug.st/serial.
package serial

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	bug "go.bug.st/serial"
	"go.bug.st/serial/enumerator"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Config describes how to open a serial port.
type Config struct {
	Port string // COM5, /dev/ttyUSB0, ...
	// USBSerial, when set, is the serial number of the USB adapter. The
	// adapter is then looked up each time the port is opened, because the
	// port name changes with the order adapters are plugged in. Port is
	// then only the name it had last.
	USBSerial string
	// OnPort is called with the adapter's port name after it is opened by
	// USBSerial. It may be nil.
	OnPort func(name string)
	// ListPorts replaces List in tests.
	ListPorts func() ([]PortInfo, error)

	Baud     int    // default 115200
	DataBits int    // default 8
	Parity   string // none (default), odd, even, mark, space
	StopBits string // 1 (default), 1.5, 2

	// LinesLow keeps DTR and RTS off while the port is open. A chip whose
	// reset and boot pins hang on them (Espressif's auto-reset circuit,
	// the USB port built into newer ESP32 chips) is otherwise reset when
	// the port opens or closes, sometimes into its bootloader, where it
	// stays silent.
	LinesLow bool
}

// goos is runtime.GOOS; tests replace it.
var goos = runtime.GOOS

// lineSetter is the part of a port that drives the modem lines.
type lineSetter interface {
	SetDTR(bool) error
	SetRTS(bool) error
}

// dropLines turns both lines off after the system raised them on open.
// RTS goes first: RTS on with DTR off is what resets the chip, and DTR on
// alone only selects the boot mode for a reset that does not come. A
// port without modem lines (a pseudo terminal) is left as it is.
func dropLines(p lineSetter) {
	_ = p.SetRTS(false)
	_ = p.SetDTR(false)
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
	if cfg.Port == "" && cfg.USBSerial == "" {
		return nil, fmt.Errorf("serial: port is required")
	}
	list := cfg.ListPorts
	if list == nil {
		list = List
	}
	// Only the console's own goroutine opens the port, so name and kind
	// need no lock. kind is the USB adapter seen when the port last opened.
	name := cfg.Port
	var kind *PortInfo
	return func() (stream.Port, error) {
		if cfg.USBSerial != "" {
			ports, err := list()
			if err != nil {
				return nil, fmt.Errorf("list serial ports: %w", err)
			}
			if name, err = Resolve(ports, name, cfg.USBSerial); err != nil {
				return nil, err
			}
		}
		p, err := bug.Open(name, mode)
		if err != nil {
			err = fmt.Errorf("open %s: %w", name, err)
			if NotThere(err) {
				if ports, lerr := list(); lerr == nil {
					err = fmt.Errorf("%w%s", err, WhereNow(name, kind, ports))
				}
			}
			return nil, err
		}
		if cfg.LinesLow && goos != "windows" {
			dropLines(p)
		}
		if ports, err := list(); err == nil {
			for _, pi := range ports {
				if SameName(pi.Name, name) && pi.IsUSB && pi.VID != "" {
					pi := pi
					kind = &pi
				}
			}
		}
		if err := p.SetReadTimeout(readTimeout); err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("set read timeout on %s: %w", name, err)
		}
		if err := limitWrites(p); err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("set write timeout on %s: %w", name, err)
		}
		if cfg.USBSerial != "" && cfg.OnPort != nil {
			cfg.OnPort(name)
		}
		m := *mode
		return &port{p: p, mode: m}, nil
	}, nil
}

// Resolve returns the name of the port whose USB adapter has the serial
// number usbSerial. Cheap adapters share one serial number, and an adapter
// with several ports has one number for all of them; then port, the name
// used last, picks among them. A missing adapter is an error: opening port
// instead could reach another board.
func Resolve(ports []PortInfo, port, usbSerial string) (string, error) {
	var found []string
	for _, p := range ports {
		if p.IsUSB && strings.EqualFold(p.SerialNumber, usbSerial) {
			found = append(found, p.Name)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("the USB serial adapter %s is not plugged in", usbSerial)
	case 1:
		return found[0], nil
	}
	for _, name := range found {
		if SameName(name, port) {
			return name, nil
		}
	}
	return "", fmt.Errorf("%d ports have the USB serial number %s (%s): choose the port again in the device settings",
		len(found), usbSerial, strings.Join(found, ", "))
}

// WhereNow tells where the adapter of a port that is not there may be. An
// adapter without a unique USB serial number is named by Windows after the
// USB socket it is in, so in another socket it is another port. kind is
// the adapter last seen on the port, or nil: then it lists the USB serial
// ports. It does not choose: an identical adapter may be another board's.
func WhereNow(name string, kind *PortInfo, ports []PortInfo) string {
	var same, usb []string
	for _, p := range ports {
		if SameName(p.Name, name) && p.Failed {
			return ". The adapter is plugged in, but Windows has not started its driver: plug it in again, or look at it in the Device Manager"
		}
		if !p.IsUSB || SameName(p.Name, name) {
			continue
		}
		label, short := p.Name, p.Name
		if product := ProductName(p); product != "" {
			label += " (" + product + ")"
		}
		if p.Failed {
			label, short = label+" (not working)", short+" (not working)"
		}
		usb = append(usb, label)
		if kind != nil && strings.EqualFold(p.VID, kind.VID) && strings.EqualFold(p.PID, kind.PID) {
			same = append(same, short)
		}
	}
	const why = ". Unplugged, or in another USB socket?"
	switch {
	case len(same) > 0:
		what := kind.VID + ":" + kind.PID
		if product := ProductName(*kind); product != "" {
			what = product + ", " + what
		}
		return fmt.Sprintf("%s The same kind of adapter (%s) is at %s now: if one is this board's, choose it in the device's settings",
			why, what, strings.Join(same, ", "))
	case len(usb) > 0:
		return why + " USB serial ports now: " + strings.Join(usb, ", ")
	}
	return why
}

// NotThere tells whether opening failed because there is no such port.
func NotThere(err error) bool {
	var pe *bug.PortError
	return (errors.As(err, &pe) && pe.Code() == bug.PortNotFound) || errors.Is(err, fs.ErrNotExist)
}

// ProductName is a port's product without the port name Windows adds,
// "(COM19)", which may be an older name than the port's.
func ProductName(p PortInfo) string {
	s := strings.TrimSpace(p.Product)
	if i := strings.LastIndex(s, " ("); i > 0 && strings.HasSuffix(s, ")") {
		if in := s[i+2 : len(s)-1]; SameName(in, p.Name) || comName.MatchString(in) {
			s = s[:i]
		}
	}
	return s
}

var comName = regexp.MustCompile(`^COM\d+$`)

// SameName tells whether two port names mean one port: Windows port names
// ignore case and may carry the \\.\ prefix.
func SameName(a, b string) bool {
	trim := func(s string) string { return strings.TrimPrefix(s, `\\.\`) }
	return a != "" && strings.EqualFold(trim(a), trim(b))
}

func toMode(cfg Config) (*bug.Mode, error) {
	m := &bug.Mode{BaudRate: cfg.Baud, DataBits: cfg.DataBits}
	if m.BaudRate == 0 {
		m.BaudRate = 115200
	}
	if m.DataBits == 0 {
		m.DataBits = 8
	}
	if cfg.LinesLow && goos == "windows" {
		// Windows sets the lines with the rest of the port's settings, so
		// they are never raised at all.
		m.InitialStatusBits = &bug.ModemOutputBits{}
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

func (p *port) Read(b []byte) (int, error) { return p.p.Read(b) }

// Write reports a write the device did not take within writeTimeout as
// stream.ErrNotTakingInput.
func (p *port) Write(b []byte) (int, error) {
	n, err := p.p.Write(b)
	if err != nil && writeTimeoutErr != nil && errors.Is(err, writeTimeoutErr) {
		err = fmt.Errorf("%w: it took nothing written to it (does its firmware read this port?)", stream.ErrNotTakingInput)
	}
	return n, err
}

// Close aborts pending writes first. On Windows, closing the handle does not
// end a write that waits for a device which never takes it on every driver,
// and the port stays open in the system while it waits.
func (p *port) Close() error {
	cancelPending(p.p)
	_ = p.p.ResetOutputBuffer()
	return p.p.Close()
}

// ResetOutputBuffer drops unsent output and aborts pending writes.
func (p *port) ResetOutputBuffer() error { return p.p.ResetOutputBuffer() }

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
	// Failed says Windows lists the adapter but its driver does not run, so
	// the port does not open.
	Failed bool `json:"failed,omitempty"`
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
	var running []string
	if goos == "windows" {
		// The details come from the list of devices, which has those with a
		// driver error too; this is the list of the ports that run.
		if names, err := bug.GetPortsList(); err == nil {
			running = append([]string{}, names...)
		}
	}
	arrange(out, running)
	return out, nil
}

// arrange sorts ports by name and number and marks those that are not among
// the running ones; nil says those are not known.
func arrange(ports []PortInfo, running []string) {
	for i, p := range ports {
		ports[i].Failed = running != nil && !slices.ContainsFunc(running, func(name string) bool { return SameName(name, p.Name) })
	}
	slices.SortStableFunc(ports, func(x, y PortInfo) int {
		a, b := strings.TrimRight(x.Name, "0123456789"), strings.TrimRight(y.Name, "0123456789")
		return cmp.Or(strings.Compare(a, b), cmp.Compare(len(x.Name), len(y.Name)), strings.Compare(x.Name, y.Name))
	})
}
