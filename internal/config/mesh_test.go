package config

import (
	"crypto/rand"
	"encoding/base64"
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

// twoLinks is a valid mesh of lab-a with links to lab-b and lab-c.
func twoLinks() *Mesh {
	return &Mesh{Name: "lab-a", Links: []Link{
		{Hub: "lab-b", Address: "192.0.2.20:7300", Secret: NewLinkSecret(), Users: []string{"alice", "local@lab-b"}},
		{Hub: "lab-c", Secret: NewLinkSecret()},
	}}
}

func TestMeshConfigValidation(t *testing.T) {
	secret := NewLinkSecret()
	many := &Mesh{Name: "lab-a"}
	for i := range MaxLinks + 1 {
		many.Links = append(many.Links, Link{Hub: fmt.Sprintf("hub-%d", i), Secret: secret})
	}
	cases := []struct {
		name string
		mesh *Mesh
		want string
	}{
		{"bad name", &Mesh{Name: "Lab_A"}, "mesh name"},
		{"links without a name", &Mesh{Links: []Link{{Hub: "lab-b", Secret: secret}}}, "links need this hub's name"},
		{"two links to one hub", &Mesh{Name: "lab-a", Links: []Link{{Hub: "lab-b", Secret: secret}, {Hub: "lab-b", Secret: secret}}}, `two links to hub "lab-b"`},
		{"a link to itself", &Mesh{Name: "lab-a", Links: []Link{{Hub: "lab-a", Secret: secret}}}, "may not name this hub"},
		{"too many links", many, "at most 32 links"},
		{"address without a port", &Mesh{Name: "lab-a", Links: []Link{{Hub: "lab-b", Address: "lab-b", Secret: secret}}}, "want host:port"},
		{"bad user", &Mesh{Name: "lab-a", Links: []Link{{Hub: "lab-b", Secret: secret, Users: []string{"Bad Name"}}}}, "user name"},
		{"bad holder grace", &Mesh{Name: "lab-a", HolderGrace: "soon"}, "holder_grace"},
		{"holder grace over an hour", &Mesh{Name: "lab-a", HolderGrace: "61m"}, "at most 1h"},
		{"bad id", &Mesh{Name: "lab-a", ID: "xyz"}, "32 hex digits"},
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
	if l, ok := c.Mesh.Link("lab-c"); !ok || l.Hub != "lab-c" {
		t.Fatalf("Link(lab-c) = %+v, %v", l, ok)
	}
	if _, ok := c.Mesh.Link("lab-x"); ok {
		t.Fatal("Link(lab-x) found a link")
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
	cp.Mesh.Links[1].Hub = "lab-y"
	if c.Mesh.Name != "lab-a" || c.Mesh.Links[0].Users[0] != "alice" || c.Mesh.Links[1].Hub != "lab-c" {
		t.Fatalf("changing the clone changed the original: %+v", c.Mesh)
	}
	if (&Config{}).Clone().Mesh != nil {
		t.Fatal("a config without a mesh cloned to one with a mesh")
	}
}

func TestLinkSecretPastedAndTyped(t *testing.T) {
	s := NewLinkSecret()
	if len(s) != 43 {
		t.Fatalf("secret %d characters", len(s))
	}
	if b, err := DecodeLinkSecret(s); err != nil || len(b) != 32 {
		t.Fatalf("decoded %d bytes, %v", len(b), err)
	}
	if b, err := DecodeLinkSecret(" " + s + "=\n"); err != nil || len(b) != 32 {
		t.Fatalf("with spaces and padding: %d bytes, %v", len(b), err)
	}

	cfg := meshConfig(&Mesh{Name: "lab-a", Links: []Link{{Hub: "lab-b", Secret: "  " + s + "\n"}}})
	if _, err := cfg.normalize(); err != nil {
		t.Fatalf("pasted secret: %v", err)
	}
	if cfg.Mesh.Links[0].Secret != s {
		t.Fatalf("secret not trimmed: %q", cfg.Mesh.Links[0].Secret)
	}

	_, err := meshConfig(&Mesh{Name: "lab-a", Links: []Link{{Hub: "lab-b", Secret: "hunter2"}}}).normalize()
	if err == nil || !strings.Contains(err.Error(), "a typed password is too weak") {
		t.Fatalf("typed password: %v", err)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("the error shows the secret: %v", err)
	}
	if !strings.HasPrefix(err.Error(), `mesh: link to "lab-b": `) {
		t.Errorf("error %q does not name the link", err)
	}

	b31 := make([]byte, 31)
	if _, err := rand.Read(b31); err != nil {
		t.Fatal(err)
	}
	short := base64.RawURLEncoding.EncodeToString(b31)
	if _, err := DecodeLinkSecret(short); err == nil {
		t.Error("a 31-byte secret decoded")
	}
	for _, bad := range []string{short, "", "!" + s[1:]} {
		_, err := meshConfig(&Mesh{Name: "lab-a", Links: []Link{{Hub: "lab-b", Secret: bad}}}).normalize()
		if err == nil || !strings.Contains(err.Error(), "a typed password is too weak") {
			t.Errorf("secret %q: %v", bad, err)
		}
	}
}

func TestMeshIDGenerated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "benchhub.yaml")
	if err := os.WriteFile(path, []byte("mesh: {name: lab-a}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	id := c.Mesh.ID
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
		t.Fatalf("id %q", id)
	}
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Mesh.ID != id {
		t.Fatalf("id changed from %q to %q", id, again.Mesh.ID)
	}

	plain := filepath.Join(dir, "plain.yaml")
	if err := os.WriteFile(plain, []byte("listen: 127.0.0.1:7300\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _, err := LoadOrCreate(plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Save(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(plain)
	if err != nil {
		t.Fatal(err)
	}
	if p.Mesh != nil || strings.Contains(string(body), "mesh") {
		t.Fatalf("a file without mesh got one:\n%s", body)
	}
}

func TestCheckMeshUser(t *testing.T) {
	for _, ok := range []string{"alice", "local@lab-b"} {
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

func TestNewHubID(t *testing.T) {
	a, b := NewHubID(), NewHubID()
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(a) || a == b {
		t.Fatalf("ids %q and %q", a, b)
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
