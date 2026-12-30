package stream

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// feed is a port a test writes the device's output to.
type feed struct {
	*pipePort
	device *io.PipeWriter
}

func newFeed() *feed {
	r, w := io.Pipe()
	return &feed{pipePort: &pipePort{in: r, closeCh: make(chan struct{})}, device: w}
}

func (f *feed) closed() bool {
	select {
	case <-f.closeCh:
		return true
	default:
		return false
	}
}

// opens is an Opener that always returns f.
func (f *feed) opens() (Port, error) { return f, nil }

func outcome(t *testing.T, first <-chan Opened) Opened {
	t.Helper()
	select {
	case o := <-first:
		return o
	case <-time.After(3 * time.Second):
		t.Fatal("no outcome of the first attempt")
		return Opened{}
	}
}

// TestReopenAnOpenPort moves an open console to another port: the old port is
// closed, the new one opens at once, and the output so far stays.
func TestReopenAnOpenPort(t *testing.T) {
	was, now := newFeed(), newFeed()
	var lost []string
	c := NewConsole(ConsoleOptions{Open: was.opens, RetryInterval: time.Hour, OnState: func(st ConsoleStatus) {
		if !st.Connected {
			lost = append(lost, st.LastError)
		}
	}})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	waitFor(t, func() bool { return c.Status().Connected })
	_, _ = was.device.Write([]byte("old"))
	waitFor(t, func() bool { return c.Status().End == 3 })

	first := c.Reopen(now.opens)
	if o := outcome(t, first); o.Err != nil || o.At != 3 {
		t.Fatalf("outcome %+v", o)
	}
	if !was.closed() || now.closed() {
		t.Errorf("old port closed: %v, new port closed: %v", was.closed(), now.closed())
	}
	_, _ = now.device.Write([]byte("new"))
	waitFor(t, func() bool { return c.Status().End == 6 })
	if data, _, _ := c.Ring().ReadFrom(0, 0); string(data) != "oldnew" {
		t.Errorf("the output is %q", data)
	}
	if st := c.Status(); st.State != StateOpen || st.LastError != "" {
		t.Errorf("status %+v", st)
	}
	cancel()
	<-done
	// Seen once for the port that was given up and once at the end, and
	// neither time as an error: nothing failed.
	if len(lost) < 2 || strings.Join(lost, "") != "" {
		t.Errorf("states without a port: %q", lost)
	}
}

// TestReopenWhileOpening moves a console that hangs in an attempt to reach
// the old address. The new one does not wait for it, and when the old
// attempt gets a port after all, that port is closed and not used.
func TestReopenWhileOpening(t *testing.T) {
	late, now := newFeed(), newFeed()
	hang := make(chan struct{})
	entered := make(chan struct{}, 1)
	c := NewConsole(ConsoleOptions{RetryInterval: time.Hour, Open: func() (Port, error) {
		entered <- struct{}{}
		<-hang
		return late, nil
	}})
	go c.Run(t.Context())
	<-entered
	if o := outcome(t, c.Reopen(now.opens)); o.Err != nil {
		t.Fatalf("outcome %+v", o)
	}
	close(hang)
	waitFor(t, late.closed)
	_, _ = now.device.Write([]byte("new"))
	waitFor(t, func() bool { return c.Status().End == 3 })
	if now.closed() || !c.Status().Connected {
		t.Error("the late port took the place of the new one")
	}
}

// TestReopenAfterAFailure does not wait for the next retry, forgets the old
// error, and reports why the new attempt failed.
func TestReopenAfterAFailure(t *testing.T) {
	c := NewConsole(ConsoleOptions{RetryInterval: time.Hour, ConnectTimeout: time.Millisecond, Open: func() (Port, error) { return nil, errors.New("no answer") }})
	go c.Run(t.Context())
	waitFor(t, func() bool { return c.Status().LastError == "no answer" })
	hang := make(chan struct{})
	first := c.Reopen(func() (Port, error) { <-hang; return nil, errors.New("another key") })
	if st := c.Status(); st.LastError != "" {
		t.Errorf("the old error is still shown: %+v", st)
	}
	close(hang)
	if o := outcome(t, first); o.Err == nil || o.Err.Error() != "another key" {
		t.Fatalf("outcome %+v", o)
	}
	if st := c.Status(); st.LastError != "another key" {
		t.Errorf("status %+v", st)
	}
	// Twice in a row: only the last one counts.
	hung := c.Reopen(func() (Port, error) { select {} })
	now := newFeed()
	if o := outcome(t, c.Reopen(now.opens)); o.Err != nil {
		t.Fatalf("outcome %+v", o)
	}
	if o := outcome(t, hung); !errors.Is(o.Err, ErrReopened) {
		t.Errorf("an attempt that was given up has the outcome %+v", o)
	}
}

// TestReopenAConsoleThatDoesNotRun changes the port the next Run opens.
func TestReopenAConsoleThatDoesNotRun(t *testing.T) {
	was, now := newFeed(), newFeed()
	c := NewConsole(ConsoleOptions{Open: was.opens})
	first := c.Reopen(now.opens)
	if st := c.Status(); st.State != StateClosed {
		t.Errorf("state %q", st.State)
	}
	go c.Run(t.Context())
	if o := outcome(t, first); o.Err != nil {
		t.Fatalf("outcome %+v", o)
	}
	_, _ = now.device.Write([]byte("new"))
	waitFor(t, func() bool { return c.Status().End == 3 })
}

// TestReopenALentPort leaves the port with the program that has it.
func TestReopenALentPort(t *testing.T) {
	was, now := newFeed(), newFeed()
	c := NewConsole(ConsoleOptions{Open: was.opens})
	go c.Run(t.Context())
	waitFor(t, func() bool { return c.Status().Connected })
	resume, err := c.Suspend(t.Context(), "the port is with esptool")
	if err != nil {
		t.Fatal(err)
	}
	first := c.Reopen(now.opens)
	time.Sleep(50 * time.Millisecond)
	if st := c.Status(); st.State != StatePaused || st.LastError != "the port is with esptool" {
		t.Errorf("status while lent: %+v", st)
	}
	resume()
	if o := outcome(t, first); o.Err != nil {
		t.Fatalf("outcome %+v", o)
	}
}
