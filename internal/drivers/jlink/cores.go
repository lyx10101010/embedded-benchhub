package jlink

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Core is one more core of the chip, reached through the same J-Link with
// its own J-Link device name, such as the nRF5340's network core.
type Core struct {
	// Name names the core for people, for example "net".
	Name string
	// Device is the core's J-Link device name, for example
	// "nRF5340_xxAA_NET".
	Device string
}

// link is one physical J-Link shared by the sessions of a chip's cores. A
// J-Link session works on one core, so each core has its own GDB Server,
// and they take turns: one server runs on the probe at a time. Two at once
// would share one RTT channel, which works in one of them only, and the
// one that connects to a core whose debug port is locked, as a blank or
// just reset nRF5340 network core's is, makes J-Link unlock it by erasing
// the whole chip.
type link struct {
	// turnMu is held while an operation uses the probe, or while the probe
	// changes hands: operations on different cores do not overlap.
	turnMu sync.Mutex
	// flashMu lets one flash or erase run on the probe at a time.
	flashMu sync.Mutex
	// members are the sessions, the main core's first.
	members []*Probe

	mu sync.Mutex
	// active is the session whose server may run; the main core's but
	// during another core's turn.
	active *Probe
	// lastUse is when the active session was last used.
	lastUse time.Time
	// serial is the probe's serial number as the main core's GDB Server
	// reported it, for the other sessions when none is configured.
	serial      string
	serialKnown chan struct{} // closed once serial is set
}

// NewCores prepares a session for each core of a chip on one J-Link:
// cfg.Device is the main core, cores are the others. The sessions share
// cfg's interface, speed, serial number, flasher and tools. The main
// core's session comes first; call Run on every session.
//
// The main core's server runs from the start. Another core's session
// stands by (StateStandby) until an operation needs it; then it takes the
// probe from the main core, which gets it back once that core has been
// idle for a while, or at once when an operation needs the main core. A
// debugger attached to a core keeps the probe until it disconnects.
// Flashing or erasing through any session stops the running server for
// the time it takes; then the main core gets the probe back.
func NewCores(cfg Config, cores []Core) ([]*Probe, error) {
	l := &link{serialKnown: make(chan struct{})}
	main, err := newSession(cfg, "", l)
	if err != nil {
		return nil, err
	}
	l.members = []*Probe{main}
	l.active = main
	for _, c := range cores {
		cc := cfg
		cc.Device, cc.RTTAddress = c.Device, ""
		s, err := newSession(cc, c.Name, l)
		if err != nil {
			return nil, err
		}
		l.members = append(l.members, s)
	}
	return l.members, nil
}

// name is the session's core for people: "main" for the main core.
func (p *Probe) name() string { return cmp.Or(p.core, "main") }

// probeSerial is the serial number that selects the probe: the configured
// one, or the one the main core's server reported.
func (p *Probe) probeSerial() string {
	if p.cfg.Serial != "" {
		return p.cfg.Serial
	}
	p.link.mu.Lock()
	defer p.link.mu.Unlock()
	return p.link.serial
}

// serialRE finds the probe's serial number in the GDB Server's output,
// which it prints once it has connected to the probe, before the target.
var serialRE = regexp.MustCompile(`(?m)^S/N:\s*(\d+)`)

// noteSerial learns the probe's serial number from the main core's
// server output, when other sessions need it to select the same probe.
func (p *Probe) noteSerial(output string) {
	if p.core != "" || p.cfg.Serial != "" || len(p.link.members) < 2 {
		return
	}
	m := serialRE.FindStringSubmatch(output)
	if m == nil {
		return
	}
	l := p.link
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.serial == "" {
		l.serial = m[1]
		close(l.serialKnown)
	}
}

// coreIdle is how long another core keeps the probe after its last
// operation before the main core gets it back.
var coreIdle = 15 * time.Second

type passiveKey struct{}

// Passive marks ctx for an operation that must not move the J-Link from
// one core to another, such as a read by someone who may only watch the
// board: on a core that does not have the J-Link it fails with
// ErrOtherCore.
func Passive(ctx context.Context) context.Context {
	return context.WithValue(ctx, passiveKey{}, true)
}

// use gives the probe to p for an operation; call done when it is over.
func (p *Probe) use(ctx context.Context) (done func(), err error) {
	l := p.link
	l.turnMu.Lock()
	if cur := l.current(); cur != p && ctx.Value(passiveKey{}) != nil {
		l.turnMu.Unlock()
		return nil, fmt.Errorf("%w: core %s has it, and using core %s would take it from that core", ErrOtherCore, cur.name(), p.name())
	}
	if err := p.take(ctx); err != nil {
		l.turnMu.Unlock()
		return nil, err
	}
	return func() {
		l.used()
		l.turnMu.Unlock()
	}, nil
}

// used notes that the active session was just used.
func (l *link) used() {
	l.mu.Lock()
	l.lastUse = time.Now()
	l.mu.Unlock()
}

// current is the session whose server may run.
func (l *link) current() *Probe {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active
}

// take makes p the session whose server runs, waiting until it is ready.
// The caller holds turnMu.
func (p *Probe) take(ctx context.Context) error {
	l := p.link
	cur := l.current()
	if cur == p {
		return nil
	}
	main := l.members[0]
	if cur.hasDebugger() {
		return fmt.Errorf("%w (on core %s)", ErrDebugger, cur.name())
	}
	if cur.Status().Run == RunHalted {
		// Stopping its session would let it run.
		return fmt.Errorf("%w: core %s is halted; resume it before using core %s", ErrCoreHalted, cur.name(), p.name())
	}
	if p != main && cur != main {
		// From one other core to another, by way of the main core, which
		// checks that the next one can be reached.
		if err := main.take(ctx); err != nil {
			return err
		}
		cur = main
	}
	if p != main {
		p.mu.Lock()
		why := p.noFirmware
		p.mu.Unlock()
		if why != "" {
			return fmt.Errorf("%w: %s, and it has not been flashed since; flash it first. J-Link connecting to a core without firmware could find it locked and unlock it by erasing the whole chip", ErrNoFirmware, why)
		}
		if p.probeSerial() == "" {
			return fmt.Errorf("%w: the probe's serial number is not known yet; the main core's session reports it once it reaches the J-Link", ErrNotReady)
		}
		if err := main.heldOff(p); err != nil {
			return err
		}
	}
	cur.pause()
	if cur == main {
		cur.mu.Lock()
		cur.state, cur.busy = StateBusy, fmt.Sprintf("the J-Link is working on core %s", p.name())
		cur.mu.Unlock()
	} else {
		cur.park()
	}
	l.mu.Lock()
	l.active, l.lastUse = p, time.Now()
	l.mu.Unlock()
	p.mu.Lock()
	p.busy = ""
	p.mu.Unlock()
	err := p.resume(ctx)
	if err != nil && p != main {
		p.park()
		l.backToMain()
		return fmt.Errorf("core %s: %w", p.name(), err)
	}
	return err
}

// backToMain gives the probe back to the main core, whose session starts
// its server again; the session that had the probe is parked already.
func (l *link) backToMain() {
	main := l.members[0]
	l.mu.Lock()
	l.active = main
	l.mu.Unlock()
	main.mu.Lock()
	main.busy = ""
	main.mu.Unlock()
	main.unpause()
}

// endTurn ends the turn of another core whose server ended without being
// asked to: the main core gets the probe back.
func (l *link) endTurn(p *Probe) {
	l.turnMu.Lock()
	defer l.turnMu.Unlock()
	if l.current() != p {
		return // a turn change or a flash parked it already
	}
	p.park()
	l.backToMain()
}

// erased notes that an erase through p left cores without firmware: p,
// and with the main core of an nRF5340 its network core, which nrfutil
// erased with it on the bench.
func (p *Probe) erased() {
	l := p.link
	main := l.members[0]
	for _, m := range l.members {
		why := ""
		switch {
		case m == p:
			why = fmt.Sprintf("benchhub erased core %s", m.name())
		case p == main:
			if _, ok := forceOffRegister(main.cfg.Device, m.cfg.Device); ok {
				why = fmt.Sprintf("benchhub erased the main core, which erases core %s too", m.name())
			}
		}
		if why != "" {
			m.mu.Lock()
			m.noFirmware = why
			m.mu.Unlock()
		}
	}
}

// park stops a session of another core that does not have the probe.
func (p *Probe) park() {
	p.pause()
	p.mu.Lock()
	p.state, p.busy, p.run = StateStandby, "", RunUnknown
	p.mu.Unlock()
}

// hasDebugger tells whether a person's debugger has the session's server.
func (p *Probe) hasDebugger() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.debugger
}

// giveBack returns the probe to the main core once another core has been
// idle for coreIdle and no debugger has it. It runs with the main core's
// session.
func (l *link) giveBack(ctx context.Context) {
	main := l.members[0]
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(coreIdle / 4):
		}
		l.turnMu.Lock()
		l.mu.Lock()
		idle := l.active != main && time.Since(l.lastUse) >= coreIdle
		cur := l.active
		l.mu.Unlock()
		// A debugger keeps the turn, and so does a halted core: stopping
		// its session would let it run.
		if idle && !cur.hasDebugger() && cur.Status().Run != RunHalted {
			if err := main.take(ctx); err != nil {
				main.logInfo("could not take the probe back", "error", err)
			}
		}
		l.turnMu.Unlock()
	}
}

// forceOffRegister is the register through which the main core holds
// another core off, for chips that have one: the nRF5340's application
// core holds its network core off with RESET.NETWORK.FORCEOFF.
func forceOffRegister(mainDevice, device string) (uint64, bool) {
	if strings.HasPrefix(strings.ToUpper(mainDevice), "NRF5340") && strings.HasSuffix(strings.ToUpper(device), "_NET") {
		return 0x50005614, true
	}
	return 0, false
}

// heldOff refuses other's turn while the main core (p) holds that core
// off: J-Link would hang connecting to it, or unlock it by erasing the
// chip.
func (p *Probe) heldOff(other *Probe) error {
	reg, ok := forceOffRegister(p.cfg.Device, other.cfg.Device)
	if !ok {
		return nil
	}
	p.opMu.Lock()
	defer p.opMu.Unlock()
	c, err := p.ready()
	if err != nil {
		return fmt.Errorf("core %s is checked through the main core, which is not ready: %w", other.name(), err)
	}
	b, err := c.ReadMemory(reg, 4)
	if err != nil {
		return fmt.Errorf("core %s: read RESET.NETWORK.FORCEOFF through the main core: %w", other.name(), err)
	}
	if len(b) > 0 && b[0]&1 != 0 {
		return fmt.Errorf("%w: the application core holds core %s off (RESET.NETWORK.FORCEOFF is 1); run an application that starts it. Flashing the core needs no session and works anyway", ErrHeldOff, other.name())
	}
	return nil
}

// errStopped means a session was asked to stop while it waited.
var errStopped = errors.New("stopped")

// waitSerial holds back a session of another core until the probe's
// serial number is known, so that with several J-Links attached its server
// cannot pick another probe than the main core's.
func (p *Probe) waitSerial(ctx context.Context) error {
	if p.core == "" || p.cfg.Serial != "" {
		return nil
	}
	p.link.mu.Lock()
	known := p.link.serialKnown
	p.link.mu.Unlock()
	select {
	case <-known:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-p.stop:
		return errStopped
	}
}
