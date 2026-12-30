package target

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// fakeAddresser is a connector that moves a board's consoles as
// internal/app does, without checking or saving anything.
type fakeAddresser struct {
	fakeConnector
	tg *Target
	// open is what the console opens at its new address.
	open stream.Opener
	fail error

	mu    sync.Mutex
	addr  Address
	calls []AddressChange
}

func (f *fakeAddresser) Address(Actor, string) (Address, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addr, nil
}

func (f *fakeAddresser) SetAddress(_ context.Context, _ Actor, console string, ch AddressChange) (was, now Address, first <-chan stream.Opened, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ch)
	if f.fail != nil {
		return Address{}, Address{}, nil, f.fail
	}
	was = f.addr
	if ch.Address != "" {
		f.addr.Where = "root@" + ch.Address
	}
	if ch.Port != "" {
		f.addr.Where, f.addr.USBSerial = ch.Port, "A12"
	}
	if ch.ForgetHostKey {
		f.addr.HostKey = ""
	}
	first, err = f.tg.MoveConsole(console, f.open, f.addr.Where, ch.Port, f.addr.USBSerial)
	return was, f.addr, first, err
}

func (f *fakeAddresser) called() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// MovePort implements PortMover.
func (f *fakeFlasher) MovePort(port, usbSerial string) { f.port = port + " " + usbSerial }

// movable is flashTarget's board, with the consoles uart0 and shell, whose
// shell was at root@10.0.0.5.
func movable(t *testing.T) (*Target, *fakeAddresser, *fakeFlasher) {
	tg, f, _ := flashTarget(t, false)
	open := func() (stream.Port, error) { return nil, errors.New("no answer") }
	ad := &fakeAddresser{fakeConnector: fakeConnector{connected: true}, tg: tg, open: open,
		addr: Address{Driver: "ssh", Where: "root@10.0.0.5", HostKey: "SHA256:old"}}
	tg.SetConnector(ad)
	return tg, ad, f
}

var newIP = AddressChange{Address: "10.0.0.9"}

// Changing an address needs operate access and control of that console,
// not of the board: someone else may hold the console next to it.
func TestSetAddressNeedsThatConsole(t *testing.T) {
	tg, ad, _ := movable(t)
	ctx := context.Background()
	if _, err := tg.SetAddress(ctx, viewer, "shell", newIP); !errors.Is(err, ErrForbidden) {
		t.Errorf("viewer: %v", err)
	}
	if _, err := tg.Address(viewer, "shell"); !errors.Is(err, ErrForbidden) {
		t.Errorf("a viewer reads the ports: %v", err)
	}
	if _, err := tg.SetAddress(ctx, claude, "shell", newIP); !errors.Is(err, ErrNotHolder) {
		t.Errorf("without control: %v", err)
	}
	if _, err := tg.SetAddress(ctx, claude, "nope", newIP); !errors.Is(err, ErrUnknown) {
		t.Errorf("an unknown console: %v", err)
	}
	if _, err := tg.Acquire(other, []string{"shell"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.SetAddress(ctx, claude, "shell", newIP); !errors.As(err, new(*HeldError)) {
		t.Errorf("held by another agent: %v", err)
	}
	tg.Release(other, nil)
	if n := ad.called(); n != 0 {
		t.Fatalf("%d refused changes were made", n)
	}

	if _, err := tg.Acquire(alice, []string{"uart0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.Acquire(claude, []string{"shell"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.SetAddress(ctx, claude, "shell", newIP); err != nil {
		t.Fatalf("holding the shell: %v", err)
	}
	if !tg.Holds(alice, "uart0") || !tg.Holds(claude, "shell") {
		t.Errorf("control changed hands: %+v", tg.Control())
	}
	if _, err := tg.Address(claude, "shell"); err != nil {
		t.Errorf("reading it: %v", err)
	}
}

// The result says how the first attempt went, and the timeline who changed
// what.
func TestSetAddressTellsWhatHappened(t *testing.T) {
	tg, ad, _ := movable(t)
	ctx := context.Background()
	if _, err := tg.Acquire(claude, []string{"shell"}); err != nil {
		t.Fatal(err)
	}
	res, err := tg.SetAddress(ctx, claude, "shell", newIP)
	if err != nil || !res.Changed || res.Connected || res.Err == nil || res.Err.Error() != "no answer" {
		t.Fatalf("an address nobody answers at: %+v, %v", res, err)
	}
	if res.Was.Where != "root@10.0.0.5" || res.Now.Where != "root@10.0.0.9" {
		t.Errorf("was %q, now %q", res.Was.Where, res.Now.Where)
	}
	if got := tg.Status().Consoles[1].Port; got != "root@10.0.0.9" {
		t.Errorf("the status shows %q", got)
	}

	ad.open = func() (stream.Port, error) {
		r, _ := io.Pipe()
		return &loopPort{r: r}, nil
	}
	res, err = tg.SetAddress(ctx, claude, "shell", AddressChange{Address: "10.0.0.7", ForgetHostKey: true})
	if err != nil || !res.Connected || res.Err != nil {
		t.Fatalf("the board's address: %+v, %v", res, err)
	}
	var said []string
	evs, _ := tg.Events().Since(0)
	for _, e := range evs {
		if e.Kind == "config" && e.Console == "shell" && e.Actor != nil && e.Actor.Same(claude) {
			said = append(said, e.Detail)
		}
	}
	if want := []string{
		"SSH address changed to root@10.0.0.9 (was root@10.0.0.5)",
		"SSH address changed to root@10.0.0.7 (was root@10.0.0.9)",
		"saved SSH host key forgotten: SHA256:old",
	}; !slices.Equal(said, want) {
		t.Errorf("the timeline says\n%s", strings.Join(said, "\n"))
	}

	// A change that is refused changes nothing.
	ad.fail = errors.New("COM9 is not there")
	if res, err := tg.SetAddress(ctx, claude, "shell", newIP); err == nil || res.Changed {
		t.Errorf("refused: %+v, %v", res, err)
	}
	if st := tg.Status().Consoles[1]; !st.Connected {
		t.Errorf("a refused change closed the console: %+v", st)
	}
}

// Losing control ends the wait, and the change stays.
func TestSetAddressWhenControlIsLost(t *testing.T) {
	defer func(d time.Duration) { addressWait = d }(addressWait)
	tg, ad, _ := movable(t)
	ad.open = func() (stream.Port, error) { select {} }
	ctx := context.Background()
	if _, err := tg.Acquire(claude, []string{"shell"}); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() { _, _ = tg.Acquire(alice, []string{"shell"}) })
	res, err := tg.SetAddress(ctx, claude, "shell", newIP)
	if !errors.Is(err, ErrRevoked) || !res.Changed || res.Now.Where != "root@10.0.0.9" {
		t.Errorf("%+v, %v", res, err)
	}

	// An address that answers nothing for long does not hold the call up.
	addressWait = 50 * time.Millisecond
	res, err = tg.SetAddress(ctx, alice, "shell", AddressChange{Address: "10.0.0.8"})
	if err != nil || res.Connected || res.Err != nil {
		t.Errorf("still trying: %+v, %v", res, err)
	}
}

// While a tool or a file transfer has the port nothing changes, and a tool
// that runs later gets the new port.
func TestSetAddressAndTheFlashingTool(t *testing.T) {
	tg, ad, f := movable(t)
	ad.addr = Address{Driver: "serial", Where: "COM5", USBSerial: "A11"}
	ctx := context.Background()
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	f.wait = 300 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		_, err := tg.SerialFlash(ctx, claude, "uart0", app, false)
		done <- err
	}()
	for deadline := time.Now().Add(2 * time.Second); tg.Status().Consoles[0].Transfer == nil; {
		if time.Now().After(deadline) {
			t.Fatal("the flash did not start")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := tg.SetAddress(ctx, claude, "uart0", AddressChange{Port: "COM9"}); !errors.Is(err, ErrFlashing) {
		t.Errorf("during a flash: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	spec, _ := tg.spec("uart0")
	tg.mu.Lock()
	spec.transfer = &TransferStatus{Name: "u-boot.bin"}
	tg.mu.Unlock()
	if _, err := tg.SetAddress(ctx, claude, "uart0", AddressChange{Port: "COM9"}); !errors.Is(err, ErrTransfer) {
		t.Errorf("during a transfer: %v", err)
	}
	tg.mu.Lock()
	spec.transfer = nil
	tg.mu.Unlock()
	if n := ad.called(); n != 0 {
		t.Fatalf("%d refused changes were made", n)
	}

	if _, err := tg.SetAddress(ctx, claude, "uart0", AddressChange{Port: "COM9"}); err != nil {
		t.Fatal(err)
	}
	if f.port != "COM9 A12" {
		t.Errorf("the tool would use %q", f.port)
	}
	evs, _ := tg.Events().Since(0)
	if got, want := evs[len(evs)-1].Detail, "serial port changed to COM9, USB adapter A12 (was COM5, USB adapter A11)"; got != want {
		t.Errorf("the timeline says %q", got)
	}
}

// A board without a connector that can do it says so.
func TestSetAddressUnsupported(t *testing.T) {
	tg, _, _ := flashTarget(t, false)
	if _, err := tg.SetAddress(context.Background(), alice, "shell", newIP); !errors.Is(err, stream.ErrUnsupported) {
		t.Errorf("got %v", err)
	}
}
