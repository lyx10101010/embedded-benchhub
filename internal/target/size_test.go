package target

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// sizedPort is a port with a terminal.
type sizedPort struct {
	loopPort
	sizeMu sync.Mutex
	last   [2]int
	calls  int
}

func (p *sizedPort) Resize(cols, rows int) error {
	p.sizeMu.Lock()
	defer p.sizeMu.Unlock()
	p.last = [2]int{cols, rows}
	p.calls++
	return nil
}

func (p *sizedPort) size() [2]int {
	p.sizeMu.Lock()
	defer p.sizeMu.Unlock()
	return p.last
}

func (p *sizedPort) count() int {
	p.sizeMu.Lock()
	defer p.sizeMu.Unlock()
	return p.calls
}

// One terminal has one size: whoever works on the console decides, and an
// agent, which has no window, leaves it to the people who watch.
func TestWhoseWindowCounts(t *testing.T) {
	pr, out := io.Pipe()
	port := &sizedPort{loopPort: loopPort{r: pr}}
	c := stream.NewConsole(stream.ConsoleOptions{Name: "shell", Open: func() (stream.Port, error) { return port, nil }})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go c.Run(ctx)
	for !c.Status().Connected {
		time.Sleep(time.Millisecond)
	}
	tg := New("board", "", []ConsoleSpec{{Console: c}}, nil)
	tg.SetAccess(ctlAccess)
	resize := func(a Actor, cols, rows int) error { return tg.Resize(a, "shell", cols, rows, false) }
	want := func(cols, rows int) {
		t.Helper()
		if got := port.size(); got != [2]int{cols, rows} {
			t.Fatalf("size %v, want %dx%d", got, cols, rows)
		}
	}

	if err := resize(ctlAlice, 90, 30); err != nil {
		t.Fatal(err)
	}
	want(90, 30)
	for _, a := range []Actor{ctlDave, ctlEve} {
		if err := resize(a, 50, 20); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s only watches or less: %v", a.Name, err)
		}
	}
	for _, s := range [][2]int{{0, 0}, {-1, 30}, {90, 0}, {1 << 20, 30}, {90, 1 << 20}} {
		if err := resize(ctlAlice, s[0], s[1]); err == nil || !strings.Contains(err.Error(), "not possible") {
			t.Errorf("%v: %v", s, err)
		}
	}
	want(90, 30)

	if _, err := tg.Acquire(ctlAlice, nil); err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if err := resize(ctlBoss, 200, 60); !errors.As(err, &held) {
		t.Errorf("a size of somebody else than the holder: %v", err)
	}
	want(90, 30)

	// Somebody who joins gets the program on the screen drawn afresh, in
	// the holder's size. Who may only watch causes nothing on the board.
	_, _ = io.WriteString(out, "\x1b[?1049h")
	for !c.Terminal().Full {
		time.Sleep(time.Millisecond)
	}
	for _, j := range []struct {
		who   Actor
		calls int
	}{{ctlBoss, 2}, {ctlDave, 0}} {
		before := port.count()
		if err := tg.Resize(j.who, "shell", 200, 60, true); err == nil {
			t.Errorf("%s joins and has a say in the size", j.who.Name)
		}
		if got := port.count() - before; got != j.calls {
			t.Errorf("%s joins: %d changes of the size, want %d", j.who.Name, got, j.calls)
		}
		want(90, 30)
	}
	tg.Release(ctlAlice, nil)

	if _, err := tg.Acquire(ctlX, nil); err != nil {
		t.Fatal(err)
	}
	want(agentCols, 30)
	if err := resize(ctlBoss, 100, 50); err != nil {
		t.Fatal(err)
	}
	want(agentCols, 50)
	if err := resize(ctlBoss, 200, 60); err != nil {
		t.Fatal(err)
	}
	want(200, 60)
	tg.Release(ctlX, nil)
	if err := resize(ctlAlice, 90, 30); err != nil {
		t.Fatal(err)
	}
	want(90, 30)
}
