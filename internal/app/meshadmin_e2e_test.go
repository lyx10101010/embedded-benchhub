//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/mesh"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// wantRenameNotice is what renaming this hub says.
const wantRenameNotice = "renaming closed every link; they come back by themselves, and the other hubs learn the new name"

// Hub IDs of hubs that are not there, for links that need not come up.
const (
	idB = "00000000000000000000000000000002"
	idC = "00000000000000000000000000000003"
)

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

// meshJSON sends a request as the administrator ada, checks the status
// and decodes the reply.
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
	{"GET", "/api/v1/admin/mesh/users", nil},
	{"POST", "/api/v1/admin/mesh/links", map[string]any{"id": idB}},
	{"PUT", "/api/v1/admin/mesh/links/lab-b", map[string]any{"off": true}},
	{"DELETE", "/api/v1/admin/mesh/links/lab-b", nil},
	{"POST", "/api/v1/admin/mesh/pending/" + idB + "/accept", map[string]any{"users": []string{"alice"}}},
	{"POST", "/api/v1/admin/mesh/pending/" + idB + "/ignore", nil},
	{"DELETE", "/api/v1/admin/mesh/known/lab-b", nil},
}

func TestMeshAdminRequiresAdmin(t *testing.T) {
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
// through lab-a's link, as alice and as lab-a's administrator: MeshHandler
// has none of them.
func meshAdminNotOverTheMesh(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a := mb.hub("lab-a")
	alice := auth.Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "alice"}}
	ada := auth.Principal{Actor: target.Actor{Kind: target.KindHuman, Name: adminName, Admin: true}, BLE: true}
	for _, p := range []auth.Principal{alice, ada} {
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
	if links := b.app.node.Links(); len(links) != 1 || links[0].Name != "lab-a" || links[0].State == "off" {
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
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"name": "Lab A"}, http.StatusBadRequest, "hub name")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab.a"}, http.StatusBadRequest, "hub name")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"holder_grace": "soon"}, http.StatusBadRequest, "holder_grace")
	// A hub is always in the mesh: no name would take it out.
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"name": ""}, http.StatusBadRequest, "a hub always has a name in the mesh")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"name": "  "}, http.StatusBadRequest, "a hub always has a name in the mesh")
	out, _ := meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-a"}, http.StatusOK)
	own, _ := out["id"].(string)
	key := savedMesh(t, b).Key
	if !hexID.MatchString(own) || key == "" {
		t.Fatalf("this hub's ID %q", own)
	}

	bad("POST", "/api/v1/admin/mesh/links", map[string]any{}, http.StatusBadRequest, "the other hub's ID")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"id": "lab-b"}, http.StatusBadRequest, "hub ID")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"id": own}, http.StatusBadRequest, "this hub's own ID")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"id": idB, "address": "nowhere"}, http.StatusBadRequest, "host:port")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"id": idB, "users": []string{"no body"}}, http.StatusBadRequest, "users")
	// A key pasted for an ID is refused, and never shown back.
	code, raw := b.do("POST", "/api/v1/admin/mesh/links", "", map[string]any{"id": key})
	if code != http.StatusBadRequest || strings.Contains(raw, key) || !strings.Contains(raw, "characters") {
		t.Fatalf("a key for an ID: %d %s", code, raw)
	}
	// The fields of links with secrets are gone, and unknown fields are
	// refused rather than ignored.
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"hub": "lab-b"}, http.StatusBadRequest, "unknown field")
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"id": idB, "secret": "x"}, http.StatusBadRequest, "unknown field")

	addr := closedAddr(t)
	meshJSON(t, b, "POST", "/api/v1/admin/mesh/links", map[string]any{"id": idB, "address": addr}, http.StatusCreated)
	bad("POST", "/api/v1/admin/mesh/links", map[string]any{"id": config.FormatHubID(idB)}, http.StatusBadRequest, config.FormatHubID(idB))
	bad("PUT", "/api/v1/admin/mesh/links/"+idB, map[string]any{"id": idC}, http.StatusBadRequest, "cannot change")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"name": ""}, http.StatusBadRequest, "a hub always has a name in the mesh")
	bad("PUT", "/api/v1/admin/mesh", map[string]any{"discovery": "yes"}, http.StatusBadRequest, "invalid JSON")

	bad("PUT", "/api/v1/admin/mesh/links/lab-x", map[string]any{"off": true}, http.StatusNotFound, "lab-x")
	bad("DELETE", "/api/v1/admin/mesh/links/lab-x", nil, http.StatusNotFound, "lab-x")
	bad("DELETE", "/api/v1/admin/mesh/links/"+idC, nil, http.StatusNotFound, idC)

	m := savedMesh(t, b)
	if m.Name != "lab-a" || len(m.Links) != 1 || m.Links[0].ID != idB || m.Links[0].Address != addr || m.Links[0].Off || m.Key != key {
		t.Fatalf("refusals changed the file: %+v", m)
	}
	if strings.Contains(b.log.String(), key) {
		t.Fatal("the log shows the key")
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
	m := savedMesh(t, b)
	if _, saved, err := m.Identity(); m.Name != "lab-a" || err != nil || saved != id {
		t.Fatalf("saved: %+v, %v", m, err)
	}
	key := m.Key
	if b.app.node.Self() != "lab-a" || b.app.node.ID() != id {
		t.Fatalf("the node is %q %q", b.app.node.Self(), b.app.node.ID())
	}

	// A link to an ID as a person writes it.
	addr := closedAddr(t)
	out, raw := meshJSON(t, b, "POST", "/api/v1/admin/mesh/links",
		map[string]any{"id": strings.ToUpper(config.FormatHubID(idB)), "address": addr, "users": []string{"alice", "watcher"}}, http.StatusCreated)
	if out["id"] != idB || out["address"] != addr || out["state"] == "" || out["state"] == nil || strings.Contains(raw, "secret") {
		t.Fatalf("POST link: %s", raw)
	}
	if l, ok := savedMesh(t, b).LinkByID(idB); !ok || l.Address != addr || strings.Join(l.Users, ",") != "alice,watcher" {
		t.Fatalf("saved: %+v", l)
	}
	// The person at another hub's bench machine is nobody special any
	// more.
	_, raw = meshJSON(t, b, "POST", "/api/v1/admin/mesh/links",
		map[string]any{"id": idC, "users": []string{"local@lab-c"}}, http.StatusBadRequest)
	if !strings.Contains(raw, "local@lab-c is gone: users sign in by name now") {
		t.Fatalf("a link for local@lab-c: %s", raw)
	}
	// One without an address waits to be dialed.
	out, _ = meshJSON(t, b, "POST", "/api/v1/admin/mesh/links", map[string]any{"id": idC}, http.StatusCreated)
	if out["state"] != "listening" {
		t.Fatalf("POST a link without an address: %v", out)
	}
	out, raw = meshJSON(t, b, "GET", "/api/v1/admin/mesh", nil, http.StatusOK)
	if strings.Contains(raw, key) || strings.Contains(raw, `"key"`) {
		t.Fatalf("GET shows the key: %s", raw)
	}
	links, _ := out["links"].([]any)
	if len(links) != 2 {
		t.Fatalf("GET links: %s", raw)
	}
	l0, _ := links[0].(map[string]any)
	if l0["id"] != idB || l0["state"] == "" || l0["state"] == nil {
		t.Fatalf("GET link: %v", l0)
	}
	if _, ok := out["hubs"].([]any); !ok {
		t.Fatalf("GET has no hubs: %s", raw)
	}

	// Editing changes what it names and keeps the rest.
	out, _ = meshJSON(t, b, "PUT", "/api/v1/admin/mesh/links/"+config.FormatHubID(idB), map[string]any{"off": true, "users": []string{"claude"}}, http.StatusOK)
	if out["off"] != true || out["state"] != "off" || out["id"] != idB {
		t.Fatalf("PUT link: %v", out)
	}
	l, _ := savedMesh(t, b).LinkByID(idB)
	if !l.Off || l.Address != addr || strings.Join(l.Users, ",") != "claude" {
		t.Fatalf("saved after PUT: %+v", l)
	}
	meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"holder_grace": "90s"}, http.StatusOK)
	if m := savedMesh(t, b); m.HolderGrace != "90s" || m.Name != "lab-a" || m.Key != key {
		t.Fatalf("saved grace: %+v", m)
	}
	if d := b.app.holderGrace(); d != 90*time.Second {
		t.Fatalf("holder grace in use: %v", d)
	}

	// Removing.
	if code, raw := b.do("DELETE", "/api/v1/admin/mesh/links/"+idB, "", nil); code != http.StatusNoContent {
		t.Fatalf("DELETE: %d %s", code, raw)
	}
	m = savedMesh(t, b)
	if _, ok := m.LinkByID(idB); ok || len(m.Links) != 1 {
		t.Fatalf("saved after DELETE: %+v", m)
	}
	ls := b.app.node.Links()
	if len(ls) != 1 || ls[0].ID != idC {
		t.Fatalf("the node's links: %+v", ls)
	}
	if strings.Contains(b.log.String(), key) {
		t.Fatal("the log shows the key")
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
	// lab-b knows this hub by its ID: the link comes back, and lab-b
	// learns the new name.
	eventually(t, "lab-b reaches lab-z and not lab-a", func() bool {
		return knows(b.app, "lab-z") && !knows(b.app, "lab-a") && linkState(b.app, "lab-z") == "connected"
	})
	// Changing only the grace says nothing.
	out, _ = meshJSON(t, a, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-z", "holder_grace": "1m"}, http.StatusOK)
	if _, ok := out["notice"]; ok {
		t.Fatalf("an unchanged name says %v", out["notice"])
	}
}

// linkState is the state of a's link to the hub that presents the name
// hub.
func linkState(a *App, hub string) string {
	for _, l := range a.node.Links() {
		if l.Name == hub {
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
	c, _, err := websocket.Dial(ctx, url, nil)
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
			if d, _ := e["detail"].(string); strings.Contains(d, "handshake refused from 127.0.0.1") && e["kind"] == "mesh" {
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

// waitUntil waits up to d for ok.
func waitUntil(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("not within %v: %s", d, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// requestingPair is lab-a and lab-b, where lab-b removed its link to
// lab-a: lab-a waits for lab-b to accept it, and lab-b holds its request.
// It returns lab-a's ID.
func requestingPair(t *testing.T) (a, b *bench, idA string) {
	t.Helper()
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a, b = mb.hub("lab-a"), mb.hub("lab-b")
	idA = hubIDOf(t, mb.hubs["lab-a"].cfg)
	if err := b.app.RemoveLink(idA); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, "lab-a asks lab-b", func() bool {
		return len(b.app.node.Pending()) == 1 && linkState(a.app, "lab-b") == "pending"
	})
	return a, b, idA
}

func TestAcceptRequest(t *testing.T) {
	a, b, idA := requestingPair(t)
	if _, err := b.app.AcceptRequest(idC, nil); !errors.Is(err, target.ErrUnknown) {
		t.Fatalf("a hub that never asked: %v", err)
	}
	if _, err := b.app.AcceptRequest("not-an-id", nil); !errors.As(err, new(errConfig)) {
		t.Fatalf("not an ID: %v", err)
	}
	info, err := b.app.AcceptRequest(config.FormatHubID(idA), []string{"alice"})
	if err != nil {
		t.Fatal(err)
	}
	if info.ID != idA || info.Name != "lab-a" || info.Address != "" || len(info.Users) != 1 || info.Users[0] != "alice" {
		t.Fatalf("the new link: %+v", info)
	}
	m := savedMesh(t, b)
	l, ok := m.LinkByID(idA)
	if !ok || l.Name != "lab-a" || l.Address != "" || len(l.Users) != 1 || l.Users[0] != "alice" || len(m.Ignored) != 0 {
		t.Fatalf("saved: %+v", m)
	}
	if reqs := b.app.node.Pending(); len(reqs) != 0 {
		t.Fatalf("the request stayed: %+v", reqs)
	}
	// Without a web port to dial back, lab-a's next attempt, within 6 s,
	// brings the link up; neither hub restarts.
	waitUntil(t, 10*time.Second, "both connected", func() bool {
		return linkState(a.app, "lab-b") == "connected" && linkState(b.app, "lab-a") == "connected"
	})
	want := "lab-a (ID " + config.ShortHubID(idA) + ") at 127.0.0.1 asks to link with this hub"
	if evs := b.app.MeshActivity(); !slices.ContainsFunc(evs, func(e target.Event) bool { return e.Detail == want }) {
		t.Fatalf("no %q in %+v", want, evs)
	}
	if _, err := b.app.AcceptRequest(idA, nil); !errors.Is(err, target.ErrUnknown) {
		t.Fatalf("accepting it again: %v", err)
	}
}

func TestIgnoreRequest(t *testing.T) {
	a, b, idA := requestingPair(t)
	if err := b.app.IgnoreRequest(idC); !errors.Is(err, target.ErrUnknown) {
		t.Fatalf("a hub that never asked: %v", err)
	}
	if err := b.app.IgnoreRequest("not-an-id"); !errors.As(err, new(errConfig)) {
		t.Fatalf("not an ID: %v", err)
	}
	if err := b.app.IgnoreRequest(idA); err != nil {
		t.Fatal(err)
	}
	if m := savedMesh(t, b); len(m.Ignored) != 1 || m.Ignored[0] != idA || len(m.Links) != 0 {
		t.Fatalf("saved: %+v", m)
	}
	if reqs := b.app.node.Pending(); len(reqs) != 0 {
		t.Fatalf("the request stayed: %+v", reqs)
	}
	// From now on lab-b refuses lab-a, and records no request.
	waitUntil(t, 10*time.Second, "lab-a refused", func() bool {
		for _, l := range a.app.node.Links() {
			if l.State == "refused" && l.Error == "lab-b refused the link: this hub does not accept links from it" {
				return true
			}
		}
		return false
	})
	if reqs := b.app.node.Pending(); len(reqs) != 0 {
		t.Fatalf("an ignored hub left a request: %+v", reqs)
	}
	if err := b.app.IgnoreRequest(idA); !errors.Is(err, target.ErrUnknown) {
		t.Fatalf("ignoring it again: %v", err)
	}
}

// The mesh section of a hub that never had one gets a key and a name
// the first time any change makes it, whichever change that is.
func TestMeshChangeGivesIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(t *testing.T, b *bench)
	}{
		{"discovery", func(t *testing.T, b *bench) {
			meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"discovery": false}, http.StatusOK)
		}},
		{"grace", func(t *testing.T, b *bench) {
			meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"holder_grace": "1m"}, http.StatusOK)
		}},
		{"link", func(t *testing.T, b *bench) {
			meshJSON(t, b, "POST", "/api/v1/admin/mesh/links", map[string]any{"id": idB}, http.StatusCreated)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newDisconnectedBench(t)
			if m := savedMesh(t, b); m.Key != "" {
				t.Fatalf("a bench with a mesh already: %+v", m)
			}
			tc.do(t, b)
			m := savedMesh(t, b)
			if _, id, err := m.Identity(); err != nil || !hexID.MatchString(id) {
				t.Fatalf("saved mesh has no usable key: %v", err)
			}
			if err := config.CheckHubName(m.Name); err != nil {
				t.Fatalf("saved mesh name %q: %v", m.Name, err)
			}
			if b.app.node.ID() == "" {
				t.Fatal("the node has no ID")
			}
		})
	}
}

func TestMeshDiscoverySetting(t *testing.T) {
	b := newDisconnectedBench(t)
	out, _ := meshJSON(t, b, "GET", "/api/v1/admin/mesh", nil, http.StatusOK)
	if out["discovery"] != true {
		t.Fatalf("discovery is on unless turned off: %v", out["discovery"])
	}
	out, _ = meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"discovery": false}, http.StatusOK)
	if out["discovery"] != false {
		t.Fatalf("PUT discovery false: %v", out["discovery"])
	}
	if m := savedMesh(t, b); m.Discovery == nil || *m.Discovery || m.DiscoveryOn() {
		t.Fatalf("saved: %+v", m)
	}
	// A change of something else leaves it as it is.
	out, _ = meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"holder_grace": "1m"}, http.StatusOK)
	if out["discovery"] != false {
		t.Fatalf("discovery changed by another setting: %v", out["discovery"])
	}
	out, _ = meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"discovery": true}, http.StatusOK)
	if out["discovery"] != true || !savedMesh(t, b).DiscoveryOn() {
		t.Fatalf("PUT discovery true: %v", out["discovery"])
	}
}

func TestMeshInfoHasNoKey(t *testing.T) {
	_, b, idA := requestingPair(t)
	key := savedMesh(t, b).Key
	if key == "" {
		t.Fatal("lab-b has no key")
	}
	out, raw := meshJSON(t, b, "GET", "/api/v1/admin/mesh", nil, http.StatusOK)
	for _, bad := range []string{key, `"key"`, `"seed"`, `"secret"`} {
		if strings.Contains(raw, bad) {
			t.Fatalf("GET shows %s: %s", bad, raw)
		}
	}
	pending, _ := out["pending"].([]any)
	if len(pending) != 1 {
		t.Fatalf("pending: %s", raw)
	}
	p, _ := pending[0].(map[string]any)
	if p["id"] != idA || p["name"] != "lab-a" || p["address"] == "" || p["first"] == nil || p["last"] == nil {
		t.Fatalf("pending request: %v", p)
	}
	nearby, ok := out["nearby"].([]any)
	if !ok || len(nearby) != 0 {
		t.Fatalf("nearby must be an empty list: %s", raw)
	}
	for _, k := range []string{"id", "discovery", "holder_grace", "links", "hubs"} {
		if _, ok := out[k]; !ok {
			t.Fatalf("GET lacks %q: %s", k, raw)
		}
	}
	// Other answers carry no key either.
	_, raw = meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"holder_grace": "1m"}, http.StatusOK)
	if strings.Contains(raw, key) {
		t.Fatalf("PUT shows the key: %s", raw)
	}
}

// Nearby hubs are listed once each, at the address heard last, and say
// whether a link to them exists.
func TestNearbyInfo(t *testing.T) {
	now := time.Now()
	heard := []mesh.Nearby{
		{ID: idB, Name: "lab-b", Address: "192.0.2.20:7300", Version: "v1", Seen: now.Add(-30 * time.Second)},
		{ID: idB, Name: "lab-b", Address: "198.51.100.20:7300", Version: "v1", Seen: now.Add(-5 * time.Second)},
		{ID: idC, Name: "lab-c", Address: "192.0.2.30:7300", Seen: now},
	}
	m := &config.Mesh{Links: []config.Link{{ID: idC}}}
	got := nearbyInfo(heard, m)
	want := []api.NearbyHub{
		{ID: idB, Name: "lab-b", Address: "198.51.100.20:7300", Version: "v1"},
		{ID: idC, Name: "lab-c", Address: "192.0.2.30:7300", Linked: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("nearby: %+v, want %+v", got, want)
	}
	if got := nearbyInfo(nil, m); got == nil || len(got) != 0 {
		t.Fatalf("no hubs heard: %#v", got)
	}
}

func TestAcceptUnknownRequest404(t *testing.T) {
	b := newDisconnectedBench(t)
	meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-a"}, http.StatusOK)
	for _, path := range []string{"accept", "ignore"} {
		code, raw := b.do("POST", "/api/v1/admin/mesh/pending/"+config.FormatHubID(idB)+"/"+path, "", nil)
		if code != http.StatusNotFound || !strings.Contains(raw, config.FormatHubID(idB)) {
			t.Errorf("%s of a hub that never asked: %d %s", path, code, raw)
		}
	}
	if m := savedMesh(t, b); len(m.Links) != 0 || len(m.Ignored) != 0 {
		t.Fatalf("a refused request changed the file: %+v", m)
	}
}

func TestMalformedID400(t *testing.T) {
	_, b, _ := requestingPair(t)
	before := savedMesh(t, b)
	key := before.Key
	// Neither an ID nor a hub name: "abc" would be a name, which the link
	// routes take and find nothing for.
	for _, id := range []string{"ZZZZ", "A_B", key} {
		for _, r := range []struct{ method, path string }{
			{"POST", "/api/v1/admin/mesh/pending/" + id + "/accept"},
			{"POST", "/api/v1/admin/mesh/pending/" + id + "/ignore"},
			{"PUT", "/api/v1/admin/mesh/links/" + id},
			{"DELETE", "/api/v1/admin/mesh/links/" + id},
		} {
			code, raw := b.do(r.method, r.path, "", map[string]any{})
			if code != http.StatusBadRequest || !strings.Contains(raw, "hub ID") || strings.Contains(raw, key) {
				t.Errorf("%s %s: %d %s, want 400 about the hub ID", r.method, r.path, code, raw)
			}
		}
		code, raw := b.do("POST", "/api/v1/admin/mesh/links", "", map[string]any{"id": id})
		if code != http.StatusBadRequest || strings.Contains(raw, key) {
			t.Errorf("POST links %q: %d %s", id, code, raw)
		}
	}
	if m := savedMesh(t, b); len(m.Links) != 0 || len(m.Ignored) != 0 {
		t.Fatalf("a refused request changed the file: %+v", m)
	}
	if len(b.app.node.Pending()) != 1 {
		t.Fatal("the request went")
	}
}

func TestAcceptRequestOverREST(t *testing.T) {
	a, b, idA := requestingPair(t)
	// Users that do not exist are refused, and the request stays.
	code, raw := b.do("POST", "/api/v1/admin/mesh/pending/"+config.FormatHubID(idA)+"/accept", "", map[string]any{"users": []string{"no body"}})
	if code != http.StatusBadRequest || !strings.Contains(raw, "users") {
		t.Fatalf("accept with bad users: %d %s", code, raw)
	}
	if len(b.app.node.Pending()) != 1 || len(savedMesh(t, b).Links) != 0 {
		t.Fatal("a refused accept changed something")
	}
	// An unknown field is refused, not ignored.
	if code, raw := b.do("POST", "/api/v1/admin/mesh/pending/"+idA+"/accept", "", map[string]any{"secret": "x"}); code != http.StatusBadRequest || !strings.Contains(raw, "unknown field") {
		t.Fatalf("accept with an unknown field: %d %s", code, raw)
	}
	// No body at all adds the link for every user.
	out, raw := meshJSON(t, b, "POST", "/api/v1/admin/mesh/pending/"+strings.ToUpper(config.FormatHubID(idA))+"/accept", nil, http.StatusOK)
	if out["id"] != idA || out["name"] != "lab-a" || out["state"] == "" || strings.Contains(raw, "users") {
		t.Fatalf("accept: %s", raw)
	}
	if l, ok := savedMesh(t, b).LinkByID(idA); !ok || len(l.Users) != 0 {
		t.Fatalf("saved: %+v", l)
	}
	waitUntil(t, 10*time.Second, "both connected", func() bool {
		return linkState(a.app, "lab-b") == "connected" && linkState(b.app, "lab-a") == "connected"
	})
	if out, _ := meshJSON(t, b, "GET", "/api/v1/admin/mesh", nil, http.StatusOK); len(out["pending"].([]any)) != 0 {
		t.Fatalf("pending after accept: %v", out["pending"])
	}
}

func TestIgnoreStopsRequests(t *testing.T) {
	a, b, idA := requestingPair(t)
	if code, raw := b.do("POST", "/api/v1/admin/mesh/pending/"+config.FormatHubID(idA)+"/ignore", "", nil); code != http.StatusNoContent {
		t.Fatalf("ignore: %d %s", code, raw)
	}
	if m := savedMesh(t, b); len(m.Ignored) != 1 || m.Ignored[0] != idA || len(m.Links) != 0 {
		t.Fatalf("saved: %+v", m)
	}
	waitUntil(t, 10*time.Second, "lab-a refused", func() bool {
		for _, l := range a.app.node.Links() {
			if l.State == "refused" {
				return true
			}
		}
		return false
	})
	if reqs := b.app.node.Pending(); len(reqs) != 0 {
		t.Fatalf("an ignored hub left a request: %+v", reqs)
	}
	if out, _ := meshJSON(t, b, "GET", "/api/v1/admin/mesh", nil, http.StatusOK); len(out["pending"].([]any)) != 0 {
		t.Fatalf("pending after ignore: %v", out["pending"])
	}
	// The same request is gone for good: ignoring it again is a 404.
	if code, _ := b.do("POST", "/api/v1/admin/mesh/pending/"+idA+"/ignore", "", nil); code != http.StatusNotFound {
		t.Fatalf("ignoring twice: %d", code)
	}
}

// Adding a hub by hand that was ignored lifts the ignore, and the link
// comes up.
func TestAddIgnoredIDUnignores(t *testing.T) {
	a, b, idA := requestingPair(t)
	if err := b.app.IgnoreRequest(idA); err != nil {
		t.Fatal(err)
	}
	if m := savedMesh(t, b); len(m.Ignored) != 1 {
		t.Fatalf("not ignored: %+v", m)
	}
	meshJSON(t, b, "POST", "/api/v1/admin/mesh/links", map[string]any{"id": config.FormatHubID(idA)}, http.StatusCreated)
	m := savedMesh(t, b)
	if len(m.Ignored) != 0 {
		t.Fatalf("still ignored: %+v", m.Ignored)
	}
	if _, ok := m.LinkByID(idA); !ok {
		t.Fatalf("no link: %+v", m)
	}
	waitUntil(t, 15*time.Second, "both connected", func() bool {
		return linkState(a.app, "lab-b") == "connected" && linkState(b.app, "lab-a") == "connected"
	})
}

// Links are found by ID, or by name when the name is unambiguous.
func TestLinkRoutesTakeIDOrName(t *testing.T) {
	b := newDisconnectedBench(t)
	meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-a"}, http.StatusOK)
	meshJSON(t, b, "POST", "/api/v1/admin/mesh/links", map[string]any{"id": idB}, http.StatusCreated)
	code, raw := b.do("PUT", "/api/v1/admin/mesh/links/"+idC, "", map[string]any{"off": true})
	if code != http.StatusNotFound {
		t.Fatalf("a well-formed ID that is not linked: %d %s", code, raw)
	}
	code, raw = b.do("DELETE", "/api/v1/admin/mesh/links/lab-x", "", nil)
	if code != http.StatusNotFound {
		t.Fatalf("a name that is not linked: %d %s", code, raw)
	}
	// Garbage that is neither is malformed, whatever the method.
	code, raw = b.do("DELETE", "/api/v1/admin/mesh/links/Not%20A%20Hub", "", nil)
	if code != http.StatusBadRequest {
		t.Fatalf("neither an ID nor a name: %d %s", code, raw)
	}
}

// Ignoring keeps working when MaxIgnored hubs are ignored: the one
// ignored longest ago is dropped.
func TestIgnoreWhenFullDropsOldest(t *testing.T) {
	_, b, idA := requestingPair(t)
	full := make([]string, config.MaxIgnored)
	for i := range full {
		full[i] = fmt.Sprintf("%032x", 0x1000+i)
	}
	if _, err := b.app.changeMesh(func(c *config.Config) error {
		c.Mesh.Ignored = slices.Clone(full)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.app.IgnoreRequest(idA); err != nil {
		t.Fatal(err)
	}
	got := savedMesh(t, b).Ignored
	if want := append(slices.Clone(full[1:]), idA); !slices.Equal(got, want) {
		t.Fatalf("ignored: %d IDs, first %s, last %s", len(got), got[0], got[len(got)-1])
	}
}

// The real path of a dial back: Listen tells the node its web port, the
// hello presents it (loopback to a hub on this machine), the request
// holds it as its address, and accepting dials the requester there. The
// link comes up before the requester asks again.
func TestAcceptDialsBackOnServedPorts(t *testing.T) {
	named := func(name string) func(*config.Config) {
		return func(c *config.Config) {
			c.EnsureMeshIdentity()
			c.Mesh.Name = name
		}
	}
	a := newServedBench(t, "127.0.0.1:0", "", named("lab-a"))
	b := newServedBench(t, "127.0.0.1:0", "", named("lab-b"))
	idA, idB := a.app.node.ID(), b.app.node.ID()
	addrA, addrB := fmt.Sprintf("127.0.0.1:%d", a.app.Settings().Port), fmt.Sprintf("127.0.0.1:%d", b.app.Settings().Port)
	if _, err := a.app.AddLink(api.LinkUpdate{ID: idB, Address: &addrB}); err != nil {
		t.Fatal(err)
	}
	request := func() (mesh.Request, bool) {
		reqs := b.app.node.Pending()
		if len(reqs) != 1 || reqs[0].ID != idA {
			return mesh.Request{}, false
		}
		return reqs[0], true
	}
	waitUntil(t, 10*time.Second, "lab-b holds lab-a's request", func() bool { _, ok := request(); return ok })
	r, _ := request()
	if r.Address != addrA {
		t.Fatalf("request address %q, want lab-a's web port %q", r.Address, addrA)
	}
	// lab-a asks again 4 to 6 s after each pending answer. Accept right
	// after one: coming up sooner than 4 s after it is the dial back.
	waitUntil(t, 10*time.Second, "lab-a asks again", func() bool {
		next, ok := request()
		return ok && next.Last.After(r.Last)
	})
	r, _ = request()
	if _, err := b.app.AcceptRequest(idA, nil); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, "both connected", func() bool {
		return linkState(a.app, "lab-b") == "connected" && linkState(b.app, "lab-a") == "connected"
	})
	if took := time.Since(r.Last); took > 3500*time.Millisecond {
		t.Fatalf("connected %v after lab-a's last request: not the dial back", took)
	}
}

// An administrator forgets a known hub that is not reached, by name or
// ID; one that is not known is not found, and users cannot.
func TestForgetKnownHub(t *testing.T) {
	b := newDisconnectedBench(t)
	meshJSON(t, b, "PUT", "/api/v1/admin/mesh", map[string]any{"name": "lab-a"}, http.StatusOK)
	idC := "0000000000000000000000000000000c"
	if _, err := b.app.changeUsers(func(c *config.Config) error {
		c.Targets[0].Access = &config.Access{Grants: []config.Grant{{User: "alice@lab-b", Level: "view"}, {User: "carol@lab-c", Level: "view"}}}
		c.Mesh.KnownHubs = map[string]string{idB: "lab-b", idC: "lab-c"}
		c.Mesh.Applied = map[string]int64{idB: 3}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out, _ := meshJSON(t, b, "GET", "/api/v1/admin/mesh", nil, http.StatusOK)
	known, _ := out["known"].([]any)
	if len(known) != 2 || known[0].(map[string]any)["name"] != "lab-b" || known[0].(map[string]any)["id"] != idB {
		t.Fatalf("known: %v", out["known"])
	}
	for _, secret := range []string{humanSecret, agentSecret} {
		if code, _ := b.do("DELETE", "/api/v1/admin/mesh/known/lab-b", secret, nil); code != http.StatusForbidden {
			t.Fatalf("a user forgot a hub: %d", code)
		}
	}
	for _, hub := range []string{"lab-x", "0000000000000000000000000000000d", "A_B"} {
		if code, raw := b.do("DELETE", "/api/v1/admin/mesh/known/"+hub, "", nil); code != http.StatusNotFound || !strings.Contains(raw, "no hub of that name or ID is known") {
			t.Fatalf("forget %s: %d %s", hub, code, raw)
		}
	}
	if m := savedMesh(t, b); len(m.KnownHubs) != 2 || m.Applied[idB] != 3 {
		t.Fatalf("a refused request changed the file: %+v", m)
	}
	meshJSON(t, b, "DELETE", "/api/v1/admin/mesh/known/lab-b", nil, http.StatusNoContent)
	meshJSON(t, b, "DELETE", "/api/v1/admin/mesh/known/"+config.FormatHubID(idC), nil, http.StatusNoContent)
	if m := savedMesh(t, b); len(m.KnownHubs) != 0 || len(m.Applied) != 0 {
		t.Fatalf("not forgotten: %+v", m)
	}
}
