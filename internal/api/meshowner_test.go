package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// fakeManager answers the admin routes these tests reach.
type fakeManager struct{ Manager }

func (fakeManager) Settings() Settings  { return Settings{Version: "test"} }
func (fakeManager) Agents() []AgentInfo { return nil }

// fakeUpdater answers the update status.
type fakeUpdater struct{ Updater }

func (fakeUpdater) UpdateStatus() UpdateStatus { return UpdateStatus{} }

// inUseConnector is a disconnected board whose port another device has.
type inUseConnector struct{}

func (inUseConnector) Connect(target.Actor, bool) error {
	return &target.InUseError{Resource: "COM5", Device: "other"}
}
func (inUseConnector) Disconnect()     {}
func (inUseConnector) Connected() bool { return false }

const (
	watcherToken = "watcher-token-0123456789"
	bossToken    = "boss-token-0123456789"
	// watcherID is the ID of the agent watcher.
	watcherID = "3a7c43a7c43a7c43a7c43a7c43a7c43a"
	// hubA is the ID of lab-a.
	hubA = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
)

// meshServer is the hub lab-c, owned by boss, with the board "board",
// which other hubs may operate, and the board "secret", which they may
// not see. Its agent watcher may view both.
func meshServer(t *testing.T) *Server {
	t.Helper()
	board := target.New("board", "", []target.ConsoleSpec{{Console: stream.NewConsole(stream.ConsoleOptions{Name: "uart"})}}, target.NewEventLog(0))
	board.SetAccess(target.Access{Agents: target.LevelView, Others: target.LevelOperate})
	secret := target.New("secret", "", nil, target.NewEventLog(0))
	secret.SetAccess(target.Access{Agents: target.LevelView})
	return &Server{
		Registry: target.NewRegistry(board, secret),
		Auth: auth.New(auth.Owner{Name: "boss", Token: bossToken},
			[]auth.Agent{{ID: watcherID, Name: "watcher", Token: watcherToken}}),
		Manager: fakeManager{},
		Updater: fakeUpdater{},
		Remote:  &fakeRemote{self: "lab-c"},
	}
}

func remotePrincipal(t *testing.T, s *Server, name string) auth.Principal {
	t.Helper()
	p, err := s.Auth.Remote("human", "", name, hubA, "lab-a")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// meshDo sends a request to the mesh handler as the dispatcher would,
// with p in the context; nil sends none.
func meshDo(t *testing.T, s *Server, p *auth.Principal, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://lab-c.mesh"+path, strings.NewReader(body))
	if p != nil {
		r = r.WithContext(auth.WithPrincipal(r.Context(), *p))
	}
	w := httptest.NewRecorder()
	s.MeshHandler().ServeHTTP(w, r)
	return w
}

func errorOf(t *testing.T, w *httptest.ResponseRecorder) ErrorBody {
	t.Helper()
	var b ErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	return b
}

// The GDB port is on the owner's PC: a user of another hub who tried
// localhost:<port> would reach a board of their own hub, so the owner
// leaves it out of what it serves over the mesh.
func TestMeshStatusHidesGDBPort(t *testing.T) {
	s := meshServer(t)
	board, _ := s.Registry.Get("board")
	board.SetProbe(stubProbe{})
	board.SetDebugPort("", 3331)
	alice := remotePrincipal(t, s, "alice")
	for _, path := range []string{"/api/v1/targets", "/api/v1/targets/board"} {
		w := meshDo(t, s, &alice, "GET", path, "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"probe"`) || strings.Contains(w.Body.String(), "gdb_port") {
			t.Fatalf("GET %s over the mesh: %d %s", path, w.Code, w.Body)
		}
	}
	// The public port keeps it.
	r := httptest.NewRequest("GET", "/api/v1/targets/board", nil)
	r.Header.Set("Authorization", "Bearer "+watcherToken)
	pw := httptest.NewRecorder()
	s.Handler().ServeHTTP(pw, r)
	if !strings.Contains(pw.Body.String(), `"gdb_port":3331`) {
		t.Fatalf("board on the public port: %d %s", pw.Code, pw.Body)
	}
}

func TestMeshHandlerAllowList(t *testing.T) {
	s := meshServer(t)
	s.Bluetooth = nil
	s.ListPorts = func() (any, error) { return []string{"COM5"}, nil }
	s.ListRelays = func() (any, error) { return []string{"relay"}, nil }
	public := s.Handler()

	closed := []struct{ method, path string }{
		{"GET", "/api/v1/admin/settings"},
		{"GET", "/api/v1/admin/agents"},
		{"POST", "/api/v1/login"},
		{"POST", "/api/v1/ws-ticket"},
		{"GET", "/api/v1/admin/update"},
		{"GET", "/api/v1/ports"},
		{"GET", "/api/v1/relays"},
		{"GET", "/api/v1/ble/scan"},
		{"GET", "/api/v1/whoami"},
		{"GET", "/mesh/v1/link"},
		{"GET", "/"},
	}
	alice := remotePrincipal(t, s, "alice")
	for _, c := range closed {
		if w := meshDo(t, s, &alice, c.method, c.path, "{}"); w.Code != http.StatusNotFound {
			t.Errorf("%s %s over the mesh: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	// The admin routes exist on the public port, so the 404 above is the
	// mesh mux's doing.
	for _, path := range []string{"/api/v1/admin/settings", "/api/v1/admin/update", "/api/v1/ports"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+bossToken)
		w := httptest.NewRecorder()
		public.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Errorf("GET %s on the public port as boss: %d %s", path, w.Code, w.Body)
		}
	}
	if w := meshDo(t, s, &alice, "GET", "/api/v1/targets/board", ""); w.Code != http.StatusOK {
		t.Fatalf("GET board over the mesh: %d %s", w.Code, w.Body)
	}
}

func TestMeshHandlerNeedsRemotePrincipal(t *testing.T) {
	s := meshServer(t)
	w := meshDo(t, s, nil, "GET", "/api/v1/targets/board", "")
	if w.Code != http.StatusUnauthorized || errorOf(t, w).Code != "unauthorized" {
		t.Fatalf("no principal: %d %s", w.Code, w.Body)
	}
	local := auth.Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "alice"}}
	w = meshDo(t, s, &local, "GET", "/api/v1/targets/board", "")
	if w.Code != http.StatusForbidden || errorOf(t, w).Code != "forbidden" {
		t.Fatalf("a principal of this hub: %d %s", w.Code, w.Body)
	}
	boss, _ := s.Auth.Lookup(bossToken)
	w = meshDo(t, s, &boss, "GET", "/api/v1/targets", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("the owner of this hub: %d %s", w.Code, w.Body)
	}
	// A principal of another hub is never the owner here, and has no
	// Bluetooth.
	if alice := remotePrincipal(t, s, "boss"); alice.IsOwner() || alice.MayUseBLE() {
		t.Fatalf("lab-a's owner called boss: %+v", alice)
	}
}

func TestMeshRepliesQualifyNames(t *testing.T) {
	s := meshServer(t)
	alice := remotePrincipal(t, s, "alice")

	w := meshDo(t, s, &alice, "GET", "/api/v1/targets", "")
	var list []target.Status
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if len(list) != 1 || list[0].Name != "lab-c/board" {
		t.Fatalf("list over the mesh: %+v", list)
	}
	w = meshDo(t, s, &alice, "GET", "/api/v1/targets/board", "")
	var st target.Status
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || st.Name != "lab-c/board" {
		t.Fatalf("board over the mesh: %d %s", w.Code, w.Body)
	}

	board, _ := s.Registry.Get("board")
	board.SetConnector(inUseConnector{})
	w = meshDo(t, s, &alice, "POST", "/api/v1/targets/board/connect", "")
	b := errorOf(t, w)
	if w.Code != http.StatusConflict || b.Code != "in_use" || b.Device != "lab-c/other" || !strings.Contains(b.Error, "lab-c/other") {
		t.Fatalf("connect in use: %d %+v", w.Code, b)
	}

	for _, name := range []string{"nope", "secret"} {
		w = meshDo(t, s, &alice, "GET", "/api/v1/targets/"+name, "")
		b = errorOf(t, w)
		want := `unknown target "lab-c/` + name + `"`
		if w.Code != http.StatusNotFound || b.Code != "not_found" || b.Error != want {
			t.Fatalf("GET %s: %d %+v, want error %q", name, w.Code, b, want)
		}
		if strings.Contains(w.Body.String(), "board") {
			t.Fatalf("GET %s names other boards: %s", name, w.Body)
		}
	}

	// The public port keeps its own names.
	r := httptest.NewRequest("GET", "/api/v1/targets/board", nil)
	r.Header.Set("Authorization", "Bearer "+watcherToken)
	pw := httptest.NewRecorder()
	s.Handler().ServeHTTP(pw, r)
	if err := json.Unmarshal(pw.Body.Bytes(), &st); err != nil || st.Name != "board" {
		t.Fatalf("board on the public port: %d %s", pw.Code, pw.Body)
	}
}

func TestMeshWebSocketUsesContextPrincipal(t *testing.T) {
	s := meshServer(t)
	alice := remotePrincipal(t, s, "alice")
	mesh := s.MeshHandler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mesh.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), alice)))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/targets/board/consoles/uart"
	// The browser's page is on lab-a: the Origin it sent there arrives
	// with the request.
	c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"http://lab-a.example:7300"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	_, b, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var hello struct {
		Type  string       `json:"type"`
		You   target.Actor `json:"you"`
		Owner bool         `json:"owner"`
	}
	if err := json.Unmarshal(b, &hello); err != nil {
		t.Fatal(err)
	}
	if hello.Type != "hello" || hello.You.Origin != "lab-a" || hello.You.OriginID != hubA || hello.You.Name != "alice" || hello.Owner {
		t.Fatalf("hello over the mesh: %s", b)
	}

	pub := httptest.NewServer(s.Handler())
	defer pub.Close()
	resp, err := http.Get(pub.URL + "/ws/targets/board/consoles/uart")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the public WebSocket without a ticket: %d", resp.StatusCode)
	}
}

// headerRecorder records the headers of the last request it got.
type headerRecorder struct{ got http.Header }

func (h *headerRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.got = r.Header.Clone()
	w.WriteHeader(http.StatusTeapot)
}

func TestPublicPortStripsMeshHeaders(t *testing.T) {
	s := meshServer(t)
	mcp, link := &headerRecorder{}, &headerRecorder{}
	s.MCP, s.MeshLink = mcp, link
	h := s.Handler()
	forged := map[string]string{
		"Benchhub-Mesh-Name":        "alice",
		"Benchhub-Mesh-Agent":       watcherID,
		"Benchhub-Mesh-Origin":      hubA,
		"Benchhub-Mesh-Origin-Name": "lab-x",
		"Benchhub-Mesh-To":          "lab-c",
		"Benchhub-Mesh-Kind":        "human",
		"Benchhub-Mesh-Via":         "lab-x",
	}
	do := func(method, path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		for k, v := range forged {
			r.Header.Set(k, v)
		}
		r.Header.Set("Benchhub-Mesh-Hub", "lab-x")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := do("GET", "/api/v1/whoami", watcherToken)
	var who struct {
		Actor target.Actor `json:"actor"`
		Owner bool         `json:"owner"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &who); err != nil || w.Code != http.StatusOK {
		t.Fatalf("whoami: %d %s", w.Code, w.Body)
	}
	if who.Actor.Name != "watcher" || who.Actor.Kind != target.KindAgent || who.Actor.ID != watcherID || who.Actor.OriginID != "" || who.Owner {
		t.Fatalf("whoami with forged mesh headers: %s", w.Body)
	}
	if w := do("GET", "/api/v1/whoami", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("whoami without a token: %d %s", w.Code, w.Body)
	}
	if w := do("GET", "/api/v1/targets/board", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("a board without a token: %d %s", w.Code, w.Body)
	}

	// No handler behind the public port sees them.
	do("POST", "/mcp", "")
	for k := range forged {
		if v := mcp.got.Values(k); len(v) != 0 {
			t.Errorf("/mcp got %s: %q", k, v)
		}
	}
	// The link endpoint is outside the auth middleware, and gets none of
	// them either, nor any other header of that prefix.
	if w := do("GET", "/mesh/v1/link", ""); w.Code != http.StatusTeapot {
		t.Fatalf("GET /mesh/v1/link: %d %s", w.Code, w.Body)
	}
	if v := link.got.Values("Benchhub-Mesh-Hub"); len(v) != 0 {
		t.Errorf("the link endpoint got Benchhub-Mesh-Hub: %q", v)
	}
	for k := range forged {
		if v := link.got.Values(k); len(v) != 0 {
			t.Errorf("/mesh/v1/link got %s: %q", k, v)
		}
	}
}

// A hub that a request came to over the mesh lists only its own boards:
// listing never travels on from there.
func TestMeshListDoesNotFanOut(t *testing.T) {
	s := meshServer(t)
	other := newFakeRemote(t, "lab-c", []Hub{{Name: "lab-d", Path: []string{"lab-d"}}}, map[string]http.Handler{
		"lab-d": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, []target.Status{{Name: "lab-d/far"}})
		}),
	})
	s.Fanout = NewFanout(other)
	alice := remotePrincipal(t, s, "alice")
	w := meshDo(t, s, &alice, "GET", "/api/v1/targets", "")
	var list []Board
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if len(list) != 1 || list[0].Name != "lab-c/board" || list[0].Hub != "" {
		t.Fatalf("list over the mesh: %s", w.Body)
	}
	if n := other.transports.Load(); n != 0 {
		t.Fatalf("the listing tried to reach another hub %d times", n)
	}
	// On the public port the same server lists lab-d's boards too.
	r := httptest.NewRequest("GET", "/api/v1/targets", nil)
	r.Header.Set("Authorization", "Bearer "+watcherToken)
	pw := httptest.NewRecorder()
	s.Handler().ServeHTTP(pw, r)
	if err := json.Unmarshal(pw.Body.Bytes(), &list); err != nil || len(list) != 3 || list[2].Name != "lab-d/far" {
		t.Fatalf("list on the public port: %d %s", pw.Code, pw.Body)
	}
}
