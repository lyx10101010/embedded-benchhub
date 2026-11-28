package app

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/jlink"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// newProbe creates the probe of a target and, when RTT is on, the console
// spec for its RTT channel. The probe does not start until Run.
func (a *App) newProbe(tc config.Target) (*jlink.Probe, *config.Console, error) {
	pc := tc.Probe
	p, err := jlink.New(jlink.Config{
		ToolsDir: pc.ToolsDir, Device: pc.Device, Interface: pc.Interface, Speed: pc.Speed,
		Serial: pc.Serial, RTTAddress: pc.RTTAddress, Flasher: pc.Flasher, Nrfutil: pc.Nrfutil, Logger: a.logger,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("device %s probe: %w", tc.Name, err)
	}
	if !pc.RTTEnabled() {
		return p, nil, nil
	}
	return p, &config.Console{Name: config.RTTConsole, Driver: driverRTT, Newline: `\r`}, nil
}

// driverRTT is the driver name shown for a probe's RTT console.
const driverRTT = "rtt"

// jlinkProbe adapts a J-Link probe to target.Probe.
type jlinkProbe struct{ p *jlink.Probe }

// probeErr keeps a driver error's message and marks it with the matching
// target error, so the API reports a stable code.
type probeErr struct{ err, kind error }

func (e probeErr) Error() string   { return e.err.Error() }
func (e probeErr) Unwrap() []error { return []error{e.err, e.kind} }

func mapProbeErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, jlink.ErrNotReady):
		return probeErr{err, target.ErrProbeNotReady}
	case errors.Is(err, jlink.ErrDebugger):
		return probeErr{err, target.ErrDebugger}
	case errors.Is(err, jlink.ErrRunning):
		return probeErr{err, target.ErrTargetRunning}
	}
	return err
}

func (j jlinkProbe) Status() target.ProbeStatus {
	st := j.p.Status()
	return target.ProbeStatus{
		Driver: st.Driver, Device: st.Device, Interface: st.Interface, Serial: st.Serial, State: st.State, Run: st.Run,
		Busy: st.Busy, LastError: st.LastError, Software: st.Software, Flasher: st.Flasher,
	}
}

func (j jlinkProbe) Attach(ctx context.Context) (io.ReadWriteCloser, func(), error) {
	conn, release, err := j.p.Attach(ctx)
	if err != nil {
		return nil, nil, mapProbeErr(err)
	}
	return conn, release, nil
}

func (j jlinkProbe) Halt(ctx context.Context) error { return mapProbeErr(j.p.Halt(ctx)) }

func (j jlinkProbe) Go(ctx context.Context) error { return mapProbeErr(j.p.Go(ctx)) }

func (j jlinkProbe) Reset(ctx context.Context, halt bool) error {
	return mapProbeErr(j.p.Reset(ctx, halt))
}

func (j jlinkProbe) ReadMemory(ctx context.Context, addr uint64, n int) ([]byte, error) {
	b, err := j.p.ReadMemory(ctx, addr, n)
	return b, mapProbeErr(err)
}

func (j jlinkProbe) WriteMemory(ctx context.Context, addr uint64, data []byte) error {
	return mapProbeErr(j.p.WriteMemory(ctx, addr, data))
}

func (j jlinkProbe) Registers(ctx context.Context) ([]target.Register, error) {
	regs, err := j.p.Registers(ctx)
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

func (j jlinkProbe) WriteRegister(ctx context.Context, name string, value uint64) error {
	return mapProbeErr(j.p.WriteRegister(ctx, name, value))
}

func (j jlinkProbe) Flash(ctx context.Context, file string, addr uint64) (string, error) {
	out, err := j.p.Flash(ctx, file, addr)
	return out, mapProbeErr(err)
}

func (j jlinkProbe) Monitor(ctx context.Context, command string) (string, error) {
	out, err := j.p.Monitor(ctx, command)
	return out, mapProbeErr(err)
}

func (j jlinkProbe) Log() string { return j.p.Log() }

func (j jlinkProbe) Erase(ctx context.Context) (string, error) {
	out, err := j.p.Erase(ctx)
	return out, mapProbeErr(err)
}
