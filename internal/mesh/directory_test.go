package mesh

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// testKey is the n-th test hub key and the hub ID it gives.
func testKey(n int) (ed25519.PrivateKey, string) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(n)
	}
	k := ed25519.NewKeyFromSeed(seed)
	return k, config.HubIDOf(k.Public().(ed25519.PublicKey))
}

// keyedTables makes a table per name whose ID is that of a real key, so
// that their directories can be signed, and returns the keys too.
func keyedTables(names ...string) (map[string]*table, map[string]ed25519.PrivateKey) {
	ts, keys := map[string]*table{}, map[string]ed25519.PrivateKey{}
	for i, n := range names {
		k, id := testKey(i + 1)
		ts[n], keys[n] = newTable(n, id), k
	}
	return ts, keys
}

// signedRoute is a route to the hub of key, called hub, with a directory
// signed by key.
func signedRoute(key ed25519.PrivateKey, hub string, version int64, users []User, renames []config.UserRename, path ...string) Route {
	r := route(hub, config.HubIDOf(key.Public().(ed25519.PublicKey)), path...)
	r.Users, r.Renames, r.DirVersion = users, renames, version
	signDirectory(key, &r)
	return r
}

// dirOf is the directory entry of the hub named hub, if a lists one.
func dirOf(tb *table, hub string) (directory, bool) {
	for _, d := range tb.directory() {
		if d.r.Hub == hub {
			return d, true
		}
	}
	return directory{}, false
}

func TestDirectoryTravelsWithTheRoute(t *testing.T) {
	ts, keys := keyedTables("a", "b", "c")
	users := []User{{"zed", "agent"}, {"ada", "human"}}
	renames := []config.UserRename{{Seq: 1, From: "bob", To: "ada"}}
	if !ts["c"].setDirectory(keys["c"], "c", 7, users, renames) {
		t.Fatal("the first directory is no change")
	}
	if ts["c"].setDirectory(keys["c"], "c", 7, users, renames) {
		t.Fatal("the same directory is a change")
	}
	converge(t, adjacency(pair("a", "b"), pair("b", "c")), ts)
	got, ok := dirOf(ts["a"], "c")
	if !ok || got.via != "b" || got.conflict {
		t.Fatalf("c listed %v, via %q, conflict %v", ok, got.via, got.conflict)
	}
	want := []User{{"ada", "human"}, {"zed", "agent"}}
	if !slices.Equal(got.r.Users, want) || !slices.Equal(got.r.Renames, renames) || got.r.DirVersion != 7 {
		t.Fatalf("a sees c's users %+v renames %+v version %d", got.r.Users, got.r.Renames, got.r.DirVersion)
	}
	// What b passed on is c's own word, signature and all.
	if !verifyDirectory(got.r) {
		t.Fatal("c's directory does not verify at a")
	}
	// b signed no directory: it is not listed.
	if d, ok := dirOf(ts["a"], "b"); ok {
		t.Fatalf("b listed: %+v", d)
	}
	// A rename of c is signed for its new name.
	ts["c"].SetSelf("c2", ts["c"].selfID)
	if r := ts["c"].announce("b")[0]; r.Sig != "" {
		t.Fatal("a directory signed for c was announced for c2")
	}
	// Read for the old name, or for the new one with the version signed
	// for the old: not signed.
	if ts["c"].setDirectory(keys["c"], "c", 8, users, renames) || ts["c"].setDirectory(keys["c"], "c2", 7, users, renames) {
		t.Fatal("signed a directory read for the old name, or under the old version")
	}
	if r := ts["c"].announce("b")[0]; r.Sig != "" {
		t.Fatalf("c2 announces %+v", r)
	}
	ts["c"].setDirectory(keys["c"], "c2", 8, users, renames)
	if r := ts["c"].announce("b")[0]; r.Hub != "c2" || r.DirVersion != 8 || !verifyDirectory(r) {
		t.Fatalf("c2 announces %+v", r)
	}
	// Nor is another content signed under a version signed already.
	if ts["c"].setDirectory(keys["c"], "c2", 8, nil, renames) || ts["c"].setDirectory(keys["c"], "c2", 6, users, renames) {
		t.Fatal("signed another directory under version 8, or an older version")
	}
}

func TestOlderOrSameVersionDirectoryDropped(t *testing.T) {
	kc, _ := testKey(3)
	v20 := signedRoute(kc, "c", 20, []User{{"carol", "human"}}, nil, "b", "c")
	v10 := signedRoute(kc, "d", 10, []User{{"carol", "human"}}, nil, "b", "d")
	other20 := signedRoute(kc, "c", 20, []User{{"mallory", "human"}}, nil, "b", "c")
	tb := newTable("a", id(1))
	tb.learn("b", []Route{v20}, true)
	// b, a's only path to c, sends an older directory of c instead, or
	// another one of the same version: a keeps neither.
	for _, r := range []Route{v10, other20} {
		tb.learn("b", []Route{r}, true)
		if d := tb.directory(); len(d) != 0 {
			t.Fatalf("v%d %s: listed %+v", r.DirVersion, r.Hub, d)
		}
		if _, _, err := tb.lookup(r.Hub); err != nil {
			t.Fatalf("the route went: %v", err)
		}
	}
	// Nor after b withdrew c and came back.
	tb.learn("b", nil, true)
	tb.learn("e", []Route{signedRoute(kc, "d", 10, []User{{"carol", "human"}}, nil, "e", "d")}, true)
	if d := tb.directory(); len(d) != 0 {
		t.Fatalf("listed %+v", d)
	}
	// The newest again is listed.
	tb.learn("b", []Route{v20}, true)
	if d, ok := dirOf(tb, "c"); !ok || d.r.DirVersion != 20 {
		t.Fatalf("%v %+v", ok, d)
	}
}

func TestDirectoryCheckedOnce(t *testing.T) {
	kc, _ := testKey(3)
	kd, _ := testKey(4)
	c := signedRoute(kc, "c", 5, []User{{"carol", "human"}}, nil, "b", "c")
	d := signedRoute(kd, "d", 5, nil, nil, "b", "x", "d")
	tb := newTable("a", id(1))
	for range 5 {
		tb.learn("b", []Route{c, d}, true)
		tb.learn("x", []Route{signedRoute(kc, "c", 5, []User{{"carol", "human"}}, nil, "x", "c")}, true)
	}
	if tb.verified != 2 {
		t.Fatalf("%d signatures checked for 2 directories", tb.verified)
	}
	// A bad signature under the version seen is dropped unchecked.
	bad := c
	bad.Users = []User{{"mallory", "human"}}
	tb.learn("b", []Route{bad}, true)
	if dd, ok := dirOf(tb, "c"); tb.verified != 2 || !ok || dd.r.Users[0].Name != "carol" {
		t.Fatalf("%d %v %+v", tb.verified, ok, dd)
	}
}

func TestForgedDirectoryIgnored(t *testing.T) {
	kc, idC := testKey(3)
	kb, _ := testKey(2)
	users := []User{{"mallory", "human"}}
	renames := []config.UserRename{{Seq: 9, From: "alice", To: "mallory"}}
	good := signedRoute(kc, "c", 5, []User{{"alice", "human"}}, nil, "b", "c")

	unsigned := route("c", idC, "b", "c")
	unsigned.Users, unsigned.Renames = users, renames

	// b signs with its own key: the key does not hash to c's ID.
	byB := route("c", idC, "b", "c")
	byB.Users, byB.Renames, byB.DirVersion = users, renames, 6
	signDirectory(kb, &byB)

	// b claims b's own key is c's, by the ID: then the route is not c's.
	tampered := good
	tampered.Renames = renames
	tamperedUsers := good
	tamperedUsers.Users = users
	newerVersion := good
	newerVersion.DirVersion = 99
	// c's directory under another name, as for a forged hub rename.
	renamed := good
	renamed.Hub, renamed.Path = "lab-x", []string{"b", "lab-x"}
	badKey := good
	badKey.Key = "!!"
	badSig := good
	badSig.Sig = good.Sig[:len(good.Sig)-4] + "AAAA"

	for name, r := range map[string]Route{
		"unsigned": unsigned, "signed by b": byB, "renames changed": tampered,
		"users changed": tamperedUsers, "version changed": newerVersion,
		"name changed": renamed, "bad key": badKey, "bad signature": badSig,
	} {
		tb := newTable("a", id(1))
		if dropped := tb.learn("b", []Route{r}, true); dropped != 0 {
			t.Fatalf("%s: the route was dropped; the hub must stay reachable", name)
		}
		if _, _, err := tb.lookup(r.Hub); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if d := tb.directory(); len(d) != 0 {
			t.Fatalf("%s: listed %+v", name, d)
		}
		// Nor is any of it passed on.
		if out := tb.announce("z"); len(out) != 2 || out[1].Users != nil || out[1].Renames != nil || out[1].Sig != "" {
			t.Fatalf("%s: passed on %+v", name, out)
		}
	}
	tb := newTable("a", id(1))
	tb.learn("b", []Route{good}, true)
	if d, ok := dirOf(tb, "c"); !ok || d.r.Users[0].Name != "alice" {
		t.Fatalf("the good directory: %v %+v", ok, d)
	}
	// Sent again with a forged change, it is dropped, not kept from
	// before.
	tb.learn("b", []Route{tampered}, true)
	if _, ok := dirOf(tb, "c"); ok {
		t.Fatal("the tampered directory replaced by the earlier one")
	}
}

func TestNewestDirectoryWins(t *testing.T) {
	kc, _ := testKey(3)
	old := signedRoute(kc, "c", 5, []User{{"alice", "human"}}, nil, "d", "c")
	cur := signedRoute(kc, "c", 6, []User{{"alicia", "human"}}, []config.UserRename{{Seq: 1, From: "alice", To: "alicia"}}, "b", "x", "c")
	oldName := signedRoute(kc, "c-old", 4, nil, nil, "d", "c-old")
	tb := newTable("a", id(1))
	// d's route is shorter, so it is the best, but its directory is
	// older.
	tb.learn("d", []Route{old, oldName}, true)
	tb.learn("b", []Route{cur}, true)
	ds := tb.directory()
	if len(ds) != 1 || ds[0].r.Hub != "c" || ds[0].r.DirVersion != 6 || ds[0].via != "d" {
		t.Fatalf("%+v", ds)
	}
	// And the newer one is what a passes on.
	for _, r := range tb.announce("z")[1:] {
		if r.Hub == "c" && (r.DirVersion != 6 || !verifyDirectory(r) || r.Path[1] != "d") {
			t.Fatalf("passed on %+v", r)
		}
	}
}

func TestSignedDirectoryOutsideTheLimitsDropped(t *testing.T) {
	kc, _ := testKey(3)
	var many []User
	for i := range MaxUsers + 1 {
		many = append(many, User{Name: fmt.Sprintf("u%03d", i), Kind: "human"})
	}
	for name, us := range map[string][]User{
		"too many":  many,
		"unsorted":  {{"b", "human"}, {"a", "human"}},
		"bad kind":  {{"a", "robot"}},
		"bad name":  {{"Bad Name", "human"}},
		"duplicate": {{"a", "human"}, {"a", "agent"}},
	} {
		tb := newTable("a", id(1))
		if dropped := tb.learn("b", []Route{signedRoute(kc, "c", 1, us, nil, "b", "c")}, true); dropped != 0 {
			t.Fatalf("%s: dropped", name)
		}
		if d := tb.directory(); len(d) != 0 {
			t.Fatalf("%s: listed", name)
		}
	}
	// An empty signed list is a directory that lists nobody.
	tb := newTable("a", id(1))
	tb.learn("b", []Route{signedRoute(kc, "c", 1, nil, nil, "b", "c")}, true)
	if d, ok := dirOf(tb, "c"); !ok || len(d.r.Users) != 0 {
		t.Fatalf("%v %+v", ok, d)
	}
}

func TestOwnUsersCappedByName(t *testing.T) {
	ts, keys := keyedTables("a")
	var many []User
	for i := range MaxUsers + 10 {
		many = append(many, User{Name: fmt.Sprintf("u%03d", MaxUsers+10-i), Kind: "human"})
	}
	ts["a"].setDirectory(keys["a"], "a", 1, many, nil)
	us := ts["a"].announce("b")[0].Users
	if len(us) != MaxUsers || us[0].Name != "u001" || us[len(us)-1].Name != fmt.Sprintf("u%03d", MaxUsers) {
		t.Fatalf("%d users from %s to %s", len(us), us[0].Name, us[len(us)-1].Name)
	}
}

func TestDirectoriesFitInAnAnnouncement(t *testing.T) {
	var big []User
	for i := range MaxUsers {
		big = append(big, User{Name: fmt.Sprintf("%s%03d", strings.Repeat("u", 28), i), Kind: "human"})
	}
	ka, ida := testKey(1)
	tb := newTable("a", ida)
	tb.setDirectory(ka, "a", 1, big, nil)
	var rs []Route
	for i := range 30 {
		hops := []string{"b"}
		for j := range i % 5 {
			hops = append(hops, fmt.Sprintf("x%d-%d", i, j))
		}
		hops = append(hops, fmt.Sprintf("h%02d", i))
		k, _ := testKey(10 + i)
		rs = append(rs, signedRoute(k, fmt.Sprintf("h%02d", i), 1, big, nil, hops...))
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
	// The nearest hubs keep theirs; the farthest lose theirs first, all
	// of it.
	longestKept, shortestStripped := 0, MaxPath
	for _, r := range out[1:] {
		if r.Users != nil {
			longestKept = max(longestKept, len(r.Path))
			if !verifyDirectory(r) {
				t.Fatalf("%s: a kept directory does not verify", r.Hub)
			}
		} else {
			shortestStripped = min(shortestStripped, len(r.Path))
			if r.Sig != "" || r.Key != "" || r.DirVersion != 0 {
				t.Fatalf("%s: stripped but signed", r.Hub)
			}
		}
	}
	if shortestStripped == MaxPath || longestKept > shortestStripped {
		t.Fatalf("kept up to %d hops, stripped from %d", longestKept, shortestStripped)
	}
}

func TestOlderHubsRouteHasNoDirectory(t *testing.T) {
	// What a hub before directories sends: no users or renames fields;
	// and what one before signatures sends: users and renames alone.
	for _, extra := range []string{``, `,"users":[{"name":"alice","kind":"human"}],"renames":[{"seq":1,"from":"a","to":"b"}]`} {
		raw := `{"type":"routes","full":true,"routes":[{"hub":"b","id":"` + id(2) + `","path":["b"],"epoch":1` + extra + `}]}`
		var m controlMsg
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		tb := newTable("a", id(1))
		if dropped := tb.learn("b", m.Routes, true); dropped != 0 {
			t.Fatal("dropped")
		}
		if d := tb.directory(); len(d) != 0 {
			t.Fatalf("%+v", d)
		}
		if _, _, err := tb.lookup("b"); err != nil {
			t.Fatal(err)
		}
	}
	// And a route without a directory says nothing of one.
	b, _ := json.Marshal(route("b", id(2), "b"))
	for _, f := range []string{"users", "renames", "dir_version", "key", "sig"} {
		if strings.Contains(string(b), f) {
			t.Fatalf("%s", b)
		}
	}
}

func TestAnnounceSinceSkipsAnUnchangedTable(t *testing.T) {
	ts, keys := keyedTables("a")
	tb := ts["a"]
	rs, gen, ok := tb.announceSince("b", 0)
	if !ok || len(rs) != 1 {
		t.Fatal("the first announcement was skipped")
	}
	if _, _, ok := tb.announceSince("b", gen); ok {
		t.Fatal("an unchanged table announced again")
	}
	for _, change := range []func(){
		func() { tb.setDirectory(keys["a"], "a", 2, []User{{"ada", "human"}}, nil) },
		func() { tb.learn("b", []Route{route("b", id(2), "b")}, true) },
		func() { tb.withdraw("b", []string{"b"}) },
		func() { tb.setOrigin([]string{"serial"}, "v1", 1) },
	} {
		change()
		var ok bool
		if _, gen, ok = tb.announceSince("b", gen); !ok {
			t.Fatal("a change was not announced")
		}
	}
	// The same directory again is no change.
	tb.setDirectory(keys["a"], "a", 2, []User{{"ada", "human"}}, nil)
	if _, _, ok := tb.announceSince("b", gen); ok {
		t.Fatal("the same directory announced again")
	}
}
