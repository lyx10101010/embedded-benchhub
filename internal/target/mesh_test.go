package target

import (
	"context"
	"errors"
	"testing"
	"time"
)

// hubA is the ID of lab-a in the mesh tests.
const hubA = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"

func TestUnsharedHubSeesNothing(t *testing.T) {
	tg := consolesTarget(t, Access{Agents: LevelOperate, Hubs: map[string]Level{hubB: LevelOperate}}, "uart", "shell")
	reg := NewRegistry(tg)

	carol := Actor{Kind: KindHuman, Name: "carol", OriginID: hubA, Origin: "lab-a"}
	if tg.Visible(carol) {
		t.Error("the owner of a hub the board is not shared with sees it")
	}
	if _, err := reg.GetFor(carol, "board"); !errors.Is(err, ErrUnknown) {
		t.Errorf("GetFor lab-a's owner: %v, want ErrUnknown", err)
	}
	if _, err := tg.Acquire(carol, nil); !errors.Is(err, ErrForbidden) {
		t.Errorf("lab-a's owner acquires: %v, want ErrForbidden", err)
	}
	// A rename of lab-b changes nothing: the share is by hub ID.
	if got := tg.Level(Actor{Kind: KindHuman, Name: "bob", OriginID: hubB, Origin: "lab-b-renamed"}, ""); got != LevelOperate {
		t.Errorf("renamed lab-b's owner: %v, want operate", got)
	}
	// A hub that calls itself lab-b but has another ID is not lab-b.
	if got := tg.Level(Actor{Kind: KindHuman, Name: "bob", OriginID: hubA, Origin: "lab-b"}, ""); got != LevelNone {
		t.Errorf("an impostor of lab-b: %v, want none", got)
	}

	tg.SetAccess(Access{Agents: LevelNone, Others: LevelManage})
	if got := tg.Level(Actor{Kind: KindAgent, ID: "x", Name: "x", OriginID: hubA}, "uart"); got != LevelOperate {
		t.Errorf("another hub's agent with others manage: %v, want operate (the cap)", got)
	}
	if got := tg.Level(carol, "uart"); got != LevelManage {
		t.Errorf("lab-a's owner with others manage: %v, want manage", got)
	}
	if got := tg.Level(Actor{Kind: KindAgent, ID: "y", Name: "y"}, "uart"); got != LevelNone {
		t.Errorf("this hub's agent with agents none: %v, want none", got)
	}
}

func TestActorStringShowsOrigin(t *testing.T) {
	alice := Actor{Kind: KindHuman, Name: "alice", OriginID: hubA, Origin: "lab-a"}
	if got := alice.String(); got != "human:alice@lab-a" {
		t.Errorf("String %q", got)
	}
	if got := (Actor{Kind: KindHuman, Name: "alice"}).String(); got != "human:alice" {
		t.Errorf("String %q", got)
	}
	if got := (Actor{Kind: KindAgent, Name: "x", OriginID: hubA}).String(); got != "agent:x@a1a1a1a1" {
		t.Errorf("String without the hub name %q", got)
	}
	if alice.Same(Actor{Kind: KindHuman, Name: "alice"}) {
		t.Error("the owner of lab-a is this hub's owner")
	}
	if !alice.Same(Actor{Kind: KindHuman, Name: "alicia", OriginID: hubA, Origin: "lab-a2"}) {
		t.Error("a rename made lab-a's owner someone else")
	}
	if alice.Same(Actor{Kind: KindAgent, Name: "alice", OriginID: hubA, Origin: "lab-a"}) {
		t.Error("Same ignores the kind")
	}
}

func TestReleaseWhere(t *testing.T) {
	acc := Access{Agents: LevelOperate, Hubs: map[string]Level{hubA: LevelOperate}}
	tg := consolesTarget(t, acc, "uart", "shell")
	alice := Actor{Kind: KindHuman, Name: "alice", OriginID: hubA, Origin: "lab-a"}
	bob := Actor{Kind: KindAgent, ID: "b0b", Name: "bob"}
	mustAcquire(t, tg, alice, "uart")
	mustAcquire(t, tg, bob, "shell")
	ctx, done, err := tg.Session(context.Background(), alice, "uart", false)
	if err != nil {
		t.Fatal(err)
	}
	defer done()

	fromLabA := func(a Actor) bool { return a.OriginID == hubA }
	const why = "control released: lab-a unreachable for 2m"
	if !tg.ReleaseWhere(fromLabA, why) {
		t.Fatal("ReleaseWhere released nothing")
	}
	if tg.Holds(alice, "uart") || tg.Holds(alice, "shell") {
		t.Fatalf("alice still holds something: %+v", tg.Control())
	}
	select {
	case <-ctx.Done():
		if got := context.Cause(ctx); got == nil || got.Error() != why {
			t.Errorf("session cause %v, want %q", got, why)
		}
	case <-time.After(time.Second):
		t.Fatal("alice's session is still running")
	}
	if !tg.Holds(bob, "shell") {
		t.Fatal("bob lost shell")
	}
	evs, _ := tg.Events().Since(0)
	n := 0
	for _, e := range evs {
		if e.Kind == "control" && e.Detail == why {
			n++
			if e.Actor == nil || !e.Actor.Same(alice) || len(e.Resources) != 1 || e.Resources[0] != "uart" {
				t.Errorf("event %+v", e)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d events with %q, want 1", n, why)
	}
	if tg.ReleaseWhere(fromLabA, why) {
		t.Fatal("a second ReleaseWhere released something")
	}
}

// holderOf is who holds resource n, or nil.
func holderOf(tg *Target, n string) *Actor {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	if h := tg.holders[n]; h != nil {
		a := h.actor
		return &a
	}
	return nil
}

// twoCarls is a board where an agent carl of this hub holds uart and an
// agent carl of lab-a holds shell: two callers of one name.
func twoCarls(t *testing.T) (tg *Target, local, remote Actor) {
	t.Helper()
	tg = consolesTarget(t, Access{Agents: LevelOperate, Hubs: map[string]Level{hubA: LevelOperate}}, "uart", "shell")
	local = Actor{Kind: KindAgent, ID: "c0", Name: "carl"}
	remote = Actor{Kind: KindAgent, ID: "c0", Name: "carl", OriginID: hubA, Origin: "lab-a"}
	mustAcquire(t, tg, local, "uart")
	var held *HeldError
	if _, err := tg.Acquire(remote, []string{"uart"}); !errors.As(err, &held) {
		t.Fatalf("lab-a's carl acquires the local carl's uart: %v", err)
	}
	mustAcquire(t, tg, remote, "shell")
	if h := holderOf(tg, "uart"); h == nil || h.OriginID != "" {
		t.Fatalf("uart holder %+v", h)
	}
	if h := holderOf(tg, "shell"); h == nil || h.OriginID != hubA {
		t.Fatalf("shell holder %+v", h)
	}
	return tg, local, remote
}

func TestReleaseWhereMatchesEachHolder(t *testing.T) {
	tg, _, _ := twoCarls(t)
	if !tg.ReleaseWhere(func(a Actor) bool { return a.OriginID == hubA }, "control released: lab-a unreachable for 2m") {
		t.Fatal("lab-a's carl was not released")
	}
	if holderOf(tg, "shell") != nil {
		t.Fatal("lab-a's carl still holds shell")
	}
	if h := holderOf(tg, "uart"); h == nil || h.OriginID != "" {
		t.Fatalf("the local carl lost uart: %+v", h)
	}
}

func TestRefreshHolderMatchesEachHolder(t *testing.T) {
	tg, local, _ := twoCarls(t)
	// The local carl was removed; lab-a's stays.
	tg.RefreshHolder(func(a Actor) bool { return !a.Same(local) })
	if holderOf(tg, "uart") != nil {
		t.Fatal("the removed carl still holds uart")
	}
	if holderOf(tg, "shell") == nil {
		t.Fatal("lab-a's carl lost shell")
	}
}

func TestSetAccessMatchesEachHolder(t *testing.T) {
	tg, _, _ := twoCarls(t)
	// lab-a may now only watch.
	tg.SetAccess(Access{Agents: LevelOperate, Hubs: map[string]Level{hubA: LevelView}})
	if holderOf(tg, "shell") != nil {
		t.Fatal("lab-a's carl still holds shell")
	}
	if holderOf(tg, "uart") == nil {
		t.Fatal("the local carl lost uart")
	}

	tg, _, _ = twoCarls(t)
	tg.SetAccess(Access{Agents: LevelView, Hubs: map[string]Level{hubA: LevelOperate}})
	if holderOf(tg, "uart") != nil {
		t.Fatal("the local carl still holds uart")
	}
	if holderOf(tg, "shell") == nil {
		t.Fatal("lab-a's carl lost shell")
	}
}
