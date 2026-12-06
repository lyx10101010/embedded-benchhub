package mesh

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

func TestDirectoryTravelsWithTheRoute(t *testing.T) {
	ts := newTables("a", "b", "c")
	users := []User{{"zed", "agent"}, {"ada", "human"}}
	renames := []config.UserRename{{Seq: 1, From: "bob", To: "ada"}}
	if !ts["c"].setDirectory(users, renames) {
		t.Fatal("the first directory is no change")
	}
	if ts["c"].setDirectory(users, renames) {
		t.Fatal("the same directory is a change")
	}
	converge(t, adjacency(pair("a", "b"), pair("b", "c")), ts)
	var got directory
	for _, d := range ts["a"].directory() {
		if d.r.Hub == "c" {
			got = d
		}
	}
	if got.via != "b" || got.conflict {
		t.Fatalf("c reached via %q, conflict %v", got.via, got.conflict)
	}
	want := []User{{"ada", "human"}, {"zed", "agent"}}
	if !slices.Equal(got.r.Users, want) || !slices.Equal(got.r.Renames, renames) {
		t.Fatalf("a sees c's users %+v renames %+v", got.r.Users, got.r.Renames)
	}
	// b has no directory: its route lists none, which is not an empty one.
	for _, d := range ts["a"].directory() {
		if d.r.Hub == "b" && d.r.Users != nil {
			t.Fatalf("b lists %+v", d.r.Users)
		}
	}
}

func TestDirectoryFromANeighbourIsCleaned(t *testing.T) {
	tb := newTable("a", id(1))
	var many []User
	for i := range MaxUsers + 50 {
		many = append(many, User{Name: fmt.Sprintf("u%03d", i), Kind: "human"})
	}
	bad := []User{{"Bad Name", "human"}, {"ok", "robot"}, {"", "human"}, {strings.Repeat("x", 40), "human"}, {"dup", "human"}, {"dup", "agent"}}
	var renames []config.UserRename
	for i := range 100 {
		renames = append(renames, config.UserRename{Seq: int64(i + 1), From: "a", To: "b"})
	}
	renames = append(renames, config.UserRename{Seq: 500, From: "a", To: "a"}, config.UserRename{Seq: 501, From: "a", To: "Bad"})
	r1 := route("b", id(2), "b")
	r1.Users = append(bad, many...)
	r1.Renames = renames
	r2 := route("c", id(3), "b", "c")
	r2.Users = []User{{"Nope", "human"}}
	if dropped := tb.learn("b", []Route{r1, r2}, true); dropped != 0 {
		t.Fatalf("a bad directory dropped %d routes: the hub must stay reachable", dropped)
	}
	for _, d := range tb.directory() {
		switch d.r.Hub {
		case "b":
			us := d.r.Users
			if len(us) != MaxUsers-1 {
				t.Fatalf("kept %d users", len(us))
			}
			if us[0] != (User{"dup", "human"}) || slices.ContainsFunc(us, func(u User) bool { return u.Kind == "robot" || u.Name == "Bad Name" }) {
				t.Fatalf("bad users kept: %+v", us[:3])
			}
			rs := d.r.Renames
			if len(rs) != config.MaxRenames || rs[len(rs)-1].Seq != 100 {
				t.Fatalf("kept %d renames ending %+v", len(rs), rs[len(rs)-1])
			}
		case "c":
			if d.r.Users == nil || len(d.r.Users) != 0 {
				t.Fatalf("c lists %+v; want an empty list", d.r.Users)
			}
		}
	}
}

func TestDirectoriesFitInAnAnnouncement(t *testing.T) {
	var big []User
	for i := range MaxUsers {
		big = append(big, User{Name: fmt.Sprintf("%s%03d", strings.Repeat("u", 28), i), Kind: "human"})
	}
	tb := newTable("a", id(1))
	tb.setDirectory(big, nil)
	var rs []Route
	for i := range 30 {
		hops := []string{"b"}
		for j := range i % 5 {
			hops = append(hops, fmt.Sprintf("x%d-%d", i, j))
		}
		hops = append(hops, fmt.Sprintf("h%02d", i))
		r := route(fmt.Sprintf("h%02d", i), id(10+i), hops...)
		r.Users = big
		rs = append(rs, r)
	}
	tb.learn("b", rs, true)
	out := tb.announce("z")
	b, _ := json.Marshal(routesMsg{Type: "routes", Full: true, Routes: out})
	if len(b) > maxControlLine*7/8 {
		t.Fatalf("announcement of %d bytes", len(b))
	}
	if len(out) != 31 || out[0].Users == nil {
		t.Fatalf("%d routes; own directory kept: %v", len(out), out[0].Users != nil)
	}
	// The nearest hubs keep theirs; the farthest lose theirs first.
	longestKept, shortestStripped := 0, MaxPath
	for _, r := range out[1:] {
		if r.Users != nil {
			longestKept = max(longestKept, len(r.Path))
		} else {
			shortestStripped = min(shortestStripped, len(r.Path))
		}
	}
	if shortestStripped == MaxPath || longestKept > shortestStripped {
		t.Fatalf("kept up to %d hops, stripped from %d", longestKept, shortestStripped)
	}
}

func TestOlderHubsRouteHasNoDirectory(t *testing.T) {
	// What a hub before directories sends: no users or renames fields.
	raw := `{"type":"routes","full":true,"routes":[{"hub":"b","id":"` + id(2) + `","path":["b"],"epoch":1}]}`
	var m controlMsg
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	tb := newTable("a", id(1))
	if dropped := tb.learn("b", m.Routes, true); dropped != 0 {
		t.Fatal("dropped")
	}
	d := tb.directory()
	if len(d) != 1 || d[0].r.Users != nil || d[0].r.Renames != nil {
		t.Fatalf("%+v", d)
	}
	// And a route without a directory says nothing of one.
	b, _ := json.Marshal(route("b", id(2), "b"))
	if strings.Contains(string(b), "users") || strings.Contains(string(b), "renames") {
		t.Fatalf("%s", b)
	}
}
