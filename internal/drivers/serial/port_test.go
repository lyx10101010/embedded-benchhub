package serial

import (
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
