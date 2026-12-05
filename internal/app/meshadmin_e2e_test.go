//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// wantRenameNotice is what renaming this hub says.
const wantRenameNotice = "renaming closed every link; the other hubs must change their link to this hub's new name"

// closedAddr is a loopback address nothing listens on, for links that
// dial: a test never reaches beyond this machine.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// meshJSON sends a request as the local administrator (secret "") or with
// a token, checks the status and decodes the reply.
func meshJSON(t *testing.T, b *bench, method, path string, body any, want int) (map[string]any, string) {
	t.Helper()
	code, raw := b.do(method, path, "", body)
	if code != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, code, want, raw)
	}
	out := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &out)
	return out, raw
}

// savedMesh is the mesh section of b's configuration file.
func savedMesh(t *testing.T, b *bench) *config.Mesh {
	t.Helper()
	b.app.mu.Lock()
	path := b.app.cfg.Path
	b.app.mu.Unlock()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return &config.Mesh{} // nothing saved yet
	}
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Mesh == nil {
		return &config.Mesh{}
	}
	return c.Mesh
}

// meshAdminRoutes are every route of the mesh's admin API, with a body
// that would be valid.
var meshAdminRoutes = []struct {
	method, path string
	body         any
}{
	{"GET", "/api/v1/admin/mesh", nil},
	{"PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-a"}},
	{"GET", "/api/v1/admin/mesh/activity", nil},
	{"POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-b"}},
	{"PUT", "/api/v1/admin/mesh/links/lab-b", map[string]any{"off": true}},
	{"DELETE", "/api/v1/admin/mesh/links/lab-b", nil},
	{"POST", "/api/v1/admin/mesh/links/lab-b/secret", nil},
}

func TestMeshAdminNeedsAdmin(t *testing.T) {
	b := newDisconnectedBench(t)
	for _, r := range meshAdminRoutes {
		for _, secret := range []string{humanSecret, agentSecret} {
			code, raw := b.do(r.method, r.path, secret, r.body)
			if code != http.StatusForbidden || !strings.Contains(raw, `"code":"admin_only"`) {
				t.Errorf("%s %s with a user's token: %d %s", r.method, r.path, code, raw)
			}
		}
	}
	if m := savedMesh(t, b); m.Name != "" || len(m.Links) != 0 {
		t.Fatalf("a refused request changed the file: %+v", m)
	}
	t.Run("not over the mesh", meshAdminNotOverTheMesh)
}

// meshAdminNotOverTheMesh sends every admin route of the mesh to lab-b
// through lab-a's link, as alice and as lab-a's bench browser: MeshHandler
// has none of them.
func meshAdminNotOverTheMesh(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a := mb.hub("lab-a")
	alice := auth.Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "alice"}}
	for _, p := range []auth.Principal{alice, auth.LocalAdmin()} {
		rt, err := a.app.node.Transport(p, "lab-b")
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range meshAdminRoutes {
			var body *strings.Reader
			if r.body != nil {
				j, _ := json.Marshal(r.body)
				body = strings.NewReader(string(j))
			} else {
				body = strings.NewReader("")
			}
			req, _ := http.NewRequest(r.method, "http://lab-b"+r.path, body)
			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatalf("%s %s from %s: %v", r.method, r.path, p.Name, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s on lab-b for %s of lab-a: %d, want 404", r.method, r.path, p.Name, resp.StatusCode)
			}
		}
	}
	b := mb.hub("lab-b")
	if got := b.app.node.Self(); got != "lab-b" {
		t.Fatalf("lab-b is called %q now", got)
	}
	if links := b.app.node.Links(); len(links) != 1 || links[0].Hub != "lab-a" || links[0].State == "off" {
		t.Fatalf("lab-b's links changed: %+v", links)
	}
}

func TestMeshAdminRefusals(t *testing.T) {
	b := newDisconnectedBench(t)
	bad := func(method, path string, body any, want int, wantText string) {
		t.Helper()
		code, raw := b.do(method, path, "", body)
		if code != want || !strings.Contains(raw, wantText) {
			t.Fatalf("%s %s %v: %d %s, want %d with %q", method, path, body, code, raw, want, wantText)
		}
	}
	// No links without this hub's name.
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-b"}, http.StatusBadRequest, "mesh.name")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"name": "Lab A"}, http.StatusBadRequest, "hub name")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab.a"}, http.StatusBadRequest, "hub name")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"holder_grace": "soon"}, http.StatusBadRequest, "holder_grace")
	meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-a"}, http.StatusOK)

	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "LAB-B"}, http.StatusBadRequest, "hub name")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-b/x"}, http.StatusBadRequest, "hub name")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{}, http.StatusBadRequest, "hub name")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-a"}, http.StatusBadRequest, "may not name this hub")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-b", "address": "nowhere"}, http.StatusBadRequest, "host:port")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-b", "users": []string{"no body"}}, http.StatusBadRequest, "users")
	// A typed password is refused, and never shown back.
	const typed = "correct-horse-battery"
	code, raw := b.do("POST", "/api/v1/admin/mesh/links", "", map[string]any{"hub": "lab-b", "secret": typed})
	if code != http.StatusBadRequest || strings.Contains(raw, typed) || !strings.Contains(raw, "generated") {
		t.Fatalf("a typed secret: %d %s", code, raw)
	}
	// Unknown fields are refused rather than ignored.
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-b", "secrets": "x"}, http.StatusBadRequest, "unknown field")

	addr := closedAddr(t)
	out, _ := meshJSON(t, b, "POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-b", "address": addr}, http.StatusCreated)
	secret, _ := out["secret"].(string)
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-b"}, http.StatusBadRequest, "lab-b")
	// The link of a typed secret keeps its old one, and no error shows it.
	code, raw = b.do("PUT", "/api/v1/admin/mesh/links/lab-b", "", map[string]any{"secret": typed})
	if code != http.StatusBadRequest || strings.Contains(raw, typed) || strings.Contains(raw, secret) {
		t.Fatalf("PUT a typed secret: %d %s", code, raw)
	}
	bad("PUT", "/api/v1/admin/mesh/links/lab-b", map[string]any{"hub": "lab-a"}, http.StatusBadRequest, "may not name this hub")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"name": ""}, http.StatusBadRequest, "mesh.name")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-b"}, http.StatusBadRequest, "may not name this hub")

	bad("PUT", "/api/v1/admin/mesh/links/lab-x", map[string]any{"off": true}, http.StatusNotFound, "lab-x")
	bad("DELETE", "/api/v1/admin/mesh/links/lab-x", nil, http.StatusNotFound, "lab-x")
	bad("POST", "/api/v1/admin/mesh/links/lab-x/secret", nil, http.StatusNotFound, "lab-x")

	m := savedMesh(t, b)
	if m.Name != "lab-a" || len(m.Links) != 1 || m.Links[0].Secret != secret || m.Links[0].Address != addr || m.Links[0].Off {
		t.Fatalf("refusals changed the file: %+v", m)
	}
	if strings.Contains(b.log.String(), secret) {
		t.Fatal("the log shows a link secret")
	}
}

var hexID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestMeshAdminLinks(t *testing.T) {
	b := newDisconnectedBench(t)
	out, _ := meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-a"}, http.StatusOK)
	id, _ := out["id"].(string)
	if out["name"] != "lab-a" || !hexID.MatchString(id) || out["holder_grace"] != "2m" {
		t.Fatalf("PUT name: %v", out)
	}
	if n, ok := out["notice"]; ok {
		t.Fatalf("naming a hub that had no name says %q", n)
	}
	if m := savedMesh(t, b); m.Name != "lab-a" || m.ID != id {
		t.Fatalf("saved: %+v", m)
	}
	if b.app.node.Self() != "lab-a" || b.app.node.ID() != id {
		t.Fatalf("the node is %q %q", b.app.node.Self(), b.app.node.ID())
	}

	// A link without a secret gets a new one, shown in this reply only.
	addr := closedAddr(t)
	out, _ = meshJSON(t, b, "POST", "/api/v1/admin/mesh/links",
		map[string]any{"hub": "lab-b", "address": addr, "users": []string{"alice", "local@lab-b"}}, http.StatusCreated)
	secret, _ := out["secret"].(string)
	if len(secret) != 43 || out["hub"] != "lab-b" || out["secret_set"] != true || out["address"] != addr {
		t.Fatalf("POST link: %v", out)
	}
	if _, err := config.DecodeLinkSecret(secret); err != nil {
		t.Fatalf("the new secret does not decode: %v", err)
	}
	m := savedMesh(t, b)
	if l, ok := m.Link("lab-b"); !ok || l.Secret != secret || l.Address != addr || strings.Join(l.Users, ",") != "alice,local@lab-b" {
		t.Fatalf("saved: %+v", m)
	}
	out, raw := meshJSON(t, b, "GET", "/api/v1/admin/mesh", nil, http.StatusOK)
	if strings.Contains(raw, secret) || strings.Contains(raw, `"secret":`) {
		t.Fatalf("GET shows a secret: %s", raw)
	}
	links, _ := out["links"].([]any)
	if len(links) != 1 {
		t.Fatalf("GET links: %s", raw)
	}
	l0, _ := links[0].(map[string]any)
	if l0["hub"] != "lab-b" || l0["secret_set"] != true || l0["state"] == "" || l0["state"] == nil {
		t.Fatalf("GET link: %v", l0)
	}
	if _, ok := out["hubs"].([]any); !ok {
		t.Fatalf("GET has no hubs: %s", raw)
	}

	// A pasted secret, with what pasting adds, is saved trimmed and not
	// shown back.
	pasted := config.NewLinkSecret()
	out, raw = meshJSON(t, b, "POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-c", "secret": " " + pasted + "\n"}, http.StatusCreated)
	if strings.Contains(raw, `"secret":`) || strings.Contains(raw, pasted) || out["secret_set"] != true {
		t.Fatalf("POST with a pasted secret: %s", raw)
	}
	if l, ok := savedMesh(t, b).Link("lab-c"); !ok || l.Secret != pasted || l.Address != "" {
		t.Fatalf("saved lab-c: %+v", l)
	}
	// A duplicate is refused, and changes nothing.
	if code, raw := b.do("POST", "/api/v1/admin/mesh/links", "", map[string]any{"hub": "lab-c"}); code != http.StatusBadRequest {
		t.Fatalf("a second link to lab-c: %d %s", code, raw)
	}
	if l, _ := savedMesh(t, b).Link("lab-c"); l.Secret != pasted {
		t.Fatal("a refused duplicate changed lab-c's secret")
	}

	// Rotating gives a new secret, once.
	out, _ = meshJSON(t, b, "POST", "/api/v1/admin/mesh/links/lab-b/secret", nil, http.StatusOK)
	rotated, _ := out["secret"].(string)
	if len(rotated) != 43 || rotated == secret || out["hub"] != "lab-b" {
		t.Fatalf("rotate: %v", out)
	}
	if l, _ := savedMesh(t, b).Link("lab-b"); l.Secret != rotated {
		t.Fatalf("saved after rotating: %+v", l)
	}

	// Editing changes what it names and keeps the rest.
	out, raw = meshJSON(t, b, "PUT", "/api/v1/admin/mesh/links/lab-b", map[string]any{"off": true, "users": []string{"claude"}}, http.StatusOK)
	if strings.Contains(raw, `"secret":`) || out["off"] != true || out["state"] != "off" {
		t.Fatalf("PUT link: %s", raw)
	}
	l, _ := savedMesh(t, b).Link("lab-b")
	if !l.Off || l.Secret != rotated || l.Address != addr || strings.Join(l.Users, ",") != "claude" {
		t.Fatalf("saved after PUT: %+v", l)
	}
	// The other hub was renamed: the link follows.
	meshJSON(t, b, "PUT", "/api/v1/admin/mesh/links/lab-c", map[string]any{"hub": "lab-d", "address": addr}, http.StatusOK)
	m = savedMesh(t, b)
	if _, ok := m.Link("lab-c"); ok {
		t.Fatalf("lab-c is still linked: %+v", m)
	}
	if l, ok := m.Link("lab-d"); !ok || l.Secret != pasted || l.Address != addr {
		t.Fatalf("saved lab-d: %+v", m)
	}
	meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"holder_grace": "90s"}, http.StatusOK)
	if m := savedMesh(t, b); m.HolderGrace != "90s" || m.Name != "lab-a" || m.ID != id {
		t.Fatalf("saved grace: %+v", m)
	}
	if d := b.app.holderGrace(); d != 90*time.Second {
		t.Fatalf("holder grace in use: %v", d)
	}

	// Removing.
	if code, raw := b.do("DELETE", "/api/v1/admin/mesh/links/lab-b", "", nil); code != http.StatusNoContent {
		t.Fatalf("DELETE: %d %s", code, raw)
	}
	m = savedMesh(t, b)
	if _, ok := m.Link("lab-b"); ok || len(m.Links) != 1 {
		t.Fatalf("saved after DELETE: %+v", m)
	}
	ls := b.app.node.Links()
	if len(ls) != 1 || ls[0].Hub != "lab-d" {
		t.Fatalf("the node's links: %+v", ls)
	}
	for _, s := range []string{secret, rotated, pasted} {
		if strings.Contains(b.log.String(), s) {
			t.Fatal("the log shows a link secret")
		}
	}
}

func TestMeshAdminRenameNotice(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a, b := mb.hub("lab-a"), mb.hub("lab-b")
	eventually(t, "lab-a's link is up", func() bool { return linkState(a.app, "lab-b") == "connected" })

	out, _ := meshJSON(t, a, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-z"}, http.StatusOK)
	if out["notice"] != wantRenameNotice || out["name"] != "lab-z" {
		t.Fatalf("rename: %v", out)
	}
	if a.app.node.Self() != "lab-z" || savedMesh(t, a).Name != "lab-z" {
		t.Fatal("the new name is not in use")
	}
	// lab-b knows this hub as lab-a: the link stays down.
	eventually(t, "lab-b forgets lab-a", func() bool { return !knows(b.app, "lab-a") })
	time.Sleep(300 * time.Millisecond)
	if knows(b.app, "lab-z") {
		t.Fatalf("lab-b reaches lab-z without a link to it: %+v", b.app.node.Hubs())
	}
	// Changing only the grace says nothing.
	out, _ = meshJSON(t, a, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-z", "holder_grace": "1m"}, http.StatusOK)
	if _, ok := out["notice"]; ok {
		t.Fatalf("an unchanged name says %v", out["notice"])
	}
}

// linkState is the state of a's link to hub.
func linkState(a *App, hub string) string {
	for _, l := range a.node.Links() {
		if l.Hub == hub {
			return l.State
		}
	}
	return ""
}

func TestMeshAdminActivity(t *testing.T) {
	b := newDisconnectedBench(t)
	meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-a"}, http.StatusOK)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(b.srv.URL, "http") + "/mesh/v1/link"
	c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Benchhub-Mesh-Hub": {"lab-q"}}})
	if err != nil {
		t.Fatal(err)
	}
	// Going away without a handshake is a refused one.
	_ = c.CloseNow()

	var acts []map[string]any
	eventually(t, "the refusal is in the activity", func() bool {
		code, raw := b.do("GET", "/api/v1/admin/mesh/activity", "", nil)
		if code != http.StatusOK {
			t.Fatalf("activity: %d %s", code, raw)
		}
		acts = nil
		if err := json.Unmarshal([]byte(raw), &acts); err != nil {
			t.Fatalf("activity: %v %s", err, raw)
		}
		for _, e := range acts {
			if d, _ := e["detail"].(string); strings.Contains(d, "lab-q") && e["kind"] == "mesh" {
				return true
			}
		}
		return false
	})
}

func TestMeshAdminActivityIsAList(t *testing.T) {
	b := newDisconnectedBench(t)
	if _, raw := meshJSON(t, b, "GET", "/api/v1/admin/mesh/activity", nil, http.StatusOK); strings.TrimSpace(raw) != "[]" {
		t.Fatalf("no activity: %s", raw)
	}
	out, raw := meshJSON(t, b, "GET", "/api/v1/admin/mesh", nil, http.StatusOK)
	if out["name"] != "" || !strings.Contains(raw, `"links":[]`) || !strings.Contains(raw, `"hubs":[]`) {
		t.Fatalf("not in a mesh: %s", raw)
	}
}
