package serial

import (
	"errors"
	"fmt"
	"testing"

	bug "go.bug.st/serial"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// recordingPort records the calls the driver makes; other methods are not
// used by these tests.
type recordingPort struct {
	bug.Port
	calls []string
}

func (r *recordingPort) ResetOutputBuffer() error { r.calls = append(r.calls, "purge"); return nil }
func (r *recordingPort) Close() error             { r.calls = append(r.calls, "close"); return nil }

// On Windows, closing a port does not cancel a write still waiting for the
// device, and the port stays open in the system: it could not be opened
// again until benchhub restarts. Closing aborts pending writes first.
func TestClosingAbortsPendingWrites(t *testing.T) {
	r := &recordingPort{}
	var p stream.Port = &port{p: r}
	if _, ok := p.(stream.OutputPurger); !ok {
		t.Fatal("a serial port cannot abort its pending writes")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 2 || r.calls[0] != "purge" || r.calls[1] != "close" {
		t.Fatalf("calls %v, want purge then close", r.calls)
	}
}

type withHandle struct {
	bug.Port
	handle uintptr
}

type namedHandle uintptr

type withNamedHandle struct {
	handle namedHandle
}

// The Windows handle is read out of the library's port to set a write
// timeout and cancel pending writes; anything else is left alone.
func TestHandleOf(t *testing.T) {
	if h, ok := handleOf(&withHandle{handle: 42}); !ok || h != 42 {
		t.Errorf("handle %d %v", h, ok)
	}
	if h, ok := handleOf(&withNamedHandle{handle: 7}); !ok || h != 7 {
		t.Errorf("a handle of a named type: %d %v", h, ok)
	}
	for _, p := range []any{&withHandle{}, &recordingPort{}, withHandle{handle: 1}, nil, (*withHandle)(nil), 3} {
		if _, ok := handleOf(p); ok {
			t.Errorf("a handle found in %#v", p)
		}
	}
}

// timingOutPort's writes fail the way a Windows write that ran into its
// timeout does.
type timingOutPort struct {
	bug.Port
	err error
}

func (p *timingOutPort) Write(b []byte) (int, error) { return 0, p.err }

// The write timeout is the device not taking input, and says so.
func TestAWriteTimeoutIsInputNotTaken(t *testing.T) {
	timeout := errors.New("The semaphore timeout period has expired.")
	old := writeTimeoutErr
	writeTimeoutErr = timeout
	defer func() { writeTimeoutErr = old }()

	p := &port{p: &timingOutPort{err: fmt.Errorf("write: %w", timeout)}}
	if _, err := p.Write([]byte("x")); !errors.Is(err, stream.ErrNotTakingInput) {
		t.Errorf("a write timeout: %v", err)
	}
	other := errors.New("device unplugged")
	p = &port{p: &timingOutPort{err: other}}
	if _, err := p.Write([]byte("x")); err != other {
		t.Errorf("another error: %v", err)
	}
}
