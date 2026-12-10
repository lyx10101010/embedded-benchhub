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

// Hub IDs of other hubs.
const (
	hubB = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	hubC = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
)

var (
	// owner is this hub's owner, agentX one of its agents.
	owner  = Actor{Kind: KindHuman, Name: "ada"}
	agentX = Actor{Kind: KindAgent, ID: "11111111111111111111111111111111", Name: "agent-x"}
	// ownerB and agentB are lab-b's owner and an agent; ownerC is
	// lab-c's owner.
	ownerB = Actor{Kind: KindHuman, Name: "bea", OriginID: hubB, Origin: "lab-b"}
	agentB = Actor{Kind: KindAgent, ID: "22222222222222222222222222222222", Name: "agent-x", OriginID: hubB, Origin: "lab-b"}
	ownerC = Actor{Kind: KindHuman, Name: "cy", OriginID: hubC, Origin: "lab-c"}
	// manager is lab-b's owner on a board shared with lab-b at manage.
	manager = ownerB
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

func TestLevelOfOwnerAgentsAndHubs(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelView, Hubs: map[string]Level{hubB: LevelManage}})
	for _, c := range []struct {
		who  Actor
		want Level
	}{
		{owner, LevelManage},
		{agentX, LevelView},
		{ownerB, LevelManage},
		// Another hub's agent operates at most.
		{agentB, LevelOperate},
		// A hub the board is not shared with does not see it.
		{ownerC, LevelNone},
		{Actor{Kind: KindAgent, ID: "x", OriginID: hubC}, LevelNone},
		// Nobody without a kind.
		{Actor{Name: "ghost"}, LevelNone},
		{Actor{Kind: "root", Name: "root"}, LevelNone},
	} {
		if got := tg.Level(c.who, ""); got != c.want {
			t.Errorf("%s: %v, want %v", c.who, got, c.want)
		}
		if got := tg.Level(c.who, "shell"); got != c.want {
			t.Errorf("%s on shell: %v, want %v", c.who, got, c.want)
		}
	}
	if tg.Visible(ownerC) {
		t.Error("an unshared hub sees the board")
	}
	if got := tg.StatusFor(agentX).YourLevel; got != "view" {
		t.Errorf("agent-x your_level %q", got)
	}

	// Others applies to every hub not listed; agents still operate at
	// most, and this hub's agents follow the board's agent level only.
	tg.SetAccess(Access{Agents: LevelNone, Hubs: map[string]Level{hubB: LevelView}, Others: LevelManage})
	for who, want := range map[Actor]Level{agentX: LevelNone, ownerB: LevelView, agentB: LevelView, ownerC: LevelManage} {
		if got := tg.Level(who, ""); got != want {
			t.Errorf("with others manage, %s: %v, want %v", who, got, want)
		}
	}
	// Even a bug that set the agent level to manage leaves agents at
	// operate.
	tg.SetAccess(Access{Agents: LevelManage})
	if got := tg.Level(agentX, ""); got != LevelOperate {
		t.Errorf("agent at manage: %v", got)
	}
}

// The same name on two hubs, or two agents of one name, are two callers;
// a renamed agent or hub is still the same one.
func TestSameComparesIDs(t *testing.T) {
	if agentX.Same(agentB) {
		t.Error("two agents called agent-x on two hubs are one caller")
	}
	renamed := agentB
	renamed.Name, renamed.Origin = "renamed", "lab-b2"
	if !agentB.Same(renamed) {
		t.Error("a renamed agent of a renamed hub is someone else")
	}
	if owner.Same(ownerB) || ownerB.Same(ownerC) || owner.Same(agentX) {
		t.Error("owners of different hubs, or an owner and an agent, are one caller")
	}
	if !owner.Same(Actor{Kind: KindHuman, Name: "local"}) {
		t.Error("the person at this machine is not the owner")
	}
	if agentX.Same(Actor{Kind: KindAgent, ID: "33333333333333333333333333333333", Name: "agent-x"}) {
		t.Error("two agents of one name on this hub are one caller")
	}
}

func TestOperateCannotTakeOver(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate, Hubs: map[string]Level{hubB: LevelOperate, hubC: LevelOperate}})
	if _, err := tg.Acquire(ownerB, nil); err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if _, err := tg.Acquire(ownerC, nil); !errors.As(err, &held) || !held.Holder.Same(ownerB) || held.Resource != "shell" {
		t.Fatalf("lab-c's owner acquire err = %v", err)
	}
	if _, err := tg.Acquire(agentX, nil); !errors.As(err, &held) {
		t.Fatalf("an agent acquire err = %v", err)
	}
	if c := tg.Control(); c.Holder == nil || !c.Holder.Same(ownerB) {
		t.Fatalf("control = %+v", c)
	}
	// This hub's owner manages: it takes over.
	if _, err := tg.Acquire(owner, nil); err != nil {
		t.Fatalf("the owner takes over: %v", err)
	}
}

func TestManageTakesOver(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate, Hubs: map[string]Level{hubB: LevelManage}})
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

// People take free control by typing; agents must acquire first, and
// never take anything from anyone.
func TestHumansFirst(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate, Hubs: map[string]Level{hubB: LevelOperate}})
	ctx := context.Background()
	if err := tg.Write(ctx, agentX, "shell", []byte("x"), WriteOptions{AutoAcquire: false}); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("an agent writes without control: %v", err)
	}
	if err := tg.Write(ctx, ownerB, "shell", []byte("x"), WriteOptions{AutoAcquire: true, Quiet: true}); err != nil {
		t.Fatalf("another hub's owner types: %v", err)
	}
	if !tg.Holds(ownerB, "shell") {
		t.Fatal("typing did not take the console")
	}
	var held *HeldError
	if _, err := tg.Acquire(agentX, []string{"shell"}); !errors.As(err, &held) {
		t.Fatalf("an agent took a console from a person: %v", err)
	}
	if _, err := tg.Acquire(agentB, []string{"shell"}); !errors.As(err, &held) {
		t.Fatalf("another hub's agent took a console from its own owner: %v", err)
	}
	if err := tg.Connect(ctx, agentX, false); !errors.Is(err, ErrNotHolder) && !errors.As(err, &held) {
		t.Fatalf("an agent connects without the board: %v", err)
	}
}

func TestViewCannotAcquireOrWrite(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelView, Hubs: map[string]Level{hubB: LevelView}})
	ctx := context.Background()
	for _, a := range []Actor{ownerB, agentX, agentB} {
		if _, err := tg.Acquire(a, nil); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s acquire: %v", a, err)
		}
		if err := tg.Write(ctx, a, "shell", []byte("x"), WriteOptions{AutoAcquire: true}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s write: %v", a, err)
		}
		if err := tg.Connect(ctx, a, false); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s connect: %v", a, err)
		}
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control = %+v", c)
	}
}

// Someone who may not see a board reads nothing of it.
func TestReadsNeedView(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelNone})
	tg.SetPower(&fakePower{}, 0)
	tg.SetProbe(newSlowProbe())
	ctx := context.Background()
	for _, a := range []Actor{agentX, ownerB} {
		if tg.Visible(a) {
			t.Fatalf("%s sees the board", a)
		}
		for what, err := range map[string]error{
			"read": func() error { _, err := tg.Read(ctx, a, "shell", nil, 0, 0, false); return err }(),
			"expect": func() error {
				_, err := tg.Expect(ctx, a, "uart", 0, regexp.MustCompile("x"), time.Millisecond)
				return err
			}(),
			"may read":  tg.MayRead(a, "uart"),
			"memory":    func() error { _, err := tg.ProbeReadMemory(ctx, a, "", 0x20000000, 4); return err }(),
			"registers": func() error { _, err := tg.ProbeRegisters(ctx, a, ""); return err }(),
			"probe log": func() error { _, err := tg.ProbeLog(a, ""); return err }(),
		} {
			if !errors.Is(err, ErrForbidden) {
				t.Errorf("%s %s: %v, want forbidden", a, what, err)
			}
		}
		if st := tg.StatusFor(a); st.Probe != nil || st.Power != nil {
			t.Errorf("status for %s: %+v", a, st)
		}
	}
	if st := tg.StatusFor(owner); st.Probe == nil || st.Power == nil {
		t.Errorf("status for the owner: %+v", st)
	}
}

func TestAttachDebuggerNeedsAPersonWhoOperates(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate, Hubs: map[string]Level{hubB: LevelManage, hubC: LevelView}})
	p := newSlowProbe()
	tg.SetProbe(p)
	ctx := context.Background()
	for _, a := range []Actor{agentX, agentB, ownerC} {
		if _, _, _, err := tg.AttachDebugger(ctx, a, ""); !errors.Is(err, ErrForbidden) {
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
	tg := twoConsoleTarget(t, Access{Agents: LevelView, Hubs: map[string]Level{hubB: LevelManage}})
	c := &fakeConnector{connected: true}
	tg.SetConnector(c)
	for _, a := range []Actor{ownerC, agentX} {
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
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate})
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
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate})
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
	a.SetAccess(Access{Agents: LevelOperate})
	b := New("b", "", nil, nil)
	b.SetAccess(Access{Agents: LevelOperate, Hubs: map[string]Level{hubB: LevelView}})
	r := NewRegistry(a, b)
	u := ownerB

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

// Whoever holds control loses it when their level drops below operate,
// and so does an agent that was removed.
func TestLoweredHolderLosesControl(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate})
	if _, err := tg.Acquire(agentX, nil); err != nil {
		t.Fatal(err)
	}
	tg.SetAccess(Access{Agents: LevelView})
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control after lowering the agents: %+v", c)
	}
	evs, _ := tg.Events().Since(0)
	if last := evs[len(evs)-1]; last.Kind != "control" || last.Detail != "control released: access changed" || last.Actor == nil || !last.Actor.Same(agentX) {
		t.Fatalf("last event %+v", last)
	}

	// A removed agent keeps nothing; the owner, still there, keeps the
	// board.
	tg.SetAccess(Access{Agents: LevelOperate})
	if _, err := tg.Acquire(agentX, []string{"shell"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.Acquire(owner, []string{"uart"}); err != nil {
		t.Fatal(err)
	}
	tg.RefreshHolder(func(a Actor) bool { return !a.Same(agentX) })
	if tg.Holds(agentX, "shell") || !tg.Holds(owner, "uart") {
		t.Fatalf("control after removing the agent: %+v", tg.Control())
	}
	if e := evs2(tg); e.Detail != "control released: agent removed" {
		t.Fatalf("last event %+v", e)
	}
	// A hub whose share is taken away loses what it holds.
	tg.SetAccess(Access{Agents: LevelOperate, Hubs: map[string]Level{hubB: LevelOperate}})
	if _, err := tg.Acquire(ownerB, []string{"shell"}); err != nil {
		t.Fatal(err)
	}
	tg.SetAccess(Access{Agents: LevelOperate})
	if tg.Holds(ownerB, "shell") {
		t.Fatalf("an unshared hub keeps control: %+v", tg.Control())
	}
}

// evs2 is the latest event of tg.
func evs2(tg *Target) Event {
	evs, _ := tg.Events().Since(0)
	return evs[len(evs)-1]
}

// The status says, for each console, what the caller may do there, and
// shows nothing but the name and state of a console the caller may not
// watch.
func TestStatusGivesEachConsolesLevel(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate, Hubs: map[string]Level{hubB: LevelView}})
	levels := func(a Actor) map[string]string {
		out := map[string]string{}
		for _, c := range tg.StatusFor(a).Consoles {
			out[c.Name] = c.YourLevel
		}
		return out
	}
	for who, want := range map[Actor]map[string]string{
		agentX: {"shell": "operate", "uart": "operate"},
		ownerB: {"shell": "view", "uart": "view"},
		ownerC: {"shell": "none", "uart": "none"},
		owner:  {"shell": "manage", "uart": "manage"},
	} {
		if got := levels(who); !maps.Equal(got, want) {
			t.Errorf("levels for %s: %v, want %v", who.Name, got, want)
		}
	}
	tg.consoles["shell"].Console.Ring().Write([]byte("secret output"))
	if shell := tg.StatusFor(ownerC).Consoles[0]; shell.Name != "shell" || shell.End != 0 {
		t.Errorf("a console lab-c may not watch shows %+v", shell)
	}
}

// Bringing the holder's rights up to date while the holder works is safe:
// run with -race.
func TestRefreshHolderWhileTheHolderWorks(t *testing.T) {
	tg := twoConsoleTarget(t, Access{Agents: LevelOperate})
	root := owner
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
	loop(func() { tg.RefreshHolder(func(Actor) bool { return true }) })
	loop(func() { tg.SetAccess(Access{Agents: LevelOperate}) })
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
