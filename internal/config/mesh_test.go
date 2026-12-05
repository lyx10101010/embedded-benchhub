package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// meshConfig is a valid configuration whose mesh section is m.
func meshConfig(m *Mesh) *Config {
	c := Default()
	c.Mesh = m
	return c
}

// Hub IDs of other hubs, for tests.
const (
	idB = "00000000000000000000000000000002"
	idC = "00000000000000000000000000000003"
)

// twoLinks is a valid mesh of lab-a with links to lab-b and lab-c.
func twoLinks() *Mesh {
	return &Mesh{Name: "lab-a", Key: NewMeshKey(), Links: []Link{
		{ID: idB, Name: "lab-b", Address: "192.0.2.20:7300", Users: []string{"alice", "bob"}},
		{ID: idC},
	}}
}

func TestMeshConfigValidation(t *testing.T) {
	many := &Mesh{Name: "lab-a"}
	for i := range MaxLinks + 1 {
		many.Links = append(many.Links, Link{ID: fmt.Sprintf("%032x", i+1)})
	}
	cases := []struct {
		name string
		mesh *Mesh
		want string
	}{
		{"bad name", &Mesh{Name: "Lab_A"}, "mesh name"},
		{"links without a name", &Mesh{Links: []Link{{ID: idB}}}, "links need this hub's name"},
		{"two links to one hub", &Mesh{Name: "lab-a", Links: []Link{{ID: idB}, {ID: idB}}}, "two links to hub 0000-"},
		{"a link without an ID", &Mesh{Name: "lab-a", Links: []Link{{Name: "lab-b"}}}, "needs the other hub's ID"},
		{"too many links", many, "at most 32 links"},
		{"address without a port", &Mesh{Name: "lab-a", Links: []Link{{ID: idB, Address: "lab-b"}}}, "want host:port"},
		{"bad user", &Mesh{Name: "lab-a", Links: []Link{{ID: idB, Users: []string{"Bad Name"}}}}, "user name"},
		{"bad holder grace", &Mesh{Name: "lab-a", HolderGrace: "soon"}, "holder_grace"},
		{"holder grace over an hour", &Mesh{Name: "lab-a", HolderGrace: "61m"}, "at most 1h"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := meshConfig(tc.mesh).normalize()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
			if !strings.HasPrefix(err.Error(), "mesh: ") {
				t.Errorf("error %q is not prefixed mesh: ", err)
			}
		})
	}
	c := meshConfig(twoLinks())
	if _, err := c.normalize(); err != nil {
		t.Fatalf("a valid two-link mesh: %v", err)
	}
	if d, err := c.Mesh.HolderGraceDuration(); err != nil || d != DefaultHolderGrace {
		t.Fatalf("holder grace %v, %v", d, err)
	}
}

func TestMeshCloneIsDeep(t *testing.T) {
	c := meshConfig(twoLinks())
	if _, err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	cp := c.Clone()
	cp.Mesh.Name = "lab-z"
	cp.Mesh.Links[0].Users[0] = "mallory"
	cp.Mesh.Links[1].ID = idB
	if c.Mesh.Name != "lab-a" || c.Mesh.Links[0].Users[0] != "alice" || c.Mesh.Links[1].ID != idC {
		t.Fatalf("changing the clone changed the original: %+v", c.Mesh)
	}
	if (&Config{}).Clone().Mesh != nil {
		t.Fatal("a config without a mesh cloned to one with a mesh")
	}
}

func TestMeshIdentityKept(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "benchhub.yaml")
	if err := os.WriteFile(path, []byte("mesh: {name: lab-a}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	_, id, err := c.Mesh.Identity()
	if err != nil || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
		t.Fatalf("id %q, %v", id, err)
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, id2, _ := again.Mesh.Identity(); id2 != id {
		t.Fatalf("id changed from %q to %q", id, id2)
	}
	if body, _ := os.ReadFile(path); strings.Contains(string(body), "\n  id:") {
		t.Fatalf("the ID was saved; it comes from the key:\n%s", body)
	}
}

func TestCheckMeshUser(t *testing.T) {
	for _, ok := range []string{"alice", "bob"} {
		if err := CheckMeshUser(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"local", "benchhub", "local@", "alice@lab-b", "local@LAB", "local@lab-b@lab-c"} {
		if err := CheckMeshUser(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCheckHubName(t *testing.T) {
	for _, ok := range []string{"lab-a", "a", "0", strings.Repeat("a", 32)} {
		if err := CheckHubName(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-a", "Lab", "lab_a", "lab.a", "lab/a", "lab@a", strings.Repeat("a", 33)} {
		if err := CheckHubName(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAccessMeshLevel(t *testing.T) {
	const board = `targets:
  - name: b1
    consoles: [{name: shell, port: /dev/ttyUSB0}]
    access: {mesh: %s}
`
	c, err := load(t, fmt.Sprintf(board, "view"))
	if err != nil {
		t.Fatalf("mesh: view: %v", err)
	}
	if c.Targets[0].Access.Mesh != "view" {
		t.Fatalf("access %+v", c.Targets[0].Access)
	}
	if _, err := load(t, fmt.Sprintf(board, "owner")); err == nil || !strings.Contains(err.Error(), "mesh") {
		t.Fatalf("mesh: owner: %v", err)
	}

	c.dropGrants(&c.Targets[0], "alice")
	if a := c.Targets[0].Access; a == nil || a.Mesh != "view" {
		t.Fatalf("dropGrants dropped an access whose only setting is mesh: %+v", a)
	}
	tg := Target{Access: &Access{Mesh: "view", Grants: []Grant{{User: "alice", Level: "view"}}}}
	c.dropGrants(&tg, "alice")
	if tg.Access == nil || tg.Access.Mesh != "view" || tg.Access.Grants != nil {
		t.Fatalf("after dropping alice's grant: %+v", tg.Access)
	}
}

// Ignoring a hub when MaxIgnored are ignored drops the one ignored
// longest ago, so ignoring keeps working; the order stays.
func TestMeshIgnoreDropsOldestWhenFull(t *testing.T) {
	m := &Mesh{}
	id := func(i int) string { return fmt.Sprintf("%032x", i+1) }
	for i := range MaxIgnored {
		m.Ignore(id(i))
	}
	m.Ignore(id(5)) // already ignored: nothing changes
	if len(m.Ignored) != MaxIgnored || m.Ignored[0] != id(0) || m.Ignored[MaxIgnored-1] != id(MaxIgnored-1) {
		t.Fatalf("%d ignored, first %s, last %s", len(m.Ignored), m.Ignored[0], m.Ignored[len(m.Ignored)-1])
	}
	m.Ignore(id(MaxIgnored))
	m.Ignore(id(MaxIgnored + 1))
	if len(m.Ignored) != MaxIgnored || m.Ignored[0] != id(2) || m.Ignored[MaxIgnored-2] != id(MaxIgnored) || m.Ignored[MaxIgnored-1] != id(MaxIgnored+1) {
		t.Fatalf("after two more: %d ignored, first %s, last two %v", len(m.Ignored), m.Ignored[0], m.Ignored[MaxIgnored-2:])
	}
	if err := meshConfig(&Mesh{Name: "lab-a", Key: NewMeshKey(), Ignored: m.Ignored}).CheckMesh(); err != nil {
		t.Fatal(err)
	}
}

// local@<hub> named the person at another hub's bench machine, who needed
// no login there. Nobody is that any more, so a link that still lists one
// is refused with a message saying why.
func TestLinkUsersRefuseLocalAt(t *testing.T) {
	const want = "local@lab-b is gone: users sign in by name now"
	if err := CheckMeshUser("local@lab-b"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("CheckMeshUser: %v", err)
	}
	_, err := meshConfig(&Mesh{Name: "lab-a", Links: []Link{{ID: idB, Users: []string{"alice", "local@lab-b"}}}}).normalize()
	if err == nil || !strings.Contains(err.Error(), want) || !strings.HasPrefix(err.Error(), "mesh: ") {
		t.Fatalf("a link with local@lab-b: %v", err)
	}
}
