package app

import (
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

// probe is a device's debug probe: the driver, and how it shows itself.
type probe struct {
	dev    probeDev
	status func() target.ProbeStatus
	// rttWhere names the RTT console's "port" in listings.
	rttWhere string
}

// newProbe creates the probe of a target and, when RTT is on, the console
// spec for its RTT channel. The probe does not start until Run.
func (a *App) newProbe(tc config.Target) (*probe, *config.Console, error) {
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
		d, err := jlink.New(jlink.Config{
			ToolsDir: pc.ToolsDir, Device: pc.Device, Interface: pc.Interface, Speed: pc.Speed,
			Serial: pc.Serial, RTTAddress: pc.RTTAddress, Flasher: pc.Flasher, Nrfutil: pc.Nrfutil, Logger: a.logger,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("device %s probe: %w", tc.Name, err)
		}
		p = &probe{dev: d, rttWhere: "J-Link RTT (" + pc.Device + ")", status: func() target.ProbeStatus {
			st := d.Status()
			return target.ProbeStatus{
				Driver: st.Driver, Device: st.Device, Interface: st.Interface, Serial: st.Serial, State: st.State, Run: st.Run,
				Busy: st.Busy, LastError: st.LastError, Software: st.Software, Flasher: st.Flasher,
			}
		}}
	}
	if !pc.RTTEnabled() {
		return p, nil, nil
	}
	return p, &config.Console{Name: config.RTTConsole, Driver: driverRTT, Newline: `\r`}, nil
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
	case errors.Is(err, jlink.ErrNotReady), errors.Is(err, openocd.ErrNotReady):
		return probeErr{err, target.ErrProbeNotReady}
	case errors.Is(err, jlink.ErrDebugger), errors.Is(err, openocd.ErrDebugger):
		return probeErr{err, target.ErrDebugger}
	case errors.Is(err, jlink.ErrRunning), errors.Is(err, openocd.ErrRunning):
		return probeErr{err, target.ErrTargetRunning}
	}
	return err
}

// The methods below make probe a target.Probe.

func (p *probe) Status() target.ProbeStatus { return p.status() }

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

func (p *probe) ReadMemory(ctx context.Context, addr uint64, n int) ([]byte, error) {
	b, err := p.dev.ReadMemory(ctx, addr, n)
	return b, mapProbeErr(err)
}

func (p *probe) WriteMemory(ctx context.Context, addr uint64, data []byte) error {
	return mapProbeErr(p.dev.WriteMemory(ctx, addr, data))
}

func (p *probe) Registers(ctx context.Context) ([]target.Register, error) {
	regs, err := p.dev.Registers(ctx)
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
