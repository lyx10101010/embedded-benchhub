package target

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// startSlowFlash starts a serial flash by claude that runs for wait and
// returns once the tool has the port, with the flash's result to come.
func startSlowFlash(t *testing.T, tg *Target, f *fakeFlasher, wait time.Duration) <-chan error {
	t.Helper()
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	f.wait = wait
	done := make(chan error, 1)
	go func() {
		_, err := tg.SerialFlash(context.Background(), claude, "uart0", app, false)
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	for f.did() == "" && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if f.did() == "" {
		t.Fatal("the flash did not start")
	}
	return done
}

// A person who takes control during a serial flash may not close the port,
// hand it to another device, or reconfigure the device: the tool, which
// keeps running, would lose the chip's replies to a console. Once the
// flash is done, all of that works again.
func TestSerialFlashKeepsThePort(t *testing.T) {
	tg, f, _ := flashTarget(t, false)
	conn := &fakeConnector{connected: true}
	tg.SetConnector(conn)
	done := startSlowFlash(t, tg, f, 400*time.Millisecond)

	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	if err := tg.Disconnect(context.Background(), alice); !errors.Is(err, ErrFlashing) {
		t.Errorf("disconnect during a serial flash: %v", err)
	}
	if err := tg.Yield(alice, "COM5"); !errors.Is(err, ErrFlashing) {
		t.Errorf("yield during a serial flash: %v", err)
	}
	if _, err := tg.BeginClose(); !errors.Is(err, ErrFlashing) {
		t.Errorf("reconfigure during a serial flash: %v", err)
	}
	if !conn.Connected() {
		t.Fatal("the port was closed during the flash")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("flash: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the flash did not finish")
	}
	if err := tg.Yield(alice, "COM5"); err != nil || conn.Connected() {
		t.Fatalf("yield after the flash: %v, connected %v", err, conn.Connected())
	}
	_ = conn.Connect(alice, false)
	if err := tg.Disconnect(context.Background(), alice); err != nil || conn.Connected() {
		t.Fatalf("disconnect after the flash: %v, connected %v", err, conn.Connected())
	}
}

// A device about to be reconfigured or removed takes no new flash; when the
// change does not go ahead, it does again.
func TestBeginCloseKeepsNewFlashesOff(t *testing.T) {
	tg, f, _ := flashTarget(t, false)
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	undo, err := tg.BeginClose()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tg.SerialFlash(context.Background(), claude, "uart0", app, false); !errors.Is(err, ErrRemoved) {
		t.Fatalf("flash while closing: %v", err)
	}
	if f.did() != "" {
		t.Fatalf("the tool ran: %s", f.did())
	}
	undo()
	if _, err := tg.SerialFlash(context.Background(), claude, "uart0", app, false); err != nil {
		t.Fatalf("flash after undo: %v", err)
	}
}

// When benchhub stops, the tool of a serial flash is stopped with it, and
// the timeline says the chip may be half-written.
func TestSerialFlashStopsWithBenchhub(t *testing.T) {
	tg, f, _ := flashTarget(t, false)
	life, stop := context.WithCancel(context.Background())
	defer stop()
	tg.SetLifetime(life)
	done := startSlowFlash(t, tg, f, time.Minute)
	stop()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "half-written") {
			t.Fatalf("flash at shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the tool was not stopped")
	}
	evs, _ := tg.Events().Since(0)
	if len(evs) == 0 || !strings.Contains(evs[len(evs)-1].Detail, "half-written") {
		t.Fatalf("timeline: %+v", evs)
	}
	if what, _ := tg.Flashing(); what != "" {
		t.Fatalf("still flashing: %s", what)
	}
}

// A disconnect or yield under way keeps new flashes off until the port is
// closed, so none starts between the check and the close.
func TestDisconnectKeepsNewFlashesOff(t *testing.T) {
	tg, _, _ := flashTarget(t, false)
	end, err := tg.beginDisconnect()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tg.beginFlash("x", true); err == nil || !strings.Contains(err.Error(), "being disconnected") {
		t.Fatalf("flash during a disconnect: %v", err)
	}
	end()
	done, err := tg.beginFlash("x", true)
	if err != nil {
		t.Fatal(err)
	}
	// And a disconnect is refused during the serial flash.
	if _, err := tg.beginDisconnect(); !errors.Is(err, ErrFlashing) {
		t.Fatalf("disconnect during a flash: %v", err)
	}
	done()
}

// Overlapping changes of a device each keep flashes off: the first one
// undone does not let a flash start under the other.
func TestOverlappingClosesKeepFlashesOff(t *testing.T) {
	tg, _, _ := flashTarget(t, false)
	undo1, err := tg.BeginClose()
	if err != nil {
		t.Fatal(err)
	}
	undo2, err := tg.BeginClose()
	if err != nil {
		t.Fatal(err)
	}
	undo1()
	undo1()
	if _, err := tg.beginFlash("x", true); !errors.Is(err, ErrRemoved) {
		t.Fatalf("flash under the second change: %v", err)
	}
	undo2()
	done, err := tg.beginFlash("x", true)
	if err != nil {
		t.Fatal(err)
	}
	done()
}

func TestFlashGateRefuses(t *testing.T) {
	tg, _, _ := flashTarget(t, false)
	hold := true
	tg.SetFlashGate(func() error {
		if hold {
			return ErrUpdating
		}
		return nil
	})
	if _, err := tg.beginFlash("x", false); !errors.Is(err, ErrUpdating) {
		t.Fatalf("flash during an update: %v", err)
	}
	hold = false
	done, err := tg.beginFlash("x", false)
	if err != nil {
		t.Fatal(err)
	}
	done()
}

// lateDisconnect is a device that is connected when a flash checks first
// and disconnected for every later check: a disconnect that began and
// ended between the flash's first check and its start.
type lateDisconnect struct {
	fakeConnector
	checks int
}

func (c *lateDisconnect) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checks++
	return c.checks == 1
}

// A serial flash whose device was disconnected after its first check
// fails at once with not_connected; it does not wait on a stopped console
// with the device marked as being flashed.
func TestSerialFlashAfterADisconnectFails(t *testing.T) {
	tg, f, _ := flashTarget(t, false)
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	tg.SetConnector(&lateDisconnect{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := tg.SerialFlash(ctx, claude, "uart0", app, false)
	if !errors.Is(err, ErrDisconnected) || ctx.Err() != nil {
		t.Fatalf("flash after a disconnect: %v (context %v)", err, ctx.Err())
	}
	if f.did() != "" {
		t.Fatalf("the tool ran: %s", f.did())
	}
	if what, _ := tg.Flashing(); what != "" {
		t.Fatalf("still flashing: %s", what)
	}
	// Nor does a probe flash start on a disconnected device.
	if _, err := tg.beginFlash("x", false); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("beginFlash on a disconnected device: %v", err)
	}
}
