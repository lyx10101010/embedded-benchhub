package target

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePower records what it was told.
type fakePower struct {
	mu    sync.Mutex
	state string
	calls []string
	fail  error
}

func (p *fakePower) Status() PowerStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.state
	if st == "" {
		st = PowerUnknown
	}
	return PowerStatus{Driver: "fake", State: st}
}

func (p *fakePower) Set(_ context.Context, on bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return p.fail
	}
	p.state = PowerOff
	if on {
		p.state = PowerOn
	}
	p.calls = append(p.calls, p.state)
	return nil
}

func (p *fakePower) did() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.calls, ",")
}

func TestPowerNeedsControl(t *testing.T) {
	tg, _, _ := newTarget(t)
	ctx := context.Background()
	if err := tg.PowerSet(ctx, alice, false); !errors.Is(err, ErrNoPower) {
		t.Fatalf("without a switch: %v", err)
	}
	if _, err := tg.PowerStatus(); !errors.Is(err, ErrNoPower) {
		t.Fatalf("status without a switch: %v", err)
	}
	p := &fakePower{}
	tg.SetPower(p, 0)

	if err := tg.PowerSet(ctx, viewer, false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if err := tg.PowerSet(ctx, claude, false); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("agent without control: %v", err)
	}
	if err := tg.PowerCycle(ctx, claude, 0); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("agent cycle without control: %v", err)
	}
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if err := tg.PowerSet(ctx, claude, false); !errors.As(err, &held) {
		t.Fatalf("agent while a person holds the board: %v", err)
	}
	if err := tg.PowerSet(ctx, bob, false); !errors.As(err, &held) {
		t.Fatalf("another person: %v", err)
	}
	if got := p.did(); got != "" {
		t.Fatalf("refused calls reached the switch: %s", got)
	}
	// Anyone may look.
	if st, err := tg.PowerStatus(); err != nil || st.State != PowerUnknown {
		t.Fatalf("status %+v, %v", st, err)
	}

	if err := tg.PowerSet(ctx, alice, false); err != nil {
		t.Fatal(err)
	}
	if err := tg.PowerSet(ctx, alice, true); err != nil {
		t.Fatal(err)
	}
	if got := p.did(); got != "off,on" {
		t.Fatalf("switch saw %q", got)
	}
	if st, _ := tg.PowerStatus(); st.State != PowerOn {
		t.Fatalf("state %q", st.State)
	}
	if st := tg.Status(); st.Power == nil || st.Power.State != PowerOn {
		t.Fatalf("target status lacks the power state: %+v", st.Power)
	}
}

func TestPowerCycle(t *testing.T) {
	tg, _, _ := newTarget(t)
	p := &fakePower{}
	tg.SetPower(p, 0)
	ctx := context.Background()
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	if err := tg.PowerCycle(ctx, claude, time.Hour); err == nil || !strings.Contains(err.Error(), "at most 1m0s") {
		t.Fatalf("an hour off: %v", err)
	}
	if err := tg.PowerCycle(ctx, claude, -5*time.Millisecond); err == nil || !strings.Contains(err.Error(), "cannot be negative") {
		t.Fatalf("a negative off time: %v", err)
	}
	start := time.Now()
	if err := tg.PowerCycle(ctx, claude, 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Fatalf("power came back after %s", d)
	}
	if got := p.did(); got != "off,on" {
		t.Fatalf("switch saw %q", got)
	}
	found := false
	evs, _ := tg.Events().Since(0)
	for _, e := range evs {
		if e.Kind == "power" && strings.Contains(e.Detail, "power-cycled") {
			found = true
		}
	}
	if !found {
		t.Fatal("no timeline entry for the power cycle")
	}
}

// A board must not stay off because a person took control back halfway.
func TestPowerCycleTurnsBackOnWhenRevoked(t *testing.T) {
	tg, _, _ := newTarget(t)
	p := &fakePower{}
	tg.SetPower(p, 0)
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- tg.PowerCycle(context.Background(), claude, 2*time.Second) }()
	deadline := time.Now().Add(time.Second)
	for p.did() != "off" && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrRevoked) {
			t.Fatalf("cycle returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the cycle did not stop when control was taken back")
	}
	if got := p.did(); got != "off,on" {
		t.Fatalf("switch saw %q", got)
	}
}

func TestPowerFailureIsReported(t *testing.T) {
	tg, _, _ := newTarget(t)
	p := &fakePower{fail: errors.New("relay unplugged")}
	tg.SetPower(p, 0)
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	if err := tg.PowerSet(context.Background(), alice, false); err == nil || !strings.Contains(err.Error(), "relay unplugged") {
		t.Fatalf("got %v", err)
	}
}
