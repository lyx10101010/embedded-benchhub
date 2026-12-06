package target

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// The cast of the target tests: alice owns this hub, bob owns lab-b,
// claude and other are agents of this hub, and viewer owns lab-c.
var (
	alice  = Actor{Kind: KindHuman, Name: "alice"}
	bob    = Actor{Kind: KindHuman, Name: "bob", OriginID: hubB, Origin: "lab-b"}
	claude = Actor{Kind: KindAgent, ID: "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1", Name: "claude"}
	other  = Actor{Kind: KindAgent, ID: "0101010101010101010101010101010f", Name: "other"}
	viewer = Actor{Kind: KindHuman, Name: "viewer", OriginID: hubC, Origin: "lab-c"}
)

// benchAccess is how the test boards are shared: alice and bob manage
// them, the agents operate them and viewer only watches.
var benchAccess = Access{Agents: LevelOperate, Hubs: map[string]Level{hubB: LevelManage, hubC: LevelView}}

// loopPort echoes nothing and records writes.
type loopPort struct {
	mu  sync.Mutex
	out []byte
	r   *io.PipeReader
}

func (p *loopPort) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *loopPort) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.out = append(p.out, b...)
	return len(b), nil
}
func (p *loopPort) Close() error { return p.r.Close() }
func (p *loopPort) written() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return string(p.out)
}

func newTarget(t *testing.T) (*Target, *loopPort, *io.PipeWriter) {
	t.Helper()
	pr, pw := io.Pipe()
	port := &loopPort{r: pr}
	opened := false
	c := stream.NewConsole(stream.ConsoleOptions{Name: "uart0", Open: func() (stream.Port, error) {
		if opened {
			return nil, errors.New("already opened once")
		}
		opened = true
		return port, nil
	}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go c.Run(ctx)
	deadline := time.Now().Add(time.Second)
	for !c.Status().Connected && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	tg := New("board", "", []ConsoleSpec{{Console: c, Prompt: regexp.MustCompile(`MT7628 # $`)}}, NewEventLog(0))
	tg.SetAccess(benchAccess)
	return tg, port, pw
}

func TestControlRules(t *testing.T) {
	tg, _, _ := newTarget(t)
	if _, err := tg.Acquire(viewer, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer acquire err = %v", err)
	}
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if _, err := tg.Acquire(other, nil); !errors.As(err, &held) || !held.Holder.Same(claude) || held.Resource != "uart0" {
		t.Fatalf("second agent err = %v", err)
	}
	// A human always wins.
	c, err := tg.Acquire(alice, nil)
	if err != nil || c.Holder == nil || !c.Holder.Same(alice) {
		t.Fatalf("human acquire = %+v, %v", c, err)
	}
	if _, err := tg.Acquire(claude, nil); !errors.As(err, &held) {
		t.Fatalf("agent should not take from human, err = %v", err)
	}
	// Another human may take over from a human.
	if _, err := tg.Acquire(bob, nil); err != nil {
		t.Fatal(err)
	}
	if c := tg.Release(alice, nil); c.State != "human" {
		t.Fatalf("release by non-holder changed state: %+v", c)
	}
	if c := tg.Release(bob, nil); c.State != "free" {
		t.Fatalf("state after release = %+v", c)
	}
}

func TestAgentWriteRequiresControl(t *testing.T) {
	tg, port, _ := newTarget(t)
	ctx := context.Background()
	if err := tg.Write(ctx, claude, "", []byte("x"), WriteOptions{}); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("err = %v, want ErrNotHolder", err)
	}
	if err := tg.Write(ctx, viewer, "", []byte("x"), WriteOptions{AutoAcquire: true}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer write err = %v", err)
	}
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	if err := tg.Write(ctx, claude, "uart0", []byte("ls\r"), WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	if port.written() != "ls\r" {
		t.Fatalf("port got %q", port.written())
	}
	// Typing never takes control away from someone else...
	var held *HeldError
	if err := tg.Write(ctx, alice, "", []byte("q"), WriteOptions{AutoAcquire: true, Quiet: true}); !errors.As(err, &held) {
		t.Fatalf("typing while the agent holds control: err = %v", err)
	}
	// ...but on a free target a human just starts typing.
	tg.Release(claude, nil)
	if err := tg.Write(ctx, alice, "", []byte("q"), WriteOptions{AutoAcquire: true, Quiet: true}); err != nil {
		t.Fatal(err)
	}
	if c := tg.Control(); c.Holder == nil || !c.Holder.Same(alice) {
		t.Fatalf("control = %+v", c)
	}
	if err := tg.Write(ctx, claude, "", []byte("x"), WriteOptions{}); err == nil {
		t.Fatal("agent wrote while a human held control")
	}
}

func TestHumanTakeoverRevokesPendingAgentCall(t *testing.T) {
	tg, _, _ := newTarget(t)
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() {
		_, err := tg.ExpectSend(context.Background(), claude, "", 0, regexp.MustCompile(`never`), []byte("4"), 5*time.Second)
		errc <- err
	}()
	time.Sleep(30 * time.Millisecond)
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errc:
		if !errors.Is(err, ErrRevoked) {
			t.Fatalf("err = %v, want ErrRevoked", err)
		}
	case <-time.After(time.Second):
		t.Fatal("pending agent call was not revoked")
	}
}

func TestExpectSendAndExecThroughTarget(t *testing.T) {
	tg, port, feed := newTarget(t)
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		_, _ = feed.Write([]byte("Hit any key to stop autoboot: 2"))
	}()
	if _, err := tg.ExpectSend(context.Background(), claude, "", 0, regexp.MustCompile(`autoboot`), []byte("4"), time.Second); err != nil {
		t.Fatal(err)
	}
	if port.written() != "4" {
		t.Fatalf("port got %q", port.written())
	}

	// The fake device answers the command after it is written.
	go func() {
		for i := 0; i < 100 && port.written() != "4printenv\r"; i++ {
			time.Sleep(5 * time.Millisecond)
		}
		_, _ = feed.Write([]byte("printenv\r\nbootdelay=2\r\nMT7628 # "))
	}()
	res, err := tg.Exec(context.Background(), claude, "", "printenv", nil, time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "bootdelay=2" {
		t.Fatalf("output = %q", res.Output)
	}

	evs, _ := tg.Events().Since(0)
	kinds := map[string]bool{}
	for _, e := range evs {
		kinds[e.Kind] = true
	}
	for _, k := range []string{"control", "expect_send", "exec"} {
		if !kinds[k] {
			t.Errorf("missing %s event in %+v", k, evs)
		}
	}
}

func TestPrintable(t *testing.T) {
	if got := Printable([]byte("ls\r\x03\\"), 0); got != `ls\r\x03\\` {
		t.Fatalf("got %q", got)
	}
	if got := Printable([]byte("abcdef"), 3); got != "abc…" {
		t.Fatalf("got %q", got)
	}
}

func TestReleaseIdleFreesIdleHumans(t *testing.T) {
	tg, _, _ := newTarget(t)
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	if tg.ReleaseIdle(time.Hour, 0) {
		t.Fatal("released a human who was just active")
	}
	time.Sleep(30 * time.Millisecond)
	if tg.ReleaseIdle(0, 0) {
		t.Fatal("idle release 0 must mean never")
	}
	// Typing keeps control.
	if err := tg.Write(context.Background(), alice, "", []byte("x"), WriteOptions{Quiet: true}); err != nil {
		t.Fatal(err)
	}
	if tg.ReleaseIdle(20*time.Millisecond, 0) {
		t.Fatal("released right after typing")
	}
	time.Sleep(30 * time.Millisecond)
	if !tg.ReleaseIdle(20*time.Millisecond, 0) || tg.Control().State != "free" {
		t.Fatalf("idle human not released: %+v", tg.Control())
	}
	// The agent can now take over, and an agent limit of 0 never releases it.
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if tg.ReleaseIdle(time.Millisecond, 0) {
		t.Fatal("an agent was released as idle")
	}
	evs, _ := tg.Events().Since(0)
	found := false
	for _, e := range evs {
		if strings.Contains(e.Detail, "without activity") {
			found = true
		}
	}
	if !found {
		t.Fatal("no timeline event for the idle release")
	}
}

func TestCloseRevokesAndBlocks(t *testing.T) {
	tg, _, _ := newTarget(t)
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() {
		_, err := tg.ExpectSend(context.Background(), claude, "", 0, regexp.MustCompile(`never`), []byte("x"), 5*time.Second)
		errc <- err
	}()
	time.Sleep(30 * time.Millisecond)
	tg.Close()
	tg.Close() // idempotent
	if err := <-errc; !errors.Is(err, ErrRemoved) {
		t.Fatalf("pending call err = %v", err)
	}
	select {
	case <-tg.Done():
	default:
		t.Fatal("Done not closed")
	}
	if _, err := tg.Acquire(alice, nil); !errors.Is(err, ErrRemoved) {
		t.Fatalf("acquire after close: %v", err)
	}
}

func TestRegistryChanges(t *testing.T) {
	a := New("a", "", nil, nil)
	b := New("b", "", nil, nil)
	r := NewRegistry(a)
	if err := r.Add(b); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(New("a", "", nil, nil)); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if _, err := r.Get(""); err == nil {
		t.Fatal("empty name must be ambiguous with two targets")
	}
	c := New("c", "", nil, nil)
	if prev, err := r.Replace("a", c); err != nil || prev != a {
		t.Fatalf("replace: %v", err)
	}
	if _, err := r.Replace("b", New("c", "", nil, nil)); err == nil {
		t.Fatal("replace onto an existing name accepted")
	}
	if got := r.Names(); strings.Join(got, ",") != "b,c" {
		t.Fatalf("names %v", got)
	}
	if all := r.All(); all[0] != c || all[1] != b {
		t.Fatal("replace did not keep the position")
	}
	if _, err := r.Remove("b"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Get(""); err != nil || got != c {
		t.Fatalf("single target lookup: %v", err)
	}
	if _, err := r.Remove("b"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("remove twice: %v", err)
	}
}
