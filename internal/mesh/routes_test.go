package mesh

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// id returns a valid hub ID that starts with the two hex digits of n.
func id(n int) string {
	return fmt.Sprintf("%02x", n) + strings.Repeat("ab", 15)
}

// pair is an undirected link between two hubs.
func pair(a, b string) [2]string { return [2]string{a, b} }

// adjacency turns undirected links into the map converge takes.
func adjacency(pairs ...[2]string) map[string][]string {
	m := map[string][]string{}
	for _, p := range pairs {
		m[p[0]] = append(m[p[0]], p[1])
		m[p[1]] = append(m[p[1]], p[0])
	}
	return m
}

// converge sends every table's announcement to each neighbour until no
// announcement changes, and fails after 50 rounds.
func converge(t *testing.T, links map[string][]string, tables map[string]*table) {
	t.Helper()
	snapshot := func() map[string]string {
		s := map[string]string{}
		for from, tos := range links {
			for _, to := range tos {
				s[from+">"+to] = fmt.Sprintf("%+v", tables[from].announce(to))
			}
		}
		return s
	}
	var prev map[string]string
	for round := 0; round < 50; round++ {
		cur := snapshot()
		if prev != nil && fmt.Sprint(cur) == fmt.Sprint(prev) {
			return
		}
		for from, tos := range links {
			for _, to := range tos {
				tables[to].learn(from, tables[from].announce(to), true)
			}
		}
		prev = cur
	}
	t.Fatal("the tables did not converge in 50 rounds")
}

// newTables makes a table per name, each with its own ID (id(1), id(2), ...
// in name order) and no origin data.
func newTables(names ...string) map[string]*table {
	m := map[string]*table{}
	for i, n := range names {
		m[n] = newTable(n, id(100+i))
	}
	return m
}

func route(hub string, hubID string, path ...string) Route {
	return Route{Hub: hub, ID: hubID, Path: path, Epoch: 1}
}

func mustCode(t *testing.T, err error, code string) *Error {
	t.Helper()
	var me *Error
	if !errors.As(err, &me) {
		t.Fatalf("err = %v, want *Error with code %s", err, code)
	}
	if me.MeshCode() != code {
		t.Fatalf("code = %s (%v), want %s", me.MeshCode(), err, code)
	}
	return me
}

func TestLearnDropsBadRoutes(t *testing.T) {
	long := []string{"lab-b"}
	for i := 0; i < 15; i++ {
		long = append(long, fmt.Sprintf("p%d", i))
	}
	long17 := append(slices.Clone(long), "lab-x") // 17 elements
	long16 := append(slices.Clone(long[:15]), "lab-x")
	cases := []struct {
		name string
		r    Route
		want int
	}{
		{"valid", route("lab-x", id(1), "lab-b", "lab-x"), 0},
		{"longest valid path", route("lab-x", id(1), long16...), 0},
		{"path contains this hub", route("lab-x", id(1), "lab-b", "lab-a", "lab-x"), 1},
		{"own id", route("lab-x", id(100), "lab-b", "lab-x"), 1},
		{"path of 17", route("lab-x", id(1), long17...), 1},
		{"path[0] is not the sender", route("lab-x", id(1), "lab-c", "lab-x"), 1},
		{"path ends elsewhere", route("lab-x", id(1), "lab-b", "lab-y"), 1},
		{"invalid name in path", route("lab-x", id(1), "lab-b", "Bad Name", "lab-x"), 1},
		{"malformed id", route("lab-x", "zz", "lab-b", "lab-x"), 1},
		{"uppercase id", route("lab-x", strings.ToUpper(id(1)), "lab-b", "lab-x"), 1},
		{"empty path", route("lab-x", id(1)), 1},
	}
	if len(long17) != 17 || len(long16) != 16 {
		t.Fatalf("test setup: %d, %d", len(long17), len(long16))
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tb := newTable("lab-a", id(100))
			if got := tb.learn("lab-b", []Route{c.r}, true); got != c.want {
				t.Fatalf("dropped = %d, want %d", got, c.want)
			}
		})
	}

	t.Run("257th route", func(t *testing.T) {
		tb := newTable("lab-a", id(100))
		var rs []Route
		for i := 0; i < MaxRoutes+1; i++ {
			h := fmt.Sprintf("h%d", i)
			rs = append(rs, route(h, id(i%90), "lab-b", h))
		}
		if got := tb.learn("lab-b", rs, true); got != 1 {
			t.Fatalf("dropped = %d, want 1", got)
		}
		if _, _, err := tb.lookup("h255"); err != nil {
			t.Fatalf("h255 should be kept: %v", err)
		}
		mustCode(t, errOf(tb.lookup("h256")), "mesh_unreachable")
		// Repeating a kept route is not a new one.
		if got := tb.learn("lab-b", rs[:1], false); got != 0 {
			t.Fatalf("repeat dropped = %d", got)
		}
		// Another route is over the limit; another neighbour has its own.
		if got := tb.learn("lab-b", rs[256:], false); got != 1 {
			t.Fatalf("257th again dropped = %d", got)
		}
		if got := tb.learn("lab-c", []Route{route("h256", id(1), "lab-c", "h256")}, false); got != 0 {
			t.Fatalf("other neighbour dropped = %d", got)
		}
		// A full table replaces the old one, so there is room again.
		if got := tb.learn("lab-b", rs[256:], true); got != 0 {
			t.Fatalf("full replace dropped = %d", got)
		}
	})
}

// errOf keeps only the error of a lookup.
func errOf(_ string, _ Route, err error) error { return err }

func TestShortestPathThenNeighbourName(t *testing.T) {
	x := id(1)
	short := route("lab-c", x, "lab-b", "lab-c")
	long := route("lab-c", x, "lab-d", "lab-y", "lab-c")
	tb := newTable("lab-a", id(100))
	tb.learn("lab-d", []Route{long}, true)
	tb.learn("lab-b", []Route{short}, true)
	next, r, err := tb.lookup("lab-c")
	if err != nil || next != "lab-b" {
		t.Fatalf("next = %q, err = %v", next, err)
	}
	if !slices.Equal(r.Path, short.Path) {
		t.Fatalf("path = %v", r.Path)
	}

	tie := func(first, second string) string {
		tb := newTable("lab-a", id(100))
		for _, n := range []string{first, second} {
			tb.learn(n, []Route{route("lab-c", x, n, "lab-c")}, true)
		}
		next, _, err := tb.lookup("lab-c")
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	if a, b := tie("lab-b", "lab-d"), tie("lab-d", "lab-b"); a != "lab-b" || b != "lab-b" {
		t.Fatalf("tie went to %q and %q, want lab-b both times", a, b)
	}
}

func TestForgetWithdrawsAndAlternativeTakesOver(t *testing.T) {
	x := id(1)
	tb := newTable("lab-a", id(100))
	tb.learn("lab-b", []Route{route("lab-c", x, "lab-b", "lab-c")}, true)
	tb.learn("lab-d", []Route{route("lab-c", x, "lab-d", "lab-y", "lab-c")}, true)
	tb.forget("lab-b")
	next, _, err := tb.lookup("lab-c")
	if err != nil || next != "lab-d" {
		t.Fatalf("next = %q, err = %v", next, err)
	}
	tb.withdraw("lab-d", []string{"lab-c"})
	mustCode(t, errOf(tb.lookup("lab-c")), "mesh_unreachable")
}

func TestWithdrawKeepsOtherHubs(t *testing.T) {
	tb := newTable("lab-a", id(100))
	tb.learn("lab-b", []Route{
		route("lab-c", id(1), "lab-b", "lab-c"),
		route("lab-e", id(2), "lab-b", "lab-e"),
	}, true)
	tb.withdraw("lab-b", []string{"lab-c", "never-heard-of"})
	mustCode(t, errOf(tb.lookup("lab-c")), "mesh_unreachable")
	if next, _, err := tb.lookup("lab-e"); err != nil || next != "lab-b" {
		t.Fatalf("lab-e: next = %q, err = %v", next, err)
	}
}

func TestConflictOnEveryHubOfALine(t *testing.T) {
	tables := newTables("h1", "h2", "h3")
	links := adjacency(pair("h1", "h2"), pair("h2", "h3"))
	id1, id2 := id(1), id(2)
	tables["h1"].learn("n1", []Route{route("dup", id1, "n1", "dup")}, false)
	tables["h3"].learn("n3", []Route{route("dup", id2, "n3", "dup")}, false)
	converge(t, links, tables)

	for _, name := range []string{"h1", "h2", "h3"} {
		tb := tables[name]
		_, _, err := tb.lookup("dup")
		me := mustCode(t, err, "mesh_conflict")
		if !strings.Contains(me.Error(), id1[:8]) || !strings.Contains(me.Error(), id2[:8]) {
			t.Errorf("%s: message %q does not name both IDs", name, me.Error())
		}
		hs := tb.hubs()
		if len(hs) == 0 || hs[0].Name != "dup" || !hs[0].Conflict || len(hs[0].Claims) != 2 {
			t.Errorf("%s: hubs() = %+v", name, hs)
		}
	}
	_, _, err := tables["h2"].lookup("dup")
	want := fmt.Sprintf("two hubs are called %q (ID %s via h1; ID %s via h3); one of them must be renamed", "dup", id1[:8], id2[:8])
	if err.Error() != want {
		t.Errorf("h2 message\n got %q\nwant %q", err.Error(), want)
	}

	tables["h1"].forget("n1")
	converge(t, links, tables)
	for name, tb := range tables {
		for _, h := range tb.hubs() {
			if h.Conflict {
				t.Errorf("%s still reports a conflict: %+v", name, h)
			}
		}
	}
	if next, _, err := tables["h1"].lookup("dup"); err != nil || next != "h2" {
		t.Errorf("h1 after the conflict: next = %q, err = %v", next, err)
	}
}

func TestConflictClaimsSortedAndHubsOrder(t *testing.T) {
	tb := newTable("lab-a", id(100))
	tb.learn("lab-b", []Route{
		route("zed", id(5), "lab-b", "zed"),
		route("dup", id(9), "lab-b", "x", "dup"),
		route("dup", id(3), "lab-b", "dup"),
		route("alpha", id(7), "lab-b", "alpha"),
	}, true)
	hs := tb.hubs()
	var names []string
	for _, h := range hs {
		names = append(names, h.Name)
	}
	if !slices.Equal(names, []string{"dup", "alpha", "zed"}) {
		t.Fatalf("order = %v", names)
	}
	c := hs[0].Claims
	if len(c) != 2 || c[0].ID != id(3) || c[1].ID != id(9) || c[0].Via != "lab-b" {
		t.Fatalf("claims = %+v", c)
	}
	if !slices.Equal(hs[0].Path, []string{"lab-b", "dup"}) {
		t.Fatalf("conflict path = %v, want the first claim's", hs[0].Path)
	}
	if hs[1].Claims != nil {
		t.Fatalf("claims on a hub that is not in conflict: %+v", hs[1].Claims)
	}
}

func TestOwnNameConflictShown(t *testing.T) {
	tb := newTable("lab-a", id(100))
	tb.setOrigin([]string{"core"}, "v1", 42)
	if n := tb.learn("lab-b", []Route{route("lab-a", id(1), "lab-b", "lab-a")}, true); n != 0 {
		t.Fatalf("own name with another ID was dropped")
	}
	hs := tb.hubs()
	if len(hs) != 1 || hs[0].Name != "lab-a" || !hs[0].Conflict || len(hs[0].Claims) != 2 {
		t.Fatalf("hubs() = %+v", hs)
	}
	_, _, err := tb.lookup("lab-a")
	mustCode(t, err, "mesh_conflict")
	ann := tb.announce("lab-c")
	if len(ann) == 0 || ann[0].Hub != "lab-a" || ann[0].ID != id(100) || !slices.Equal(ann[0].Path, []string{"lab-a"}) {
		t.Fatalf("announce does not start with the origin route: %+v", ann)
	}
}

func TestNoOwnEntryWithoutConflict(t *testing.T) {
	tb := newTable("lab-a", id(100))
	if hs := tb.hubs(); len(hs) != 0 {
		t.Fatalf("hubs() = %+v", hs)
	}
}

func TestTriangleConvergesAfterDrop(t *testing.T) {
	tables := newTables("a", "b", "c")
	links := adjacency(pair("a", "b"), pair("b", "c"), pair("a", "c"))
	converge(t, links, tables)
	if next, _, err := tables["a"].lookup("c"); err != nil || next != "c" {
		t.Fatalf("before the drop: next = %q, err = %v", next, err)
	}

	tables["a"].forget("c")
	tables["c"].forget("a")
	links = adjacency(pair("a", "b"), pair("b", "c"))
	converge(t, links, tables)

	if next, r, err := tables["a"].lookup("c"); err != nil || next != "b" || !slices.Equal(r.Path, []string{"b", "c"}) {
		t.Fatalf("after the drop: next = %q, path = %v, err = %v", next, r.Path, err)
	}
	for from := range tables {
		for to := range tables {
			if from == to {
				continue
			}
			at, hops := from, 0
			for at != to {
				next, _, err := tables[at].lookup(to)
				if err != nil {
					t.Fatalf("%s to %s: at %s: %v", from, to, at, err)
				}
				at = next
				if hops++; hops > 3 {
					t.Fatalf("%s to %s does not end within 3 hops", from, to)
				}
			}
		}
	}
}

func TestAnnounceSplitHorizonAndPrepend(t *testing.T) {
	tb := newTable("lab-a", id(100))
	tb.setOrigin([]string{"core", "probe"}, "v1.2", 1700000000)
	tb.learn("lab-b", []Route{route("from-b", id(1), "lab-b", "from-b")}, true)
	deep := []string{"lab-c"}
	for i := 0; i < 14; i++ {
		deep = append(deep, fmt.Sprintf("p%d", i))
	}
	deep = append(deep, "deep") // 16 elements: one more would be 17
	if len(deep) != MaxPath {
		t.Fatalf("setup: %d", len(deep))
	}
	tb.learn("lab-c", []Route{
		{Hub: "from-c", ID: id(2), Path: []string{"lab-c", "from-c"}, Groups: []string{"g"}, Version: "v9", Epoch: 7},
		{Hub: "deep", ID: id(3), Path: deep, Epoch: 1},
	}, true)

	toB := tb.announce("lab-b")
	if len(toB) < 1 {
		t.Fatal("empty announcement")
	}
	o := toB[0]
	if o.Hub != "lab-a" || o.ID != id(100) || !slices.Equal(o.Path, []string{"lab-a"}) ||
		!slices.Equal(o.Groups, []string{"core", "probe"}) || o.Version != "v1.2" || o.Epoch != 1700000000 {
		t.Fatalf("origin route = %+v", o)
	}
	var hubs []string
	for _, r := range toB[1:] {
		hubs = append(hubs, r.Hub)
		if r.Hub == "from-c" {
			if !slices.Equal(r.Path, []string{"lab-a", "lab-c", "from-c"}) || r.Version != "v9" || r.Epoch != 7 || !slices.Equal(r.Groups, []string{"g"}) {
				t.Fatalf("from-c = %+v", r)
			}
		}
	}
	if !slices.Equal(hubs, []string{"from-c"}) {
		t.Fatalf("to lab-b: %v, want only from-c (from-b is split horizon, deep is too long)", hubs)
	}

	toC := tb.announce("lab-c")
	hubs = nil
	for _, r := range toC[1:] {
		hubs = append(hubs, r.Hub)
	}
	if !slices.Equal(hubs, []string{"from-b"}) {
		t.Fatalf("to lab-c: %v", hubs)
	}

	// What was learned is not changed by announcing.
	if _, r, _ := tb.lookup("from-c"); !slices.Equal(r.Path, []string{"lab-c", "from-c"}) {
		t.Fatalf("stored path changed: %v", r.Path)
	}
	// What was announced is the receiver's own copy.
	toB[1].Path[0] = "mutated"
	if _, r, _ := tb.lookup("from-c"); r.Path[0] != "lab-c" {
		t.Fatalf("announce shares memory with the table")
	}
}

func TestAnnounceBestRoutePerHubAndID(t *testing.T) {
	tb := newTable("lab-a", id(100))
	tb.learn("lab-b", []Route{route("x", id(1), "lab-b", "m", "x")}, true)
	tb.learn("lab-c", []Route{route("x", id(1), "lab-c", "x")}, true)
	tb.learn("lab-d", []Route{route("y", id(2), "lab-d", "y")}, true)
	ann := tb.announce("lab-e")
	var got []string
	for _, r := range ann[1:] {
		got = append(got, fmt.Sprintf("%s/%v", r.Hub, r.Path))
	}
	want := []string{"x/[lab-a lab-c x]", "y/[lab-a lab-d y]"}
	if !slices.Equal(got, want) {
		t.Fatalf("announced %v, want %v", got, want)
	}
}

func TestFullReplacesAdjRIBIn(t *testing.T) {
	tb := newTable("lab-a", id(100))
	tb.learn("lab-b", []Route{route("x", id(1), "lab-b", "x")}, true)
	tb.learn("lab-b", []Route{route("y", id(2), "lab-b", "y")}, true)
	mustCode(t, errOf(tb.lookup("x")), "mesh_unreachable")
	if _, _, err := tb.lookup("y"); err != nil {
		t.Fatal(err)
	}
	tb.learn("lab-b", []Route{route("z", id(3), "lab-b", "z")}, false)
	for _, h := range []string{"y", "z"} {
		if _, _, err := tb.lookup(h); err != nil {
			t.Fatalf("%s: %v", h, err)
		}
	}
	// A partial update replaces a route with the same hub and ID.
	tb.learn("lab-b", []Route{route("y", id(2), "lab-b", "m", "y")}, false)
	if _, r, _ := tb.lookup("y"); len(r.Path) != 3 {
		t.Fatalf("path = %v", r.Path)
	}
}

func TestLearnCopiesRoutes(t *testing.T) {
	tb := newTable("lab-a", id(100))
	r := route("x", id(1), "lab-b", "x")
	r.Groups = []string{"g"}
	tb.learn("lab-b", []Route{r}, true)
	r.Path[0] = "mutated"
	r.Groups[0] = "mutated"
	_, got, err := tb.lookup("x")
	if err != nil || got.Path[0] != "lab-b" || got.Groups[0] != "g" {
		t.Fatalf("table shares memory with the caller: %+v, %v", got, err)
	}
}

func TestSetSelfReoriginates(t *testing.T) {
	tb := newTable("lab-a", id(100))
	tb.setOrigin([]string{"core"}, "v1", 5)
	tb.learn("lab-b", []Route{
		route("x", id(1), "lab-b", "lab-new", "x"),
		route("y", id(2), "lab-b", "y"),
		route("z", id(110), "lab-b", "z"),
	}, true)
	tb.SetSelf("lab-new", id(110))

	mustCode(t, errOf(tb.lookup("x")), "mesh_unreachable")
	mustCode(t, errOf(tb.lookup("z")), "mesh_unreachable")
	if next, _, err := tb.lookup("y"); err != nil || next != "lab-b" {
		t.Fatalf("y: next = %q, err = %v", next, err)
	}
	ann := tb.announce("lab-c")
	o := ann[0]
	if o.Hub != "lab-new" || o.ID != id(110) || !slices.Equal(o.Path, []string{"lab-new"}) ||
		!slices.Equal(o.Groups, []string{"core"}) || o.Version != "v1" || o.Epoch != 5 {
		t.Fatalf("origin after SetSelf = %+v", o)
	}
	for _, r := range ann[1:] {
		if r.Hub == "x" || r.Hub == "z" {
			t.Fatalf("announced a dropped route: %+v", r)
		}
		if r.Path[0] != "lab-new" {
			t.Fatalf("path not prepended with the new name: %v", r.Path)
		}
	}
	// The new name loops from now on.
	if n := tb.learn("lab-b", []Route{route("x", id(1), "lab-b", "lab-new", "x")}, false); n != 1 {
		t.Fatalf("dropped = %d, want 1", n)
	}
	// The old name is an ordinary hub name again.
	if n := tb.learn("lab-b", []Route{route("w", id(4), "lab-b", "lab-a", "w")}, false); n != 0 {
		t.Fatalf("old name dropped = %d", n)
	}
}

func TestConcurrentUse(t *testing.T) {
	tb := newTable("lab-a", id(100))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			tb.learn("lab-b", []Route{route("x", id(1), "lab-b", "x")}, true)
			tb.withdraw("lab-b", []string{"x"})
		}
	}()
	for i := 0; i < 200; i++ {
		tb.announce("lab-c")
		tb.hubs()
		tb.lookup("x")
		tb.SetSelf("lab-a", id(100))
	}
	<-done
}

func TestErrors(t *testing.T) {
	cases := []struct {
		err  *Error
		code string
		msg  string
	}{
		{unreachable("lab-x"), "mesh_unreachable", `hub "lab-x" is unreachable`},
		{busy("lab-x"), "mesh_busy", `too many requests on the link to "lab-x"; try again`},
		{loop("lab-x"), "mesh_loop", `request loop through "lab-x"`},
		{conflict("dup", []Claim{{ID: id(1), Via: "n1"}, {ID: id(2), Via: "n2"}}), "mesh_conflict",
			fmt.Sprintf(`two hubs are called "dup" (ID %s via n1; ID %s via n2); one of them must be renamed`, id(1)[:8], id(2)[:8])},
	}
	for _, c := range cases {
		if c.err.MeshCode() != c.code || c.err.Error() != c.msg || c.err.Code != c.code {
			t.Errorf("got %q %q, want %q %q", c.err.MeshCode(), c.err.Error(), c.code, c.msg)
		}
	}
	if e := unreachable("lab-x"); e.Hub != "lab-x" {
		t.Errorf("Hub = %q", e.Hub)
	}
}

func TestNoRouteAnnouncedBackToAHubOnItsPath(t *testing.T) {
	for name, links := range map[string]map[string][]string{
		"square":   adjacency(pair("a", "b"), pair("b", "c"), pair("c", "d"), pair("d", "a")),
		"triangle": adjacency(pair("a", "b"), pair("b", "c"), pair("a", "c")),
		"ring of 6": adjacency(pair("a", "b"), pair("b", "c"), pair("c", "d"), pair("d", "e"),
			pair("e", "f"), pair("f", "a")),
	} {
		t.Run(name, func(t *testing.T) {
			var names []string
			for n := range links {
				names = append(names, n)
			}
			tables := newTables(names...)
			converge(t, links, tables)
			for from, tos := range links {
				for _, to := range tos {
					for _, r := range tables[from].announce(to) {
						if slices.Contains(r.Path[1:], to) {
							t.Errorf("%s announced %s to %s although %s is on its path %v", from, r.Hub, to, to, r.Path)
						}
					}
					if n := tables[to].learn(from, tables[from].announce(to), true); n != 0 {
						t.Errorf("%s dropped %d routes of a healthy neighbour %s", to, n, from)
					}
				}
			}
		})
	}
}

func TestAnnounceSkipsRoutesThroughReceiver(t *testing.T) {
	tb := newTable("lab-a", id(100))
	tb.learn("lab-c", []Route{route("x", id(1), "lab-c", "lab-b", "x")}, true)
	tb.learn("lab-d", []Route{route("y", id(2), "lab-d", "y")}, true)
	var hubs []string
	for _, r := range tb.announce("lab-b")[1:] {
		hubs = append(hubs, r.Hub)
	}
	if !slices.Equal(hubs, []string{"y"}) {
		t.Fatalf("to lab-b: %v, want only y (x passes lab-b)", hubs)
	}
	// The receiver would have dropped it as a loop; check that it is
	// what the filter prevents.
	rb := newTable("lab-b", id(101))
	if n := rb.learn("lab-a", tb.announce("lab-b"), true); n != 0 {
		t.Fatalf("lab-b dropped %d", n)
	}
	hubs = nil
	for _, r := range tb.announce("lab-d")[1:] {
		hubs = append(hubs, r.Hub)
	}
	if !slices.Equal(hubs, []string{"x"}) {
		t.Fatalf("to lab-d: %v", hubs)
	}
}
