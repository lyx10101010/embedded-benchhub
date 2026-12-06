package target

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// The cast of the per-console control tests.
var (
	ctlX     = Actor{Kind: KindAgent, Name: "x"}
	ctlBoss  = Actor{Kind: KindHuman, Name: "boss", Admin: true}
	ctlCarol = Actor{Kind: KindHuman, Name: "carol"}
	ctlDave  = Actor{Kind: KindHuman, Name: "dave"}
	ctlEve   = Actor{Kind: KindHuman, Name: "eve"}
)

// ctlAccess: alice and x operate the board, carol manages uart only and
// everyone else watches.
var ctlAccess = Access{Default: LevelView, Grants: []Grant{
	{User: "alice", Level: LevelOperate},
	{User: "alice@lab-a", Level: LevelOperate},
	{User: "x", Level: LevelOperate},
	{User: "carol", Level: LevelManage, Consoles: []string{"uart"}},
}}

// consolesTarget is a board with the named consoles, all open, in that
// order.
func consolesTarget(t *testing.T, acc Access, names ...string) *Target {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var specs []ConsoleSpec
	for _, name := range names {
		pr, _ := io.Pipe()
		port := &loopPort{r: pr}
		c := stream.NewConsole(stream.ConsoleOptions{Name: name, Open: func() (stream.Port, error) { return port, nil }})
		go c.Run(ctx)
		specs = append(specs, ConsoleSpec{Console: c})
	}
	deadline := time.Now().Add(time.Second)
	for _, s := range specs {
		for !s.Console.Status().Connected && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
	}
	tg := New("board", "", specs, NewEventLog(0))
	tg.SetAccess(acc)
	return tg
}

// uartShell is the board most tests use: uart, then shell.
func uartShell(t *testing.T) *Target {
	return consolesTarget(t, ctlAccess, "uart", "shell")
}

// lastControl is the detail of the latest control event.
func lastControl(t *testing.T, tg *Target) string {
	t.Helper()
	evs, _ := tg.Events().Since(0)
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == "control" {
			return evs[i].Detail
		}
	}
	t.Fatal("no control event")
	return ""
}

func consoleControl(t *testing.T, c Control, name string) ConsoleControl {
	t.Helper()
	for _, cc := range c.Consoles {
		if cc.Name == name {
			return cc
		}
	}
	t.Fatalf("no console %q in %+v", name, c)
	return ConsoleControl{}
}

func mustAcquire(t *testing.T, tg *Target, a Actor, consoles ...string) Control {
	t.Helper()
	c, err := tg.Acquire(a, consoles)
	if err != nil {
		t.Fatalf("%s acquires %v: %v", a, consoles, err)
	}
	return c
}

func TestTwoUsersTwoConsoles(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, ctlX, "shell")
	c := mustAcquire(t, tg, alice, "uart")
	if c.State != "partial" || c.Holder != nil || !c.Since.IsZero() {
		t.Fatalf("summary %+v", c)
	}
	if u := consoleControl(t, c, "uart"); u.State != "human" || u.Holder == nil || !u.Holder.Same(alice) || u.Since.IsZero() {
		t.Errorf("uart %+v", u)
	}
	if s := consoleControl(t, c, "shell"); s.State != "agent" || s.Holder == nil || !s.Holder.Same(ctlX) {
		t.Errorf("shell %+v", s)
	}
	if c.Consoles[0].Name != "uart" || c.Consoles[1].Name != "shell" {
		t.Errorf("consoles not in board order: %+v", c.Consoles)
	}
}

func TestWholeBoardRefusedWhileConsoleHeld(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, ctlX, "shell")
	_, err := tg.Acquire(alice, nil)
	var held *HeldError
	if !errors.As(err, &held) || held.Resource != "shell" || !held.Holder.Same(ctlX) {
		t.Fatalf("whole board while shell is held: %v", err)
	}
	if !strings.HasPrefix(err.Error(), "shell is controlled by agent:x since ") {
		t.Errorf("error text %q", err)
	}
	if tg.Holds(alice, "uart") || tg.Holds(alice, "shell") || tg.Holds(alice, "") {
		t.Fatal("a refused acquire left alice holding something")
	}
}

func TestAtomicAcquire(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, ctlX, "shell")
	var held *HeldError
	if _, err := tg.Acquire(alice, []string{"uart", "shell"}); !errors.As(err, &held) || held.Resource != "shell" {
		t.Fatalf("acquire of uart and shell: %v", err)
	}
	if tg.Holds(alice, "uart") {
		t.Fatal("alice got uart from a refused acquire")
	}
	if c := tg.Control(); consoleControl(t, c, "uart").State != "free" {
		t.Fatalf("uart after the refused acquire: %+v", c)
	}
}

func TestManageTakesOneConsole(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, ctlX)
	uctx, udone, err := tg.Session(context.Background(), ctlX, "uart", false)
	if err != nil {
		t.Fatal(err)
	}
	defer udone()
	sctx, sdone, err := tg.Session(context.Background(), ctlX, "shell", false)
	if err != nil {
		t.Fatal(err)
	}
	defer sdone()

	mustAcquire(t, tg, ctlBoss, "uart")
	if !tg.Holds(ctlBoss, "uart") || tg.Holds(ctlX, "uart") {
		t.Fatal("uart did not go to boss")
	}
	if !tg.Holds(ctlX, "shell") {
		t.Fatal("x lost shell, which boss did not take")
	}
	if tg.Holds(ctlX, "") {
		t.Fatal("x still holds the whole board")
	}
	select {
	case <-uctx.Done():
		if !errors.Is(context.Cause(uctx), ErrRevoked) {
			t.Fatalf("uart session cause %v", context.Cause(uctx))
		}
	case <-time.After(time.Second):
		t.Fatal("x's session on uart was not cancelled")
	}
	if sctx.Err() != nil {
		t.Fatalf("x's session on shell ended: %v", context.Cause(sctx))
	}
	if got := lastControl(t, tg); got != "took control of uart from agent:x" {
		t.Errorf("event %q", got)
	}
}

func TestConsoleManageCannotTakeBoard(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, ctlX, "shell")
	mustAcquire(t, tg, ctlCarol, "uart")
	if _, err := tg.Acquire(ctlCarol, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("carol takes the whole board: %v", err)
	}
	if !tg.Holds(ctlX, "shell") {
		t.Fatal("x lost shell")
	}
}

func TestAgentNeverTakes(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, alice, "uart")
	bot := Actor{Kind: KindAgent, Name: "x", Admin: true}
	var held *HeldError
	if _, err := tg.Acquire(bot, []string{"uart"}); !errors.As(err, &held) || held.Resource != "uart" {
		t.Fatalf("an admin agent acquires uart from a person: %v", err)
	}
	if !tg.Holds(alice, "uart") {
		t.Fatal("alice lost uart to an agent")
	}
}

func TestWholeBoardNeedsEveryConsole(t *testing.T) {
	tg := consolesTarget(t, Access{Default: LevelOperate, Grants: []Grant{
		{User: "dave", Level: LevelView, Consoles: []string{"shell"}},
	}}, "uart", "shell")
	if _, err := tg.Acquire(ctlDave, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("dave takes the whole board: %v", err)
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("a refused acquire changed control: %+v", c)
	}
	mustAcquire(t, tg, ctlDave, "uart")
}

func TestReleaseOneOfWholeBoard(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, ctlX)
	if got := lastControl(t, tg); got != "acquired control of the whole board" {
		t.Errorf("acquire event %q", got)
	}
	c := tg.Release(ctlX, []string{"uart"})
	if !tg.Holds(ctlX, "shell") || tg.Holds(ctlX, "uart") || tg.Holds(ctlX, "") {
		t.Fatalf("after releasing uart: %+v", c)
	}
	if c.State != "partial" {
		t.Errorf("summary %+v", c)
	}
	if got := lastControl(t, tg); got != "released control of uart" {
		t.Errorf("event %q", got)
	}
	if c := tg.Release(ctlX, nil); c.State != "free" {
		t.Fatalf("after releasing everything: %+v", c)
	}
	if got := lastControl(t, tg); got != "released control of shell" {
		t.Errorf("event %q", got)
	}

	mustAcquire(t, tg, ctlX)
	tg.Release(ctlX, nil)
	if got := lastControl(t, tg); got != "released control of the whole board" {
		t.Errorf("event %q", got)
	}
}

func TestOperateUserCannotDisturbOtherConsole(t *testing.T) {
	tg := uartShell(t)
	tg.SetPower(&fakePower{}, 0)
	ctx := context.Background()
	mustAcquire(t, tg, ctlX, "shell")
	sctx, done, err := tg.Session(ctx, ctlX, "shell", false)
	if err != nil {
		t.Fatal(err)
	}
	defer done()

	if err := tg.Write(ctx, alice, "uart", []byte("x"), WriteOptions{AutoAcquire: true, Quiet: true}); err != nil {
		t.Fatalf("alice types on uart: %v", err)
	}
	if !tg.Holds(alice, "uart") || tg.Holds(alice, "shell") {
		t.Fatal("typing on uart did not take just uart")
	}
	var held *HeldError
	if err := tg.PowerSet(ctx, alice, false); !errors.As(err, &held) || held.Resource != "shell" {
		t.Fatalf("alice's power button: %v", err)
	}
	if sctx.Err() != nil || !tg.Holds(ctlX, "shell") {
		t.Fatalf("x was disturbed: %v", context.Cause(sctx))
	}
}

func TestOnTheFlyNeverTakes(t *testing.T) {
	tg := uartShell(t)
	tg.SetPower(&fakePower{}, 0)
	p := newSlowProbe()
	tg.SetProbe(p)
	ctx := context.Background()
	mustAcquire(t, tg, ctlX, "shell")
	for what, f := range map[string]func() error{
		"power": func() error { return tg.PowerSet(ctx, ctlBoss, false) },
		"session": func() error {
			_, done, err := tg.Session(ctx, ctlBoss, "", true)
			if err == nil {
				done()
			}
			return err
		},
		"debugger": func() error {
			_, _, release, err := tg.AttachDebugger(ctx, ctlBoss)
			if err == nil {
				release()
			}
			return err
		},
	} {
		var held *HeldError
		if err := f(); !errors.As(err, &held) || held.Resource != "shell" {
			t.Errorf("%s: %v, want shell held", what, err)
		}
		if !tg.Holds(ctlX, "shell") {
			t.Fatalf("%s took shell from x", what)
		}
		if tg.Holds(ctlBoss, "uart") {
			t.Fatalf("%s left boss holding uart", what)
		}
	}
	if len(p.ops) != 0 {
		t.Fatalf("the probe was used: %v", p.ops)
	}
}

func TestIdleReleaseIsPerActor(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, ctlX, "uart", "shell")
	_, done, err := tg.Session(context.Background(), ctlX, "shell", false)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if tg.ReleaseIdle(0, time.Millisecond) {
		t.Fatal("released while an operation runs on shell")
	}
	if !tg.Holds(ctlX, "uart") {
		t.Fatal("x lost uart while working on shell")
	}
	done()
	time.Sleep(10 * time.Millisecond)
	if !tg.ReleaseIdle(0, time.Millisecond) {
		t.Fatal("an idle agent was not released")
	}
	if tg.Holds(ctlX, "uart") || tg.Holds(ctlX, "shell") || tg.Control().State != "free" {
		t.Fatalf("after the idle release: %+v", tg.Control())
	}
	if got := lastControl(t, tg); !strings.Contains(got, "without activity") {
		t.Errorf("event %q", got)
	}
}

func TestSetAccessDropsOnlyLostConsoles(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, alice)
	tg.SetAccess(Access{Default: LevelOperate, Grants: []Grant{
		{User: "alice", Level: LevelView, Consoles: []string{"shell"}},
	}})
	if !tg.Holds(alice, "uart") {
		t.Fatal("alice lost uart, which she may still operate")
	}
	if tg.Holds(alice, "shell") || tg.Holds(alice, "") {
		t.Fatalf("alice keeps what she may no longer operate: %+v", tg.Control())
	}
	if got := lastControl(t, tg); got != "control released: access changed" {
		t.Errorf("event %q", got)
	}
}

func TestBoardWithoutConsoles(t *testing.T) {
	tg := New("bare", "", nil, nil)
	tg.SetAccess(ctlAccess)
	c := mustAcquire(t, tg, alice)
	if c.State != "human" || c.Holder == nil || c.Holder.Name != "alice" || len(c.Consoles) != 0 {
		t.Fatalf("control %+v", c)
	}
	if !tg.Holds(alice, "") {
		t.Fatal("alice does not hold the board")
	}
	var held *HeldError
	if _, err := tg.Acquire(ctlX, nil); !errors.As(err, &held) || held.Resource != ResourceBoard {
		t.Fatalf("x acquires a held board: %v", err)
	}
}

func TestConsoleNamedBoardIsUnknown(t *testing.T) {
	tg := uartShell(t)
	if _, err := tg.Acquire(alice, []string{"board"}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("acquire board: %v", err)
	}
	if _, err := tg.Acquire(alice, []string{"nope"}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("acquire nope: %v", err)
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control %+v", c)
	}
	// Nor can the board be released on its own.
	mustAcquire(t, tg, alice)
	if tg.Release(alice, []string{"board"}); !tg.Holds(alice, "") {
		t.Fatalf("releasing board changed control: %+v", tg.Control())
	}
}

func TestEventNamesConsolesInBoardOrder(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, alice, "shell", "uart")
	if got := lastControl(t, tg); got != "acquired control of the whole board" {
		t.Errorf("two of two consoles: %q", got)
	}
	if !tg.Holds(alice, "") {
		t.Error("naming every console did not give the whole board")
	}

	tg3 := consolesTarget(t, ctlAccess, "uart", "shell", "rtt")
	mustAcquire(t, tg3, alice, "shell", "uart")
	if got := lastControl(t, tg3); got != "acquired control of uart, shell" {
		t.Errorf("two of three consoles: %q", got)
	}
	mustAcquire(t, tg3, alice, "rtt")
	if got := lastControl(t, tg3); got != "acquired control of rtt" {
		t.Errorf("one console: %q", got)
	}
}

func TestConnectNeedsNothingHeldByOthers(t *testing.T) {
	tg := uartShell(t)
	conn := &fakeConnector{}
	tg.SetConnector(conn)
	ctx := context.Background()
	mustAcquire(t, tg, ctlX, "shell")
	var held *HeldError
	if err := tg.Connect(ctx, alice, false); !errors.As(err, &held) || held.Resource != "shell" {
		t.Fatalf("alice connects while x holds shell: %v", err)
	}
	if err := tg.Connect(ctx, ctlX, false); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("x connects holding only shell: %v", err)
	}
	if err := tg.Yield(alice, "COM5"); !errors.As(err, &held) {
		t.Fatalf("alice yields while x holds shell: %v", err)
	}
	if conn.Connected() {
		t.Fatal("a refused connect connected")
	}
	tg.Release(ctlX, nil)
	if err := tg.Connect(ctx, alice, false); err != nil || !conn.Connected() {
		t.Fatalf("alice connects a free board: %v", err)
	}
}

func TestControlForHidesUnviewableHolders(t *testing.T) {
	tg := consolesTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "x", Level: LevelOperate},
		{User: "eve", Level: LevelNone, Consoles: []string{"shell"}},
	}}, "uart", "shell")
	mustAcquire(t, tg, ctlX, "shell")
	if s := consoleControl(t, tg.ControlFor(ctlEve), "shell"); s.State != "agent" || s.Holder != nil {
		t.Errorf("eve sees shell as %+v", s)
	}
	if s := consoleControl(t, tg.ControlFor(alice), "shell"); s.Holder == nil || !s.Holder.Same(ctlX) {
		t.Errorf("alice sees shell as %+v", s)
	}
	if st := tg.StatusFor(ctlEve); consoleControl(t, st.Control, "shell").Holder != nil {
		t.Errorf("eve's status shows shell's holder: %+v", st.Control)
	}
	// The summary of a whole-board hold names who holds shell too.
	mustAcquire(t, tg, ctlX)
	if c := tg.ControlFor(ctlEve); c.State != "agent" || c.Holder != nil {
		t.Errorf("eve sees the whole board as %+v", c)
	}
}

func TestNotHolderSaysWhatToAcquire(t *testing.T) {
	tg := uartShell(t)
	ctx := context.Background()
	_, _, err := tg.Session(ctx, ctlX, "shell", false)
	if !errors.Is(err, ErrNotHolder) || err.Error() != `you do not hold control of console "shell": call acquire_control with consoles ["shell"] (or for the whole board)` {
		t.Errorf("console: %v", err)
	}
	mustAcquire(t, tg, ctlX, "shell")
	_, _, err = tg.Session(ctx, ctlX, "", false)
	if !errors.Is(err, ErrNotHolder) || err.Error() != "this needs the whole board: call acquire_control without consoles" {
		t.Errorf("whole board: %v", err)
	}
	if ErrNotHolder.Error() != "you do not hold control" {
		t.Errorf("ErrNotHolder %q", ErrNotHolder)
	}
}

// A user who manages only uart takes it from a whole-board holder, who
// keeps shell and loses the board.
func TestConsoleManagerTakesConsoleFromWholeBoard(t *testing.T) {
	tg := uartShell(t)
	mustAcquire(t, tg, ctlX)
	mustAcquire(t, tg, ctlCarol, "uart")
	if !tg.Holds(ctlCarol, "uart") || tg.Holds(ctlX, "uart") {
		t.Fatalf("uart did not go to carol: %+v", tg.Control())
	}
	if !tg.Holds(ctlX, "shell") {
		t.Fatal("x lost shell, which carol does not manage")
	}
	if tg.Holds(ctlX, "") {
		t.Fatal("x still holds the whole board")
	}
	tg.mu.Lock()
	b := tg.holders[ResourceBoard]
	tg.mu.Unlock()
	if b != nil {
		t.Fatalf("someone holds the board resource: %s", b.actor)
	}
	if got := lastControl(t, tg); got != "took control of uart from agent:x" {
		t.Errorf("event %q", got)
	}
}

// Managing every console is not managing the board: the board resource
// itself is refused while someone else holds it.
func TestManagingEveryConsoleDoesNotTakeTheBoard(t *testing.T) {
	tg := consolesTarget(t, Access{Default: LevelOperate, Grants: []Grant{
		{User: "dave", Level: LevelManage, Consoles: []string{"uart", "shell"}},
	}}, "uart", "shell")
	if tg.Level(ctlDave, "") != LevelOperate || tg.Level(ctlDave, "uart") != LevelManage || tg.Level(ctlDave, "shell") != LevelManage {
		t.Fatalf("dave's levels: board %s, uart %s, shell %s", tg.Level(ctlDave, ""), tg.Level(ctlDave, "uart"), tg.Level(ctlDave, "shell"))
	}
	mustAcquire(t, tg, ctlX)
	_, err := tg.Acquire(ctlDave, nil)
	var held *HeldError
	if !errors.As(err, &held) || held.Resource != ResourceBoard || !held.Holder.Same(ctlX) {
		t.Fatalf("dave takes the whole board from x: %v", err)
	}
	if !tg.Holds(ctlX, "") {
		t.Fatalf("a refused acquire changed control: %+v", tg.Control())
	}
}

// Connecting, disconnecting and yielding act on the whole board: a user
// who may not operate a console may not do them, and is not told who
// holds that console.
func TestConnectNeedsOperateOnEveryConsole(t *testing.T) {
	tg := consolesTarget(t, Access{Default: LevelOperate, Grants: []Grant{
		{User: "dave", Level: LevelView, Consoles: []string{"shell"}},
		{User: "eve", Level: LevelNone, Consoles: []string{"shell"}},
	}}, "uart", "shell")
	conn := &fakeConnector{}
	tg.SetConnector(conn)
	ctx := context.Background()
	for _, a := range []Actor{ctlDave, ctlEve} {
		if err := tg.Connect(ctx, a, false); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s connects: %v", a, err)
		}
	}
	if conn.Connected() {
		t.Fatal("a refused connect connected")
	}
	conn.Connect(alice, false)
	for _, a := range []Actor{ctlDave, ctlEve} {
		if err := tg.Disconnect(ctx, a); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s disconnects: %v", a, err)
		}
		if err := tg.Yield(a, "COM5"); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s yields: %v", a, err)
		}
	}
	if !conn.Connected() {
		t.Fatal("a refused disconnect or yield disconnected the board")
	}
	// With shell held, the refusal still does not name its holder.
	mustAcquire(t, tg, ctlX, "shell")
	for _, a := range []Actor{ctlDave, ctlEve} {
		var held *HeldError
		if err := tg.Disconnect(ctx, a); errors.As(err, &held) || strings.Contains(fmt.Sprint(err), "agent:x") {
			t.Errorf("%s disconnects while x holds shell: %v", a, err)
		}
		if err := tg.Yield(a, "COM5"); errors.As(err, &held) || strings.Contains(fmt.Sprint(err), "agent:x") {
			t.Errorf("%s yields while x holds shell: %v", a, err)
		}
	}
}

// controlSeen is the details of the control events a sees.
func controlSeen(tg *Target, a Actor) []string {
	evs, _ := tg.Events().Since(0)
	var out []string
	for _, e := range evs {
		if e.Kind == "control" && tg.MaySee(a, e) {
			out = append(out, e.Detail)
		}
	}
	return out
}

// Control events name who holds what, so a user who may not watch a
// console does not see its control change hands.
func TestControlEventsNeedViewOfTheirConsoles(t *testing.T) {
	tg := consolesTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "x", Level: LevelOperate},
		{User: "eve", Level: LevelNone, Consoles: []string{"shell"}},
	}}, "uart", "shell")
	mustAcquire(t, tg, ctlX, "shell")
	mustAcquire(t, tg, ctlBoss, "shell") // took control of shell from agent:x
	tg.Release(ctlBoss, nil)
	mustAcquire(t, tg, ctlX, "uart")
	tg.Release(ctlX, []string{"uart"})
	mustAcquire(t, tg, ctlX)
	tg.Release(ctlX, nil)
	// Released for inactivity and when access changes.
	mustAcquire(t, tg, ctlX, "shell")
	tg.mu.Lock()
	tg.holders["shell"].lastActive = time.Now().Add(-time.Hour)
	tg.mu.Unlock()
	if !tg.ReleaseIdle(0, time.Minute) {
		t.Fatal("x was not released as idle")
	}
	mustAcquire(t, tg, ctlX, "shell")
	tg.SetAccess(Access{Default: LevelView, Grants: []Grant{
		{User: "x", Level: LevelOperate, Consoles: []string{"uart"}},
		{User: "eve", Level: LevelNone, Consoles: []string{"shell"}},
	}})

	all := controlSeen(tg, alice)
	if len(all) != 11 {
		t.Fatalf("alice sees %d control events: %q", len(all), all)
	}
	want := []string{"acquired control of uart", "released control of uart"}
	if got := controlSeen(tg, ctlEve); !slices.Equal(got, want) {
		t.Errorf("eve sees %q, want %q", got, want)
	}
}

// On a board without consoles, control events need view of the board.
func TestControlEventsOfABoardWithoutConsoles(t *testing.T) {
	tg := consolesTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "x", Level: LevelOperate},
		{User: "eve", Level: LevelNone},
	}})
	mustAcquire(t, tg, ctlX)
	if got := controlSeen(tg, alice); len(got) != 1 {
		t.Errorf("alice sees %q", got)
	}
	if got := controlSeen(tg, ctlEve); len(got) != 0 {
		t.Errorf("eve sees %q", got)
	}
}

// A debugger turned away leaves a trace in the timeline, since the
// debugger itself only sees its connection closed. It names who holds
// what, so only those who may watch that console see it.
func TestRefusedDebuggerIsInTheTimeline(t *testing.T) {
	tg := consolesTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "x", Level: LevelOperate},
		{User: "alice", Level: LevelOperate},
		{User: "eve", Level: LevelNone, Consoles: []string{"shell"}},
	}}, "uart", "shell")
	tg.SetProbe(newSlowProbe())
	mustAcquire(t, tg, ctlX, "shell")
	refused := func(a Actor) Event {
		t.Helper()
		client, other := net.Pipe()
		defer other.Close()
		if err := tg.ServeDebugger(context.Background(), a, client); err == nil {
			t.Fatalf("%s attached a debugger", a)
		}
		evs, _ := tg.Events().Since(0)
		e := evs[len(evs)-1]
		if e.Kind != "probe" || !strings.HasPrefix(e.Detail, "debugger refused: ") || e.Actor == nil || !e.Actor.Same(a) {
			t.Fatalf("latest event %+v", e)
		}
		return e
	}
	e := refused(alice)
	if !strings.HasPrefix(e.Detail, "debugger refused: shell is controlled by agent:x since ") {
		t.Errorf("detail %q", e.Detail)
	}
	if !tg.MaySee(alice, e) || !tg.MaySee(ctlX, e) {
		t.Error("people who watch shell do not see the refusal")
	}
	if tg.MaySee(ctlEve, e) {
		t.Error("eve, who may not watch shell, sees who holds it")
	}
	if !tg.Holds(ctlX, "shell") || tg.Holds(alice, "uart") {
		t.Fatalf("a refused debugger changed control: %+v", tg.Control())
	}
	// Other refusals name nobody's console.
	if e := refused(ctlX); !strings.Contains(e.Detail, "only people attach") || !tg.MaySee(ctlEve, e) {
		t.Errorf("agent's refusal %+v", e)
	}
}

// pipeProbe is a probe whose GDB server is the far end of a pipe.
type pipeProbe struct{ *slowProbe }

func (p pipeProbe) Attach(context.Context) (io.ReadWriteCloser, func(), error) {
	server, far := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, far) }()
	return server, func() { _ = far.Close() }, nil
}

// The GDB port on the bench PC cannot tell who connects. It attaches as
// the board's holder only for a person of this hub who holds the whole
// board; otherwise as local, which is refused while anyone holds any of
// the board. Nobody's hold grows and nobody is named for the debugger.
func TestLocalDebuggerAttachesAsHolderOnlyForAWholeBoardPerson(t *testing.T) {
	local := Actor{Kind: KindHuman, Name: "local", Admin: true}
	remote := Actor{Kind: KindHuman, Name: "alice", Origin: "lab-a"}
	serve := func(tg *Target) (chan error, net.Conn) {
		client, other := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- tg.ServeLocalDebugger(context.Background(), local, client) }()
		return done, other
	}
	for _, c := range []struct {
		name     string
		holder   Actor
		consoles []string
	}{
		{"a person holding one console", alice, []string{"shell"}},
		{"an agent holding the whole board", ctlX, nil},
		{"a user of another hub holding the whole board", remote, nil},
	} {
		tg := uartShell(t)
		tg.SetProbe(pipeProbe{newSlowProbe()})
		mustAcquire(t, tg, c.holder, c.consoles...)
		before := tg.Control()
		done, other := serve(tg)
		// Closing the client ends an attached debugger at once, with no
		// error, so a debugger let in fails the test instead of hanging it.
		_ = other.Close()
		var held *HeldError
		if err := <-done; !errors.As(err, &held) {
			t.Fatalf("%s: %v, want refused as held", c.name, err)
		}
		evs, _ := tg.Events().Since(0)
		e := evs[len(evs)-1]
		if e.Actor == nil || !e.Actor.Same(local) || !strings.HasPrefix(e.Detail, "debugger refused: ") {
			t.Fatalf("%s: event %+v", c.name, e)
		}
		whole := c.consoles == nil
		if got := tg.Control(); got.State != before.State || tg.Holds(local, "uart") || tg.Holds(c.holder, "") != whole || !tg.Holds(c.holder, "shell") {
			t.Fatalf("%s: control changed: %+v", c.name, got)
		}
	}

	// A person of this hub with the whole board debugs as themselves.
	tg := uartShell(t)
	tg.SetProbe(pipeProbe{newSlowProbe()})
	mustAcquire(t, tg, alice)
	done, other := serve(tg)
	deadline := time.Now().Add(2 * time.Second)
	for tg.Status().Probe == nil || tg.Status().Probe.Debugger != alice.String() {
		if time.Now().After(deadline) {
			t.Fatalf("the debugger is not alice's: %+v", tg.Status().Probe)
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = other.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	evs, _ := tg.Events().Since(0)
	var seen []string
	for _, e := range evs {
		if e.Kind == "probe" && e.Actor != nil && e.Actor.Same(alice) {
			seen = append(seen, e.Detail)
		}
	}
	if !slices.Equal(seen, []string{"attached a debugger on this machine's GDB port", "detached the debugger on this machine's GDB port"}) {
		t.Fatalf("timeline: %q", seen)
	}
	// No holder at all: local takes the free board on the fly.
	tg.Release(alice, nil)
	done, other = serve(tg)
	deadline = time.Now().Add(2 * time.Second)
	for !tg.Holds(local, "") {
		if time.Now().After(deadline) {
			t.Fatalf("local did not take the free board: %+v", tg.Control())
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = other.Close()
	<-done
}
