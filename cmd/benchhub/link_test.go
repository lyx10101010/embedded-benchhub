package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// meshCmd runs benchhub mesh with stdin and returns the exit code and
// output.
func meshCmd(stdin string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = runMesh(args, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

// link runs benchhub link with stdin and returns the exit code and
// output.
func link(stdin string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = runLink(args, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

// Hub IDs of other hubs, for tests.
const (
	idB = "00000000000000000000000000000002"
	idC = "00000000000000000000000000000003"
)

func TestLinkCommands(t *testing.T) {
	path := userConfig(t, "")

	// No links before this hub has a name.
	code, out, errOut := link("", "add", idB, "-config", path)
	if code != exitError || !strings.Contains(errOut, "set this hub's name first: benchhub mesh name <name>") {
		t.Fatalf("add before a name: exit %d, %q, %q", code, out, errOut)
	}
	if load(t, path).Mesh != nil {
		t.Fatal("a refused add wrote a mesh section")
	}

	if code, out, errOut := meshCmd("", "name", "lab-a", "-config", path); code != exitOK || out != "this hub is now called lab-a\n" {
		t.Fatalf("mesh name: exit %d, %q, %q", code, out, errOut)
	}
	m := load(t, path).Mesh
	if m == nil || m.Name != "lab-a" || m.Key == "" {
		t.Fatalf("saved mesh: %+v", m)
	}
	key := m.Key

	grouped := config.FormatHubID(idB)
	code, out, errOut = link("", "add", strings.ToUpper(grouped), "--address", "192.0.2.20:7300", "--users", "alice,claude", "-config", path)
	if code != exitOK || out != "link to hub "+grouped+" added\n" {
		t.Fatalf("add: exit %d, %q, %q", code, out, errOut)
	}
	m = load(t, path).Mesh
	l, ok := m.LinkByID(idB)
	if !ok || l.ID != idB || l.Address != "192.0.2.20:7300" || strings.Join(l.Users, ",") != "alice,claude" || m.Key != key {
		t.Fatalf("saved: %+v", m)
	}
	if code, out, errOut := link("", "add", idC, "-config", path); code != exitOK || out != "link to hub "+config.FormatHubID(idC)+" added\n" {
		t.Fatalf("add lab-c: exit %d, %q, %q", code, out, errOut)
	}

	code, out, errOut = link("", "list", "-config", path)
	if code != exitOK || strings.Contains(out+errOut, key) {
		t.Fatalf("list: exit %d, %q, %q", code, out, errOut)
	}
	for _, want := range []string{"ID", "NAME", "ADDRESS", "USERS", "OFF", grouped, "192.0.2.20:7300", "alice,claude", "everyone", "dynamic"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list lacks %q: %q", want, out)
		}
	}

	if code, _, errOut := link("", "add", idB, "-config", path); code != exitError || !strings.Contains(errOut, grouped) {
		t.Fatalf("a second link to lab-b: exit %d, %q", code, errOut)
	}
	_, own, _ := m.Identity()
	if code, _, errOut := link("", "add", own, "-config", path); code != exitError || !strings.Contains(errOut, "this hub's own ID") {
		t.Fatalf("a link to this hub: exit %d, %q", code, errOut)
	}
	// A key pasted for an ID is refused and not printed.
	if code, out, errOut := link("", "add", key, "-config", path); code != exitError || strings.Contains(out+errOut, key) {
		t.Fatalf("a key for an ID: exit %d, %q, %q", code, out, errOut)
	}
	// Keys are base64url, so one in 64 starts with "-": it is still the
	// argument, refused and not printed, before or after the flags.
	dashKey := "-7e8MaVFWT-JdwG57rIHaR3LdWDGBJDEIJQCGIVHNnY"
	for _, args := range [][]string{{"add", dashKey, "-config", path}, {"add", "-config", path, dashKey}} {
		if code, out, errOut := link("", args...); code != exitError || strings.Contains(out+errOut, dashKey) {
			t.Fatalf("a key starting with -: %v: exit %d, %q, %q", args[1:], code, out, errOut)
		}
	}

	if code, out, errOut := link("", "rm", idB, "-config", path); code != exitOK || out != "link to hub "+grouped+" removed\n" {
		t.Fatalf("rm: exit %d, %q, %q", code, out, errOut)
	}
	m = load(t, path).Mesh
	if _, ok := m.LinkByID(idB); ok || len(m.Links) != 1 {
		t.Fatalf("saved after rm: %+v", m)
	}
	if code, _, errOut := link("", "rm", idB, "-config", path); code != exitError || !strings.Contains(errOut, idB) {
		t.Fatalf("rm twice: exit %d, %q", code, errOut)
	}
	// The users are untouched by all of this.
	if c := load(t, path); len(c.Users) != 2 || c.Users[0].Token != oldToken {
		t.Fatalf("users changed: %+v", c.Users)
	}
}

func TestMeshNameRefusals(t *testing.T) {
	path := userConfig(t, "")
	if code, _, errOut := meshCmd("", "name", "Lab A", "-config", path); code != exitError || !strings.Contains(errOut, "hub name") {
		t.Fatalf("a bad name: exit %d, %q", code, errOut)
	}
	if load(t, path).Mesh != nil {
		t.Fatal("a refused name was saved")
	}
	// mesh with no arguments prints, so it is not here: it would read the
	// default configuration file.
	for _, args := range [][]string{{"bogus"}, {"name", "-config", path}, {"name", "a", "b", "-config", path}, {"-config", path, "extra"}} {
		if code, _, _ := meshCmd("", args...); code != exitUsage {
			t.Errorf("mesh %q: exit %d, want %d", args, code, exitUsage)
		}
	}
	for _, args := range [][]string{{}, {"bogus"}, {"add", "-config", path}, {"rm", "-config", path}, {"list", "x", "-config", path}} {
		if code, _, _ := link("", args...); code != exitUsage {
			t.Errorf("link %q: exit %d, want %d", args, code, exitUsage)
		}
	}
	// A missing file is created by mesh name, as by user add.
	missing := filepath.Join(t.TempDir(), "new", "benchhub.yaml")
	if code, _, errOut := meshCmd("", "name", "lab-a", "-config", missing); code != exitOK {
		t.Fatalf("mesh name on a new file: exit %d, %q", code, errOut)
	}
	if _, err := os.Stat(missing); err != nil {
		t.Fatal(err)
	}
}

func TestLinkRefusesWhileTheServerRuns(t *testing.T) {
	path := userConfig(t, "")
	if code, _, errOut := meshCmd("", "name", "lab-a", "-config", path); code != exitOK {
		t.Fatalf("mesh name: %q", errOut)
	}
	if code, _, errOut := link("", "add", idB, "-config", path); code != exitOK {
		t.Fatalf("add: %q", errOut)
	}
	c := load(t, path)
	c.Listen = healthServer(t)
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	// Links are changed in Settings, Mesh, not in Settings, Users.
	const wantRunning = "benchhub is running with this configuration; stop it first (systemctl --user stop benchhub) or change the mesh in Settings, Mesh"
	for _, args := range [][]string{
		{"add", idC},
		{"rm", idB},
	} {
		code, out, errOut := link("", append(args, "-config", path)...)
		if code != exitError || !strings.Contains(errOut, wantRunning) || out != "" {
			t.Errorf("link %v while running: exit %d, %q, %q", args, code, out, errOut)
		}
	}
	if code, _, errOut := meshCmd("", "name", "lab-z", "-config", path); code != exitError || !strings.Contains(errOut, wantRunning) {
		t.Errorf("mesh name while running: exit %d, %q", code, errOut)
	}
	if code, _, errOut := meshCmd("", "forget", "lab-b", "-config", path); code != exitError || !strings.Contains(errOut, wantRunning) {
		t.Errorf("mesh forget while running: exit %d, %q", code, errOut)
	}
	if m := load(t, path).Mesh; m.Name != "lab-a" || len(m.Links) != 1 {
		t.Fatalf("changed while running: %+v", m)
	}
	// Listing is safe.
	if code, out, errOut := link("", "list", "-config", path); code != exitOK || !strings.Contains(out, config.FormatHubID(idB)) {
		t.Fatalf("list while running: exit %d, %q, %q", code, out, errOut)
	}
}

func TestMeshPrintsStableID(t *testing.T) {
	path := userConfig(t, "")
	if load(t, path).Mesh != nil {
		t.Fatal("the test config has a mesh already")
	}
	code, out, errOut := meshCmd("", "-config", path)
	if code != exitOK || errOut != "" {
		t.Fatalf("mesh: exit %d, %q, %q", code, out, errOut)
	}
	m := load(t, path).Mesh
	if m == nil || m.Key == "" || m.Name == "" {
		t.Fatalf("the identity was not saved: %+v", m)
	}
	_, id, err := m.Identity()
	if err != nil {
		t.Fatal(err)
	}
	want := "name: " + m.Name + "\nid: " + config.FormatHubID(id) + "\n"
	if out != want {
		t.Fatalf("mesh printed %q, want %q", out, want)
	}
	if strings.Contains(out+errOut, m.Key) {
		t.Fatal("mesh printed the key")
	}
	// The ID is the same the next time, and after a rename.
	if _, again, _ := meshCmd("", "-config", path); again != out {
		t.Fatalf("mesh printed %q the second time", again)
	}
	if code, _, errOut := meshCmd("", "name", "lab-a", "-config", path); code != exitOK {
		t.Fatalf("mesh name: %q", errOut)
	}
	_, renamed, _ := meshCmd("", "-config", path)
	if want := "name: lab-a\nid: " + config.FormatHubID(id) + "\n"; renamed != want {
		t.Fatalf("after a rename: %q, want %q", renamed, want)
	}
	// A file that does not exist yet is made, as by mesh name.
	missing := filepath.Join(t.TempDir(), "new", "benchhub.yaml")
	if code, out, errOut := meshCmd("", "-config", missing); code != exitOK || !strings.HasPrefix(out, "name: ") {
		t.Fatalf("mesh on a new file: exit %d, %q, %q", code, out, errOut)
	}
	if m := load(t, missing).Mesh; m == nil || m.Key == "" {
		t.Fatalf("a new file has no identity: %+v", m)
	}
	// Arguments other than name are refused.
	if code, _, _ := meshCmd("", "bogus"); code != exitUsage {
		t.Fatalf("mesh bogus: exit %d", code)
	}
}

// While benchhub serves the file, mesh prints what is saved, and refuses
// only when printing would mean saving an identity that is not there: the
// running hub would overwrite it, with another key.
func TestMeshWhileTheServerRuns(t *testing.T) {
	path := userConfig(t, "")
	c := load(t, path)
	c.Listen = healthServer(t)
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := meshCmd("", "-config", path)
	if code != exitError || out != "" || !strings.Contains(errOut, "benchhub is running with this configuration") {
		t.Fatalf("mesh without an identity while running: exit %d, %q, %q", code, out, errOut)
	}
	if load(t, path).Mesh != nil {
		t.Fatal("a refused mesh wrote the file")
	}
	// Once the hub has its identity, which it saves when it starts,
	// printing is always allowed.
	c = load(t, path)
	c.EnsureMeshIdentity()
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	_, id, _ := c.Mesh.Identity()
	code, out, errOut = meshCmd("", "-config", path)
	if code != exitOK || out != "name: "+c.Mesh.Name+"\nid: "+config.FormatHubID(id)+"\n" {
		t.Fatalf("mesh while running: exit %d, %q, %q", code, out, errOut)
	}
}

func TestLinkAddByID(t *testing.T) {
	path := userConfig(t, "")
	if code, _, errOut := meshCmd("", "name", "lab-a", "-config", path); code != exitOK {
		t.Fatalf("mesh name: %q", errOut)
	}
	// The ID as shown by the other hub, in capitals and with spaces.
	spelled := strings.ToUpper(strings.ReplaceAll(config.FormatHubID(idB), "-", " "))
	code, out, errOut := link("", "add", spelled, "--users", "alice, claude,alice,", "--address", "192.0.2.20:7300", "-config", path)
	if code != exitOK || out != "link to hub "+config.FormatHubID(idB)+" added\n" {
		t.Fatalf("add: exit %d, %q, %q", code, out, errOut)
	}
	l, ok := load(t, path).Mesh.LinkByID(idB)
	if !ok || l.ID != idB || l.Name != "" || l.Address != "192.0.2.20:7300" || strings.Join(l.Users, ",") != "alice,claude" {
		t.Fatalf("saved: %+v", l)
	}
	// The ID may come after the flags, and the link needs nothing else.
	if code, _, errOut := link("", "add", "-config", path, idC); code != exitOK {
		t.Fatalf("add with the ID last: exit %d, %q", code, errOut)
	}
	if l, _ := load(t, path).Mesh.LinkByID(idC); l == nil || l.Address != "" || len(l.Users) != 0 {
		t.Fatalf("a link with only an ID: %+v", l)
	}
	// Refusals: not an ID, a duplicate, and this hub's own ID.
	_, own, _ := load(t, path).Mesh.Identity()
	for arg, want := range map[string]string{
		"lab-b": "hub ID", config.FormatHubID(idB): "already a link", own: "own ID",
	} {
		if code, _, errOut := link("", "add", arg, "-config", path); code != exitError || !strings.Contains(errOut, want) {
			t.Errorf("add %q: exit %d, %q, want %q", arg, code, errOut, want)
		}
	}
	if n := len(load(t, path).Mesh.Links); n != 2 {
		t.Fatalf("%d links saved", n)
	}
}

func TestLinkRmAmbiguousName(t *testing.T) {
	path := userConfig(t, "")
	if code, _, errOut := meshCmd("", "name", "lab-a", "-config", path); code != exitOK {
		t.Fatalf("mesh name: %q", errOut)
	}
	// Two hubs that present the same name, as the names are learned and
	// nothing makes them unique.
	c := load(t, path)
	c.Mesh.Links = []config.Link{{ID: idB, Name: "lab-x"}, {ID: idC, Name: "lab-x"}}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := link("", "rm", "lab-x", "-config", path)
	if code != exitError || out != "" || !strings.Contains(errOut, "more than one link") || !strings.Contains(errOut, "hub ID") {
		t.Fatalf("rm of a shared name: exit %d, %q, %q", code, out, errOut)
	}
	if n := len(load(t, path).Mesh.Links); n != 2 {
		t.Fatalf("a refused rm left %d links", n)
	}
	// The ID names one of them.
	if code, out, errOut := link("", "rm", config.FormatHubID(idC), "-config", path); code != exitOK || out != "link to hub "+config.FormatHubID(idC)+" removed\n" {
		t.Fatalf("rm by ID: exit %d, %q, %q", code, out, errOut)
	}
	if links := load(t, path).Mesh.Links; len(links) != 1 || links[0].ID != idB {
		t.Fatalf("saved: %+v", links)
	}
	// Now the name is unique, and removes the other.
	if code, _, errOut := link("", "rm", "lab-x", "-config", path); code != exitOK {
		t.Fatalf("rm by name: %q", errOut)
	}
}

// Nothing in the help of the mesh commands speaks of a secret.
func TestMeshHelpHasNoSecret(t *testing.T) {
	_, a, _ := meshCmd("", "help")
	_, b, _ := link("", "help")
	for _, text := range []string{a, b, meshUsage, linkUsage} {
		if strings.Contains(strings.ToLower(text), "secret") {
			t.Fatalf("help mentions a secret: %s", text)
		}
	}
	// The bare command, on a line of its own: "benchhub mesh name" is
	// another command.
	bare := false
	for _, line := range strings.Split(a, "\n") {
		bare = bare || strings.TrimSpace(line) == "benchhub mesh"
	}
	if !bare {
		t.Fatalf("mesh help lacks the bare command: %s", a)
	}
}

// Adding an ignored hub by hand is a decision, which lifts the ignore,
// as in the page and the REST API.
func TestLinkAddLiftsIgnore(t *testing.T) {
	path := userConfig(t, "")
	if code, _, errOut := meshCmd("", "name", "lab-a", "-config", path); code != exitOK {
		t.Fatalf("mesh name: %q", errOut)
	}
	cfg := load(t, path)
	cfg.Mesh.Ignored = []string{idC, idB}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := link("", "add", config.FormatHubID(idB), "-config", path); code != exitOK {
		t.Fatalf("add an ignored hub: exit %d, %q, %q", code, out, errOut)
	}
	m := load(t, path).Mesh
	if _, ok := m.LinkByID(idB); !ok || len(m.Ignored) != 1 || m.Ignored[0] != idC {
		t.Fatalf("saved: links %+v, ignored %v", m.Links, m.Ignored)
	}
}

func TestMeshNameRefusesANameAGrantNames(t *testing.T) {
	path := userConfig(t, "")
	cfg := load(t, path)
	cfg.Targets[0].Access.Grants = append(cfg.Targets[0].Access.Grants, config.Grant{User: "carol@lab-b", Level: "view"})
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	// lab-b is the hub carol@lab-b is for: as this hub's name, the grant
	// would match nobody, and the file would not load.
	code, _, errOut := meshCmd("", "name", "lab-b", "-config", path)
	if code != exitError || !strings.Contains(errOut, "give this hub another name") {
		t.Fatalf("mesh name lab-b: exit %d, %q", code, errOut)
	}
	if m := load(t, path).Mesh; m != nil && m.Name == "lab-b" {
		t.Fatal("the refused name was saved")
	}
	if code, _, errOut := meshCmd("", "name", "lab-a", "-config", path); code != exitOK {
		t.Fatalf("mesh name lab-a: exit %d, %q", code, errOut)
	}
	if _, err := config.Load(path); err != nil {
		t.Fatal(err)
	}
}

func TestMeshForget(t *testing.T) {
	path := userConfig(t, "")
	if code, _, errOut := meshCmd("", "forget", "lab-b", "-config", path); code != exitError || !strings.Contains(errOut, "set this hub's name first") {
		t.Fatalf("forget before a name: exit %d, %q", code, errOut)
	}
	if code, _, errOut := meshCmd("", "name", "lab-a", "-config", path); code != exitOK {
		t.Fatalf("mesh name: %q", errOut)
	}
	cfg := load(t, path)
	cfg.Targets[0].Access.Grants = append(cfg.Targets[0].Access.Grants,
		config.Grant{User: "carol@lab-b", Level: "view"}, config.Grant{User: "dan@lab-c", Level: "view"})
	cfg.Mesh.KnownHubs = map[string]string{idB: "lab-b", idC: "lab-c"}
	cfg.Mesh.Applied = map[string]int64{idB: 4, idC: 1}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"forget"}, {"forget", "lab-x"}, {"forget", "lab-b", "lab-c"}} {
		if code, out, _ := meshCmd("", append(args, "-config", path)...); code == exitOK || out != "" {
			t.Errorf("mesh %v: exit %d, %q", args, code, out)
		}
	}
	if m := load(t, path).Mesh; len(m.KnownHubs) != 2 {
		t.Fatalf("a refused forget changed the file: %+v", m)
	}
	code, out, errOut := meshCmd("", "forget", "lab-b", "-config", path)
	if code != exitOK || out != "hub "+config.FormatHubID(idB)+" forgotten\n" {
		t.Fatalf("forget lab-b: exit %d, %q, %q", code, out, errOut)
	}
	if code, _, errOut := meshCmd("", "forget", config.FormatHubID(idC), "-config", path); code != exitOK {
		t.Fatalf("forget by ID: exit %d, %q", code, errOut)
	}
	m := load(t, path).Mesh
	if len(m.KnownHubs) != 0 || len(m.Applied) != 0 {
		t.Fatalf("not forgotten: %+v", m)
	}
	if !slices.Contains(grantUsersOf(load(t, path)), "carol@lab-b") {
		t.Fatal("a grant went with the hub")
	}
}

// grantUsersOf lists the users of every grant in c.
func grantUsersOf(c *config.Config) []string {
	var out []string
	for _, tg := range c.Targets {
		if tg.Access != nil {
			for _, g := range tg.Access.Grants {
				out = append(out, g.User)
			}
		}
	}
	return out
}
