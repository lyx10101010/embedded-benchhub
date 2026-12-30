package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/sshconsole"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Address implements target.Addresser.
func (c *connector) Address(a target.Actor, console string) (target.Address, error) {
	return c.a.address(c.name, console, a)
}

// SetAddress implements target.Addresser.
func (c *connector) SetAddress(ctx context.Context, a target.Actor, console string, ch target.AddressChange) (was, now target.Address, first <-chan stream.Opened, err error) {
	return c.a.setAddress(ctx, c.name, console, a, ch)
}

// opener returns how a console's own port or SSH session is opened, and
// where that is, for people.
func (a *App) opener(targetName string, cc config.Console) (open stream.Opener, where string, err error) {
	name := cc.Name
	if cc.Driver == config.DriverSSH {
		open, err = sshconsole.Opener(sshconsole.Config{
			Address: cc.Address, User: cc.User, Password: cc.Password, KeyFile: cc.KeyFile, HostKey: cc.HostKey,
			OnHostKey: func(fp string) { a.pinHostKey(targetName, name, cc.Address, fp) },
		})
		return open, placeOf(cc), err
	}
	last := cc.Port
	open, err = serial.Opener(serial.Config{
		Port: cc.Port, Baud: cc.Baud, DataBits: cc.DataBits, Parity: cc.Parity, StopBits: cc.StopBits,
		USBSerial: cc.USBSerial, ListPorts: listPorts, LinesLow: linesLow(cc),
		OnPort: func(port string) {
			a.movePort(targetName, name, cc.USBSerial, last, port)
			last = port
		},
	})
	return open, placeOf(cc), err
}

// placeOf says where a console is, for people: user@host or a port's name.
func placeOf(cc config.Console) string {
	switch {
	case cc.Driver == config.DriverSSH:
		return cc.User + "@" + cc.Address
	case cc.Port == "":
		return "USB " + cc.USBSerial
	}
	return cc.Port
}

func addressOf(cc config.Console) target.Address {
	if cc.Driver == config.DriverSSH {
		return target.Address{Driver: cc.Driver, Where: placeOf(cc), HostKey: cc.HostKey}
	}
	return target.Address{Driver: cc.Driver, Where: placeOf(cc), USBSerial: cc.USBSerial}
}

// findConsole returns a device and one of its consoles in cfg, to change
// them there; nil when it has no console of that name in the
// configuration, as for a probe's RTT console.
func findConsole(cfg *config.Config, device, console string) (*config.Target, *config.Console) {
	for i := range cfg.Targets {
		t := &cfg.Targets[i]
		if t.Name != device {
			continue
		}
		for j := range t.Consoles {
			if t.Consoles[j].Name == console {
				return t, &t.Consoles[j]
			}
		}
	}
	return nil, nil
}

// address says how a console is reached, and for a serial console which
// ports this machine has and who is set to use them.
func (a *App) address(name, console string, actor target.Actor) (target.Address, error) {
	a.mu.Lock()
	cfg := a.cfg.Clone()
	connected := map[string]bool{}
	for n := range a.runners {
		connected[n] = true
	}
	a.mu.Unlock()
	_, cc := findConsole(cfg, name, console)
	if cc == nil {
		return target.Address{}, target.ErrFixedAddress
	}
	out := addressOf(*cc)
	if cc.Driver == config.DriverSSH {
		return out, nil
	}
	ports, err := listPorts()
	if err != nil {
		return target.Address{}, fmt.Errorf("list serial ports: %w", err)
	}
	for _, p := range ports {
		sp := target.SerialPort{Name: p.Name, USB: p.IsUSB, Product: serial.ProductName(p), VID: p.VID, PID: p.PID, USBSerial: p.SerialNumber,
			Failed: p.Failed, Own: usesPort(*cc, p, ports)}
		for _, t := range cfg.Targets {
			uses := isRelayPort(t, p.Name)
			for _, c := range t.Consoles {
				own := t.Name == name && c.Name == console
				uses = uses || !own && c.Driver == config.DriverSerial && usesPort(c, p, ports)
			}
			// Several devices may be set to one port; the connected one has it.
			if uses && !sp.InUse {
				sp.Used, sp.InUse, sp.UsedBy = true, connected[t.Name], a.nameFor(actor, t.Name)
			}
		}
		out.Ports = append(out.Ports, sp)
	}
	return out, nil
}

// usesPort tells whether a serial console is set to the port p, one of
// ports: by its adapter's serial number, if it follows that, or by name.
// The name picks among adapters that share a number.
func usesPort(c config.Console, p serial.PortInfo, ports []serial.PortInfo) bool {
	if c.USBSerial == "" {
		return serial.SameName(c.Port, p.Name)
	}
	name, err := serial.Resolve(ports, c.Port, c.USBSerial)
	return err == nil && serial.SameName(name, p.Name)
}

// isRelayPort tells whether port is that of t's power switch.
func isRelayPort(t config.Target, port string) bool {
	return t.Power != nil && serial.SameName(t.Power.Port, port)
}

// setAddress changes where a console is reached: it checks and saves the
// change, and makes the running console open its port there. The device's
// other consoles, its probe and whoever holds them notice nothing.
func (a *App) setAddress(ctx context.Context, name, console string, actor target.Actor, ch target.AddressChange) (was, now target.Address, first <-chan stream.Opened, err error) {
	fail := func(err error) (target.Address, target.Address, <-chan stream.Opened, error) {
		return target.Address{}, target.Address{}, nil, err
	}
	var ports []serial.PortInfo
	if ch.Port != "" {
		if ports, err = listPorts(); err != nil {
			return fail(fmt.Errorf("list serial ports: %w", err))
		}
	}
	// Between saving the change and moving the console, the device must not
	// be rebuilt from what an editor sent.
	a.editMu.Lock()
	defer a.editMu.Unlock()
	if ctx.Err() != nil {
		return fail(context.Cause(ctx))
	}
	t, err := a.Registry.Get(name)
	if err != nil {
		return fail(err)
	}
	before, after, connected, err := a.saveAddress(name, console, actor, ch, ports)
	if err != nil {
		return fail(err)
	}
	was, now = addressOf(before), addressOf(after)
	if sameAddress(before, after) {
		return was, now, nil, nil
	}
	open, where, err := a.opener(name, after)
	if err != nil {
		return fail(err)
	}
	if first, err = t.MoveConsole(console, open, where, after.Port, after.USBSerial); err != nil {
		return fail(err)
	}
	a.logger.Info("console moved", "device", name, "console", console, "from", was.Where, "to", now.Where,
		"host_key_forgotten", was.HostKey != "" && now.HostKey == "", "by", actor.String())
	if !connected {
		first = nil
	}
	return was, now, first, nil
}

// saveAddress checks the change and saves it, when it is one, and returns
// the console's settings before and after, and whether the device is
// connected.
func (a *App) saveAddress(name, console string, actor target.Actor, ch target.AddressChange, ports []serial.PortInfo) (before, after config.Console, connected bool, err error) {
	fail := func(err error) (config.Console, config.Console, bool, error) {
		return config.Console{}, config.Console{}, false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.cfg.Clone()
	tc, cc := findConsole(next, name, console)
	if cc == nil {
		return fail(target.ErrFixedAddress)
	}
	before, connected = *cc, a.runners[name] != nil
	if err := changeAddress(cc, ch, ports); err != nil {
		return fail(errConfig{err})
	}
	if sameAddress(before, *cc) {
		return before, before, connected, nil
	}
	if err := config.NormalizeTarget(tc); err != nil {
		return fail(errConfig{err})
	}
	if ch.Port != "" {
		for _, other := range next.Targets {
			if isRelayPort(other, cc.Port) {
				return fail(errConfig{fmt.Errorf("%s is the port of a power switch", cc.Port)})
			}
		}
		if cs := a.conflictsLocked(*tc); connected && len(cs) > 0 {
			return fail(&target.InUseError{Resource: cs[0].resource, Device: a.nameFor(actor, cs[0].device)})
		}
	}
	if err := a.saveLocked(next); err != nil {
		return fail(fmt.Errorf("saving configuration: %w", err))
	}
	a.cfg = next
	return before, *cc, connected, nil
}

// sameAddress tells whether two settings of a console reach it the same
// way.
func sameAddress(x, y config.Console) bool {
	return x.Address == y.Address && x.HostKey == y.HostKey && x.Port == y.Port && x.USBSerial == y.USBSerial
}

// changeAddress makes the change to a console's settings. ports are this
// machine's serial ports.
func changeAddress(cc *config.Console, ch target.AddressChange, ports []serial.PortInfo) error {
	if cc.Driver == config.DriverSSH {
		if ch.Port != "" {
			return fmt.Errorf("console %q is an SSH console: give its address, not a serial port", cc.Name)
		}
		if ch.Address != "" {
			addr, err := newAddress(cc.Address, ch.Address)
			if err != nil {
				return err
			}
			cc.Address = addr
		}
		if ch.ForgetHostKey {
			cc.HostKey = ""
		}
		return nil
	}
	if ch.Address != "" || ch.ForgetHostKey {
		return fmt.Errorf("console %q is a serial port: give its port, not an SSH address or host key", cc.Name)
	}
	var have []string
	for _, p := range ports {
		if serial.SameName(p.Name, ch.Port) {
			cc.Port = p.Name
			if cc.USBSerial != "" {
				// It goes on following an adapter: this one, if it has a
				// number.
				cc.USBSerial = p.SerialNumber
			}
			return nil
		}
		have = append(have, p.Name)
	}
	if len(have) == 0 {
		return fmt.Errorf("there is no port %s on the bench PC: it has no serial ports now", ch.Port)
	}
	return fmt.Errorf("there is no port %s on the bench PC: it has %s", ch.Port, strings.Join(have, ", "))
}

// newAddress is the address to, with the port of the address was when it
// has none of its own: a board that got another IP address still has its
// SSH server on the same port.
func newAddress(was, to string) (string, error) {
	to = strings.TrimSpace(to)
	if strings.Contains(to, "@") {
		return "", errors.New("the user cannot be changed here: give the address as host or host:port")
	}
	host, port, err := net.SplitHostPort(to)
	if err != nil {
		// No port, or an IPv6 address.
		host, port = strings.Trim(to, "[]"), ""
	} else if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("%q is no address: the port must be 1 to 65535", to)
	}
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\") || strings.Contains(host, ":") && net.ParseIP(strings.SplitN(host, "%", 2)[0]) == nil {
		return "", fmt.Errorf("%q is no address: give host or host:port", to)
	}
	if port == "" {
		if _, port, err = net.SplitHostPort(was); err != nil {
			return to, nil
		}
	}
	return net.JoinHostPort(host, port), nil
}

var _ target.Addresser = (*connector)(nil)
