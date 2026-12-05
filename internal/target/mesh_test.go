package target

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRemoteActorGetsMeshLevel(t *testing.T) {
	tg := consolesTarget(t, Access{Default: LevelOperate, Mesh: LevelNone, Grants: []Grant{
		{User: "bob", Level: LevelOperate},
	}}, "uart", "shell")
	reg := NewRegistry(tg)

	remoteCarol := Actor{Kind: KindHuman, Name: "carol", Origin: "lab-a"}
	if tg.Visible(remoteCarol) {
		t.Error("a remote user without a grant sees a board whose mesh level is none")
	}
	if _, err := reg.GetFor(remoteCarol, "board"); !errors.Is(err, ErrUnknown) {
		t.Errorf("GetFor remote carol: %v, want ErrUnknown", err)
	}
	if _, err := tg.Acquire(remoteCarol, nil); !errors.Is(err, ErrForbidden) {
		t.Errorf("remote carol acquires: %v, want ErrForbidden", err)
	}
	if got := tg.Level(Actor{Kind: KindHuman, Name: "carol"}, ""); got != LevelOperate {
		t.Errorf("local carol: %v, want operate", got)
	}
	if got := tg.Level(Actor{Kind: KindHuman, Name: "bob", Origin: "lab-a"}, ""); got != LevelOperate {
		t.Errorf("remote bob with a grant: %v, want operate", got)
	}
	// Admin never arrives from another hub; if a bug set it, the board
	// still gives the mesh level.
	if got := tg.Level(Actor{Kind: KindHuman, Name: "carol", Admin: true, Origin: "lab-a"}, ""); got != LevelNone {
		t.Errorf("remote carol flagged admin: %v, want none", got)
	}

	tg.SetAccess(Access{Default: LevelNone, Mesh: LevelManage})
	if got := tg.Level(Actor{Kind: KindAgent, Name: "x", Origin: "lab-a"}, "uart"); got != LevelOperate {
		t.Errorf("remote agent with mesh manage: %v, want operate (the cap)", got)
	}
	if got := tg.Level(remoteCarol, "uart"); got != LevelManage {
		t.Errorf("remote carol with mesh manage: %v, want manage", got)
	}
	if got := tg.Level(Actor{Kind: KindHuman, Name: "carol"}, "uart"); got != LevelNone {
		t.Errorf("local carol with default none: %v, want none", got)
	}
}

func TestActorStringShowsOrigin(t *testing.T) {
	alice := Actor{Kind: KindHuman, Name: "alice", Origin: "lab-a"}
	if got := alice.String(); got != "human:alice@lab-a" {
		t.Errorf("String %q", got)
	}
	local := Actor{Kind: KindHuman, Name: "local@lab-a", Origin: "lab-a"}
	if got := local.String(); got != "human:local@lab-a" {
		t.Errorf("String %q", got)
	}
	if got := (Actor{Kind: KindHuman, Name: "alice"}).String(); got != "human:alice" {
		t.Errorf("String %q", got)
	}
	if !alice.Same(Actor{Kind: KindHuman, Name: "alice"}) || !alice.Same(Actor{Kind: KindHuman, Name: "alice", Origin: "lab-b"}) {
		t.Error("Same compares the origin")
	}
	if alice.Same(Actor{Kind: KindAgent, Name: "alice", Origin: "lab-a"}) {
		t.Error("Same ignores the kind")
	}
}

func TestReleaseWhere(t *testing.T) {
	acc := Access{Default: LevelView, Mesh: LevelView, Grants: []Grant{
		{User: "alice", Level: LevelOperate},
		{User: "bob", Level: LevelOperate},
	}}
	tg := consolesTarget(t, acc, "uart", "shell")
	alice := Actor{Kind: KindHuman, Name: "alice", Origin: "lab-a"}
	bob := Actor{Kind: KindHuman, Name: "bob"}
	mustAcquire(t, tg, alice, "uart")
	mustAcquire(t, tg, bob, "shell")
	ctx, done, err := tg.Session(context.Background(), alice, "uart", false)
	if err != nil {
		t.Fatal(err)
	}
	defer done()

	fromLabA := func(a Actor) bool { return a.Origin == "lab-a" }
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

// A holder whose kind changed is nobody's any more: it loses everything.
func TestRefreshHolderDropsAHolderOfAnotherKind(t *testing.T) {
	tg := consolesTarget(t, Access{Default: LevelNone, Mesh: LevelManage}, "uart", "shell")
	carl := Actor{Kind: KindHuman, Name: "carl", Origin: "lab-a", Claimed: KindAgent}
	mustAcquire(t, tg, carl)
	var asked Actor
	tg.RefreshHolder(func(a Actor) (Actor, bool) {
		asked = a
		a.Kind = a.Claimed
		return a, true
	})
	if asked.Claimed != KindAgent {
		t.Errorf("RefreshHolder asked about %+v, without the claimed kind", asked)
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control after carl became an agent: %+v", c)
	}
	evs, _ := tg.Events().Since(0)
	if e := evs[len(evs)-1]; e.Detail != "control released: user changed" {
		t.Errorf("last event %+v", e)
	}
	if !carl.Same(Actor{Kind: KindHuman, Name: "carl"}) {
		t.Error("Same compares the claimed kind")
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

// mixedCarls is a board where a local agent carl holds uart and an agent
// carl of lab-a holds shell. Same calls them one caller, but each holder
// is released for what is true of its own actor.
func mixedCarls(t *testing.T) (tg *Target, local, remote Actor) {
	t.Helper()
	tg = consolesTarget(t, Access{Default: LevelOperate, Mesh: LevelOperate}, "uart", "shell")
	local = Actor{Kind: KindAgent, Name: "carl"}
	remote = Actor{Kind: KindAgent, Name: "carl", Origin: "lab-a", Claimed: KindAgent}
	mustAcquire(t, tg, local, "uart")
	mustAcquire(t, tg, remote, "shell")
	if h := holderOf(tg, "uart"); h == nil || h.Origin != "" {
		t.Fatalf("uart holder %+v", h)
	}
	if h := holderOf(tg, "shell"); h == nil || h.Origin != "lab-a" {
		t.Fatalf("shell holder %+v", h)
	}
	return tg, local, remote
}

func TestReleaseWhereMatchesEachHolder(t *testing.T) {
	tg, _, _ := mixedCarls(t)
	if !tg.ReleaseWhere(func(a Actor) bool { return a.Origin == "lab-a" }, "control released: lab-a unreachable for 2m") {
		t.Fatal("lab-a's carl was not released")
	}
	if holderOf(tg, "shell") != nil {
		t.Fatal("lab-a's carl still holds shell")
	}
	if h := holderOf(tg, "uart"); h == nil || h.Origin != "" {
		t.Fatalf("the local carl lost uart: %+v", h)
	}

	tg, _, _ = mixedCarls(t)
	if !tg.ReleaseWhere(func(a Actor) bool { return a.Origin == "" }, "local") {
		t.Fatal("the local carl was not released")
	}
	if holderOf(tg, "uart") != nil {
		t.Fatal("the local carl still holds uart")
	}
	if h := holderOf(tg, "shell"); h == nil || h.Origin != "lab-a" {
		t.Fatalf("lab-a's carl lost shell: %+v", h)
	}
	evs, _ := tg.Events().Since(0)
	if e := evs[len(evs)-1]; e.Detail != "local" || e.Actor == nil || e.Actor.Origin != "" {
		t.Fatalf("event of the release: %+v", e)
	}
}

func TestRefreshHolderMatchesEachHolder(t *testing.T) {
	tg, _, _ := mixedCarls(t)
	// lab-a's carl is gone; the local carl stays.
	tg.RefreshHolder(func(a Actor) (Actor, bool) { return a, a.Origin == "" })
	if holderOf(tg, "shell") != nil {
		t.Fatal("lab-a's carl still holds shell")
	}
	if holderOf(tg, "uart") == nil {
		t.Fatal("the local carl lost uart")
	}

	tg, _, _ = mixedCarls(t)
	tg.RefreshHolder(func(a Actor) (Actor, bool) { return a, a.Origin != "" })
	if holderOf(tg, "uart") != nil {
		t.Fatal("the local carl still holds uart")
	}
	if holderOf(tg, "shell") == nil {
		t.Fatal("lab-a's carl lost shell")
	}
}

func TestSetAccessMatchesEachHolder(t *testing.T) {
	tg, _, _ := mixedCarls(t)
	// Users of other hubs may now only watch.
	tg.SetAccess(Access{Default: LevelOperate, Mesh: LevelView})
	if holderOf(tg, "shell") != nil {
		t.Fatal("lab-a's carl still holds shell")
	}
	if holderOf(tg, "uart") == nil {
		t.Fatal("the local carl lost uart")
	}

	tg, _, _ = mixedCarls(t)
	tg.SetAccess(Access{Default: LevelView, Mesh: LevelOperate})
	if holderOf(tg, "uart") != nil {
		t.Fatal("the local carl still holds uart")
	}
	if holderOf(tg, "shell") == nil {
		t.Fatal("lab-a's carl lost shell")
	}
}
