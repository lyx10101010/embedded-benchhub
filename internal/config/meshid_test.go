package config

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const zeroSeedID = "139e3940e64b5491722088d9a0d74162"

func TestParseHubID(t *testing.T) {
	const id = "3f9c0e12aaaabbbbccccdddd00001111"
	for _, in := range []string{
		id,
		"3f9c-0e12-aaaa-bbbb-cccc-dddd-0000-1111",
		"3F9C-0E12-AAAA-BBBB-CCCC-DDDD-0000-1111",
		" 3f9c 0e12 aaaa bbbb cccc dddd 0000 1111\n",
	} {
		got, err := ParseHubID(in)
		if err != nil || got != id {
			t.Errorf("ParseHubID(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{
		"", id[:31], id + "0", "3f9c0e12aaaabbbbccccdddd0000111g", "not an id",
	} {
		if got, err := ParseHubID(in); err == nil {
			t.Errorf("ParseHubID(%q) = %q, want an error", in, got)
		}
	}
	if got := FormatHubID(id); got != "3f9c-0e12-aaaa-bbbb-cccc-dddd-0000-1111" {
		t.Errorf("FormatHubID = %q", got)
	}
	if got := ShortHubID(id); got != "3f9c0e12" {
		t.Errorf("ShortHubID = %q", got)
	}
	if got := ShortHubID("abc"); got != "abc" {
		t.Errorf("ShortHubID of a short string = %q", got)
	}
}

func TestParseHubIDHidesPastedText(t *testing.T) {
	// A key pasted where an ID belongs must not land in an error, a log
	// or a page: only text that looks like an ID is shown back.
	key := NewMeshKey()
	for _, in := range []string{key, "secret: " + key, "ab-cd SECRET"} {
		_, err := ParseHubID(in)
		if err == nil || strings.Contains(err.Error(), in) || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), key[:8]) {
			t.Errorf("ParseHubID(%q): %v", in, err)
		}
		if err != nil && !strings.Contains(err.Error(), fmt.Sprintf("%d characters", len([]rune(in)))) {
			t.Errorf("ParseHubID(%q) does not give the length: %v", in, err)
		}
		cfg := meshConfig(&Mesh{Name: "lab-a", Key: NewMeshKey(), Links: []Link{{ID: in}}})
		if err := cfg.CheckMesh(); err == nil || strings.Contains(err.Error(), in) || strings.Contains(err.Error(), key[:8]) {
			t.Errorf("CheckMesh with link ID %q: %v", in, err)
		}
		cfg = meshConfig(&Mesh{Name: "lab-a", Key: NewMeshKey(), Ignored: []string{in}})
		if err := cfg.CheckMesh(); err == nil || strings.Contains(err.Error(), in) || strings.Contains(err.Error(), key[:8]) {
			t.Errorf("CheckMesh with ignored %q: %v", in, err)
		}
	}
	// Text shaped like an ID is shown, so a typo can be found.
	if _, err := ParseHubID("3f9c-0e12-abc"); err == nil || !strings.Contains(err.Error(), "3f9c-0e12-abc") {
		t.Errorf("a short ID: %v", err)
	}
}

func TestMeshKeyDecodedStrictly(t *testing.T) {
	// The zero seed is 43 "A"s; a last character whose unused bits are
	// set encodes the same bytes, and is not the key benchhub wrote.
	if _, _, err := (&Mesh{Key: strings.Repeat("A", 42) + "B"}).Identity(); err == nil {
		t.Fatal("a key with stray bits was accepted")
	}
	if _, _, err := (&Mesh{Key: strings.Repeat("A", 43)}).Identity(); err != nil {
		t.Fatal(err)
	}
}

func TestHubIDOfKnownKey(t *testing.T) {
	pub := ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey)
	if got := HubIDOf(pub); got != zeroSeedID {
		t.Fatalf("HubIDOf(zero seed) = %s, want %s", got, zeroSeedID)
	}
	m := &Mesh{Key: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
	_, id, err := m.Identity()
	if err != nil || id != zeroSeedID {
		t.Fatalf("Identity of the zero seed: %q, %v", id, err)
	}
}

func TestDefaultHubName(t *testing.T) {
	for in, want := range map[string]string{
		"Lab_PC.example": "lab-pc",
		"---":            "hub",
		"":               "hub",
		"UPPER":          "upper",
		".example":       "hub",
		"a__b.c":         "a-b", // cut at the first dot; "__" becomes "--", then one "-"
		"bench  pc":      "bench-pc",
		"café":           "caf",
		strings.Repeat("a", 31) + "-" + strings.Repeat("b", 8): strings.Repeat("a", 31),
	} {
		got := DefaultHubName(in)
		if got != want {
			t.Errorf("DefaultHubName(%q) = %q, want %q", in, got, want)
		}
		if err := CheckHubName(got); err != nil {
			t.Errorf("DefaultHubName(%q) = %q breaks the name rule: %v", in, got, err)
		}
	}
	long := DefaultHubName(strings.Repeat("abcd-", 8))
	if len(long) > 32 || strings.HasSuffix(long, "-") {
		t.Errorf("40 characters gave %q", long)
	}
}

func stubHostname(t *testing.T, name string) {
	t.Helper()
	old := Hostname
	Hostname = func() (string, error) { return name, nil }
	t.Cleanup(func() { Hostname = old })
}

func TestLoadDoesNotCreateMeshKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	if err := os.WriteFile(path, []byte("listen: 127.0.0.1:7300\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Mesh != nil {
		t.Fatalf("Load made a mesh section: %+v", c.Mesh)
	}
	body, _ := os.ReadFile(path)
	if strings.Contains(string(body), "key") {
		t.Fatalf("Load changed the file:\n%s", body)
	}
	if err := os.WriteFile(path, []byte("mesh: {name: lab-a}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Mesh.Key != "" {
		t.Fatal("Load made a key")
	}
}

func TestLoadOrCreateKeepsMeshKey(t *testing.T) {
	stubHostname(t, "Lab_PC.example")
	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	c, created, err := LoadOrCreate(path)
	if err != nil || !created {
		t.Fatalf("create: %v, %v", created, err)
	}
	_, id, err := c.Mesh.Identity()
	if err != nil {
		t.Fatal(err)
	}
	if c.Mesh.Name != "lab-pc" || id == "" {
		t.Fatalf("name %q, identity %q", c.Mesh.Name, id)
	}
	again, created, err := LoadOrCreate(path)
	if err != nil || created {
		t.Fatalf("second: %v, %v", created, err)
	}
	_, id2, err := again.Mesh.Identity()
	if err != nil || id2 != id || again.Mesh.Key != c.Mesh.Key || again.Mesh.Name != "lab-pc" {
		t.Fatalf("second load: id %q (want %q), %v", id2, id, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v, %v", info, err)
	}

	// An existing file without a mesh section gets one, once.
	old := filepath.Join(t.TempDir(), "old.yaml")
	if err := os.WriteFile(old, []byte("listen: 127.0.0.1:7300\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o1, _, err := LoadOrCreate(old)
	if err != nil {
		t.Fatal(err)
	}
	o2, _, err := LoadOrCreate(old)
	if err != nil {
		t.Fatal(err)
	}
	if o1.Mesh == nil || o1.Mesh.Key == "" || o1.Mesh.Key != o2.Mesh.Key {
		t.Fatalf("keys %q and %q", o1.Mesh.Key, o2.Mesh.Key)
	}

	// A name the owner chose is kept.
	named := filepath.Join(t.TempDir(), "named.yaml")
	if err := os.WriteFile(named, []byte("mesh: {name: my-hub}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n, _, err := LoadOrCreate(named)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := n.Mesh.Identity(); n.Mesh.Name != "my-hub" || err != nil {
		t.Fatalf("name %q, %v", n.Mesh.Name, err)
	}
}

func TestEnsureMeshIdentityReportsChange(t *testing.T) {
	stubHostname(t, "bench")
	c := Default()
	if !c.EnsureMeshIdentity() || c.Mesh == nil || c.Mesh.Name != "bench" {
		t.Fatalf("first call: %+v", c.Mesh)
	}
	if c.EnsureMeshIdentity() {
		t.Fatal("second call reported a change")
	}
}

func TestMeshKeyNotInJSON(t *testing.T) {
	c := Default()
	c.EnsureMeshIdentity()
	for _, v := range []any{c.Mesh, c} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), c.Mesh.Key) || strings.Contains(string(b), `"key"`) {
			t.Fatalf("the key is in the JSON: %s", b)
		}
	}
	if cl := c.Clone(); cl.Mesh.Key != c.Mesh.Key {
		t.Fatal("Clone dropped the key")
	}
}

func TestBadMeshKeyErrorHidesIt(t *testing.T) {
	const bad = "not-a-valid-key-SECRETSECRET"
	_, _, err := (&Mesh{Key: bad}).Identity()
	if err == nil || strings.Contains(err.Error(), "SECRETSECRET") {
		t.Fatalf("Identity: %v", err)
	}
	if _, _, err := (&Mesh{}).Identity(); err == nil {
		t.Fatal("no key, no error")
	}
	var nilMesh *Mesh
	if _, _, err := nilMesh.Identity(); err == nil {
		t.Fatal("nil mesh, no error")
	}
	_, err = meshConfig(&Mesh{Name: "lab-a", Key: bad}).normalize()
	if err == nil || strings.Contains(err.Error(), "SECRETSECRET") {
		t.Fatalf("normalize: %v", err)
	}
	// A key of the right length but wrong characters.
	_, _, err = (&Mesh{Key: strings.Repeat("!", 43)}).Identity()
	if err == nil || strings.Contains(err.Error(), "!!!") {
		t.Fatalf("43 bad characters: %v", err)
	}
	// Valid base64url of the wrong length.
	_, _, err = (&Mesh{Key: "AAAA"}).Identity()
	if err == nil || strings.Contains(err.Error(), "AAAA") {
		t.Fatalf("short key: %v", err)
	}
}

func TestCheckMeshLinkIDs(t *testing.T) {
	key := NewMeshKey()
	_, own, err := (&Mesh{Key: key}).Identity()
	if err != nil {
		t.Fatal(err)
	}
	const (
		b = "00000000000000000000000000000001"
		c = "00000000000000000000000000000002"
	)
	manyIgnored := make([]string, MaxIgnored+1)
	for i := range manyIgnored {
		manyIgnored[i] = fmt.Sprintf("%032x", i+100)
	}
	cases := []struct {
		name string
		m    *Mesh
		want string
	}{
		{"duplicate ID", &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: b}, {ID: b}}}, "two links"},
		{"duplicate ID in another spelling", &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: b}, {ID: FormatHubID(b)}}}, "two links"},
		{"own ID", &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: own}}}, "this hub"},
		{"malformed ID", &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: "xyz"}}}, "hub ID"},
		{"bad learned name", &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: b, Name: "Bad Name"}}}, "hub name"},
		{"bad address", &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: b, Address: "lab-b"}}}, "want host:port"},
		{"bad user", &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: b, Users: []string{"Bad Name"}}}}, "user name"},
		{"ignored and linked", &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: b}}, Ignored: []string{b}}, "ignored"},
		{"ignored own ID", &Mesh{Name: "lab-a", Key: key, Ignored: []string{own}}, "this hub"},
		{"malformed ignored", &Mesh{Name: "lab-a", Key: key, Ignored: []string{"zz"}}, "hub ID"},
		{"too many ignored", &Mesh{Name: "lab-a", Key: key, Ignored: manyIgnored}, "at most"},
		{"bad key", &Mesh{Name: "lab-a", Key: "nope"}, "key"},
	}
	for _, tc := range cases {
		err := meshConfig(tc.m).CheckMesh()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", tc.name, err, tc.want)
		}
	}

	ok := &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: FormatHubID(b), Name: "lab-b", Address: "192.0.2.20:7300", Users: []string{"alice"}}, {ID: c}}, Ignored: []string{" " + FormatHubID("00000000000000000000000000000003")}}
	cfg := meshConfig(ok)
	if err := cfg.CheckMesh(); err != nil {
		t.Fatalf("valid mesh: %v", err)
	}
	if ok.Links[0].ID != b || ok.Ignored[0] != "00000000000000000000000000000003" {
		t.Fatalf("IDs were not normalized: %+v", ok)
	}
	// Two links may present the same learned name.
	same := &Mesh{Name: "lab-a", Key: key, Links: []Link{{ID: b, Name: "x"}, {ID: c, Name: "x"}}}
	if err := meshConfig(same).CheckMesh(); err != nil {
		t.Fatalf("same learned name: %v", err)
	}
}

func TestFindLink(t *testing.T) {
	const (
		b = "00000000000000000000000000000001"
		c = "00000000000000000000000000000002"
		d = "00000000000000000000000000000003"
	)
	m := &Mesh{Name: "lab-a", Links: []Link{{ID: b, Name: "lab-b"}, {ID: c, Name: "twin"}, {ID: d, Name: "twin"}, {ID: "00000000000000000000000000000004"}}}
	if l, ok := m.LinkByID(FormatHubID(c)); !ok || l.ID != c {
		t.Fatalf("LinkByID: %v %v", l, ok)
	}
	if _, ok := m.LinkByID("00000000000000000000000000000009"); ok {
		t.Fatal("LinkByID found a stranger")
	}
	if l, err := m.FindLink("lab-b"); err != nil || l.ID != b {
		t.Fatalf("by name: %v, %v", l, err)
	}
	if l, err := m.FindLink(FormatHubID(d)); err != nil || l.ID != d {
		t.Fatalf("by ID: %v, %v", l, err)
	}
	if _, err := m.FindLink("twin"); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Fatalf("ambiguous name: %v", err)
	}
	if _, err := m.FindLink("nobody"); err == nil || !errors.Is(err, ErrNoLink) {
		t.Fatalf("unknown: %v", err)
	}
	var nilMesh *Mesh
	if _, err := nilMesh.FindLink("lab-b"); err == nil {
		t.Fatal("nil mesh found a link")
	}
	// An ID wins over a name that looks like it.
	m.Links = append(m.Links, Link{ID: "00000000000000000000000000000005", Name: b})
	if l, err := m.FindLink(b); err != nil || l.ID != b {
		t.Fatalf("ID should win: %v, %v", l, err)
	}
}

func TestDiscoveryOn(t *testing.T) {
	off := false
	on := true
	for _, tc := range []struct {
		m    *Mesh
		want bool
	}{{nil, true}, {&Mesh{}, true}, {&Mesh{Discovery: &on}, true}, {&Mesh{Discovery: &off}, false}} {
		if got := tc.m.DiscoveryOn(); got != tc.want {
			t.Errorf("%+v: %v", tc.m, got)
		}
	}
	m := &Mesh{Discovery: &off, Ignored: []string{"x"}}
	cp := m.Clone()
	*cp.Discovery = true
	cp.Ignored[0] = "y"
	if *m.Discovery || m.Ignored[0] != "x" {
		t.Fatal("Clone shares Discovery or Ignored")
	}
}

func TestOldMeshConfigIsExplained(t *testing.T) {
	const want = "mesh: links now use hub IDs instead of names and secrets; remove the mesh section's id and links and add the hubs again (docs/mesh.md)"
	const id = "00000000000000000000000000000001"
	for name, body := range map[string]string{
		"mesh id":           "mesh: {name: lab-a, id: 0123456789abcdef0123456789abcdef}\n",
		"link hub, secret":  "mesh:\n  name: lab-a\n  links:\n    - {hub: lab-b, secret: q0SxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxM}\n",
		"link id and hub":   "mesh:\n  name: lab-a\n  links:\n    - {id: " + id + ", hub: lab-b}\n",
		"link id, secret":   "mesh:\n  name: lab-a\n  links:\n    - {id: " + id + ", secret: q0SxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxM}\n",
		"empty secret only": "mesh:\n  name: lab-a\n  links:\n    - {id: " + id + ", secret: \"\"}\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "benchhub.yaml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, load := range []func(string) error{
				func(p string) error { _, err := Load(p); return err },
				func(p string) error { _, _, err := LoadOrCreate(p); return err },
			} {
				err := load(path)
				if err == nil || !strings.HasSuffix(err.Error(), want) {
					t.Fatalf("got %v, want an error ending %q", err, want)
				}
				if strings.Contains(err.Error(), "q0S") {
					t.Fatalf("the error shows the secret: %v", err)
				}
			}
			if got, _ := os.ReadFile(path); string(got) != body {
				t.Fatalf("the file was changed:\n%s", got)
			}
		})
	}
}
