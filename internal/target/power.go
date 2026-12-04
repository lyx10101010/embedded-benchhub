package target

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Power states.
const (
	PowerOn  = "on"
	PowerOff = "off"
	// PowerUnknown is the state of a switch that cannot be read back and
	// has not been set since benchhub started.
	PowerUnknown = "unknown"
)

// PowerStatus is a snapshot of a power switch.
type PowerStatus struct {
	Driver string `json:"driver"`
	// Where names the switch for people, for example "COM7, relay 1".
	Where string `json:"where,omitempty"`
	// State is on, off or unknown.
	State     string `json:"state"`
	LastError string `json:"last_error,omitempty"`
}

// Power is a power switch resource: it turns the board's supply on and
// off. Drivers implement it (see internal/drivers/relay).
type Power interface {
	Status() PowerStatus
	// Set turns the board's power on or off.
	Set(ctx context.Context, on bool) error
}

// ErrNoPower means the target has no power switch.
var ErrNoPower = errors.New("this device has no power switch")

// Limits of the time a power cycle keeps the board off.
const (
	DefaultPowerCycle = 2 * time.Second
	MaxPowerCycle     = time.Minute
)

// SetPower attaches a power switch to the target. cycle is how long a
// power cycle keeps the board off unless the caller says otherwise; zero
// means DefaultPowerCycle.
func (t *Target) SetPower(p Power, cycle time.Duration) {
	if cycle <= 0 {
		cycle = DefaultPowerCycle
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.power, t.powerCycle = p, cycle
}

func (t *Target) powerOf() (Power, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.power == nil {
		return nil, ErrNoPower
	}
	return t.power, nil
}

// PowerStatus returns the state of the power switch. Transports check
// first that the caller may watch the whole board (MayRead).
func (t *Target) PowerStatus() (PowerStatus, error) {
	p, err := t.powerOf()
	if err != nil {
		return PowerStatus{}, err
	}
	return p.Status(), nil
}

// powerSession checks control like a console write: agents must hold
// control, people take it on the fly when the target is free. It needs
// operate access to the whole board, because it acts on the whole chip.
func (t *Target) powerSession(ctx context.Context, a Actor) (Power, context.Context, context.CancelFunc, error) {
	p, err := t.powerOf()
	if err != nil {
		return nil, nil, nil, err
	}
	if err := t.live(); err != nil {
		return nil, nil, nil, err
	}
	sctx, done, err := t.Session(ctx, a, "", a.Kind == KindHuman)
	if err != nil {
		return nil, nil, nil, err
	}
	t.touch(a)
	return p, sctx, done, nil
}

func (t *Target) powerEvent(a Actor, format string, args ...any) {
	t.events.Add(Event{Kind: "power", Actor: &a, Detail: fmt.Sprintf(format, args...)})
}

// PowerSet turns the board's power on or off.
func (t *Target) PowerSet(ctx context.Context, a Actor, on bool) error {
	p, sctx, done, err := t.powerSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	word := "off"
	if on {
		word = "on"
	}
	if err := p.Set(sctx, on); err != nil {
		t.powerEvent(a, "turning the power %s failed: %v", word, err)
		return err
	}
	t.powerEvent(a, "turned the power %s", word)
	return nil
}

// PowerCycle turns the power off, waits off (the device's own time when
// zero) and turns it on again. When control is taken back during the wait, the
// power still comes back on at once: a board must not stay off because of
// an abandoned call.
func (t *Target) PowerCycle(ctx context.Context, a Actor, off time.Duration) error {
	if off == 0 {
		t.mu.Lock()
		off = t.powerCycle
		t.mu.Unlock()
	}
	if off < 0 {
		return errors.New("the off time cannot be negative; 0 uses the device's setting")
	}
	if off > MaxPowerCycle {
		return fmt.Errorf("the off time must be at most %s", MaxPowerCycle)
	}
	p, sctx, done, err := t.powerSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	if err := p.Set(sctx, false); err != nil {
		t.powerEvent(a, "turning the power off failed: %v", err)
		return err
	}
	var stopped error
	select {
	case <-time.After(off):
	case <-sctx.Done():
		stopped = context.Cause(sctx)
	}
	if err := p.Set(context.WithoutCancel(ctx), true); err != nil {
		t.powerEvent(a, "the power is off: turning it on again failed: %v", err)
		return fmt.Errorf("the power is off: turning it on again failed: %w", err)
	}
	if stopped != nil {
		t.powerEvent(a, "power-cycled the board (cut short: %v)", stopped)
		return stopped
	}
	t.powerEvent(a, "power-cycled the board (off for %s)", off)
	return nil
}
