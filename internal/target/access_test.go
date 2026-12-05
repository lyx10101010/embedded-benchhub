package target

import (
	"context"
	"errors"
	"io"
	"maps"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

var (
	agentX  = Actor{Kind: KindAgent, Name: "agent-x"}
	manager = Actor{Kind: KindHuman, Name: "manager"}
)

// twoConsoleTarget is a board with the consoles shell and uart, both open.
func twoConsoleTarget(t *testing.T, acc Access) *Target {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var specs []ConsoleSpec
	for _, name := range []string{"shell", "uart"} {
		pr, _ := io.Pipe()
		port := &loopPort{r: pr}
		c := stream.NewConsole(stream.ConsoleOptions{Name: name, Open: func() (stream.Port, error) { return port, nil }})
		go c.Run(ctx)
		specs = append(specs, ConsoleSpec{Console: c})
	}
	deadline := time.Now().Add(time.Second)
	for !(specs[0].Console.Status().Connected && specs[1].Console.Status().Connected) && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	tg := New("board", "", specs, NewEventLog(0))
	tg.SetAccess(acc)
	return tg
}

func TestParseLevel(t *testing.T) {
	for _, l := range []Level{LevelNone, LevelView, LevelOperate, LevelManage} {
		b, err := l.MarshalText()
		if err != nil {
			t.Fatal(err)
		}
		var back Level
		if err := back.UnmarshalText(b); err != nil || back != l {
			t.Fatalf("%s: round trip gave %v, %v", b, back, err)
		}
	}
	for _, s := range []string{"", "admin", "View"} {
		if _, err := ParseLevel(s); err == nil {
			t.Errorf("ParseLevel(%q) accepted", s)
		}
	}
}

func TestLevelGrantOverridesDefault(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "agent-x", Level: LevelOperate, Consoles: []string{"shell"}},
		{User: "bob", Level: LevelNone},
	}})
	if got := tg.Level(agentX, "shell"); got != LevelOperate {
		t.Errorf("shell: %v", got)
	}
	if got := tg.Level(agentX, "uart"); got != LevelView {
		t.Errorf("uart: %v", got)
	}
	if got := tg.Level(agentX, ""); got != LevelView {
		t.Errorf("board: %v", got)
	}
	if !tg.Visible(agentX) {
		t.Error("agent-x cannot see the board")
	}
	if tg.Visible(bob) {
		t.Error("a none grant did not hide the board")
	}
	if !tg.Visible(alice) {
		t.Error("the default view does not show the board")
	}
	// The status shows the best level a has anywhere on the board.
	if got := tg.StatusFor(agentX).YourLevel; got != "operate" {
		t.Errorf("agent-x your_level %q", got)
	}
	if got := tg.StatusFor(alice).YourLevel; got != "view" {
		t.Errorf("alice your_level %q", got)
	}
}

func TestAgentCappedAtOperate(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{{User: "agent-x", Level: LevelManage}}})
	if got := tg.Level(agentX, ""); got != LevelOperate {
		t.Fatalf("agent level %v, want operate", got)
	}
}

func TestAdminIsManage(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelNone})
	if got := tg.Level(Actor{Kind: KindHuman, Name: "root", Admin: true}, ""); got != LevelManage {
		t.Fatalf("admin level %v", got)
	}
	if got := tg.Level(alice, ""); got != LevelNone {
		t.Fatalf("plain user level %v", got)
	}
}

func TestOperateCannotTakeOver(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "alice", Level: LevelOperate},
		{User: "bob", Level: LevelOperate},
	}})
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if _, err := tg.Acquire(bob, nil); !errors.As(err, &held) || !held.Holder.Same(alice) || held.Resource != "shell" {
		t.Fatalf("bob acquire err = %v", err)
	}
	if c := tg.Control(); c.Holder == nil || !c.Holder.Same(alice) {
		t.Fatalf("control = %+v", c)
	}
}

func TestManageTakesOver(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "agent-x", Level: LevelOperate},
		{User: "manager", Level: LevelManage},
	}})
	if _, err := tg.Acquire(agentX, nil); err != nil {
		t.Fatal(err)
	}
	sctx, done, err := tg.Session(context.Background(), agentX, "shell", false)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	c, err := tg.Acquire(manager, nil)
	if err != nil || c.Holder == nil || !c.Holder.Same(manager) {
		t.Fatalf("manager acquire = %+v, %v", c, err)
	}
	select {
	case <-sctx.Done():
		if !errors.Is(context.Cause(sctx), ErrRevoked) {
			t.Fatalf("cause = %v", context.Cause(sctx))
		}
	case <-time.After(time.Second):
		t.Fatal("the agent's session was not cancelled")
	}
}

func TestViewCannotAcquireOrWrite(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView})
	ctx := context.Background()
	if _, err := tg.Acquire(alice, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("acquire: %v", err)
	}
	if err := tg.Write(ctx, alice, "shell", []byte("x"), WriteOptions{AutoAcquire: true}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("write: %v", err)
	}
	if err := tg.Connect(ctx, alice, false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("connect: %v", err)
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control = %+v", c)
	}
}

func TestConsoleGrantLimitsWrites(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "agent-x", Level: LevelOperate, Consoles: []string{"shell"}},
	}})
	tg.SetPower(&fakePower{}, 0)
	tg.SetProbe(newSlowProbe())
	ctx := context.Background()
	// A grant limited to some consoles does not give the whole board.
	if _, err := tg.Acquire(agentX, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("whole board: %v", err)
	}
	if _, err := tg.Acquire(agentX, []string{"shell"}); err != nil {
		t.Fatal(err)
	}
	if err := tg.Write(ctx, agentX, "shell", []byte("ls\r"), WriteOptions{}); err != nil {
		t.Fatalf("write shell: %v", err)
	}
	if err := tg.Write(ctx, agentX, "uart", []byte("ls\r"), WriteOptions{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("write uart: %v", err)
	}
	if err := tg.PowerSet(ctx, agentX, false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("power: %v", err)
	}
	if err := tg.ProbeReset(ctx, agentX, false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("probe reset: %v", err)
	}
	if err := tg.Connect(ctx, agentX, false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("connect: %v", err)
	}
}

// Seeing a board is not seeing all of it: a user granted one console of a
// hidden-by-default board reads that console only, and nothing of the
// board as a whole.
func TestReadsNeedViewOfWhatIsRead(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelNone, Grants: []Grant{
		{User: "agent-x", Level: LevelOperate, Consoles: []string{"shell"}},
	}})
	tg.SetPower(&fakePower{}, 0)
	tg.SetProbe(newSlowProbe())
	ctx := context.Background()
	if !tg.Visible(agentX) {
		t.Fatal("agent-x does not see the board")
	}
	if _, err := tg.Read(ctx, agentX, "shell", nil, 0, 0, false); err != nil {
		t.Fatalf("read shell: %v", err)
	}
	if err := tg.MayRead(agentX, "shell"); err != nil {
		t.Fatalf("may read shell: %v", err)
	}
	for what, err := range map[string]error{
		"read uart": func() error { _, err := tg.Read(ctx, agentX, "uart", nil, 0, 0, false); return err }(),
		"expect uart": func() error {
			_, err := tg.Expect(ctx, agentX, "uart", 0, regexp.MustCompile("x"), time.Millisecond)
			return err
		}(),
		"may read uart":  tg.MayRead(agentX, "uart"),
		"may read board": tg.MayRead(agentX, ""),
		"memory":         func() error { _, err := tg.ProbeReadMemory(ctx, agentX, 0x20000000, 4); return err }(),
		"registers":      func() error { _, err := tg.ProbeRegisters(ctx, agentX); return err }(),
		"probe log":      func() error { _, err := tg.ProbeLog(agentX); return err }(),
	} {
		if !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v, want forbidden", what, err)
		}
	}
	// The status still lists the consoles, but not the probe and power
	// switch, which belong to the board as a whole.
	if st := tg.StatusFor(agentX); len(st.Consoles) != 2 || st.Probe != nil || st.Power != nil {
		t.Errorf("status for agent-x: %+v", st)
	}
	if st := tg.StatusFor(manager); st.Probe != nil {
		t.Errorf("status for someone who sees nothing: %+v", st)
	}
	root := Actor{Kind: KindHuman, Name: "root", Admin: true}
	if st := tg.StatusFor(root); st.Probe == nil || st.Power == nil {
		t.Errorf("status for an administrator: %+v", st)
	}
}

func TestAttachDebuggerNeedsAPersonWhoOperates(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "agent-x", Level: LevelManage},
		{User: "carol", Level: LevelOperate, Consoles: []string{"shell"}},
	}})
	p := newSlowProbe()
	tg.SetProbe(p)
	ctx := context.Background()
	carol := Actor{Kind: KindHuman, Name: "carol"}
	for _, a := range []Actor{agentX, alice, carol} {
		if _, _, _, err := tg.AttachDebugger(ctx, a); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v", a, err)
		}
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("a refused debugger took control: %+v", c)
	}
	if len(p.ops) != 0 {
		t.Fatalf("the probe was used: %v", p.ops)
	}
}

func TestYieldNeedsOperate(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "agent-x", Level: LevelOperate, Consoles: []string{"shell"}},
		{User: "manager", Level: LevelManage},
	}})
	c := &fakeConnector{connected: true}
	tg.SetConnector(c)
	for _, a := range []Actor{alice, agentX} {
		if err := tg.Yield(a, "COM5"); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v", a, err)
		}
	}
	if !c.Connected() {
		t.Fatal("a refused yield disconnected the board")
	}
	if err := tg.Yield(manager, "COM5"); err != nil || c.Connected() {
		t.Fatalf("manager yield: %v, connected %v", err, c.Connected())
	}
}

// fakeConnector is a connector that only remembers its state.
type fakeConnector struct {
	mu        sync.Mutex
	connected bool
}

func (c *fakeConnector) Connect(Actor, bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connected = true
	return nil
}

func (c *fakeConnector) Disconnect() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connected = false
}

func (c *fakeConnector) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// An operation that takes longer than the idle limit, such as a long
// exec or a flash, is activity: its holder is not released during it,
// and the idle time counts from its end.
func TestReleaseIdleSparesAnOperationInFlight(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{{User: "agent-x", Level: LevelOperate}}})
	if _, err := tg.Acquire(agentX, nil); err != nil {
		t.Fatal(err)
	}
	const limit = 20 * time.Millisecond
	ctx, done, err := tg.Session(context.Background(), agentX, "shell", false)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * limit)
	if tg.ReleaseIdle(0, limit) || ctx.Err() != nil {
		t.Fatalf("released during an operation: %+v, %v", tg.Control(), context.Cause(ctx))
	}
	done()
	if tg.ReleaseIdle(0, limit) {
		t.Fatal("released at once after an operation ended")
	}
	time.Sleep(2 * limit)
	if !tg.ReleaseIdle(0, limit) {
		t.Fatalf("not released when idle after the operation: %+v", tg.Control())
	}
}

func TestReleaseIdleAgents(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{{User: "agent-x", Level: LevelOperate}}})
	if _, err := tg.Acquire(agentX, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if tg.ReleaseIdle(0, 0) {
		t.Fatal("limits of 0 released someone")
	}
	if !tg.ReleaseIdle(0, time.Millisecond) || tg.Control().State != "free" {
		t.Fatalf("idle agent not released: %+v", tg.Control())
	}
}

func TestRegistryGetForHidesBoards(t *testing.T) {
	a := New("a", "", nil, nil)
	a.SetAccess(Access{Default: LevelNone})
	b := New("b", "", nil, nil)
	b.SetAccess(Access{Default: LevelView})
	r := NewRegistry(a, b)
	u := Actor{Kind: KindHuman, Name: "u"}

	_, hidden := r.GetFor(u, "a")
	_, missing := r.GetFor(u, "nope")
	if !errors.Is(hidden, ErrUnknown) || !errors.Is(missing, ErrUnknown) {
		t.Fatalf("errors %v / %v", hidden, missing)
	}
	if strings.Replace(hidden.Error(), `"a"`, `"nope"`, 1) != missing.Error() {
		t.Fatalf("a hidden board reads differently from a missing one:\n%v\n%v", hidden, missing)
	}
	if got, err := r.GetFor(u, ""); err != nil || got != b {
		t.Fatalf("only visible board: %v, %v", got, err)
	}
	if got, err := r.GetFor(u, "b"); err != nil || got != b {
		t.Fatalf("visible board: %v, %v", got, err)
	}
	if vis := r.Visible(u); len(vis) != 1 || vis[0] != b {
		t.Fatalf("visible %v", vis)
	}
}

// An agent never manages, even with the admin flag that only a bug could
// give it: it cannot take control from a person.
func TestAgentAdminIsCappedAtOperate(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{
		{User: "manager", Level: LevelManage},
		{User: "agent-x", Level: LevelOperate},
	}})
	bot := Actor{Kind: KindAgent, Name: "agent-x", Admin: true}
	if got := tg.Level(bot, ""); got > LevelOperate {
		t.Fatalf("admin agent level %v, want at most operate", got)
	}
	if _, err := tg.Acquire(manager, nil); err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if _, err := tg.Acquire(bot, nil); !errors.As(err, &held) {
		t.Fatalf("an admin agent took control from a person: %v", err)
	}
}

// Whoever holds control loses what their access no longer lets them
// operate, and everything when it drops below operate everywhere on the
// board, as removing them would.
func TestLoweredHolderLosesControl(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelView, Grants: []Grant{{User: "agent-x", Level: LevelOperate}}})
	if _, err := tg.Acquire(agentX, nil); err != nil {
		t.Fatal(err)
	}
	// Operate on one console keeps that console, and only that one.
	tg.SetAccess(Access{Default: LevelView, Grants: []Grant{{User: "agent-x", Level: LevelOperate, Consoles: []string{"shell"}}}})
	if !tg.Holds(agentX, "shell") || tg.Holds(agentX, "uart") || tg.Holds(agentX, "") {
		t.Fatalf("control after narrowing the grant: %+v", tg.Control())
	}
	tg.SetAccess(Access{Default: LevelView})
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control after taking the grant away: %+v", c)
	}
	evs, _ := tg.Events().Since(0)
	if last := evs[len(evs)-1]; last.Kind != "control" || last.Detail != "control released: access changed" || last.Actor == nil || !last.Actor.Same(agentX) {
		t.Fatalf("last event %+v", last)
	}

	// A demoted administrator is no longer one.
	root := Actor{Kind: KindHuman, Name: "root", Admin: true}
	if _, err := tg.Acquire(root, nil); err != nil {
		t.Fatal(err)
	}
	tg.RefreshHolder(func(a Actor) (Actor, bool) { a.Admin = false; return a, true })
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control of a demoted administrator: %+v", c)
	}
	// Nor does a removed user keep control.
	tg.SetAccess(Access{Default: LevelOperate})
	if _, err := tg.Acquire(manager, nil); err != nil {
		t.Fatal(err)
	}
	tg.RefreshHolder(func(a Actor) (Actor, bool) { return a, a.Name != "manager" })
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control of a removed user: %+v", c)
	}
}

// The status says, for each console, what the caller may do there, and
// shows nothing but the name and state of a console the caller may not
// watch: a page then opens a console it may watch, not one it would be
// refused.
func TestStatusGivesEachConsolesLevel(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelNone, Grants: []Grant{
		{User: "agent-x", Level: LevelOperate, Consoles: []string{"uart"}},
		{User: "carol", Level: LevelView},
	}})
	tg.mu.Lock()
	tg.consoles["shell"].transfer = &TransferStatus{Name: "secret.bin", Protocol: "ymodem", Total: 4096}
	tg.consoles["shell"].Port = "/dev/ttyUSB7"
	tg.mu.Unlock()
	tg.consoles["shell"].Console.Ring().Write([]byte("secret output"))
	levels := func(a Actor) map[string]string {
		out := map[string]string{}
		for _, c := range tg.StatusFor(a).Consoles {
			out[c.Name] = c.YourLevel
		}
		return out
	}
	carol := Actor{Kind: KindHuman, Name: "carol"}
	root := Actor{Kind: KindHuman, Name: "root", Admin: true}
	for who, want := range map[Actor]map[string]string{
		agentX: {"shell": "none", "uart": "operate"},
		carol:  {"shell": "view", "uart": "view"},
		root:   {"shell": "manage", "uart": "manage"},
	} {
		if got := levels(who); !maps.Equal(got, want) {
			t.Errorf("levels for %s: %v, want %v", who.Name, got, want)
		}
	}
	shell := tg.StatusFor(agentX).Consoles[0]
	if shell.Name != "shell" || shell.Transfer != nil || shell.Port != "" || shell.End != 0 {
		t.Errorf("a console agent-x may not watch shows %+v", shell)
	}
	if shell := tg.StatusFor(carol).Consoles[0]; shell.Transfer == nil || shell.Port != "/dev/ttyUSB7" {
		t.Errorf("a console carol may watch shows %+v", shell)
	}
}

// Bringing the holder's rights up to date while the holder works is safe:
// run with -race.
func TestRefreshHolderWhileTheHolderWorks(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Default: LevelOperate})
	root := Actor{Kind: KindHuman, Name: "root", Admin: true}
	if _, err := tg.Acquire(root, nil); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var others sync.WaitGroup
	loop := func(f func()) {
		others.Add(1)
		go func() {
			defer others.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		}()
	}
	admin := false
	loop(func() {
		admin = !admin
		tg.RefreshHolder(func(a Actor) (Actor, bool) { a.Admin = admin; return a, true })
	})
	loop(func() { tg.SetAccess(Access{Default: LevelOperate}) })
	for i := range 2000 {
		_, done, err := tg.Session(context.Background(), root, "", false)
		if err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
		done()
		if _, err := tg.Acquire(root, nil); err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		_ = tg.Control()
	}
	close(stop)
	others.Wait()
	if c := tg.Control(); c.Holder == nil || !c.Holder.Same(root) {
		t.Fatalf("control after the refreshes: %+v", c)
	}
}
