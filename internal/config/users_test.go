package config

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// load writes body to a file and loads it.
func load(t *testing.T, body string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

const twoBoards = `users:
  - {name: alice, kind: human, admin: true, token: alice-token-0123456789}
  - {name: agent-x, kind: agent, token: agent-x-token-0123456789}
targets:
  - name: b1
    consoles: [{name: shell, port: /dev/ttyUSB0}, {name: debug, port: /dev/ttyUSB1}]
  - name: b2
    consoles: [{name: uart0, port: /dev/ttyUSB2}]
    access:
      default: none
      grants:
        - {user: agent-x, level: view}
        - {user: alice, level: manage}
`

func TestOldTokensRefused(t *testing.T) {
	_, err := load(t, "tokens:\n  - {name: me, role: human, secret: 0123456789abcdef}\n")
	if err == nil || !strings.Contains(err.Error(), "benchhub now has users") {
		t.Fatalf("tokens section: %v", err)
	}
	_, err = load(t, "ssh_authorized_keys: [ssh-ed25519 AAAA me]\n")
	if err == nil || !strings.Contains(err.Error(), "ssh_keys") {
		t.Fatalf("ssh_authorized_keys: %v", err)
	}
}

func TestDefaultHasNoUsers(t *testing.T) {
	c := Default()
	if len(c.Users) != 0 {
		t.Fatalf("users %+v", c.Users)
	}
	if d, err := c.AgentIdleReleaseDuration(); err != nil || d != 10*time.Minute {
		t.Fatalf("agent idle release %v %v", d, err)
	}
	if d, err := (&Config{AgentIdleRelease: "0"}).AgentIdleReleaseDuration(); err != nil || d != 0 {
		t.Fatalf("agent idle release off: %v %v", d, err)
	}
	if _, err := load(t, "agent_idle_release: soon\n"); err == nil {
		t.Fatal("a bad agent idle release loaded")
	}
	if !strings.HasPrefix(NewToken(), "bh_") || NewToken() == NewToken() {
		t.Fatal("NewToken")
	}
}

func TestUserValidation(t *testing.T) {
	const good = "alice-token-0123456789"
	for name, users := range map[string]string{
		"reserved name":          `[{name: local, kind: human, token: ` + good + `}]`,
		"bad name":               `[{name: a+b, kind: human, token: ` + good + `}]`,
		"duplicate name":         `[{name: a, kind: human, token: ` + good + `}, {name: a, kind: human, token: other-token-0123456789}]`,
		"bad kind":               `[{name: a, kind: viewer, token: ` + good + `}]`,
		"agent admin":            `[{name: a, kind: agent, admin: true, token: ` + good + `}]`,
		"agent password":         `[{name: a, kind: agent, password_hash: "$2a$10$abc", token: ` + good + `}]`,
		"short token":            `[{name: a, kind: human, token: 0123456789abcde}]`,
		"duplicate token":        `[{name: a, kind: human, token: ` + good + `}, {name: b, kind: agent, token: ` + good + `}]`,
		"not a bcrypt hash":      `[{name: a, kind: human, password_hash: secret, token: ` + good + `}]`,
		"bad ssh key":            `[{name: a, kind: human, token: ` + good + `, ssh_keys: [ssh-ed25519 notbase64 me]}]`,
		"name benchhub":          `[{name: benchhub, kind: human, token: ` + good + `}]`,
		"upper case name":        `[{name: Alice, kind: human, token: ` + good + `}]`,
		"name starts with a dot": `[{name: .a, kind: human, token: ` + good + `}]`,
	} {
		if _, err := load(t, "users: "+users+"\n"); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
	c, err := load(t, "users: [{name: alice.b_c-1, kind: human, token: "+good+", password_hash: \"$2a$10$abc\"}]\n")
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := c.User("alice.b_c-1"); !ok || u.Kind != "human" {
		t.Fatalf("User: %+v %v", u, ok)
	}
	if _, ok := c.User("bob"); ok {
		t.Fatal("unknown user found")
	}
}

func TestAccessValidation(t *testing.T) {
	for name, access := range map[string]string{
		"bad default":     `{default: root}`,
		"bad level":       `{grants: [{user: alice, level: admin}]}`,
		"duplicate grant": `{grants: [{user: alice, level: view}, {user: alice, level: operate}]}`,
		"bad user name":   `{grants: [{user: "Alice Smith", level: view}]}`,
		"ssh separator":   `{grants: [{user: "alice+b1", level: view}]}`,
		"reserved name":   `{grants: [{user: local, level: view}]}`,
	} {
		body := "targets: [{name: b1, consoles: [{name: shell, port: x}], access: " + access + "}]\n"
		if _, err := load(t, body); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

func TestGrantNamesMissingConsole(t *testing.T) {
	_, err := load(t, `targets:
  - name: b1
    consoles: [{name: shell, port: x}]
  - name: b2
    consoles: [{name: uart0, port: y}]
    access: {grants: [{user: x, level: operate, consoles: [y]}]}
`)
	want := `targets[1]: access: user "x" is granted console "y", which this device does not have`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
	// The probe's RTT console counts.
	if _, err := load(t, `targets:
  - name: b1
    probe: {driver: jlink, device: nRF52840_xxAA}
    access: {grants: [{user: x, level: operate, consoles: [rtt]}]}
`); err != nil {
		t.Fatalf("grant of the RTT console: %v", err)
	}
}

func TestAgentManageGrantRefused(t *testing.T) {
	_, err := load(t, `users: [{name: bot, kind: agent, token: bot-token-0123456789}]
targets:
  - name: b1
    consoles: [{name: shell, port: x}]
    access: {grants: [{user: bot, level: manage}]}
`)
	if err == nil || !strings.Contains(err.Error(), "bot") {
		t.Fatalf("manage grant to an agent: %v", err)
	}
	c, err := load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetGrantsOf("agent-x", []UserGrant{{Target: "b1", Level: "manage"}}); err == nil {
		t.Fatal("SetGrantsOf gave an agent manage")
	}
	tc := Target{Name: "b3", Consoles: []Console{{Name: "c", Port: "z"}}, Access: &Access{Grants: []Grant{{User: "agent-x", Level: "manage"}}}}
	if err := NormalizeTarget(&tc); err != nil {
		t.Fatal(err)
	}
	if err := c.CheckAccess(&tc); err == nil {
		t.Fatal("CheckAccess let an agent manage")
	}
}

func TestUnknownGrantUserAllowed(t *testing.T) {
	c, err := load(t, `grants_by_hub: true
targets:
  - name: b1
    consoles: [{name: shell, port: x}]
    access: {default: view, grants: [{user: someone-new, level: manage}]}
`)
	if err != nil {
		t.Fatal(err)
	}
	// A plain name is a user of this hub, also one not added yet: it is
	// not taken for a user of another hub.
	if g := c.GrantsOf("someone-new"); len(g) != 1 || g[0].Level != "manage" {
		t.Fatalf("grants %+v", g)
	}
}

func TestGrantUserForms(t *testing.T) {
	for user, ok := range map[string]bool{
		"yancy":            true,
		"yancy@hub-b":      true,
		"yancy@*":          true,
		"yancy@":           false,
		"@hub-b":           false,
		"yancy@Hub B":      false,
		"yancy@hub.b":      false,
		"yancy@hub-b@more": false,
		"Yancy@hub-b":      false,
		"local@hub-b":      false,
	} {
		if err := CheckGrantUser(user); (err == nil) != ok {
			t.Errorf("CheckGrantUser(%q): %v", user, err)
		}
		body := "grants_by_hub: true\ntargets: [{name: b1, consoles: [{name: shell, port: x}], access: {grants: [{user: \"" + user + "\", level: view}]}}]\n"
		if _, err := load(t, body); (err == nil) != ok {
			t.Errorf("loading a grant to %q: %v", user, err)
		}
	}
	// The same name of two hubs is two users, each with a grant.
	if _, err := load(t, `grants_by_hub: true
targets: [{name: b1, consoles: [{name: shell, port: x}], access: {grants: [{user: yancy, level: view}, {user: yancy@hub-b, level: manage}, {user: yancy@*, level: view}]}}]
`); err != nil {
		t.Fatal(err)
	}
}

func TestGrantToThisHubByItsNameRefused(t *testing.T) {
	_, err := load(t, `grants_by_hub: true
mesh: {name: hub-a}
targets: [{name: b1, consoles: [{name: shell, port: x}], access: {grants: [{user: yancy@hub-a, level: view}]}}]
`)
	if err == nil || !strings.Contains(err.Error(), `"yancy@hub-a" names this hub; grant this hub's user as "yancy"`) {
		t.Fatalf("grant to name@<this hub>: %v", err)
	}
	c, err := load(t, `grants_by_hub: true
mesh: {name: hub-a}
targets: [{name: b1, consoles: [{name: shell, port: x}], access: {grants: [{user: yancy@hub-b, level: view}]}}]
`)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckOwnHubGrants(); err != nil {
		t.Fatal(err)
	}
	c.Mesh.Name = "hub-b"
	if err := c.CheckOwnHubGrants(); err == nil || !strings.Contains(err.Error(), "yancy@hub-b") {
		t.Fatalf("renaming this hub to the hub of a grant: %v", err)
	}
}

func TestOldGrantsMigrateToAnyHub(t *testing.T) {
	const old = `users: [{name: yancy, kind: human, token: yancy-token-0123456789}]
targets:
  - name: b1
    consoles: [{name: shell, port: x}]
    access: {grants: [{user: yancy, level: manage}, {user: remote-bob, level: operate}]}
`
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	got := c.Targets[0].Access.Grants
	if len(got) != 2 || got[0].User != "yancy" || got[1].User != "remote-bob@*" || got[1].Level != "operate" {
		t.Fatalf("migrated grants: %+v", got)
	}
	if !c.GrantsByHub || len(c.Notes) != 1 || !strings.Contains(c.Notes[0], `remote-bob@* on "b1"`) {
		t.Fatalf("migration: %v %q", c.GrantsByHub, c.Notes)
	}
	// The migration is saved and runs once: a plain name that is no user
	// here, granted after it, stays a plain name.
	again, err := Load(path)
	if err != nil || again.Targets[0].Access.Grants[1].User != "remote-bob@*" || len(again.Notes) != 0 {
		t.Fatalf("reloaded: %v %+v %q", err, again, again.Notes)
	}
	again.Targets[0].Access.Grants = append(again.Targets[0].Access.Grants, Grant{User: "newcomer", Level: "view"})
	if err := again.Save(); err != nil {
		t.Fatal(err)
	}
	third, err := Load(path)
	if err != nil || third.Targets[0].Access.Grants[2].User != "newcomer" {
		t.Fatalf("a plain grant after the migration: %v %+v", err, third.Targets[0].Access)
	}
}

func TestSetGrantsOfRewritesTargets(t *testing.T) {
	c, err := load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	if g := c.GrantsOf("agent-x"); len(g) != 1 || g[0].Target != "b2" || g[0].Level != "view" {
		t.Fatalf("before: %+v", g)
	}
	want := []UserGrant{{Target: "b1", Level: "operate", Consoles: []string{"shell"}}}
	if err := c.SetGrantsOf("agent-x", want); err != nil {
		t.Fatal(err)
	}
	got := c.GrantsOf("agent-x")
	if len(got) != 1 || got[0].Target != "b1" || got[0].Level != "operate" || !slices.Equal(got[0].Consoles, []string{"shell"}) {
		t.Fatalf("after: %+v", got)
	}
	// alice's grant on b2 and its default stay.
	if a := c.Targets[1].Access; a == nil || a.Default != "none" || len(a.Grants) != 1 || a.Grants[0].User != "alice" {
		t.Fatalf("b2 access %+v", a)
	}
	for name, g := range map[string][]UserGrant{
		"unknown target":  {{Target: "b9", Level: "view"}},
		"bad level":       {{Target: "b1", Level: "root"}},
		"missing console": {{Target: "b1", Level: "view", Consoles: []string{"nope"}}},
		"same target":     {{Target: "b1", Level: "view"}, {Target: "b1", Level: "operate"}},
	} {
		if err := c.SetGrantsOf("agent-x", g); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A refused change changes nothing.
	if got := c.GrantsOf("agent-x"); len(got) != 1 || got[0].Target != "b1" {
		t.Fatalf("after refused changes: %+v", got)
	}
	// A user of another bench may have grants, under a valid name only.
	if err := c.SetGrantsOf("bob.elsewhere", []UserGrant{{Target: "b1", Level: "view"}}); err != nil {
		t.Fatalf("grant to a user of another bench: %v", err)
	}
	for _, name := range []string{"Bob", "bob/b1", "benchhub", ""} {
		if err := c.SetGrantsOf(name, []UserGrant{{Target: "b1", Level: "view"}}); err == nil {
			t.Errorf("grant to %q accepted", name)
		}
	}
	if err := c.SetGrantsOf("agent-x", nil); err != nil || len(c.GrantsOf("agent-x")) != 0 {
		t.Fatalf("clearing: %v %+v", err, c.GrantsOf("agent-x"))
	}
}

func TestRemoveUserDropsGrants(t *testing.T) {
	c, err := load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveUser("agent-x"); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.User("agent-x"); ok {
		t.Fatal("user still there")
	}
	if g := c.GrantsOf("agent-x"); len(g) != 0 {
		t.Fatalf("grants left: %+v", g)
	}
	if g := c.GrantsOf("alice"); len(g) != 1 {
		t.Fatalf("alice's grants: %+v", g)
	}
	if err := c.RemoveUser("agent-x"); err == nil {
		t.Fatal("removed an unknown user")
	}
}

func TestUserKeysAndSave(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " laptop"
	c, err := load(t, "users: [{name: alice, kind: human, token: alice-token-0123456789, ssh_keys: ['"+key+"']}]\n")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := c.UserKeys()
	if err != nil || len(keys["alice"]) != 1 || keys["alice"][0].Name != "laptop" {
		t.Fatalf("keys %+v %v", keys, err)
	}
	if _, err := load(t, "users: [{name: a, kind: human, token: a-token-0123456789abc, ssh_keys: ['"+key+"']}, {name: b, kind: human, token: b-token-0123456789abc, ssh_keys: ['"+key+"']}]\n"); err == nil {
		t.Fatal("one key of two users loaded")
	}

	// Users and access survive a save, and Clone copies them deeply.
	c, err = load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	c.Path = filepath.Join(t.TempDir(), "saved.yaml")
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	again, err := Load(c.Path)
	if err != nil || len(again.Users) != 2 || again.Targets[1].Access == nil || len(again.Targets[1].Access.Grants) != 2 {
		t.Fatalf("reloaded %+v %v", again, err)
	}
	cl := again.Clone()
	cl.Users[0].Name = "changed"
	cl.Targets[1].Access.Grants[0].Level = "operate"
	if again.Users[0].Name != "alice" || again.Targets[1].Access.Grants[0].Level != "view" {
		t.Fatal("Clone shares users or access")
	}
}

// The revision changes with any change of the access, and only then.
func TestAccessRevision(t *testing.T) {
	a := &Access{Default: "view", Grants: []Grant{{User: "claude", Level: "operate", Consoles: []string{"uart0"}}}}
	if a.Revision() != a.Clone().Revision() {
		t.Fatal("a copy has another revision")
	}
	seen := map[string]bool{}
	for _, b := range []*Access{
		nil,
		{},
		a,
		{Default: "none", Grants: a.Grants},
		{Default: "view", Grants: []Grant{{User: "claude", Level: "view", Consoles: []string{"uart0"}}}},
		{Default: "view", Grants: []Grant{{User: "claude", Level: "operate"}}},
	} {
		r := b.Revision()
		if r == "" || seen[r] {
			t.Fatalf("revision %q of %+v is empty or not unique", r, b)
		}
		seen[r] = true
	}
}

// The names of the person at a loopback GDB port and of benchhub itself
// can never be a user's, so nobody signs in as them and no grant names
// them.
func TestReservedNames(t *testing.T) {
	for _, name := range []string{"local", "benchhub"} {
		if err := CheckUserName(name); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("CheckUserName(%q) = %v, want reserved", name, err)
		}
	}
	if err := CheckUserName("locally"); err != nil {
		t.Errorf("a name that only starts with local: %v", err)
	}
}

func TestRenameUserMovesGrants(t *testing.T) {
	c, err := load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	before := c.Clone()
	if err := c.RenameUser("agent-x", " agent-y "); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.User("agent-x"); ok {
		t.Fatal("the old name is still a user")
	}
	u, ok := c.User("agent-y")
	if !ok || u.Token != "agent-x-token-0123456789" || u.Kind != KindAgent {
		t.Fatalf("renamed user: %+v", u)
	}
	if g := c.GrantsOf("agent-y"); len(g) != 1 || g[0].Target != "b2" || g[0].Level != "view" {
		t.Fatalf("grants of the new name: %+v", g)
	}
	if g := c.GrantsOf("agent-x"); len(g) != 0 {
		t.Fatalf("grants left under the old name: %+v", g)
	}
	if g := c.GrantsOf("alice"); len(g) != 1 || g[0].Level != "manage" {
		t.Fatalf("alice's grants: %+v", g)
	}
	// The configuration it was cloned from is untouched.
	if _, ok := before.User("agent-x"); !ok || len(before.GrantsOf("agent-x")) != 1 {
		t.Fatal("the rename changed the clone's source")
	}
	if err := c.CheckUsers(); err != nil {
		t.Fatal(err)
	}
	// The same name changes nothing.
	if err := c.RenameUser("alice", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.User("alice"); !ok {
		t.Fatal("alice is gone")
	}
}

func TestRenameUserRefused(t *testing.T) {
	for name, c := range map[string]struct{ from, to, want string }{
		"unknown user":           {"nobody", "somebody", "unknown user"},
		"bad name":               {"agent-x", "Agent X", "user name"},
		"empty name":             {"agent-x", " ", "user name"},
		"name with a slash":      {"agent-x", "a/b", "user name"},
		"reserved local":         {"agent-x", "local", "reserved"},
		"reserved benchhub":      {"agent-x", "benchhub", "reserved"},
		"taken":                  {"agent-x", "alice", "taken"},
		"grant of nobody here":   {"agent-x", "remote-bob", "no user of this hub"},
		"user a link speaks for": {"agent-x", "carol", "speaks for"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := load(t, twoBoards)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Targets[0].Access = &Access{Grants: []Grant{{User: "remote-bob", Level: "view"}}}
			cfg.Mesh = &Mesh{Name: "here", Links: []Link{{Users: []string{"carol"}}}}
			before := cfg.Clone()
			err = cfg.RenameUser(c.from, c.to)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("rename %q to %q: %v", c.from, c.to, err)
			}
			if !slices.EqualFunc(cfg.Users, before.Users, func(a, b User) bool { return a.Name == b.Name }) ||
				len(cfg.GrantsOf("agent-x")) != 1 || len(cfg.GrantsOf("remote-bob")) != 1 {
				t.Fatalf("a refused rename changed the configuration: %+v", cfg.Users)
			}
		})
	}
}

// A grant to a user of another hub never clashes with a name here, and a
// rename leaves it alone.
func TestRenameUserKeepsOtherHubsGrants(t *testing.T) {
	c, err := load(t, twoBoards)
	if err != nil {
		t.Fatal(err)
	}
	c.Targets[0].Access = &Access{Grants: []Grant{{User: "bob@hub-b", Level: "view"}, {User: "agent-x@*", Level: "operate"}}}
	if err := c.RenameUser("agent-x", "bob"); err != nil {
		t.Fatal(err)
	}
	if g := c.Targets[0].Access.Grants; g[0].User != "bob@hub-b" || g[1].User != "agent-x@*" {
		t.Fatalf("grants of other hubs changed: %+v", g)
	}
	if g := c.GrantsOf("bob"); len(g) != 1 || g[0].Target != "b2" {
		t.Fatalf("bob's grants: %+v", g)
	}
}
