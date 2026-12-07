package app

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// connector opens and closes the ports of one device. A device starts
// disconnected unless the owner set it to connect at start
// (ConnectAtStart).
type connector struct {
	a    *App
	name string
}

// Connect implements target.Connector.
func (c *connector) Connect(actor target.Actor, takeOver bool) error {
	return c.a.connect(c.name, actor, takeOver)
}

// Disconnect implements target.Connector.
func (c *connector) Disconnect() { c.a.stopRunner(c.name) }

// Connected implements target.Connector.
func (c *connector) Connected() bool {
	c.a.mu.Lock()
	defer c.a.mu.Unlock()
	return c.a.runners[c.name] != nil
}

// conflict is a port that another connected device uses.
type conflict struct {
	device   string
	resource string
}

// connect starts a device unless another connected device uses one of its
// ports. With takeOver those devices are disconnected first, on behalf of
// actor, unless someone else holds their control.
func (a *App) connect(name string, actor target.Actor, takeOver bool) error {
	for {
		a.mu.Lock()
		if a.ctx == nil {
			a.mu.Unlock()
			return errors.New("benchhub has not started yet")
		}
		if a.runners[name] != nil {
			a.mu.Unlock()
			return nil
		}
		tc, ok := a.targetConfigLocked(name)
		if !ok {
			a.mu.Unlock()
			return fmt.Errorf("%w: unknown device %q", target.ErrUnknown, name)
		}
		conflicts := a.conflictsLocked(tc)
		if len(conflicts) == 0 {
			a.startTargetLocked(name)
			a.mu.Unlock()
			return nil
		}
		a.mu.Unlock()
		if !takeOver {
			return &target.InUseError{Resource: conflicts[0].resource, Device: a.nameFor(actor, conflicts[0].device)}
		}
		for _, c := range conflicts {
			other, err := a.Registry.Get(c.device)
			if err != nil {
				continue
			}
			if err := other.Yield(actor, c.resource); err != nil {
				// The refusal is about the other device, not this one,
				// which the caller may well operate.
				if errors.Is(err, target.ErrForbidden) {
					return fmt.Errorf("%w: %s is in use by %s, which you may not operate; ask someone who may to disconnect it", target.ErrForbidden, c.resource, target.DeviceName(a.nameFor(actor, c.device)))
				}
				return fmt.Errorf("%s is in use by %s: %w", c.resource, target.DeviceName(a.nameFor(actor, c.device)), err)
			}
			// The timeline says "another device"; the bench's own log
			// names it.
			a.logger.Info("device disconnected for another", "device", c.device, "for", name, "port", c.resource, "by", actor.String())
		}
		// Check again: another device may have connected meanwhile.
		takeOver = false
	}
}

// nameFor is the name of device as actor may be told it: empty when actor
// may not see the device, which reads as "another device".
func (a *App) nameFor(actor target.Actor, device string) string {
	if t, err := a.Registry.Get(device); err == nil && t.Visible(actor) {
		return device
	}
	return ""
}

// reconnect starts a reconfigured device that was connected, unless its new
// ports are in use; then it stays disconnected and the timeline says why.
func (a *App) reconnect(t *target.Target, tc config.Target) {
	a.mu.Lock()
	conflicts := a.conflictsLocked(tc)
	if len(conflicts) == 0 {
		a.startTargetLocked(tc.Name)
	}
	a.mu.Unlock()
	if len(conflicts) > 0 {
		// Everyone who reads this timeline reads this text, and some may
		// not see the other device: it is not named.
		t.Events().Add(target.Event{Kind: "connection", Detail: fmt.Sprintf(
			"not reconnected: %s is in use by %s", conflicts[0].resource, target.DeviceName(""))})
		a.logger.Info("device not reconnected: a port is in use", "device", tc.Name, "port", conflicts[0].resource, "in_use_by", conflicts[0].device)
	}
}

// ConnectAtStart connects the devices set to connect when benchhub starts,
// in the configuration's order. One whose port an earlier device has
// stays disconnected and its timeline says why. It acts for nobody: no
// one holds control of the devices it connects.
func (a *App) ConnectAtStart() {
	a.mu.Lock()
	var chosen []config.Target
	for _, tc := range a.cfg.Targets {
		if tc.AutoConnect {
			chosen = append(chosen, tc)
		}
	}
	a.mu.Unlock()
	for _, tc := range chosen {
		t, err := a.Registry.Get(tc.Name)
		if err != nil {
			continue
		}
		a.mu.Lock()
		running := a.runners[tc.Name] != nil
		conflicts := a.conflictsLocked(tc)
		if !running && len(conflicts) == 0 {
			a.startTargetLocked(tc.Name)
		}
		a.mu.Unlock()
		switch {
		case running:
		case len(conflicts) > 0:
			// As in reconnect, the timeline does not name the other device.
			t.Events().Add(target.Event{Kind: "connection", Detail: fmt.Sprintf(
				"not connected at start: %s is in use by %s", conflicts[0].resource, target.DeviceName(""))})
			a.logger.Info("device not connected at start: a port is in use", "device", tc.Name, "port", conflicts[0].resource, "in_use_by", conflicts[0].device)
		default:
			t.Events().Add(target.Event{Kind: "connection", Detail: "connected when benchhub started"})
			a.logger.Info("device connected at start", "device", tc.Name)
		}
	}
}

func (a *App) targetConfigLocked(name string) (config.Target, bool) {
	for _, tc := range a.cfg.Targets {
		if tc.Name == name {
			return tc, true
		}
	}
	return config.Target{}, false
}

// conflictsLocked lists the connected devices that use a port of tc, one
// entry per device.
func (a *App) conflictsLocked(tc config.Target) []conflict {
	mine := usesOf(tc)
	var out []conflict
	for _, other := range a.cfg.Targets {
		if other.Name == tc.Name || a.runners[other.Name] == nil {
			continue
		}
	search:
		for _, m := range mine {
			for _, o := range usesOf(other) {
				if m.clashes(o) {
					out = append(out, conflict{device: other.Name, resource: m.resource})
					break search
				}
			}
		}
	}
	return out
}

// use is a port that only one device can have open at a time. SSH
// consoles have none: a board accepts several sessions.
type use struct {
	kind     string // "serial", "jlink" or "openocd"
	id       string // normalized port, or the probe's serial number
	usb      string // serial number of a serial port's USB adapter, if it is found by that
	resource string // for people, for example "COM5" or "the J-Link"
}

func usesOf(tc config.Target) []use {
	var out []use
	for _, c := range tc.Consoles {
		if c.Driver != config.DriverSerial {
			continue
		}
		u := use{kind: "serial", usb: strings.ToLower(c.USBSerial), resource: c.Port}
		if c.Port != "" {
			u.id = normalizePort(c.Port)
		} else {
			u.resource = "the USB serial adapter " + c.USBSerial
		}
		if u.id != "" || u.usb != "" {
			out = append(out, u)
		}
	}
	if p := tc.Probe; p != nil {
		// Probes of the two drivers are different hardware, so they do not
		// clash with each other.
		kind, res := "jlink", "the J-Link"
		if p.Driver == config.ProbeOpenOCD {
			// So are OpenOCD probes of different adapters: a CMSIS-DAP and
			// an ST-Link, or a board script's own (an ESP32's USB JTAG).
			adapter := p.Adapter
			if strings.TrimSpace(adapter) == "" {
				adapter = p.Target
			}
			kind = "openocd " + strings.ToLower(strings.ReplaceAll(strings.TrimSpace(adapter), `\`, "/"))
			res = "the debug probe"
		}
		if p.Serial != "" {
			res += " " + p.Serial
		}
		out = append(out, use{kind: kind, id: p.Serial, resource: res})
	}
	return out
}

// clashes tells whether two uses need the same port. A J-Link without a
// serial number is whichever probe is attached, so it clashes with any.
// The name of a serial port found by its adapter's serial number may be
// out of date; a clash that this misses still fails when the port is opened.
func (u use) clashes(o use) bool {
	if u.kind != o.kind {
		return false
	}
	if u.kind != "serial" {
		return u.id == "" || o.id == "" || u.id == o.id
	}
	// Two adapters are two ports, whatever names they had last. One adapter
	// may have several ports, so the same adapter is not yet a clash.
	if u.usb != "" && o.usb != "" && u.usb != o.usb {
		return false
	}
	if u.id == "" || o.id == "" {
		return u.id == o.id && u.usb == o.usb
	}
	return u.id == o.id
}

// normalizePort makes the names of one serial port compare equal: Windows
// port names ignore case and may carry the \\.\ prefix.
func normalizePort(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(strings.TrimPrefix(p, `\\.\`))
	}
	return filepath.Clean(p)
}
