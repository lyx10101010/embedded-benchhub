package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/gdbrsp"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/jlink"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/openocd"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// probeDev is what a probe driver offers. The J-Link and the OpenOCD driver
// both keep a GDB server running and have the same operations.
type probeDev interface {
	Run(ctx context.Context)
	RTTOpener() stream.Opener
	Halt(ctx context.Context) error
	Go(ctx context.Context) error
	Reset(ctx context.Context, halt bool) error
	ReadMemory(ctx context.Context, addr uint64, n int) ([]byte, error)
	WriteMemory(ctx context.Context, addr uint64, data []byte) error
	Registers(ctx context.Context) ([]gdbrsp.Register, error)
	WriteRegister(ctx context.Context, name string, value uint64) error
	Flash(ctx context.Context, file string, addr uint64) (string, error)
	Erase(ctx context.Context) (string, error)
	Monitor(ctx context.Context, command string) (string, error)
	Log() string
	Attach(ctx context.Context) (net.Conn, func(), error)
}

// probe is a device's debug probe: the driver of one core, and how it
// shows itself. The main core's probe holds the chip's other cores.
type probe struct {
	dev    probeDev
	status func() target.ProbeStatus
	// rttWhere names the RTT console's "port" in listings.
	rttWhere string
	// name is the core's name; "" for the main core.
	name string
	// rtt is the core's RTT console, or "" when it has none: only the
	// main core has one, since a J-Link carries RTT for one session.
	rtt string
	// cores are the chip's other cores on the same probe (J-Link only).
	cores []*probe
}

// rttConsole is the console of one core's RTT channel and the core it
// belongs to.
type rttConsole struct {
	spec config.Console
	core *probe
}

// all is the main core and the other cores.
func (p *probe) all() []*probe { return append([]*probe{p}, p.cores...) }

// newProbe creates the probe of a target and the console specs of the
// cores' RTT channels that are on, the main core's first. The probe does
// not start until Run.
func (a *App) newProbe(tc config.Target) (*probe, []rttConsole, error) {
	pc := tc.Probe
	var p *probe
	if pc.Driver == config.ProbeOpenOCD {
		d, err := openocd.New(openocd.Config{
			Program: pc.OpenOCD, Interface: pc.Adapter, Target: pc.Target, Serial: pc.Serial, Speed: pc.Speed,
			Commands: pc.Commands, ResetOnConnect: pc.ResetOnConnect, RTT: pc.RTTEnabled(), RTTAddress: pc.RTTAddress, ESP: pc.IsESP(), Logger: a.logger,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("device %s probe: %w", tc.Name, err)
		}
		chip := pc.Chip()
		p = &probe{dev: d, rttWhere: "RTT (" + chip + ")", status: func() target.ProbeStatus {
			st := d.Status()
			return target.ProbeStatus{
				Driver: config.ProbeOpenOCD, Device: chip, Interface: st.Interface, Serial: st.Serial, State: st.State, Run: st.Run,
				Busy: st.Busy, LastError: st.LastError, Software: st.Software,
			}
		}}
	} else {
		var extra []jlink.Core
		for _, c := range pc.Cores {
			extra = append(extra, jlink.Core{Name: c.Name, Device: c.Device})
		}
		devs, err := jlink.NewCores(jlink.Config{
			ToolsDir: pc.ToolsDir, Device: pc.Device, Interface: pc.Interface, Speed: pc.Speed,
			Serial: pc.Serial, RTTAddress: pc.RTTAddress, Flasher: pc.Flasher, Nrfutil: pc.Nrfutil, Logger: a.logger,
		}, extra)
		if err != nil {
			return nil, nil, fmt.Errorf("device %s probe: %w", tc.Name, err)
		}
		p = jlinkCore(devs[0], "")
		for i, c := range pc.Cores {
			p.cores = append(p.cores, jlinkCore(devs[i+1], c.Name))
		}
	}
	if pc.RTTEnabled() {
		p.rtt = config.RTTConsole
	}
	var rtts []rttConsole
	for _, c := range p.all() {
		if c.rtt != "" {
			rtts = append(rtts, rttConsole{spec: config.Console{Name: c.rtt, Driver: driverRTT, Newline: `\r`}, core: c})
		}
	}
	return p, rtts, nil
}

// jlinkCore is the probe of one core of a J-Link.
func jlinkCore(d *jlink.Probe, name string) *probe {
	return &probe{dev: d, name: name, rttWhere: "J-Link RTT (" + d.Status().Device + ")", status: func() target.ProbeStatus {
		st := d.Status()
		return target.ProbeStatus{
			Driver: st.Driver, Device: st.Device, Interface: st.Interface, Serial: st.Serial, State: st.State, Run: st.Run,
			Busy: st.Busy, LastError: st.LastError, Software: st.Software, Flasher: st.Flasher,
		}
	}}
}

// driverRTT is the driver name shown for a probe's RTT console.
const driverRTT = "rtt"

// probeErr keeps a driver error's message and marks it with the matching
// target error, so the API reports a stable code.
type probeErr struct{ err, kind error }

func (e probeErr) Error() string   { return e.err.Error() }
func (e probeErr) Unwrap() []error { return []error{e.err, e.kind} }

func mapProbeErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, jlink.ErrNotReady), errors.Is(err, jlink.ErrHeldOff), errors.Is(err, jlink.ErrNoFirmware), errors.Is(err, openocd.ErrNotReady):
		return probeErr{err, target.ErrProbeNotReady}
	case errors.Is(err, jlink.ErrCoreHalted):
		return probeErr{err, target.ErrCoreHalted}
	case errors.Is(err, jlink.ErrOtherCore):
		return probeErr{err, target.ErrOtherCore}
	case errors.Is(err, jlink.ErrDebugger), errors.Is(err, openocd.ErrDebugger):
		return probeErr{err, target.ErrDebugger}
	case errors.Is(err, jlink.ErrRunning), errors.Is(err, openocd.ErrRunning):
		return probeErr{err, target.ErrTargetRunning}
	}
	return err
}

// The methods below make probe a target.Probe.

// Status is the core's status; the main core's lists every core when the
// probe has more than one.
func (p *probe) Status() target.ProbeStatus {
	st := p.status()
	if len(p.cores) == 0 {
		return st
	}
	for _, c := range p.all() {
		cs := st
		if c != p {
			cs = c.status()
		}
		st.Cores = append(st.Cores, target.CoreStatus{Name: cmp.Or(c.name, target.MainCore), Device: cs.Device,
			State: cs.State, Run: cs.Run, Busy: cs.Busy, LastError: cs.LastError, RTT: c.rtt})
	}
	return st
}

// Core returns another core of the chip; it makes probe a target.MultiCore.
func (p *probe) Core(name string) (target.Probe, bool) {
	for _, c := range p.cores {
		if c.name == name {
			return c, true
		}
	}
	return nil, false
}

// CoreNames lists the cores, the main one first.
func (p *probe) CoreNames() []string {
	names := []string{target.MainCore}
	for _, c := range p.cores {
		names = append(names, c.name)
	}
	return names
}

func (p *probe) Attach(ctx context.Context) (io.ReadWriteCloser, func(), error) {
	conn, release, err := p.dev.Attach(ctx)
	if err != nil {
		return nil, nil, mapProbeErr(err)
	}
	return conn, release, nil
}

func (p *probe) Halt(ctx context.Context) error { return mapProbeErr(p.dev.Halt(ctx)) }

func (p *probe) Go(ctx context.Context) error { return mapProbeErr(p.dev.Go(ctx)) }

func (p *probe) Reset(ctx context.Context, halt bool) error {
	return mapProbeErr(p.dev.Reset(ctx, halt))
}

// passive passes target.Passive on to the J-Link driver, whose cores take
// turns on the probe.
func passive(ctx context.Context) context.Context {
	if target.IsPassive(ctx) {
		return jlink.Passive(ctx)
	}
	return ctx
}

func (p *probe) ReadMemory(ctx context.Context, addr uint64, n int) ([]byte, error) {
	b, err := p.dev.ReadMemory(passive(ctx), addr, n)
	return b, mapProbeErr(err)
}

func (p *probe) WriteMemory(ctx context.Context, addr uint64, data []byte) error {
	return mapProbeErr(p.dev.WriteMemory(ctx, addr, data))
}

func (p *probe) Registers(ctx context.Context) ([]target.Register, error) {
	regs, err := p.dev.Registers(passive(ctx))
	if err != nil {
		return nil, mapProbeErr(err)
	}
	out := make([]target.Register, 0, len(regs))
	for _, r := range regs {
		if !r.Missing {
			out = append(out, target.Register{Name: r.Name, Bits: r.Bits, Value: r.Value})
		}
	}
	return out, nil
}

func (p *probe) WriteRegister(ctx context.Context, name string, value uint64) error {
	return mapProbeErr(p.dev.WriteRegister(ctx, name, value))
}

func (p *probe) Flash(ctx context.Context, file string, addr uint64) (string, error) {
	out, err := p.dev.Flash(ctx, file, addr)
	return out, mapProbeErr(err)
}

func (p *probe) Monitor(ctx context.Context, command string) (string, error) {
	out, err := p.dev.Monitor(ctx, command)
	return out, mapProbeErr(err)
}

func (p *probe) Log() string { return p.dev.Log() }

func (p *probe) Erase(ctx context.Context) (string, error) {
	out, err := p.dev.Erase(ctx)
	return out, mapProbeErr(err)
}
