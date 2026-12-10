package target

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

// slowProbe is a debug probe whose Flash runs until release is closed.
type slowProbe struct {
	mu       sync.Mutex
	flashing chan struct{} // closed when a flash has started
	release  chan struct{}
	ops      []string
}

func newSlowProbe() *slowProbe {
	return &slowProbe{flashing: make(chan struct{}), release: make(chan struct{})}
}

func (p *slowProbe) did(op string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ops = append(p.ops, op)
}

func (p *slowProbe) Status() ProbeStatus               { return ProbeStatus{State: "ready", Run: "running"} }
func (p *slowProbe) Halt(context.Context) error        { p.did("halt"); return nil }
func (p *slowProbe) Go(context.Context) error          { p.did("go"); return nil }
func (p *slowProbe) Reset(context.Context, bool) error { p.did("reset"); return nil }
func (p *slowProbe) ReadMemory(_ context.Context, _ uint64, n int) ([]byte, error) {
	return make([]byte, n), nil
}
func (p *slowProbe) WriteMemory(context.Context, uint64, []byte) error          { return nil }
func (p *slowProbe) Registers(context.Context) ([]Register, error)              { return nil, nil }
func (p *slowProbe) WriteRegister(context.Context, string, uint64) error        { return nil }
func (p *slowProbe) Monitor(context.Context, string) (string, error)            { return "", nil }
func (p *slowProbe) Log() string                                                { return "" }
func (p *slowProbe) Attach(context.Context) (io.ReadWriteCloser, func(), error) { return nil, nil, nil }
func (p *slowProbe) Erase(context.Context) (string, error)                      { p.did("erase"); return "", nil }
func (p *slowProbe) Flash(context.Context, string, uint64) (string, error) {
	p.did("flash")
	close(p.flashing)
	<-p.release
	return "Verified OK", nil
}

// One chip takes one flash at a time. esptool resets the chip into its
// loader, which breaks a flash through the probe, and the other way round;
// on a board with two serial ports, both reach the same chip.
func TestOneFlashAtATime(t *testing.T) {
	tg, f, _ := flashTarget(t, false)
	p := newSlowProbe()
	tg.SetProbe(p)
	ctx := context.Background()
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	addr := uint64(0x10000)

	// A flash through the probe keeps esptool and other flashes out.
	done := make(chan error, 1)
	go func() {
		_, err := tg.ProbeFlash(ctx, claude, "", "/tmp/app.bin", &addr, "app.bin")
		done <- err
	}()
	<-p.flashing
	if _, err := tg.SerialFlash(ctx, claude, "uart0", app, false); !errors.Is(err, ErrFlashing) {
		t.Errorf("esptool during a probe flash: %v", err)
	}
	if f.did() != "" {
		t.Errorf("the serial flasher ran: %s", f.did())
	}
	if _, err := tg.ProbeErase(ctx, claude, ""); !errors.Is(err, ErrFlashing) {
		t.Errorf("erase during a probe flash: %v", err)
	}
	close(p.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// While esptool has the chip, the probe keeps its hands off.
	f.wait = 300 * time.Millisecond
	sdone := make(chan error, 1)
	go func() {
		_, err := tg.SerialFlash(ctx, claude, "uart0", app, false)
		sdone <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for f.did() == "" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	p2 := newSlowProbe()
	tg.SetProbe(p2)
	if _, err := tg.ProbeFlash(ctx, claude, "", "/tmp/app.bin", &addr, "app.bin"); !errors.Is(err, ErrFlashing) {
		t.Errorf("probe flash during esptool: %v", err)
	}
	if err := tg.ProbeReset(ctx, claude, "", false); !errors.Is(err, ErrFlashing) {
		t.Errorf("probe reset during esptool: %v", err)
	}
	if _, err := tg.SerialFlash(ctx, claude, "shell", app, false); !errors.Is(err, ErrFlashing) && !errors.Is(err, ErrNoFlasher) {
		t.Errorf("a second serial flash: %v", err)
	}
	if err := <-sdone; err != nil {
		t.Fatal(err)
	}
	if len(p2.ops) != 0 {
		t.Errorf("the probe was used during esptool: %v", p2.ops)
	}
	// Afterwards the probe is free again.
	if err := tg.ProbeReset(ctx, claude, "", false); err != nil {
		t.Errorf("probe reset afterwards: %v", err)
	}
}
