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

func TestOldTokensRefused(t *testing.T) {
	_, err := load(t, "tokens:\n  - {name: me, role: human, secret: 0123456789abcdef}\n")
	if err == nil || !strings.Contains(err.Error(), "owner and agents") {
		t.Fatalf("tokens section: %v", err)
	}
	_, err = load(t, "ssh_authorized_keys: [ssh-ed25519 AAAA me]\n")
	if err == nil || !strings.Contains(err.Error(), "owner.ssh_keys") {
		t.Fatalf("ssh_authorized_keys: %v", err)
	}
}

func TestAgentIdleRelease(t *testing.T) {
	c := Default()
	if d, err := c.AgentIdleReleaseDuration(); err != nil || d != 10*time.Minute {
		t.Fatalf("agent idle release %v %v", d, err)
	}
	if d, err := (&Config{AgentIdleRelease: "0"}).AgentIdleReleaseDuration(); err != nil || d != 0 {
		t.Fatalf("agent idle release off: %v %v", d, err)
	}
	if _, err := (&Config{AgentIdleRelease: "soon"}).AgentIdleReleaseDuration(); err == nil {
		t.Fatal("a bad agent idle release was accepted")
	}
}

// A file without an owner token gets one, and the file is saved with it.
func TestOwnerTokenMadeWhenMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte("listen: 127.0.0.1:7300\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, err := LoadOrCreate(path)
	if err != nil || len(c.Owner.Token) < MinTokenLength {
		t.Fatalf("owner %+v, %v", c.Owner, err)
	}
	again, err := Load(path)
	if err != nil || again.Owner.Token != c.Owner.Token {
		t.Fatalf("the owner token was not saved: %+v, %v", again.Owner, err)
	}
}

func TestOwnerName(t *testing.T) {
	c := Default()
	if c.OwnerName() != "owner" {
		t.Fatalf("no hub name: %q", c.OwnerName())
	}
	c.Mesh = &Mesh{Name: "lab-a"}
	if c.OwnerName() != "lab-a" {
		t.Fatalf("defaults to the hub name: %q", c.OwnerName())
	}
	c.Owner.Name = "Ada Lovelace"
	if c.OwnerName() != "Ada Lovelace" || c.CheckPeople() != nil {
		t.Fatalf("owner name %q, %v", c.OwnerName(), c.CheckPeople())
	}
	// '@' and '/' would make the owner look like an agent of another hub
	// in timelines, or like a board.
	for _, bad := range []string{"local", "benchhub", " ada", "a\x00b", strings.Repeat("a", 65), "claude@lab-a", "lab-a/imx"} {
		if CheckOwnerName(bad) == nil {
			t.Errorf("owner name %q accepted", bad)
		}
	}
	for _, bad := range []string{"claude@lab-a", "a/b"} {
		if CheckAgentName(bad) == nil {
			t.Errorf("agent name %q accepted", bad)
		}
	}
}

// Names of a file from before the owner lose their '@' and '/' to '-',
// and the notes say so.
func TestLegacyNamesLoseAtAndSlash(t *testing.T) {
	c, err := load(t, "users:\n  - {name: al@home, kind: human, admin: true, password_hash: $2a$10$abcdefghijklmnopqrstuv, token: alice-token-0123456789}\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Owner.Name != "al-home" || !strings.Contains(strings.Join(c.Notes, "\n"), `owner "al@home" is now called "al-home"`) {
		t.Fatalf("owner %q, notes %q", c.Owner.Name, c.Notes)
	}
}

func TestAgentsAddRenameTokenRemove(t *testing.T) {
	c := Default()
	a, err := c.AddAgent(" claude ")
	if err != nil || a.Name != "claude" || CheckAgentID(a.ID) != nil || len(a.Token) < MinTokenLength {
		t.Fatalf("added %+v, %v", a, err)
	}
	if _, err := c.AddAgent("claude"); err == nil {
		t.Fatal("a second agent of one name was added")
	}
	for _, bad := range []string{"", "Claude", "a b", "a+b", "a@b", "local", "benchhub"} {
		if _, err := c.AddAgent(bad); err == nil {
			t.Errorf("agent name %q accepted", bad)
		}
	}
	b, err := c.AddAgent("codex")
	if err != nil || b.ID == a.ID || b.Token == a.Token {
		t.Fatalf("second agent %+v, %v", b, err)
	}
	if err := c.CheckPeople(); err != nil {
		t.Fatal(err)
	}

	// A rename keeps the ID and the token.
	if err := c.RenameAgent(a.ID, "codex"); err == nil {
		t.Fatal("renamed to another agent's name")
	}
	if err := c.RenameAgent(a.ID, "claude-2"); err != nil {
		t.Fatal(err)
	}
	if got, ok := c.Agent(a.ID); !ok || got.Name != "claude-2" || got.Token != a.Token {
		t.Fatalf("after the rename: %+v", got)
	}
	if got, err := c.FindAgent("claude-2"); err != nil || got.ID != a.ID {
		t.Fatalf("FindAgent by name: %+v, %v", got, err)
	}
	if got, err := c.FindAgent(strings.ToUpper(a.ID)); err != nil || got.ID != a.ID {
		t.Fatalf("FindAgent by ID: %+v, %v", got, err)
	}
	if _, err := c.FindAgent("nobody"); err == nil {
		t.Fatal("found an agent that does not exist")
	}

	tok, err := c.NewAgentToken(a.ID)
	if err != nil || tok == a.Token {
		t.Fatalf("new token %q, %v", tok, err)
	}
	if err := c.RemoveAgent(a.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Agent(a.ID); ok || len(c.Agents) != 1 {
		t.Fatalf("agents after removing: %+v", c.Agents)
	}
	if err := c.RemoveAgent(a.ID); err == nil {
		t.Fatal("removed an unknown agent")
	}
	if _, err := c.NewAgentToken(a.ID); err == nil {
		t.Fatal("gave an unknown agent a token")
	}
}

// A token says who signs in, so the owner and every agent have their own.
func TestTokensAreUnique(t *testing.T) {
	c := Default()
	a, _ := c.AddAgent("claude")
	c.Agents[0].Token = c.Owner.Token
	if err := c.CheckPeople(); err == nil {
		t.Fatal("an agent with the owner's token passed")
	}
	c.Agents[0].Token = a.Token
	b, _ := c.AddAgent("codex")
	c.Agents[1].Token = a.Token
	if err := c.CheckPeople(); err == nil {
		t.Fatalf("two agents with one token passed: %+v", b)
	}
}

func TestOwnerKeysAndSave(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " laptop"
	c, err := load(t, "owner: {token: owner-token-0123456789, ssh_keys: ['"+key+"']}\n")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := c.OwnerKeys()
	if err != nil || len(keys) != 1 || keys[0].Name != "laptop" {
		t.Fatalf("keys %+v %v", keys, err)
	}
	if _, err := load(t, "owner: {ssh_keys: ['"+key+"', '"+key+"']}\n"); err == nil {
		t.Fatal("one key listed twice loaded")
	}

	// The owner, agents and shares survive a save, and Clone copies them
	// deeply.
	body := `owner: {name: ada, token: owner-token-0123456789}
agents:
  - {id: 0123456789abcdef0123456789abcdef, name: claude, token: claude-token-0123456789}
targets:
  - name: b1
    agents: view
    consoles: [{name: shell, port: /dev/ttyUSB0}]
    share:
      hubs: [{hub: ` + idB + `, name: lab-b, level: operate}]
      others: view
`
	c, err = load(t, body)
	if err != nil {
		t.Fatal(err)
	}
	c.Path = filepath.Join(t.TempDir(), "saved.yaml")
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	again, err := Load(c.Path)
	if err != nil || again.Owner.Name != "ada" || len(again.Agents) != 1 || again.Targets[0].Agents != "view" ||
		again.Targets[0].Share == nil || len(again.Targets[0].Share.Hubs) != 1 || again.Targets[0].Share.Others != "view" {
		t.Fatalf("reloaded %+v %v", again, err)
	}
	cl := again.Clone()
	cl.Agents[0].Name = "changed"
	cl.Owner.SSHKeys = append(cl.Owner.SSHKeys, "x")
	cl.Targets[0].Share.Hubs[0].Level = "manage"
	if again.Agents[0].Name != "claude" || len(again.Owner.SSHKeys) != 0 || again.Targets[0].Share.Hubs[0].Level != "operate" {
		t.Fatal("Clone shares agents, keys or shares")
	}
}

func TestShareValidation(t *testing.T) {
	board := func(share string) string {
		return "targets:\n  - name: b1\n    consoles: [{name: shell, port: /dev/ttyUSB0}]\n    share: " + share + "\n"
	}
	for name, share := range map[string]string{
		"bad level":      "{hubs: [{hub: " + idB + ", level: owner}]}",
		"bad hub":        "{hubs: [{hub: lab-b, level: view}]}",
		"hub twice":      "{hubs: [{hub: " + idB + ", level: view}, {hub: " + FormatHubID(idB) + ", level: operate}]}",
		"bad others":     "{others: all}",
		"unknown fields": "{users: [alice]}",
	} {
		if _, err := load(t, board(share)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
	// IDs are written canonically, and a bad label is only dropped.
	c, err := load(t, board("{hubs: [{hub: "+strings.ToUpper(FormatHubID(idB))+", name: Lab_B, level: View}]}"))
	if err != nil {
		t.Fatal(err)
	}
	if h := c.Targets[0].Share.Hubs[0]; h.Hub != idB || h.Name != "" || h.Level != "view" {
		t.Fatalf("share %+v", h)
	}
	// Agents operate by default; that is not written.
	c, err = load(t, "targets:\n  - name: b1\n    agents: operate\n    consoles: [{name: shell, port: /dev/ttyUSB0}]\n")
	if err != nil || c.Targets[0].Agents != "" || c.Targets[0].AgentLevel() != "operate" {
		t.Fatalf("agents %q, %v", c.Targets[0].Agents, err)
	}
	// A board is not shared with its own hub.
	key := NewMeshKey()
	m := &Mesh{Name: "lab-a", Key: key}
	_, own, _ := m.Identity()
	_, err = load(t, "mesh: {name: lab-a, key: "+key+"}\n"+board("{hubs: [{hub: "+own+", level: view}]}"))
	if err == nil || !strings.Contains(err.Error(), "own hub") {
		t.Fatalf("a share with this hub: %v", err)
	}
}

func TestRelabelShares(t *testing.T) {
	c := Default()
	c.Targets = []Target{
		{Name: "b1", Share: &Share{Hubs: []HubShare{{Hub: idB, Name: "lab-b", Level: "view"}, {Hub: idC, Name: "lab-c", Level: "view"}}}},
		{Name: "b2"},
		{Name: "b3", Share: &Share{Hubs: []HubShare{{Hub: idB, Level: "operate"}}}},
	}
	before := c.Clone()
	if !c.RelabelShares(idB, "lab-b2") {
		t.Fatal("nothing relabelled")
	}
	if c.Targets[0].Share.Hubs[0].Name != "lab-b2" || c.Targets[0].Share.Hubs[1].Name != "lab-c" || c.Targets[2].Share.Hubs[0].Name != "lab-b2" {
		t.Fatalf("shares %+v %+v", c.Targets[0].Share, c.Targets[2].Share)
	}
	if before.Targets[0].Share.Hubs[0].Name != "lab-b" {
		t.Fatal("relabelling changed a clone")
	}
	if c.RelabelShares(idB, "lab-b2") || c.RelabelShares(idB, "Bad Name") {
		t.Fatal("relabelled to the same or a bad name")
	}
}

// The revision changes with any change of the agent level or the share,
// and only then.
func TestShareRevision(t *testing.T) {
	a := Target{Agents: "view", Share: &Share{Hubs: []HubShare{{Hub: idB, Level: "operate"}}}}
	b := a
	b.Share = a.Share.Clone()
	if a.Revision() != b.Revision() {
		t.Fatal("a copy has another revision")
	}
	// A label follows a rename by itself: an editor that loaded the board
	// before is not refused for it.
	b.Share.Hubs[0].Name = "lab-b-renamed"
	if a.Revision() != b.Revision() {
		t.Fatal("a new label changed the revision")
	}
	seen := map[string]bool{}
	for _, x := range []Target{
		{},
		a,
		{Agents: "none", Share: a.Share},
		{Agents: "view"},
		{Agents: "view", Share: &Share{Others: "view"}},
		{Agents: "view", Share: &Share{Hubs: []HubShare{{Hub: idB, Level: "view"}}}},
	} {
		r := x.Revision()
		if r == "" || seen[r] {
			t.Fatalf("revision %q of %+v is empty or not unique", r, x)
		}
		seen[r] = true
	}
}

// legacyFile is a file from before the owner: an administrator, another
// administrator, a person, two agents, grants, a mesh level and the
// fields that followed renames.
const legacyFile = `users:
  - {name: bob, kind: human, token: bob-token-0123456789}
  - {name: alice, kind: human, admin: true, password_hash: $2a$10$abcdefghijklmnopqrstuv, token: alice-token-0123456789, ssh_keys: ['%s'], ble: true}
  - {name: carol, kind: human, admin: true, token: carol-token-0123456789}
  - {name: claude, kind: agent, token: claude-token-0123456789}
  - {name: codex, kind: agent, token: codex-token-0123456789, ble: true}
grants_by_hub: true
targets:
  - name: b1
    consoles: [{name: shell, port: /dev/ttyUSB0}]
    access:
      default: view
      mesh: operate
      grants:
        - {user: claude, level: operate}
        - {user: bob@lab-b, level: manage, consoles: [shell]}
  - name: b2
    consoles: [{name: shell, port: /dev/ttyUSB1}]
    access: {default: none}
  - name: b3
    consoles: [{name: shell, port: /dev/ttyUSB2}]
  - name: b4
    consoles: [{name: shell, port: /dev/ttyUSB3}, {name: rtt, port: /dev/ttyUSB4}]
    access:
      default: none
      grants:
        - {user: codex, level: manage, consoles: [rtt]}
        - {user: bob, level: manage}
mesh:
  name: lab-a
  renames: [{seq: 1, from: al, to: alice}]
  applied: {` + idB + `: 3}
  known_hubs: {` + idB + `: lab-b}
  seen_versions: {` + idB + `: 7}
  directory_version: 12
  links:
    - {id: ` + idB + `, name: lab-b, users: [bob]}
`

// A file from before the owner is converted once: the first administrator
// who is a person becomes the owner, agents keep their tokens under new
// IDs, the rest is dropped, and each step is noted for the log.
func TestLegacyConversion(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	sp, _ := ssh.NewPublicKey(pub)
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " laptop"
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte(strings.Replace(legacyFile, "%s", key, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	if o := c.Owner; o.Name != "alice" || o.Token != "alice-token-0123456789" || !strings.HasPrefix(o.PasswordHash, "$2a$") || len(o.SSHKeys) != 1 {
		t.Fatalf("owner %+v", o)
	}
	if len(c.Agents) != 2 || c.Agents[0].Name != "claude" || c.Agents[0].Token != "claude-token-0123456789" ||
		c.Agents[1].Name != "codex" || CheckAgentID(c.Agents[0].ID) != nil || c.Agents[0].ID == c.Agents[1].ID {
		t.Fatalf("agents %+v", c.Agents)
	}
	if s := c.Targets[0].Share; s == nil || s.Others != "operate" || len(s.Hubs) != 0 || c.Targets[0].Agents != "" {
		t.Fatalf("b1 share %+v, agents %q", s, c.Targets[0].Agents)
	}
	if c.Targets[1].Share != nil {
		t.Fatalf("b2 share %+v", c.Targets[1].Share)
	}
	// Agents get what the most able of them could do before, at most
	// operate: operate through claude's grant on b1, nothing on b2, view
	// on b3 without an access block, and operate through codex's grant
	// on one console of b4. A person's grant counts for no agent.
	for i, want := range []string{"", "none", "view", ""} {
		if got := c.Targets[i].Agents; got != want {
			t.Errorf("%s: agents %q, want %q", c.Targets[i].Name, got, want)
		}
	}
	notes := strings.Join(c.Notes, "\n")
	for _, want := range []string{`"alice" is now this hub's owner`, `agent "claude"`, `agent "codex"`, `person "bob" was dropped`,
		`person "carol" was dropped`, `device "b1": its 2 grants were dropped`, `device "b1": other hubs may operate it`, "lab-b no longer lists users",
		`device "b1": this hub's agents may operate it`, `device "b2": this hub's agents may not see it`, `device "b3": this hub's agents may view it`,
		"codex could use the Bluetooth adapter"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	// The file is written in the new form, and reads back the same.
	body, _ := os.ReadFile(path)
	for _, gone := range []string{"users:", "grants", "access:", "renames", "applied", "known_hubs", "seen_versions", "directory_version", "grants_by_hub", "ble:"} {
		if strings.Contains(string(body), gone) {
			t.Errorf("the saved file still has %q:\n%s", gone, body)
		}
	}
	again, err := Load(path)
	if err != nil || len(again.Notes) != 0 || !slices.Equal(again.Agents, c.Agents) || again.Owner.Token != c.Owner.Token {
		t.Fatalf("reloaded: %+v, notes %v, %v", again.Agents, again.Notes, err)
	}
}

// With the ble tool group on, every converted agent may use the adapter,
// also those whose own setting did not let them; the notes say so.
func TestLegacyConversionBLEGroupOn(t *testing.T) {
	c, err := load(t, "mcp_tools_on: [ble]\nusers:\n  - {name: claude, kind: agent, token: claude-token-0123456789}\n  - {name: codex, kind: agent, token: codex-token-0123456789, ble: true}\n")
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(c.Notes, "\n"); !strings.Contains(notes, "every agent may use the Bluetooth adapter") || !strings.Contains(notes, "also claude,") {
		t.Fatalf("notes:\n%s", notes)
	}
}

// A file whose people include no administrator gets an owner without a
// password, to be set with the setup code; an owner already there stays.
func TestLegacyConversionWithoutAdministrator(t *testing.T) {
	c, err := load(t, "users: [{name: bob, kind: human, token: bob-token-0123456789}]\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.HasOwnerPassword() || c.Owner.Token == "bob-token-0123456789" || len(c.Agents) != 0 {
		t.Fatalf("owner %+v, agents %+v", c.Owner, c.Agents)
	}
	c, err = load(t, "owner: {token: owner-token-0123456789}\nusers: [{name: alice, kind: human, admin: true, token: alice-token-0123456789}]\n")
	if err != nil || c.Owner.Token != "owner-token-0123456789" {
		t.Fatalf("owner %+v, %v", c.Owner, err)
	}
	// An administrator with a token and no password keeps the token
	// through setup, and is told how to set the password.
	c, err = load(t, "users: [{name: alice, kind: human, admin: true, token: alice-token-0123456789}]\n")
	if err != nil || c.Owner.Token != "alice-token-0123456789" || !c.Owner.KeepTokenAtSetup || !strings.Contains(strings.Join(c.Notes, "\n"), "had no password") {
		t.Fatalf("owner %+v, notes %q, %v", c.Owner, c.Notes, err)
	}
	// Once a password is set the token is the owner's like any other.
	c, err = load(t, "owner: {password_hash: $2a$10$abcdefghijklmnopqrstuv, token: owner-token-0123456789, keep_token_at_setup: true}\n")
	if err != nil || c.Owner.KeepTokenAtSetup {
		t.Fatalf("owner %+v, %v", c.Owner, err)
	}
}
