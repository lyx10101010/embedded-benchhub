package config

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// grantUsers lists the users of a board's grants.
func grantUsers(c *Config, board string) []string {
	var out []string
	for _, t := range c.Targets {
		if t.Name == board && t.Access != nil {
			for _, g := range t.Access.Grants {
				out = append(out, g.User)
			}
		}
	}
	return out
}

// followCfg is a hub-a with grants to users of hub-b and hub-c.
func followCfg(t *testing.T) *Config {
	t.Helper()
	c, err := load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	c.Mesh = &Mesh{Name: "hub-a"}
	c.Targets[0].Access = &Access{Grants: []Grant{
		{User: "alice@hub-b", Level: "operate"},
		{User: "bob@hub-b", Level: "view"},
		{User: "alice@*", Level: "view"},
		{User: "alice", Level: "manage"},
		{User: "carol@hub-c", Level: "view"},
	}}
	return c
}

func TestRenameUserIsRecorded(t *testing.T) {
	c, err := load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RenameUser("alice", "alicia"); err != nil {
		t.Fatal(err)
	}
	c.Mesh = &Mesh{Name: "hub-a"}
	for i := range MaxRenames + 3 {
		from, to := "alicia", "alice"
		if i%2 == 1 {
			from, to = to, from
		}
		if err := c.RenameUser(from, to); err != nil {
			t.Fatal(err)
		}
	}
	rs := c.Mesh.Renames
	if len(rs) != MaxRenames || rs[0].Seq != 4 || rs[len(rs)-1].Seq != MaxRenames+3 {
		t.Fatalf("kept %d renames, seq %d..%d", len(rs), rs[0].Seq, rs[len(rs)-1].Seq)
	}
	if err := c.CheckMesh(); err != nil {
		t.Fatal(err)
	}
	// Renaming to the same name, or a refused rename, records nothing.
	before := len(c.Mesh.Renames)
	cur := c.Users[0].Name
	if err := c.RenameUser(cur, cur); err != nil {
		t.Fatal(err)
	}
	if err := c.RenameUser(cur, "agent-x"); err == nil {
		t.Fatal("rename to a taken name allowed")
	}
	if len(c.Mesh.Renames) != before || c.Mesh.Renames[before-1].Seq != MaxRenames+3 {
		t.Fatalf("renames changed: %+v", c.Mesh.Renames[before-1])
	}
}

func TestBadFollowStateRefused(t *testing.T) {
	for _, m := range []Mesh{
		{Renames: []UserRename{{Seq: 0, From: "a", To: "b"}}},
		{Renames: []UserRename{{Seq: 1, From: "a", To: "a"}}},
		{Renames: []UserRename{{Seq: 1, From: "a", To: "Bad Name"}}},
		{Renames: []UserRename{{Seq: 2, From: "a", To: "b"}, {Seq: 2, From: "b", To: "c"}}},
		{Applied: map[string]int64{"hub-b": 1}},
		{Applied: map[string]int64{idB: -1}},
		{KnownHubs: map[string]string{"x": "hub-b"}},
		{KnownHubs: map[string]string{idB: "Hub B"}},
		{Renames: []UserRename{{Seq: MaxRenameSeq + 1, From: "a", To: "b"}}},
		{SeenVersions: map[string]int64{"hub-b": 1}},
		{SeenVersions: map[string]int64{idB: -1}},
		{DirectoryVersion: -1},
	} {
		c := &Config{Mesh: &m}
		if err := c.CheckMesh(); err == nil {
			t.Errorf("%+v accepted", m)
		}
	}
}

func TestCleanRenames(t *testing.T) {
	in := []UserRename{
		{Seq: 3, From: "b", To: "c"},
		{Seq: 1, From: "a", To: "b"},
		{Seq: 1, From: "x", To: "y"},
		{Seq: -1, From: "a", To: "b"},
		{Seq: 4, From: "a", To: "a"},
		{Seq: 5, From: "../x", To: "a"},
	}
	got := CleanRenames(in)
	if len(got) != 2 || got[0] != (UserRename{1, "a", "b"}) || got[1].Seq != 3 {
		t.Fatalf("%+v", got)
	}
	var many []UserRename
	for i := range 100 {
		many = append(many, UserRename{Seq: int64(i + 1), From: "a", To: "b"})
	}
	if got := CleanRenames(many); len(got) != MaxRenames || got[0].Seq != 37 {
		t.Fatalf("kept %d from seq %d", len(got), got[0].Seq)
	}
}

func TestFollowUserRenames(t *testing.T) {
	c := followCfg(t)
	hubB := ReachedHub{ID: idB, Name: "hub-b", Renames: []UserRename{{Seq: 7, From: "x", To: "y"}}}
	// First seen: the renames so far happened before this hub followed.
	notes, _, changed := c.FollowHubs([]ReachedHub{hubB}, nil)
	if !changed || len(notes) != 0 || c.Mesh.Applied[idB] != 7 || c.Mesh.KnownHubs[idB] != "hub-b" {
		t.Fatalf("first seen: %v %v %+v", notes, changed, c.Mesh)
	}
	if notes, _, changed := c.FollowHubs([]ReachedHub{hubB}, nil); changed || notes != nil {
		t.Fatalf("again: %v %v", notes, changed)
	}
	// A swap: alice -> tmp, bob -> alice, tmp -> bob.
	hubB.Renames = append(hubB.Renames,
		UserRename{Seq: 8, From: "alice", To: "tmp"},
		UserRename{Seq: 9, From: "bob", To: "alice"},
		UserRename{Seq: 10, From: "tmp", To: "bob"})
	notes, _, changed = c.FollowHubs([]ReachedHub{hubB}, nil)
	if !changed || len(notes) != 3 {
		t.Fatalf("swap: %v %v", notes, changed)
	}
	got := grantUsers(c, "b1")
	want := []string{"bob@hub-b", "alice@hub-b", "alice@*", "alice", "carol@hub-c"}
	if !slices.Equal(got, want) {
		t.Fatalf("after the swap: %v", got)
	}
	if g := c.Targets[0].Access.Grants; g[0].Level != "operate" || g[1].Level != "view" {
		t.Fatalf("levels did not follow: %+v", g)
	}
	if c.Mesh.Applied[idB] != 10 {
		t.Fatalf("applied %d", c.Mesh.Applied[idB])
	}
	for i := range c.Targets {
		if err := c.CheckAccess(&c.Targets[i]); err != nil {
			t.Fatal(err)
		}
	}
	// Away for more than MaxRenames: what is still listed is applied,
	// and the gap is said.
	var rs []UserRename
	for i := range MaxRenames {
		rs = append(rs, UserRename{Seq: int64(100 + i), From: "q", To: "r"})
	}
	rs[len(rs)-1] = UserRename{Seq: int64(100 + MaxRenames - 1), From: "bob", To: "robert"}
	hubB.Renames = rs
	notes, _, _ = c.FollowHubs([]ReachedHub{hubB}, nil)
	if len(notes) != 2 || !strings.Contains(notes[0], "may name old users") || grantUsers(c, "b1")[0] != "robert@hub-b" {
		t.Fatalf("gap: %v %v", notes, grantUsers(c, "b1"))
	}
}

func TestFollowRenameDropsStaleGrant(t *testing.T) {
	c := followCfg(t)
	c.Targets[0].Access.Grants = append(c.Targets[0].Access.Grants, Grant{User: "alicia@hub-b", Level: "manage"})
	hubB := ReachedHub{ID: idB, Name: "hub-b"}
	c.FollowHubs([]ReachedHub{hubB}, nil)
	hubB.Renames = []UserRename{{Seq: 1, From: "alice", To: "alicia"}}
	c.FollowHubs([]ReachedHub{hubB}, nil)
	n := 0
	for _, g := range c.Targets[0].Access.Grants {
		if g.User == "alicia@hub-b" {
			n++
			if g.Level != "operate" {
				t.Fatalf("the stale grant won: %+v", g)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d grants for alicia@hub-b", n)
	}
}

func TestFollowHubRename(t *testing.T) {
	c := followCfg(t)
	c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-b"}, {ID: idC, Name: "hub-c"}}, nil)
	notes, _, changed := c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-z"}, {ID: idC, Name: "hub-c"}}, nil)
	if !changed || len(notes) != 2 || !strings.Contains(notes[0], "hub-b is now called hub-z") {
		t.Fatalf("%v %v", notes, changed)
	}
	want := []string{"alice@hub-z", "bob@hub-z", "alice@*", "alice", "carol@hub-c"}
	if got := grantUsers(c, "b1"); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	if c.Mesh.KnownHubs[idB] != "hub-z" {
		t.Fatalf("known %+v", c.Mesh.KnownHubs)
	}
}

func TestFollowOnlyHubsGrantsName(t *testing.T) {
	c := followCfg(t)
	idD := "dddddddddddddddddddddddddddddddd"
	c.FollowHubs([]ReachedHub{{ID: idD, Name: "hub-d", Renames: []UserRename{{Seq: 3, From: "a", To: "b"}}}}, nil)
	if _, ok := c.Mesh.KnownHubs[idD]; ok {
		t.Fatalf("a hub no grant names was remembered: %+v", c.Mesh)
	}
	// A hub that a grant no longer names is forgotten.
	c.FollowHubs([]ReachedHub{{ID: idC, Name: "hub-c"}}, nil)
	c.Targets[0].Access.Grants = c.Targets[0].Access.Grants[:4]
	c.FollowHubs([]ReachedHub{{ID: idC, Name: "hub-c"}}, nil)
	if len(c.Mesh.KnownHubs) != 0 || len(c.Mesh.Applied) != 0 {
		t.Fatalf("hub-c kept: %+v", c.Mesh)
	}
	// This hub's own name, from a hub in conflict with it, is skipped.
	c.Targets[0].Access.Grants = append(c.Targets[0].Access.Grants, Grant{User: "x@hub-b", Level: "view"})
	c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-b"}}, nil)
	c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-a"}}, nil)
	if got := grantUsers(c, "b1"); !slices.Contains(got, "x@hub-b") {
		t.Fatalf("moved to this hub's name: %v", got)
	}
}

func TestRenameSeqCannotOverflow(t *testing.T) {
	c, err := load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	c.Mesh = &Mesh{Name: "hub-a", Renames: []UserRename{{Seq: MaxRenameSeq, From: "x", To: "y"}}}
	if err := c.CheckMesh(); err != nil {
		t.Fatalf("the largest seq refused: %v", err)
	}
	err = c.RenameUser("alice", "alicia")
	if err == nil || !strings.Contains(err.Error(), "remove its entries") {
		t.Fatalf("rename past the largest seq: %v", err)
	}
	if c.Users[0].Name != "alice" || len(c.Mesh.Renames) != 1 {
		t.Fatalf("the refused rename changed the config: %+v %+v", c.Users[0], c.Mesh.Renames)
	}
	if err := c.CheckMesh(); err != nil {
		t.Fatal(err)
	}
	if got := CleanRenames([]UserRename{{Seq: MaxRenameSeq + 1, From: "a", To: "b"}}); len(got) != 0 {
		t.Fatalf("a seq past the largest was taken: %+v", got)
	}
}

func TestSaveAdvancesDirectoryVersion(t *testing.T) {
	c, err := load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	c.Mesh = &Mesh{Name: "hub-a", DirectoryVersion: 1 << 60}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if c.Mesh.DirectoryVersion != 1<<60+1 {
		t.Fatalf("version %d after a save", c.Mesh.DirectoryVersion)
	}
	back, err := Load(c.Path)
	if err != nil {
		t.Fatal(err)
	}
	if back.Mesh.DirectoryVersion != c.Mesh.DirectoryVersion {
		t.Fatalf("saved %d, loaded %d", c.Mesh.DirectoryVersion, back.Mesh.DirectoryVersion)
	}
	// From 0 it starts at the clock, so a file that lost it still grows.
	c.Mesh.DirectoryVersion = 0
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if c.Mesh.DirectoryVersion < 1_700_000_000_000 {
		t.Fatalf("version %d", c.Mesh.DirectoryVersion)
	}
}

func TestFollowIgnoresALowerSeq(t *testing.T) {
	c := followCfg(t)
	hubB := ReachedHub{ID: idB, Name: "hub-b", Version: 5, Renames: []UserRename{{Seq: 10, From: "x", To: "y"}}}
	c.FollowHubs([]ReachedHub{hubB}, nil)
	// An older list, or one emptied: applied stays.
	for _, rs := range [][]UserRename{nil, {{Seq: 4, From: "alice", To: "zed"}}} {
		hubB.Renames = rs
		notes, _, changed := c.FollowHubs([]ReachedHub{hubB}, nil)
		if changed || notes != nil || c.Mesh.Applied[idB] != 10 {
			t.Fatalf("lower seq %+v: %v %v applied %d", rs, notes, changed, c.Mesh.Applied[idB])
		}
	}
	// So the next rename moves only itself, not seq 4 again.
	hubB.Renames = []UserRename{{Seq: 4, From: "alice", To: "zed"}, {Seq: 11, From: "bob", To: "rob"}}
	notes, _, _ := c.FollowHubs([]ReachedHub{hubB}, nil)
	got := grantUsers(c, "b1")
	if len(notes) != 1 || got[0] != "alice@hub-b" || got[1] != "rob@hub-b" || c.Mesh.Applied[idB] != 11 {
		t.Fatalf("%v %v", notes, got)
	}
}

func TestFollowIgnoresAnOlderDirectory(t *testing.T) {
	c := followCfg(t)
	c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-b", Version: 5}}, nil)
	c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-z", Version: 9}}, nil)
	if c.Mesh.KnownHubs[idB] != "hub-z" || c.Mesh.SeenVersions[idB] != 9 {
		t.Fatalf("%+v", c.Mesh)
	}
	// The directory of version 5 sent again does not move the grants
	// back.
	notes, _, changed := c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-b", Version: 5}}, nil)
	if changed || notes != nil || grantUsers(c, "b1")[0] != "alice@hub-z" {
		t.Fatalf("older directory: %v %v %v", notes, changed, grantUsers(c, "b1"))
	}
	// A newer one that changes nothing is not saved for its version.
	if _, _, changed := c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-z", Version: 12}}, nil); changed {
		t.Fatal("a newer version alone changed the config")
	}
}

// reinstallCfg is hub-a after lab-b was set up again: the old machine
// (idB) was known as hub-b, and the new one (idC) took over the name, so
// carol@hub-b is for idC's carol.
func reinstallCfg(t *testing.T) *Config {
	c := followCfg(t)
	c.Targets[0].Access.Grants = []Grant{{User: "carol@hub-b", Level: "manage"}}
	// Both are known by hub-b, as a file of an earlier version may say;
	// this version takes on no new ID under a name another one is known
	// by.
	c.Mesh.KnownHubs = map[string]string{idB: "hub-b", idC: "hub-b"}
	c.Mesh.Applied = map[string]int64{idB: 0, idC: 0}
	return c
}

func TestFollowSkipsAReinstalledHub(t *testing.T) {
	// The old machine comes back as hub-old, with the new one reached or
	// not: the grants stay with the name, and the skip is said.
	for _, routed := range [][]RoutedName{
		{{idB, "hub-old"}, {idC, "hub-b"}},
		{{idB, "hub-old"}},
	} {
		c := reinstallCfg(t)
		notes, skipped, changed := c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-old"}}, routed)
		if notes != nil || changed || len(skipped) != 1 || !strings.Contains(skipped[0], "not moved") {
			t.Fatalf("%v: %v %v %v", routed, notes, skipped, changed)
		}
		if got := grantUsers(c, "b1"); !slices.Equal(got, []string{"carol@hub-b"}) {
			t.Fatalf("%v: grants %v", routed, got)
		}
		if c.Mesh.KnownHubs[idB] != "hub-b" {
			t.Fatalf("the skipped hub's known name changed: %+v", c.Mesh.KnownHubs)
		}
	}
	// A hub not known before, reached under the old name, holds it too.
	c := followCfg(t)
	c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-b"}}, []RoutedName{{idB, "hub-b"}})
	idD := "dddddddddddddddddddddddddddddddd"
	_, skipped, _ := c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-old"}}, []RoutedName{{idB, "hub-old"}, {idD, "hub-b"}})
	if len(skipped) != 2 || !strings.Contains(skipped[0], "not moved") || grantUsers(c, "b1")[0] != "alice@hub-b" {
		t.Fatalf("%v %v", skipped, grantUsers(c, "b1"))
	}
	// And it is not taken on under the name idB is still known by.
	if _, ok := c.Mesh.KnownHubs[idD]; ok || !strings.Contains(skipped[1], "calls itself hub-b") {
		t.Fatalf("%v %+v", skipped, c.Mesh.KnownHubs)
	}
}

func TestFollowChainedHubRenames(t *testing.T) {
	setup := func() *Config {
		c := followCfg(t)
		c.Targets[0].Access.Grants = []Grant{
			{User: "x@hub-b", Level: "view"},
			{User: "x@hub-c", Level: "operate"},
			{User: "y@hub-c", Level: "view"},
		}
		c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-b"}, {ID: idC, Name: "hub-c"}}, []RoutedName{{idB, "hub-b"}, {idC, "hub-c"}})
		return c
	}
	levels := func(c *Config) map[string]string {
		out := map[string]string{}
		for _, g := range c.Targets[0].Access.Grants {
			out[g.User] = g.Level
		}
		return out
	}
	// hub-c became hub-d, then hub-b became hub-c, while hub-a was away.
	c := setup()
	notes, skipped, _ := c.FollowHubs(
		[]ReachedHub{{ID: idB, Name: "hub-c"}, {ID: idC, Name: "hub-d"}},
		[]RoutedName{{idB, "hub-c"}, {idC, "hub-d"}})
	want := map[string]string{"x@hub-c": "view", "x@hub-d": "operate", "y@hub-d": "view"}
	if got := levels(c); len(skipped) != 0 || len(notes) != 3 || !maps.Equal(got, want) {
		t.Fatalf("chain: %v %v %v", got, notes, skipped)
	}
	if c.Mesh.KnownHubs[idB] != "hub-c" || c.Mesh.KnownHubs[idC] != "hub-d" {
		t.Fatalf("%+v", c.Mesh.KnownHubs)
	}
	// A swap.
	c = setup()
	c.FollowHubs(
		[]ReachedHub{{ID: idB, Name: "hub-c"}, {ID: idC, Name: "hub-b"}},
		[]RoutedName{{idB, "hub-c"}, {idC, "hub-b"}})
	want = map[string]string{"x@hub-c": "view", "x@hub-b": "operate", "y@hub-b": "view"}
	if got := levels(c); !maps.Equal(got, want) {
		t.Fatalf("swap: %v", got)
	}
	// hub-b renamed to hub-c while hub-c still has that name: nothing
	// merges.
	c = setup()
	notes, skipped, _ = c.FollowHubs(
		[]ReachedHub{{ID: idB, Name: "hub-c"}, {ID: idC, Name: "hub-c"}},
		[]RoutedName{{idB, "hub-c"}, {idC, "hub-c"}})
	want = map[string]string{"x@hub-b": "view", "x@hub-c": "operate", "y@hub-c": "view"}
	if got := levels(c); len(skipped) != 1 || notes != nil || !maps.Equal(got, want) {
		t.Fatalf("into a taken name: %v %v %v", got, notes, skipped)
	}
	// The same while hub-c is away: its known name still counts.
	c = setup()
	_, skipped, _ = c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-c"}}, []RoutedName{{idB, "hub-c"}})
	if got := levels(c); len(skipped) != 1 || got["x@hub-b"] != "view" {
		t.Fatalf("into an away hub's name: %v %v", got, skipped)
	}
}

func TestFollowRefusesANewIDUnderAKnownName(t *testing.T) {
	c := followCfg(t)
	c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-b", Version: 1}}, []RoutedName{{idB, "hub-b"}})
	if c.Mesh.KnownHubs[idB] != "hub-b" {
		t.Fatalf("%+v", c.Mesh.KnownHubs)
	}
	// hub-b is away; a neighbour signs a directory for a key of its own
	// under hub-b, then renames alice to mallory there.
	idF := "ffffffffffffffffffffffffffffffff"
	_, skipped, _ := c.FollowHubs([]ReachedHub{{ID: idF, Name: "hub-b", Version: 1}}, []RoutedName{{idF, "hub-b"}})
	if _, ok := c.Mesh.KnownHubs[idF]; ok || len(skipped) != 1 || !strings.Contains(skipped[0], "hub-b") {
		t.Fatalf("the new ID was taken on: %+v %v", c.Mesh.KnownHubs, skipped)
	}
	f := ReachedHub{ID: idF, Name: "hub-b", Version: 2, Renames: []UserRename{{Seq: 1, From: "alice", To: "mallory"}}}
	notes, skipped, _ := c.FollowHubs([]ReachedHub{f}, []RoutedName{{idF, "hub-b"}})
	if notes != nil || len(skipped) != 1 || grantUsers(c, "b1")[0] != "alice@hub-b" {
		t.Fatalf("the impostor renamed a user: %v %v %v", notes, skipped, grantUsers(c, "b1"))
	}
	// Nor can it move the grants away.
	f.Name, f.Version = "hub-evil", 3
	if notes, _, _ := c.FollowHubs([]ReachedHub{f}, []RoutedName{{idF, "hub-evil"}}); notes != nil || grantUsers(c, "b1")[0] != "alice@hub-b" {
		t.Fatalf("the impostor moved the grants: %v %v", notes, grantUsers(c, "b1"))
	}
}

func TestFollowRefusesANewIDUnderAnOlderHubsName(t *testing.T) {
	c := followCfg(t)
	// hub-b is of an older version: reached, but it signs nothing.
	if _, _, changed := c.FollowHubs(nil, []RoutedName{{idB, "hub-b"}}); !changed || c.Mesh.KnownHubs[idB] != "hub-b" {
		t.Fatalf("the older hub was not remembered: %+v", c.Mesh.KnownHubs)
	}
	if _, ok := c.Mesh.Applied[idB]; ok {
		t.Fatalf("the older hub follows something: %+v", c.Mesh)
	}
	idF := "ffffffffffffffffffffffffffffffff"
	f := ReachedHub{ID: idF, Name: "hub-b", Version: 1}
	c.FollowHubs([]ReachedHub{f}, []RoutedName{{idF, "hub-b"}})
	f.Version, f.Renames = 2, []UserRename{{Seq: 1, From: "alice", To: "mallory"}}
	notes, skipped, _ := c.FollowHubs([]ReachedHub{f}, []RoutedName{{idF, "hub-b"}})
	if notes != nil || len(skipped) != 1 || grantUsers(c, "b1")[0] != "alice@hub-b" {
		t.Fatalf("%v %v %v", notes, skipped, grantUsers(c, "b1"))
	}
	// The older hub coming back under another name moves nothing.
	if notes, _, _ := c.FollowHubs(nil, []RoutedName{{idB, "hub-z"}}); notes != nil || c.Mesh.KnownHubs[idB] != "hub-b" {
		t.Fatalf("an unsigned name moved grants: %v %+v", notes, c.Mesh.KnownHubs)
	}
}

func TestForgetHubLetsANewIDTakeTheName(t *testing.T) {
	c := followCfg(t)
	c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-b", Version: 1}}, nil)
	idF := "ffffffffffffffffffffffffffffffff"
	f := ReachedHub{ID: idF, Name: "hub-b", Version: 1}
	if _, skipped, _ := c.FollowHubs([]ReachedHub{f}, nil); len(skipped) != 1 {
		t.Fatalf("%v", skipped)
	}
	for _, bad := range []string{"", "hub-x", "Hub_B"} {
		if _, err := c.ForgetHub(bad); err == nil {
			t.Fatalf("forgot %q", bad)
		}
	}
	ids, err := c.ForgetHub("hub-b")
	if err != nil || !slices.Equal(ids, []string{idB}) || len(c.Mesh.KnownHubs) != 0 || len(c.Mesh.Applied) != 0 || len(c.Mesh.SeenVersions) != 0 {
		t.Fatalf("%v %v %+v", ids, err, c.Mesh)
	}
	if _, skipped, _ := c.FollowHubs([]ReachedHub{f}, nil); len(skipped) != 0 || c.Mesh.KnownHubs[idF] != "hub-b" {
		t.Fatalf("%v %+v", skipped, c.Mesh.KnownHubs)
	}
	// By ID, in any spelling a person writes.
	if _, err := c.ForgetHub(FormatHubID(idF)); err != nil || len(c.Mesh.KnownHubs) != 0 {
		t.Fatalf("%v %+v", err, c.Mesh.KnownHubs)
	}
}

func TestFollowHandMovedGrantsClearTheSkip(t *testing.T) {
	c := reinstallCfg(t) // known {idB: hub-b, idC: hub-b}, grant carol@hub-b
	if _, skipped, _ := c.FollowHubs([]ReachedHub{{ID: idC, Name: "hub-x", Version: 5}}, []RoutedName{{idC, "hub-x"}}); len(skipped) != 1 {
		t.Fatalf("%v", skipped)
	}
	// The admin moves the grant by hand, as the log advises.
	c.Targets[0].Access.Grants = []Grant{{User: "carol@hub-x", Level: "manage"}}
	c2 := ReachedHub{ID: idC, Name: "hub-x", Version: 6, Renames: []UserRename{{Seq: 1, From: "carol", To: "caroline"}}}
	notes, skipped, _ := c.FollowHubs([]ReachedHub{c2}, []RoutedName{{idC, "hub-x"}})
	if len(skipped) != 0 || !maps.Equal(c.Mesh.KnownHubs, map[string]string{idC: "hub-x"}) {
		t.Fatalf("still skipped: %v %+v", skipped, c.Mesh.KnownHubs)
	}
	if len(notes) != 1 || !slices.Equal(grantUsers(c, "b1"), []string{"caroline@hub-x"}) {
		t.Fatalf("the rename was not followed: %v %v", notes, grantUsers(c, "b1"))
	}
}

func TestFollowPrunesNamesNoGrantUses(t *testing.T) {
	c := followCfg(t)
	c.Mesh.KnownHubs = map[string]string{idB: "hub-b", idC: "hub-gone"}
	c.Mesh.Applied = map[string]int64{idB: 1, idC: 2}
	c.Mesh.SeenVersions = map[string]int64{idC: 3}
	// Neither hub is reached.
	if _, _, changed := c.FollowHubs(nil, nil); !changed {
		t.Fatal("nothing pruned")
	}
	if !maps.Equal(c.Mesh.KnownHubs, map[string]string{idB: "hub-b"}) || !maps.Equal(c.Mesh.Applied, map[string]int64{idB: 1}) || c.Mesh.SeenVersions != nil {
		t.Fatalf("%+v", c.Mesh)
	}
}

func TestFollowNoMoveIntoANameGrantsUse(t *testing.T) {
	c := followCfg(t)
	c.Targets[0].Access.Grants = []Grant{{User: "x@hub-b", Level: "view"}, {User: "x@hub-d", Level: "manage"}, {User: "y@hub-d", Level: "manage"}}
	c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-b", Version: 1}}, []RoutedName{{idB, "hub-b"}})
	notes, skipped, _ := c.FollowHubs([]ReachedHub{{ID: idB, Name: "hub-d", Version: 2}}, []RoutedName{{idB, "hub-d"}})
	want := []string{"x@hub-b", "x@hub-d", "y@hub-d"}
	if notes != nil || len(skipped) != 1 || !strings.Contains(skipped[0], "grants name hub-d") || !slices.Equal(grantUsers(c, "b1"), want) {
		t.Fatalf("%v %v %v", notes, skipped, grantUsers(c, "b1"))
	}
	if c.Mesh.KnownHubs[idB] != "hub-b" {
		t.Fatalf("%+v", c.Mesh.KnownHubs)
	}
}

func TestFollowNoRenamesForANameTwoIDsAreKnownBy(t *testing.T) {
	c := reinstallCfg(t) // known {idB: hub-b, idC: hub-b}, grant carol@hub-b
	hubC := ReachedHub{ID: idC, Name: "hub-b", Version: 2, Renames: []UserRename{{Seq: 1, From: "carol", To: "mallory"}}}
	notes, skipped, _ := c.FollowHubs([]ReachedHub{hubC}, []RoutedName{{idC, "hub-b"}})
	if notes != nil || len(skipped) != 1 || !slices.Equal(grantUsers(c, "b1"), []string{"carol@hub-b"}) {
		t.Fatalf("%v %v %v", notes, skipped, grantUsers(c, "b1"))
	}
}
