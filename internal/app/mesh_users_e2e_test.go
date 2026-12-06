//go:build !windows

package app

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// meshUsers is what b's GET /api/v1/admin/mesh/users lists, as
// "name@hub (kind)", with "local" for this hub's users.
func meshUsers(t *testing.T, b *bench) []string {
	t.Helper()
	code, raw := b.do("GET", "/api/v1/admin/mesh/users", "", nil)
	var us []api.MeshUser
	if err := json.Unmarshal([]byte(raw), &us); code != http.StatusOK || err != nil {
		t.Fatalf("mesh users: %d %s", code, raw)
	}
	var out []string
	for _, u := range us {
		s := u.Name + "@" + u.Hub + " (" + u.Kind + ")"
		if u.Local {
			s += " local"
		}
		out = append(out, s)
	}
	return out
}

// listsAll reports whether got holds every entry of want.
func listsAll(got []string, want ...string) bool {
	for _, w := range want {
		if !slices.Contains(got, w) {
			return false
		}
	}
	return true
}

// Each hub lists its own users and those of every hub it reaches, as far
// as the link they come through lets their hub speak for them.
func TestMeshUsersDirectory(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}, {"lab-b", "lab-c"}}, nil)
	a := mb.hub("lab-a")
	got := meshUsers(t, a)
	if !slices.Equal(got[:4], []string{"ada@lab-a (human) local", "alice@lab-a (human) local", "claude@lab-a (agent) local", "watcher@lab-a (human) local"}) {
		t.Fatalf("lab-a's own users: %v", got)
	}
	eventually(t, "lab-a lists lab-b's and lab-c's users", func() bool {
		return listsAll(meshUsers(t, a), "alice@lab-b (human)", "claude@lab-b (agent)", "ada@lab-c (human)", "watcher@lab-c (human)")
	})
	// A user added on lab-c is announced.
	if _, err := mb.hub("lab-c").app.changeUsers(func(c *config.Config) error {
		c.Users = append(c.Users, config.User{Name: "zoe", Kind: config.KindAgent, Token: "zoe-token-0123456789"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "lab-a lists zoe@lab-c", func() bool { return slices.Contains(meshUsers(t, a), "zoe@lab-c (agent)") })

	// lab-a's link to lab-b speaks for alice only: that is all lab-a
	// lists of lab-b, and of lab-c behind it.
	if _, err := a.app.UpdateLink("lab-b", api.LinkUpdate{Users: &[]string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	got = meshUsers(t, a)
	var remote []string
	for _, u := range got {
		if !strings.HasSuffix(u, " local") {
			remote = append(remote, u)
		}
	}
	if !slices.Equal(remote, []string{"alice@lab-b (human)", "alice@lab-c (human)"}) {
		t.Fatalf("through a link for alice only: %v", got)
	}
}

// Renaming a user of lab-b moves lab-a's grants to that user along, in
// order, also when lab-a was away during the renames; renaming lab-b
// itself moves them to the new hub name.
func TestMeshRenamesFollow(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a, b := mb.hub("lab-a"), mb.hub("lab-b")
	idB := hubIDOf(t, mb.hubs["lab-b"].cfg)
	setGrants(t, a, []map[string]any{
		{"user": "alice@lab-b", "level": "operate"},
		{"user": "watcher@lab-b", "level": "view"},
		{"user": "alice@*", "level": "view"},
		{"user": "alice", "level": "manage"},
	}, http.StatusOK)
	waitUntil(t, 15*time.Second, "lab-a follows lab-b", func() bool {
		_, ok := savedMesh(t, a).Applied[idB]
		return ok && savedMesh(t, a).KnownHubs[idB] == "lab-b"
	})
	grants := func() map[string]string {
		a.app.mu.Lock()
		defer a.app.mu.Unlock()
		out := map[string]string{}
		for _, g := range a.app.cfg.Targets[0].Access.Grants {
			out[g.User] = g.Level
		}
		return out
	}
	ada := auth.Principal{Actor: target.Actor{Kind: target.KindHuman, Name: adminName, Admin: true}}
	rename := func(from, to string) {
		t.Helper()
		if _, err := b.app.RenameUser(ada, from, to); err != nil {
			t.Fatal(err)
		}
	}

	// A swap: alice -> tmp, watcher -> alice, tmp -> watcher.
	rename("alice", "tmp")
	rename("watcher", "alice")
	rename("tmp", "watcher")
	waitUntil(t, 15*time.Second, "the swap reaches lab-a", func() bool {
		g := grants()
		return g["watcher@lab-b"] == "operate" && g["alice@lab-b"] == "view"
	})
	if g := grants(); g["alice@*"] != "view" || g["alice"] != "manage" || len(g) != 4 {
		t.Fatalf("other grants changed: %v", g)
	}
	const entry = "grant alice@lab-b → tmp@lab-b on board-01"
	if !slices.ContainsFunc(a.app.MeshActivity(), func(e target.Event) bool { return e.Detail == entry }) {
		t.Fatalf("no activity entry %q: %+v", entry, a.app.MeshActivity())
	}
	if rs := savedMesh(t, b).Renames; len(rs) != 3 || rs[2] != (config.UserRename{Seq: 3, From: "tmp", To: "watcher"}) {
		t.Fatalf("lab-b's saved renames: %+v", rs)
	}

	// lab-a is away while watcher becomes walter; it catches up when it
	// is back, from what it saved.
	mb.stop("lab-a")
	rename("watcher", "walter")
	saved, err := config.Load(mb.hubs["lab-a"].cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	mb.hubs["lab-a"].cfg = saved
	mb.restart("lab-a")
	a = mb.hub("lab-a")
	waitUntil(t, 15*time.Second, "lab-a catches up", func() bool { return grants()["walter@lab-b"] == "operate" })

	// lab-b is renamed lab-z: lab-a's grants follow its ID.
	name := "lab-z"
	if _, err := b.app.UpdateMesh(api.MeshUpdate{Name: &name}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 15*time.Second, "the hub rename reaches lab-a", func() bool {
		g := grants()
		return g["walter@lab-z"] == "operate" && g["alice@lab-z"] == "view"
	})
	if g := grants(); g["walter@lab-b"] != "" || len(g) != 4 {
		t.Fatalf("after the hub rename: %v", g)
	}
	if savedMesh(t, a).KnownHubs[idB] != "lab-z" {
		t.Fatalf("known hubs: %+v", savedMesh(t, a).KnownHubs)
	}
}
