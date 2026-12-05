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

// secretAfter returns the line after the one that starts with prefix.
func secretAfter(t *testing.T, out, prefix string) string {
	t.Helper()
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, prefix) && i+1 < len(lines) {
			return strings.TrimSpace(lines[i+1])
		}
	}
	t.Fatalf("no %q line in %q", prefix, out)
	return ""
}

func TestLinkCommands(t *testing.T) {
	path := userConfig(t, "")

	// No links before this hub has a name.
	code, out, errOut := link("", "add", "lab-b", "-config", path)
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
	if m == nil || m.Name != "lab-a" || len(m.ID) != 32 {
		t.Fatalf("saved mesh: %+v", m)
	}
	id := m.ID

	code, out, errOut = link("", "add", "lab-b", "--address", "192.0.2.20:7300", "--users", "alice,claude", "-config", path)
	if code != exitOK || !strings.HasPrefix(out, "link to lab-b added\n") {
		t.Fatalf("add: exit %d, %q, %q", code, out, errOut)
	}
	secret := secretAfter(t, out, "secret (shown once; on lab-b, run: benchhub link add lab-a --secret-stdin):")
	if len(secret) != 43 || strings.Count(out+errOut, secret) != 1 {
		t.Fatalf("the secret is not printed once: %q %q", out, errOut)
	}
	m = load(t, path).Mesh
	l, ok := m.Link("lab-b")
	if !ok || l.Secret != secret || l.Address != "192.0.2.20:7300" || strings.Join(l.Users, ",") != "alice,claude" || m.ID != id {
		t.Fatalf("saved: %+v", m)
	}

	code, out, errOut = link("", "list", "-config", path)
	if code != exitOK || strings.Contains(out+errOut, secret) {
		t.Fatalf("list: exit %d, %q, %q", code, out, errOut)
	}
	for _, want := range []string{"HUB", "ADDRESS", "USERS", "OFF", "lab-b", "192.0.2.20:7300", "alice,claude"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list lacks %q: %q", want, out)
		}
	}

	// The other side pastes the secret.
	pasted := config.NewLinkSecret()
	code, out, errOut = link(pasted+"\n", "add", "lab-c", "--secret-stdin", "-config", path)
	if code != exitOK || out != "link to lab-c added\n" || strings.Contains(out+errOut, pasted) {
		t.Fatalf("add --secret-stdin: exit %d, %q, %q", code, out, errOut)
	}
	if l, ok := load(t, path).Mesh.Link("lab-c"); !ok || l.Secret != pasted || l.Address != "" {
		t.Fatalf("saved lab-c: %+v", l)
	}
	// A typed password is refused and not printed.
	if code, out, errOut := link("hunter2-hunter2\n", "add", "lab-d", "--secret-stdin", "-config", path); code != exitError || strings.Contains(out+errOut, "hunter2") {
		t.Fatalf("a typed secret: exit %d, %q, %q", code, out, errOut)
	}
	if code, _, errOut := link("", "add", "lab-d", "--secret-stdin", "-config", path); code != exitError || errOut == "" {
		t.Fatalf("no secret on stdin: exit %d, %q", code, errOut)
	}
	if code, _, errOut := link("", "add", "lab-b", "-config", path); code != exitError || !strings.Contains(errOut, "lab-b") {
		t.Fatalf("a second link to lab-b: exit %d, %q", code, errOut)
	}
	if code, _, errOut := link("", "add", "lab-a", "-config", path); code != exitError || !strings.Contains(errOut, "may not name this hub") {
		t.Fatalf("a link to this hub: exit %d, %q", code, errOut)
	}
	if code, _, errOut := link("", "add", "Lab-E", "-config", path); code != exitError || !strings.Contains(errOut, "hub name") {
		t.Fatalf("a bad hub name: exit %d, %q", code, errOut)
	}

	code, out, errOut = link("", "secret", "lab-b", "-config", path)
	if code != exitOK || !strings.HasPrefix(out, "new secret for lab-b (shown once; the link stays down until lab-b has it):\n") {
		t.Fatalf("secret: exit %d, %q, %q", code, out, errOut)
	}
	rotated := secretAfter(t, out, "new secret for lab-b")
	if l, _ := load(t, path).Mesh.Link("lab-b"); len(rotated) != 43 || rotated == secret || l.Secret != rotated {
		t.Fatalf("rotated %q, saved %+v", rotated, l)
	}
	if code, _, errOut := link("", "secret", "lab-x", "-config", path); code != exitError || !strings.Contains(errOut, "lab-x") {
		t.Fatalf("secret of an unknown link: exit %d, %q", code, errOut)
	}

	if code, out, errOut := link("", "rm", "lab-b", "-config", path); code != exitOK || out != "link to lab-b removed\n" {
		t.Fatalf("rm: exit %d, %q, %q", code, out, errOut)
	}
	m = load(t, path).Mesh
	if _, ok := m.Link("lab-b"); ok || len(m.Links) != 1 {
		t.Fatalf("saved after rm: %+v", m)
	}
	if code, _, errOut := link("", "rm", "lab-b", "-config", path); code != exitError || !strings.Contains(errOut, "lab-b") {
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
	if code, _, errOut := link("", "add", "lab-b", "-config", path); code != exitOK {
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
		{"add", "lab-c"},
		{"rm", "lab-b"},
		{"secret", "lab-b"},
	} {
		code, out, errOut := link(config.NewLinkSecret()+"\n", append(args, "-config", path)...)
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
	if code, out, errOut := link("", "list", "-config", path); code != exitOK || !strings.Contains(out, "lab-b") {
		t.Fatalf("list while running: exit %d, %q, %q", code, out, errOut)
	}
}
