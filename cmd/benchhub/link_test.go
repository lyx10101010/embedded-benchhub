package main

import (
	"bytes"
	"os"
	"path/filepath"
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
	for _, want := range []string{"ID", "NAME", "ADDRESS", "USERS", "OFF", grouped, "192.0.2.20:7300", "alice,claude", "(all)"} {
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
	for _, args := range [][]string{{}, {"bogus"}, {"name", "-config", path}, {"name", "a", "b", "-config", path}} {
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
	if m := load(t, path).Mesh; m.Name != "lab-a" || len(m.Links) != 1 {
		t.Fatalf("changed while running: %+v", m)
	}
	// Listing is safe.
	if code, out, errOut := link("", "list", "-config", path); code != exitOK || !strings.Contains(out, config.FormatHubID(idB)) {
		t.Fatalf("list while running: exit %d, %q, %q", code, out, errOut)
	}
}
