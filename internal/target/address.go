package target

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// ErrFixedAddress means a console has no address or port of its own that could
// change: an RTT console goes through the board's debug probe.
var ErrFixedAddress = errors.New("this console goes through the board's debug probe and has no address or port of its own")

// Address is how a console is reached.
type Address struct {
	// Driver is "ssh" or "serial".
	Driver string
	// Where is user@host or user@host:port of an SSH console, or the name
	// of a serial port.
	Where string
	// HostKey is the saved fingerprint of an SSH console's host key; empty
	// when none is saved, and the next connection saves the board's.
	HostKey string
	// USBSerial is the serial number of the USB adapter a serial console
	// follows, whatever its port is called; empty when it goes by the name.
	USBSerial string
	// Ports are the serial ports the bench PC has now, for a serial
	// console.
	Ports []SerialPort
}

// port names a serial port with the adapter it is found by.
func (a Address) port() string {
	if a.USBSerial == "" {
		return a.Where
	}
	return a.Where + ", USB adapter " + a.USBSerial
}

// SerialPort is a serial port of the bench PC.
type SerialPort struct {
	Name string
	// Product and USBSerial describe a USB adapter, as far as it says.
	Product   string
	USB       bool
	VID, PID  string
	USBSerial string
	// Failed says the port's driver does not run, so it does not open.
	Failed bool
	// Own says the port is the console's own.
	Own bool
	// Used says another device is set to use the port, UsedBy which one:
	// empty when the caller may not see it. InUse says that device is
	// connected, so the port is taken now.
	Used, InUse bool
	UsedBy      string
}

// AddressChange is what SetAddress changes; empty fields stay as they are.
type AddressChange struct {
	// Address is the new host or host:port of an SSH console. The user
	// stays, and so does the port when there is none in it.
	Address string
	// ForgetHostKey drops the saved host key of an SSH console, so that
	// the next connection trusts the one it finds and saves that.
	ForgetHostKey bool
	// Port is the new serial port of a serial console.
	Port string
}

// AddressResult says what SetAddress did.
type AddressResult struct {
	Was, Now Address
	// Changed is false when the console had the settings asked for.
	Changed bool
	// Connected says the console is open at its new address, and Next the
	// offset where its output from there starts.
	Connected bool
	Next      int64
	// Err is why the first attempt failed; benchhub keeps trying. nil and
	// not Connected: it was still trying when the call returned, or the
	// device is disconnected.
	Err error
}

// Addresser is a Connector that can change where a console is reached.
type Addresser interface {
	// Address says how console is reached; a may not learn the names of
	// devices it does not see.
	Address(a Actor, console string) (Address, error)
	// SetAddress checks and saves ch and moves the console (MoveConsole),
	// unless ctx ended first. first gets the outcome of the first attempt;
	// it is nil when nothing changed or the device is disconnected.
	SetAddress(ctx context.Context, a Actor, console string, ch AddressChange) (was, now Address, first <-chan stream.Opened, err error)
}

// PortMover is a Flasher that can be told another port.
type PortMover interface {
	MovePort(port, usbSerial string)
}

// addressWait is how long SetAddress waits for the first attempt: an SSH
// connection gives up after 10 seconds.
var addressWait = 15 * time.Second

// addressOf returns console and what changes its address, for a caller who
// may operate it.
func (t *Target) addressOf(a Actor, console string) (*ConsoleSpec, Addresser, error) {
	spec, err := t.spec(console)
	if err != nil {
		return nil, nil, err
	}
	if err := t.mayOperate(a, spec.Console.Name()); err != nil {
		return nil, nil, err
	}
	ad, ok := t.connectorOf().(Addresser)
	if !ok {
		return nil, nil, stream.ErrUnsupported
	}
	return spec, ad, nil
}

// Address says how a console is reached. It needs operate access, since it
// lists the bench PC's ports, but no control.
func (t *Target) Address(a Actor, console string) (Address, error) {
	spec, ad, err := t.addressOf(a, console)
	if err != nil {
		return Address{}, err
	}
	return ad.Address(a, spec.Console.Name())
}

// SetAddress changes where a console is reached, for a board that came back
// from a reboot or an upgrade with another IP address, another SSH host key
// or on another serial port. The caller needs control of that console only:
// the board's other consoles stay open and in the hands they are in, so the
// new address can be read on one of them. The change is saved. It waits for
// the first attempt to connect; what becomes of that is in the result, and
// does not undo the change. When control is lost while it waits, the error
// says so and the result still says what changed.
func (t *Target) SetAddress(ctx context.Context, a Actor, console string, ch AddressChange) (AddressResult, error) {
	spec, ad, err := t.addressOf(a, console)
	if err != nil {
		return AddressResult{}, err
	}
	name := spec.Console.Name()
	sctx, done, err := t.Session(ctx, a, name, a.Kind == KindHuman)
	if err != nil {
		return AddressResult{}, err
	}
	defer done()
	if err := t.portFree(spec); err != nil {
		return AddressResult{}, err
	}
	was, now, first, err := ad.SetAddress(sctx, a, name, ch)
	if err != nil {
		return AddressResult{}, err
	}
	res := AddressResult{Was: was, Now: now}
	for _, what := range describeMove(was, now) {
		res.Changed = true
		t.events.Add(Event{Kind: "config", Console: name, Actor: &a, Detail: what})
	}
	if first == nil {
		if st := spec.Console.Status(); st.Connected {
			res.Connected, res.Next = true, st.End
		} else if st.LastError != "" {
			res.Err = errors.New(st.LastError)
		}
		return res, nil
	}
	timeout := time.NewTimer(addressWait)
	defer timeout.Stop()
	select {
	case o := <-first:
		res.Connected, res.Next, res.Err = o.Err == nil, o.At, o.Err
	case <-timeout.C:
	case <-sctx.Done():
		return res, context.Cause(sctx)
	}
	return res, nil
}

// portFree fails while a tool or a file transfer has the console.
func (t *Target) portFree(spec *ConsoleSpec) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.flash.serial {
		return fmt.Errorf("%w (%s); wait until it is done", ErrFlashing, t.flash.what)
	}
	if spec.transfer != nil {
		return ErrTransfer
	}
	return nil
}

// describeMove says for the timeline what is different between was and now.
func describeMove(was, now Address) []string {
	var out []string
	switch {
	case was.Where == now.Where && was.USBSerial == now.USBSerial:
	case now.Driver == "ssh":
		out = append(out, fmt.Sprintf("SSH address changed to %s (was %s)", now.Where, was.Where))
	default:
		out = append(out, fmt.Sprintf("serial port changed to %s (was %s)", now.port(), was.port()))
	}
	if was.HostKey != "" && now.HostKey == "" {
		out = append(out, "saved SSH host key forgotten: "+was.HostKey)
	}
	return out
}

// MoveConsole makes a console open its port with open from now on. where is
// the address or port its status shows; port and usbSerial are the serial
// port for the console's flashing tool. It returns how the first attempt
// goes; see stream.Console.Reopen.
func (t *Target) MoveConsole(console string, open stream.Opener, where, port, usbSerial string) (<-chan stream.Opened, error) {
	spec, err := t.spec(console)
	if err != nil {
		return nil, err
	}
	t.SetConsolePort(spec.Console.Name(), where)
	if m, ok := spec.Flasher.(PortMover); ok {
		m.MovePort(port, usbSerial)
	}
	return spec.Console.Reopen(open), nil
}
