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
}

func (p *sizedPort) Resize(cols, rows int) error {
	p.sizeMu.Lock()
	defer p.sizeMu.Unlock()
	p.last = [2]int{cols, rows}
	return nil
}

func (p *sizedPort) size() [2]int {
	p.sizeMu.Lock()
	defer p.sizeMu.Unlock()
	return p.last
}

// One terminal has one size: whoever works on the console decides, and an
// agent, which has no window, leaves it to the people who watch.
func TestWhoseWindowCounts(t *testing.T) {
	pr, _ := io.Pipe()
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
