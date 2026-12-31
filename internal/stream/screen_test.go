package stream

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestScreenModes(t *testing.T) {
	const tmux = "\x1b[?1049h\x1b[?1000;1006h\x1b[?25l"
	for _, c := range []struct {
		name        string
		chunks      []string
		full        bool
		before, end string // before is what output from the very end needs
	}{
		{"plain output", []string{"boot\r\n\x1b[32mok\x1b[0m\r\n# "}, false, "", ""},
		{"tmux runs", []string{"# tmux\r\n" + tmux + "panes"}, true,
			"\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h",
			"\x1b[0m\x1b[r\x1b[?25h\x1b[?1000l\x1b[?1006l\x1b[?1049l"},
		{"tmux was left", []string{tmux, "panes", "\x1b[?25h\x1b[?1000;1006l\x1b[?1049l# "}, false, "", ""},
		{"a sequence in pieces", []string{"\x1b", "[?10", "49", "h"}, true, "\x1b[?1049h", "\x1b[0m\x1b[r\x1b[?1049l"},
		{"not a mode", []string{"\x1b[?6n\x1b[", "2J\x1b[?12h"}, false, "", ""},
		{"a prompt that takes pastes", []string{"\x1b[?2004h# "}, false, "\x1b[?2004h", "\x1b[0m\x1b[r\x1b[?2004l"},
		{"a reset", []string{tmux + "\x1bc# "}, false, "", ""},
	} {
		var s screen
		off := int64(0)
		for _, chunk := range c.chunks {
			s.feed([]byte(chunk), off)
			off += int64(len(chunk))
		}
		if s.full() != c.full {
			t.Errorf("%s: full %v", c.name, s.full())
		}
		if got := string(s.before(off)); got != c.before {
			t.Errorf("%s: before %q, want %q", c.name, got, c.before)
		}
		if got := s.before(0); len(got) != 0 {
			t.Errorf("%s: the whole output needs nothing before it, got %q", c.name, got)
		}
		if got := string(s.end()); got != c.end {
			t.Errorf("%s: end %q, want %q", c.name, got, c.end)
		}
		if s.full() || len(s.end()) != 0 {
			t.Errorf("%s: something is left after the end", c.name)
		}
	}
}

// termPort is a port with a terminal, which notes the sizes it gets.
type termPort struct {
	*io.PipeReader
	mu    sync.Mutex
	sizes [][2]int
}

func (p *termPort) Write(b []byte) (int, error) { return len(b), nil }

func (p *termPort) Resize(cols, rows int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sizes = append(p.sizes, [2]int{cols, rows})
	return nil
}

func (p *termPort) got() [][2]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.sizes
	p.sizes = nil
	return out
}

func TestResize(t *testing.T) {
	type size = [2]int
	var mu sync.Mutex
	var port *termPort
	var device *io.PipeWriter
	c := NewConsole(ConsoleOptions{Name: "shell", RetryInterval: 5 * time.Millisecond, Open: func() (Port, error) {
		mu.Lock()
		defer mu.Unlock()
		r, w := io.Pipe()
		port, device = &termPort{PipeReader: r}, w
		return port, nil
	}})
	now := func() (*termPort, *io.PipeWriter) {
		mu.Lock()
		defer mu.Unlock()
		return port, device
	}
	expect := func(what string, want ...size) {
		t.Helper()
		p, _ := now()
		got := p.got()
		if len(got) != len(want) {
			t.Fatalf("%s: sizes %v, want %v", what, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: sizes %v, want %v", what, got, want)
			}
		}
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(3 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("never happened: %s", what)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go c.Run(ctx)
	wait("the port is open", func() bool { return c.Status().Connected })

	if err := c.Widen(160); err != nil {
		t.Fatal(err)
	}
	expect("nobody said how large it is")
	for _, s := range []size{{100, 30}, {100, 30}, {90, 30}} {
		if err := c.Resize(s[0], s[1], true); err != nil {
			t.Fatal(err)
		}
	}
	expect("a size counts once", size{100, 30}, size{90, 30})
	_ = c.Widen(160)
	_ = c.Widen(120)
	expect("widened", size{160, 30})

	// With a program on the whole screen, somebody who joins gets it drawn.
	_, dev := now()
	_, _ = io.WriteString(dev, "\x1b[?1049h")
	wait("the program has the screen", func() bool { return c.screen.full() })
	_ = c.Resize(160, 30, false)
	expect("the same size")
	_ = c.Resize(160, 30, true)
	expect("drawn afresh", size{160, 29}, size{160, 30})

	// The session ends: the screen is left, and the next one gets the size.
	first, _ := now()
	_ = dev.CloseWithError(io.ErrUnexpectedEOF)
	wait("the next session", func() bool { p, _ := now(); return p != first && c.Status().Connected })
	wait("its size", func() bool {
		p, _ := now()
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.sizes) == 1 && p.sizes[0] == size{160, 30}
	})
	if out, _, _ := c.Ring().ReadFrom(0, 1<<10); !strings.HasSuffix(string(out), "\x1b[?1049l") || c.screen.full() {
		t.Errorf("the screen of the old session stays: %q", out)
	}
}

// A line without a terminal of its own has no size, and its board goes on
// when the port is lost: what a program set there still counts.
func TestResizeWithoutATerminal(t *testing.T) {
	r, w := io.Pipe()
	c := NewConsole(ConsoleOptions{Name: "uart0", RetryInterval: time.Hour, Open: func() (Port, error) {
		return struct {
			io.ReadCloser
			io.Writer
		}{r, io.Discard}, nil
	}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go c.Run(ctx)
	for !c.Status().Connected {
		time.Sleep(time.Millisecond)
	}
	if err := c.Resize(100, 30, false); err != ErrUnsupported {
		t.Errorf("resize: %v", err)
	}
	_, _ = io.WriteString(w, "\x1b[?1049h")
	_ = w.Close()
	for c.Status().Connected {
		time.Sleep(time.Millisecond)
	}
	if out, _, _ := c.Ring().ReadFrom(0, 1<<10); string(out) != "\x1b[?1049h" {
		t.Errorf("output %q", out)
	}
}

// Whoever shows the console must know how large its terminal is before it
// shows what a program drew for that size.
func TestTerminal(t *testing.T) {
	r, dev := io.Pipe()
	port := &termPort{PipeReader: r}
	c := NewConsole(ConsoleOptions{Name: "shell", Open: func() (Port, error) { return port, nil }})
	if got := c.Terminal(); got != (Terminal{}) {
		t.Errorf("before the port is open: %+v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	for !c.Status().Connected {
		time.Sleep(time.Millisecond)
	}
	if got := c.Terminal(); got != (Terminal{Cols: DefaultCols, Rows: DefaultRows}) {
		t.Errorf("nobody said how large it is: %+v", got)
	}
	port.got()
	c.Redraw()
	if got := port.got(); len(got) != 0 {
		t.Errorf("nothing has the whole screen, but the size changed: %v", got)
	}

	// By the time the output is there, so is what it did to the terminal.
	for i := range 200 {
		changed := c.Ring().Changed()
		seq, full := "\x1b[?1049h", true
		if i%2 == 1 {
			seq, full = "\x1b[?1049l", false
		}
		go func() { _, _ = io.WriteString(dev, seq) }()
		<-changed
		if got := c.Terminal().Full; got != full {
			t.Fatalf("output %d: full %v", i, got)
		}
	}
	_, _ = io.WriteString(dev, "\x1b[?1049h")
	for !c.Terminal().Full {
		time.Sleep(time.Millisecond)
	}
	if err := c.Resize(100, 30, false); err != nil {
		t.Fatal(err)
	}
	port.got()
	c.Redraw()
	if got := port.got(); len(got) != 2 || got[0] != [2]int{100, 29} || got[1] != [2]int{100, 30} {
		t.Errorf("drawn afresh with the sizes %v", got)
	}
	if got := c.Terminal(); got != (Terminal{Cols: 100, Rows: 30, Full: true}) {
		t.Errorf("a program on the whole screen: %+v", got)
	}
	cancel()
	<-done
	if got := c.Terminal(); got != (Terminal{}) {
		t.Errorf("the port is closed: %+v", got)
	}
}

// A serial line has no terminal, whatever is told about it.
func TestNoTerminal(t *testing.T) {
	r, dev := io.Pipe()
	c := NewConsole(ConsoleOptions{Name: "uart", Open: func() (Port, error) {
		return struct {
			io.Reader
			io.WriteCloser
		}{r, dev}, nil
	}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go c.Run(ctx)
	for !c.Status().Connected {
		time.Sleep(time.Millisecond)
	}
	_ = c.Resize(100, 30, true)
	c.Redraw()
	go func() { _, _ = io.WriteString(dev, "\x1b[?1049h") }()
	for !c.screen.full() {
		time.Sleep(time.Millisecond)
	}
	if got := c.Terminal(); got != (Terminal{}) {
		t.Errorf("a serial line: %+v", got)
	}
}
