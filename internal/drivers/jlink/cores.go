package jlink

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"sync"
)

// Core is one more core of the chip, reached through the same J-Link with
// its own J-Link device name, such as the nRF5340's network core.
type Core struct {
	// Name names the core for people, for example "net".
	Name string
	// Device is the core's J-Link device name, for example
	// "nRF5340_xxAA_NET".
	Device string
	// RTTAddress pins the core's RTT control block, as Config.RTTAddress.
	RTTAddress string
}

// link is one physical J-Link shared by the sessions of a chip's cores. A
// J-Link session works on one core, so each core has its own GDB Server;
// SEGGER's software lets several share a probe.
type link struct {
	// flashMu lets one flash or erase run on the probe at a time.
	flashMu sync.Mutex
	// members are the sessions, the main core's first.
	members []*Probe

	mu sync.Mutex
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
// Flashing or erasing through any session stops every session's server
// for the time it takes, so that no server talks to the probe meanwhile.
func NewCores(cfg Config, cores []Core) ([]*Probe, error) {
	l := &link{serialKnown: make(chan struct{})}
	main, err := newSession(cfg, "", l)
	if err != nil {
		return nil, err
	}
	l.members = []*Probe{main}
	for _, c := range cores {
		cc := cfg
		cc.Device, cc.RTTAddress = c.Device, c.RTTAddress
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

// errStopped means a session was asked to stop while it waited.
var errStopped = errors.New("stopped")

// waitSerial holds back a session of another core until the probe's
// serial number is known, so that with several J-Links attached its server
// cannot pick another probe than the main core's.
func (p *Probe) waitSerial(ctx context.Context) error {
	if p.core == "" || p.cfg.Serial != "" {
		return nil
	}
	select {
	case <-p.link.serialKnown:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-p.stop:
		return errStopped
	}
}
