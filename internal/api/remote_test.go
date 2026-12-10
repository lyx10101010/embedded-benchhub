package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// testMeshErr is a mesh error as internal/mesh gives it: api knows it
// only by its MeshCode method.
type testMeshErr struct{ code, msg string }

func (e testMeshErr) Error() string    { return e.msg }
func (e testMeshErr) MeshCode() string { return e.code }

// ownerRequest is a request an owning hub got.
type ownerRequest struct {
	line   string // method and request URI
	header http.Header
}

// fakeRemote is the mesh as the edge's api sees it. Each owner's handler
// runs behind an httptest.Server; Transport carries a request there with
// the mesh headers, and the owner's side puts the principal that the
// owner's dispatcher would into the context.
type fakeRemote struct {
	self   string
	hubs   []Hub
	owners map[string]http.Handler
	errs   map[string]error

	servers map[string]*httptest.Server
	// transports counts the calls of Transport.
	transports atomic.Int32
	mu         sync.Mutex
	got        map[string][]ownerRequest
	conns      map[string][]net.Conn
}

func newFakeRemote(t *testing.T, self string, hubs []Hub, owners map[string]http.Handler) *fakeRemote {
	t.Helper()
	f := &fakeRemote{
		self: self, hubs: hubs, owners: owners, errs: map[string]error{},
		servers: map[string]*httptest.Server{}, got: map[string][]ownerRequest{}, conns: map[string][]net.Conn{},
	}
	for hub, h := range owners {
		srv := httptest.NewServer(f.ownerSide(hub, h))
		t.Cleanup(srv.Close)
		f.servers[hub] = srv
	}
	return f
}

func (f *fakeRemote) Self() string   { return f.self }
func (f *fakeRemote) SelfID() string { return fakeHubID(f.self) }
func (f *fakeRemote) Hubs() []Hub    { return f.hubs }

// ownerSide is what an owner's dispatcher does before MeshHandler: it
// records the request and builds the user's principal from the headers,
// of the hub the link proves (f.self): no header says which hub.
func (f *fakeRemote) ownerSide(hub string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.got[hub] = append(f.got[hub], ownerRequest{line: r.Method + " " + r.URL.RequestURI(), header: r.Header.Clone()})
		f.mu.Unlock()
		p := auth.Principal{Actor: target.Actor{
			Kind: target.Kind(r.Header.Get("Benchhub-Mesh-Kind")), ID: r.Header.Get("Benchhub-Mesh-Agent"),
			Name: r.Header.Get("Benchhub-Mesh-Name"), OriginID: fakeHubID(f.self), Origin: f.self,
		}}
		h.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	})
}

// fakeHubID is the ID of the hub name in these tests.
func fakeHubID(name string) string {
	if name == "lab-a" {
		return hubA
	}
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:16])
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (f *fakeRemote) Transport(p auth.Principal, hub string) (http.RoundTripper, error) {
	f.transports.Add(1)
	if err := f.errs[hub]; err != nil {
		return nil, err
	}
	if p.Name == auth.SystemName || p.Name == auth.LocalName || p.Name == "" || p.OriginID != "" {
		return nil, testMeshErr{"forbidden", "not sent on"}
	}
	srv, ok := f.servers[hub]
	if !ok {
		return nil, testMeshErr{"mesh_unreachable", fmt.Sprintf("hub %q is unreachable", hub)}
	}
	addr := srv.Listener.Addr().String()
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		if err == nil {
			f.mu.Lock()
			f.conns[hub] = append(f.conns[hub], c)
			f.mu.Unlock()
		}
		return c, err
	}}
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		out := r.Clone(r.Context())
		out.Header.Set("Benchhub-Mesh-Name", p.Name)
		out.Header.Set("Benchhub-Mesh-Kind", string(p.Kind))
		if p.Kind == target.KindAgent {
			out.Header.Set("Benchhub-Mesh-Agent", p.ID)
		}
		return tr.RoundTrip(out)
	}), nil
}

// requests are the requests hub's owner got.
func (f *fakeRemote) requests(hub string) []ownerRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got[hub])
}

// count is how many requests hub's owner got with the given line.
func (f *fakeRemote) count(hub, line string) int {
	n := 0
	for _, r := range f.requests(hub) {
		if r.line == line {
			n++
		}
	}
	return n
}

// total is how many requests every owner got together.
func (f *fakeRemote) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, rs := range f.got {
		n += len(rs)
	}
	return n
}

// cut closes the edge's connections to hub's owner, as a link that
// breaks.
func (f *fakeRemote) cut(hub string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns[hub] {
		_ = c.Close()
	}
}

// capturePort is a serial port that keeps what is typed into it.
type capturePort struct {
	r  *io.PipeReader
	w  *io.PipeWriter
	mu sync.Mutex
	in bytes.Buffer
}

func (p *capturePort) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *capturePort) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.in.Write(b)
}
func (p *capturePort) Close() error { return nil }

func (p *capturePort) typed() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.in.String()
}

// stubProbe is a probe that is attached and does nothing.
type stubProbe struct{ target.Probe }

func (stubProbe) Status() target.ProbeStatus { return target.ProbeStatus{} }

// ownerServer is the owning hub lab-c with the board "board", whose open
// console "uart" users of other hubs may operate.
func ownerServer(t *testing.T) (*Server, *capturePort) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	port := &capturePort{r: pr, w: pw}
	c := stream.NewConsole(stream.ConsoleOptions{Name: "uart", Open: func() (stream.Port, error) { return port, nil }})
	go c.Run(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for !c.Status().Connected && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	board := target.New("board", "", []target.ConsoleSpec{{Console: c}}, target.NewEventLog(0))
	board.SetAccess(target.Access{Agents: target.LevelOperate, Others: target.LevelOperate})
	return &Server{
		Registry: target.NewRegistry(board),
		Auth:     auth.New(auth.Owner{}, nil),
		Remote:   &fakeRemote{self: "lab-c"},
		Version:  "owner-version",
	}, port
}

const (
	aliceToken = "alice-token-0123456789"
	agentToken = "agent-token-0123456789"
	// claudeID is the ID of the agent claude.
	claudeID = "c1a0dec1a0dec1a0dec1a0dec1a0dec1"
)

// edgeOwner is the owner of the edge lab-a; edgeAgents are its agents.
var (
	edgeOwner  = auth.Owner{Name: "alice", Token: aliceToken}
	edgeAgents = []auth.Agent{
		{ID: watcherID, Name: "watcher", Token: watcherToken},
		{ID: claudeID, Name: "claude", Token: agentToken},
	}
)

// edgeManager answers the admin route of one device.
type edgeManager struct{ fakeManager }

func (edgeManager) TargetConfig(name string) (config.Target, error) {
	return config.Target{}, notFound{fmt.Errorf("no device %q", name)}
}

// edge is the hub lab-a, where the users sign in, with its own board
// board-01.
type edge struct {
	t      *testing.T
	s      *Server
	remote *fakeRemote
	url    string
	// agentsMayFlash is what the edge's owner lets agents do.
	agentsMayFlash atomic.Bool
}

// labC is the hub lab-c, one hop away.
var labC = Hub{Name: "lab-c", ID: "c0ffee00c0ffee00c0ffee00c0ffee00", Path: []string{"lab-c"}, Version: "owner-version"}

func newEdge(t *testing.T, owners map[string]http.Handler, hubs ...Hub) *edge {
	t.Helper()
	if len(hubs) == 0 {
		hubs = []Hub{labC}
	}
	board := target.New("board-01", "", []target.ConsoleSpec{{Console: stream.NewConsole(stream.ConsoleOptions{Name: "uart"})}}, target.NewEventLog(0))
	board.SetAccess(target.Access{Agents: target.LevelOperate})
	e := &edge{t: t, remote: newFakeRemote(t, "lab-a", hubs, owners)}
	e.agentsMayFlash.Store(true)
	e.s = &Server{
		Registry: target.NewRegistry(board),
		Auth:     auth.New(edgeOwner, edgeAgents),
		Remote:   e.remote,
		Manager:  edgeManager{},
		Version:  "edge-version",
		AgentsMayUse: func(group string) bool {
			return (group != groupFlash && group != groupSerialFlash) || e.agentsMayFlash.Load()
		},
	}
	e.s.Fanout = NewFanout(e.remote)
	srv := httptest.NewServer(e.s.Handler())
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

// do sends a request to the edge with token.
func (e *edge) do(method, path, token, body string) (*http.Response, []byte) {
	e.t.Helper()
	r, err := http.NewRequest(method, e.url+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func bodyError(t *testing.T, b []byte) ErrorBody {
	t.Helper()
	var eb ErrorBody
	if err := json.Unmarshal(b, &eb); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return eb
}

// dial opens the console WebSocket at path (target/consoles/console) with
// a ticket of token's user.
func (e *edge) dial(ctx context.Context, token, path string, header http.Header) (*websocket.Conn, *http.Response, error) {
	e.t.Helper()
	resp, b := e.do("POST", "/api/v1/ws-ticket", token, "")
	var tk struct{ Ticket string }
	if err := json.Unmarshal(b, &tk); err != nil || resp.StatusCode != http.StatusOK {
		e.t.Fatalf("ticket: %d %s", resp.StatusCode, b)
	}
	u := "ws" + strings.TrimPrefix(e.url, "http") + "/ws/targets/" + path + "?ticket=" + tk.Ticket
	return websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: header})
}

// relayed is a message of the console stream, as the browser gets it.
type relayed struct {
	Type    string          `json:"type"`
	You     *target.Actor   `json:"you"`
	Control *target.Control `json:"control"`
	Error   string          `json:"error"`
	Code    string          `json:"code"`
}

// next reads text messages until one satisfies ok.
func next(ctx context.Context, t *testing.T, c *websocket.Conn, ok func(relayed) bool) relayed {
	t.Helper()
	for {
		typ, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var m relayed
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if ok(m) {
			return m
		}
	}
}

func isType(typ string) func(relayed) bool {
	return func(m relayed) bool { return m.Type == typ }
}

// closeOf reads until the stream ends and returns its close status and
// reason.
func closeOf(ctx context.Context, t *testing.T, c *websocket.Conn) (websocket.StatusCode, string) {
	t.Helper()
	for {
		_, _, err := c.Read(ctx)
		if err == nil {
			continue
		}
		var ce websocket.CloseError
		if !errors.As(err, &ce) {
			t.Fatalf("the stream ended without a close frame: %v", err)
		}
		return ce.Code, ce.Reason
	}
}

func TestSplitName(t *testing.T) {
	cases := []struct {
		in, hub, board string
		ok             bool
	}{
		{"board", "", "board", true},
		{"lab-a/board", "", "board", true},
		{"lab-b/board", "lab-b", "board", true},
		{"", "", "", true},
		{"lab-b/", "", "", false},
		{"/board", "", "", false},
		{"lab-b/x/y", "", "", false},
		{"LAB-B/x", "", "", false},
	}
	for _, c := range cases {
		hub, board, ok := SplitName(c.in, "lab-a")
		if ok != c.ok || (ok && (hub != c.hub || board != c.board)) {
			t.Errorf("SplitName(%q) = %q, %q, %v; want %q, %q, %v", c.in, hub, board, ok, c.hub, c.board, c.ok)
		}
	}
}

func TestForwardREST(t *testing.T) {
	owner, port := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})

	resp, b := e.do("GET", "/api/v1/targets/lab-c%2Fboard", aliceToken, "")
	var st target.Status
	if err := json.Unmarshal(b, &st); err != nil || resp.StatusCode != http.StatusOK || st.Name != "lab-c/board" {
		t.Fatalf("GET lab-c/board: %d %s", resp.StatusCode, b)
	}
	got := e.remote.requests("lab-c")
	if len(got) != 1 || got[0].line != "GET /api/v1/targets/board" {
		t.Fatalf("the owner got %+v", got)
	}
	for _, k := range []string{"Authorization", "Cookie", auth.LocalHeader} {
		if v := got[0].header.Values(k); len(v) != 0 {
			t.Errorf("the owner got %s: %q", k, v)
		}
	}
	// The page sees only its own hub's version, or it would take the
	// owner's for an update.
	if v := resp.Header.Values(VersionHeader); !slices.Equal(v, []string{"edge-version"}) {
		t.Errorf("version header: %q", v)
	}

	if resp, b := e.do("POST", "/api/v1/targets/lab-c%2Fboard/control/acquire", aliceToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("acquire: %d %s", resp.StatusCode, b)
	}
	resp, b = e.do("POST", "/api/v1/targets/lab-c%2Fboard/consoles/uart/write", aliceToken, `{"data":"hello\r"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("write: %d %s", resp.StatusCode, b)
	}
	if port.typed() != "hello\r" {
		t.Fatalf("the console got %q", port.typed())
	}
	if n := e.remote.count("lab-c", "POST /api/v1/targets/board/consoles/uart/write"); n != 1 {
		t.Fatalf("writes at the owner: %d", n)
	}
}

func TestAdminIsNeverForwarded(t *testing.T) {
	owner, _ := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	resp, b := e.do("GET", "/api/v1/admin/targets/lab-c%2Fboard", aliceToken, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("admin path with a hub prefix: %d %s", resp.StatusCode, b)
	}
	if n := e.remote.total(); n != 0 {
		t.Fatalf("the owner got %d requests", n)
	}
}

func TestEdgeAgentMayUse(t *testing.T) {
	owner, _ := ownerServer(t)
	board, _ := owner.Registry.Get("board")
	board.SetProbe(stubProbe{})
	owner.AgentsMayUse = func(group string) bool { return group != groupFlash }
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	e.agentsMayFlash.Store(false)

	// A console name may hold "/" (escaped), and any segment may be
	// escaped: the owner's router unescapes each segment.
	for _, path := range []string{"probe/flash", "probe/erase", "consoles/uart/flash", "consoles/a%2Fb/flash", "%70robe/flash", "consoles/uart/%66lash"} {
		resp, b := e.do("POST", "/api/v1/targets/lab-c%2Fboard/"+path, agentToken, `{"file_id":"x"}`)
		if resp.StatusCode != http.StatusForbidden || bodyError(t, b).Code != "tool_off" {
			t.Fatalf("agent %s with the edge refusing: %d %s", path, resp.StatusCode, b)
		}
	}
	if n := e.remote.total(); n != 0 {
		t.Fatalf("the owner got %d requests", n)
	}
	// It keeps agents only from those: a person goes through, and so do
	// the agent's other requests.
	if resp, b := e.do("POST", "/api/v1/targets/lab-c%2Fboard/probe/flash", aliceToken, `{"file_id":"x"}`); bodyError(t, b).Code == "tool_off" {
		t.Fatalf("a person was kept from flashing: %d %s", resp.StatusCode, b)
	}
	if resp, b := e.do("GET", "/api/v1/targets/lab-c%2Fboard", agentToken, ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("the agent's status: %d %s", resp.StatusCode, b)
	}

	e.agentsMayFlash.Store(true)
	before := e.remote.total()
	resp, b := e.do("POST", "/api/v1/targets/lab-c%2Fboard/probe/flash", agentToken, `{"file_id":"x"}`)
	if resp.StatusCode != http.StatusForbidden || bodyError(t, b).Code != "tool_off" {
		t.Fatalf("agent with the owner refusing: %d %s", resp.StatusCode, b)
	}
	if e.remote.total() != before+1 {
		t.Fatal("the owner did not answer the refusal")
	}
}

func TestForwardMeshErrors(t *testing.T) {
	e := newEdge(t, nil)
	e.remote.errs["lab-x"] = testMeshErr{"mesh_unreachable", `hub "lab-x" is unreachable`}
	e.remote.errs["lab-y"] = testMeshErr{"mesh_conflict", `two hubs are called "lab-y"; one of them must be renamed`}
	cases := []struct {
		hub    string
		status int
		code   string
	}{
		{"lab-x", http.StatusBadGateway, "mesh_unreachable"},
		{"lab-y", http.StatusConflict, "mesh_conflict"},
		{"lab-z", http.StatusBadGateway, "mesh_unreachable"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, c := range cases {
		resp, b := e.do("GET", "/api/v1/targets/"+c.hub+"%2Fboard", aliceToken, "")
		eb := bodyError(t, b)
		if resp.StatusCode != c.status || eb.Code != c.code || !strings.Contains(eb.Error, c.hub) {
			t.Errorf("REST to %s: %d %s", c.hub, resp.StatusCode, b)
		}
		_, wresp, err := e.dial(ctx, aliceToken, c.hub+"%2Fboard/consoles/uart", nil)
		if err == nil || wresp == nil || wresp.StatusCode != c.status {
			t.Errorf("WebSocket to %s: %v %v", c.hub, err, wresp)
			continue
		}
		wb, _ := io.ReadAll(wresp.Body)
		if eb := bodyError(t, wb); eb.Code != c.code {
			t.Errorf("WebSocket to %s: %s", c.hub, wb)
		}
	}
}

func TestClassifyMeshErrors(t *testing.T) {
	for code, status := range map[string]int{
		"mesh_unreachable": http.StatusBadGateway,
		"mesh_conflict":    http.StatusConflict,
		"mesh_busy":        http.StatusServiceUnavailable,
		"mesh_loop":        http.StatusLoopDetected,
		"forbidden":        http.StatusForbidden,
	} {
		err := fmt.Errorf("wrapped: %w", testMeshErr{code, "text"})
		got, body := Classify(err)
		if got != status || body.Code != code {
			t.Errorf("%s: %d %+v", code, got, body)
		}
	}
}

// hijacker answers the start of a reply and drops the connection.
func hijacker(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Ty")
		_ = buf.Flush()
		_ = conn.Close()
	})
}

func TestForwardLinkLost(t *testing.T) {
	e := newEdge(t, map[string]http.Handler{"lab-c": hijacker(t)})
	resp, b := e.do("GET", "/api/v1/targets/lab-c%2Fboard", aliceToken, "")
	eb := bodyError(t, b)
	if resp.StatusCode != http.StatusBadGateway || eb.Code != "mesh_unreachable" || eb.Error != "link to lab-c lost" {
		t.Fatalf("a link lost mid-reply: %d %s", resp.StatusCode, b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, wresp, err := e.dial(ctx, aliceToken, "lab-c%2Fboard/consoles/uart", nil)
	if err == nil || wresp == nil || wresp.StatusCode != http.StatusBadGateway {
		t.Fatalf("WebSocket: %v %v", err, wresp)
	}
}

func TestForwardWebSocket(t *testing.T) {
	owner, port := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := e.dial(ctx, aliceToken, "lab-c%2Fboard/consoles/uart", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	hello := next(ctx, t, c, isType("hello"))
	if hello.You == nil || hello.You.Origin != "lab-a" || hello.You.Name != "alice" {
		t.Fatalf("hello: %+v", hello)
	}
	take, _ := json.Marshal(map[string]string{"type": "take", "scope": "board"})
	if err := c.Write(ctx, websocket.MessageText, take); err != nil {
		t.Fatal(err)
	}
	m := next(ctx, t, c, func(m relayed) bool { return m.Control != nil && m.Control.State == "human" })
	if h := m.Control.Holder; h == nil || h.Name != "alice" || h.Origin != "lab-a" {
		t.Fatalf("control after take: %+v", m.Control)
	}
	input, _ := json.Marshal(map[string]string{"type": "input", "data": "ls\r"})
	if err := c.Write(ctx, websocket.MessageText, input); err != nil {
		t.Fatal(err)
	}
	for port.typed() != "ls\r" {
		if ctx.Err() != nil {
			t.Fatalf("the console got %q", port.typed())
		}
		time.Sleep(5 * time.Millisecond)
	}
	got := e.remote.requests("lab-c")
	if len(got) != 1 || got[0].line != "GET /ws/targets/board/consoles/uart" {
		t.Fatalf("the owner got %+v", got)
	}
}

func TestForwardWebSocketChecksOrigin(t *testing.T) {
	owner, _ := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := e.dial(ctx, aliceToken, "lab-c%2Fboard/consoles/uart", http.Header{"Origin": {"http://evil.example"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("another site's page: %v %v", err, resp)
	}
	if n := e.remote.total(); n != 0 {
		t.Fatalf("the owner got %d requests", n)
	}
	// The page of this hub may.
	c, _, err := e.dial(ctx, aliceToken, "lab-c%2Fboard/consoles/uart", http.Header{"Origin": {e.url}})
	if err != nil {
		t.Fatal(err)
	}
	c.CloseNow()
}

func TestForwardWebSocketLinkLost(t *testing.T) {
	owner, _ := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := e.dial(ctx, aliceToken, "lab-c%2Fboard/consoles/uart", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	next(ctx, t, c, isType("live"))
	e.remote.cut("lab-c")
	code, reason := closeOf(ctx, t, c)
	if code != websocket.StatusGoingAway || reason != "link to lab-c lost" {
		t.Fatalf("close: %d %q", code, reason)
	}
}

func TestForwardWebSocketPassesOwnerClose(t *testing.T) {
	owner, _ := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := e.dial(ctx, aliceToken, "lab-c%2Fboard/consoles/uart", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	next(ctx, t, c, isType("live"))
	// The board's access changes so that users of other hubs may no
	// longer see it: the owner ends the stream and says why.
	board, _ := owner.Registry.Get("board")
	board.SetAccess(target.Access{Agents: target.LevelOperate})
	owner.Auth.SetPeople(auth.Owner{}, nil)
	code, reason := closeOf(ctx, t, c)
	if code != websocket.StatusPolicyViolation || reason != "forbidden" {
		t.Fatalf("close: %d %q", code, reason)
	}
}

// The stream of an agent that is removed meanwhile ends, and says why;
// another agent's removal keeps it.
func TestRemoteStreamEndsWhenAgentRemoved(t *testing.T) {
	owner, _ := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := e.dial(ctx, agentToken, "lab-c%2Fboard/consoles/uart", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	next(ctx, t, c, isType("live"))
	// Another agent's removal keeps the stream.
	e.s.Auth.SetPeople(edgeOwner, edgeAgents[1:])
	ping, _ := json.Marshal(map[string]string{"type": "ping"})
	if err := c.Write(ctx, websocket.MessageText, ping); err != nil {
		t.Fatal(err)
	}
	e.s.Auth.SetPeople(edgeOwner, nil)
	m := next(ctx, t, c, isType("error"))
	if m.Code != "unauthorized" || m.Error != errUserGone.Error() {
		t.Fatalf("error: %+v", m)
	}
	code, reason := closeOf(ctx, t, c)
	if code != websocket.StatusPolicyViolation || reason != "signed out" {
		t.Fatalf("close: %d %q", code, reason)
	}
}

// listOf is the edge's list of boards for token's user.
func (e *edge) listOf(token string) []Board {
	e.t.Helper()
	resp, b := e.do("GET", "/api/v1/targets", token, "")
	var out []Board
	if err := json.Unmarshal(b, &out); err != nil || resp.StatusCode != http.StatusOK {
		e.t.Fatalf("list: %d %s", resp.StatusCode, b)
	}
	return out
}

func names(bs []Board) []string {
	var out []string
	for _, b := range bs {
		out = append(out, b.Name)
	}
	return out
}

// fakeClock is a clock that moves only when told.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestListFanout(t *testing.T) {
	owner, _ := ownerServer(t)
	// lab-e lists a board without its prefix, which is not its own.
	labE := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, []target.Status{{Name: "board"}, {Name: "lab-e/ok"}, {Name: "lab-c/board"}})
	})
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler(), "lab-e": labE},
		labC, Hub{Name: "lab-e", Path: []string{"lab-b", "lab-e"}})
	clock := &fakeClock{now: time.Now()}
	e.s.Fanout.now = clock.Now

	list := e.listOf(aliceToken)
	if !slices.Equal(names(list), []string{"board-01", "lab-c/board", "lab-e/ok"}) {
		t.Fatalf("list: %v", names(list))
	}
	if list[0].Hub != "" || list[0].Path != nil {
		t.Fatalf("this hub's board: %+v", list[0])
	}
	if list[1].Hub != "lab-c" || !slices.Equal(list[1].Path, []string{"lab-c"}) {
		t.Fatalf("lab-c's board: hub %q path %v", list[1].Hub, list[1].Path)
	}
	if list[2].Hub != "lab-e" || !slices.Equal(list[2].Path, []string{"lab-b", "lab-e"}) {
		t.Fatalf("lab-e's board: hub %q path %v", list[2].Hub, list[2].Path)
	}
	const listing = "GET /api/v1/targets"
	if n := e.remote.count("lab-c", listing); n != 1 {
		t.Fatalf("lab-c was asked %d times", n)
	}
	clock.add(listCacheTTL - time.Millisecond)
	e.listOf(aliceToken)
	if n := e.remote.count("lab-c", listing); n != 1 {
		t.Fatalf("a second list within 2 s asked lab-c again: %d", n)
	}
	// Another user's boards are not alice's.
	e.listOf(watcherToken)
	if n := e.remote.count("lab-c", listing); n != 2 {
		t.Fatalf("watcher's list: lab-c asked %d times", n)
	}
	clock.add(time.Millisecond)
	e.listOf(aliceToken)
	if n := e.remote.count("lab-c", listing); n != 3 {
		t.Fatalf("after 2 s: lab-c asked %d times", n)
	}
}

// A listing can be narrowed: to this hub's boards (asking no other hub),
// to one hub's (asking only that one), to connected boards, or to boards
// whose name or description has some text.
func TestListFilters(t *testing.T) {
	owner, _ := ownerServer(t)
	labE := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, []target.Status{{Name: "lab-e/gateway", Description: "BLE gateway", Connected: true}, {Name: "lab-e/node"}})
	})
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler(), "lab-e": labE},
		labC, Hub{Name: "lab-e", Path: []string{"lab-b", "lab-e"}})
	const listing = "GET /api/v1/targets"
	asks := func() (int, int) { return e.remote.count("lab-c", listing), e.remote.count("lab-e", listing) }
	list := func(query string) []string {
		t.Helper()
		resp, b := e.do("GET", "/api/v1/targets"+query, aliceToken, "")
		var out []Board
		if err := json.Unmarshal(b, &out); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("list %s: %d %s", query, resp.StatusCode, b)
		}
		return names(out)
	}
	if l := list("?local=1"); !slices.Equal(l, []string{"board-01"}) {
		t.Fatalf("local: %v", l)
	}
	if c, le := asks(); c+le != 0 {
		t.Fatalf("a local listing asked other hubs: lab-c %d, lab-e %d", c, le)
	}
	// This hub's own name is the same as local.
	if l := list("?hub=lab-a"); !slices.Equal(l, []string{"board-01"}) {
		t.Fatalf("hub=lab-a: %v", l)
	}
	if l := list("?hub=lab-e"); !slices.Equal(l, []string{"lab-e/gateway", "lab-e/node"}) {
		t.Fatalf("hub=lab-e: %v", l)
	}
	if c, le := asks(); c != 0 || le != 1 {
		t.Fatalf("hub=lab-e asked lab-c %d, lab-e %d times", c, le)
	}
	if l := list("?hub=lab-x"); len(l) != 0 {
		t.Fatalf("an unknown hub: %v", l)
	}
	if l := list("?connected=1"); slices.Contains(l, "lab-e/node") || !slices.Contains(l, "lab-e/gateway") {
		t.Fatalf("connected: %v", l)
	}
	if l := list("?match=GATEWAY"); !slices.Equal(l, []string{"lab-e/gateway"}) {
		t.Fatalf("match by name: %v", l)
	}
	if l := list("?match=ble"); !slices.Equal(l, []string{"lab-e/gateway"}) {
		t.Fatalf("match by description: %v", l)
	}
	if resp, b := e.do("GET", "/api/v1/targets?connected=maybe", aliceToken, ""); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a bad flag: %d %s", resp.StatusCode, b)
	}
}

// A hub that refuses the user (403: its link does not let this hub speak
// for them) logs each refusal; its answer is kept for a minute, not 2 s,
// so a page polling every 3 s does not ask it again and again.
func TestListFanoutKeepsRefusal(t *testing.T) {
	refuse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusForbidden, ErrorBody{Error: "lab-c does not let lab-a speak for alice here", Code: "forbidden"})
	})
	e := newEdge(t, map[string]http.Handler{"lab-c": refuse})
	clock := &fakeClock{now: time.Now()}
	e.s.Fanout.now = clock.Now
	const listing = "GET /api/v1/targets"
	if l := names(e.listOf(aliceToken)); !slices.Equal(l, []string{"board-01"}) {
		t.Fatalf("list: %v", l)
	}
	clock.add(listCacheTTL)
	e.listOf(aliceToken)
	clock.add(listRefusedTTL - listCacheTTL - time.Millisecond)
	e.listOf(aliceToken)
	if n := e.remote.count("lab-c", listing); n != 1 {
		t.Fatalf("lab-c, which refused alice, was asked %d times within a minute", n)
	}
	clock.add(time.Millisecond)
	e.listOf(aliceToken)
	if n := e.remote.count("lab-c", listing); n != 2 {
		t.Fatalf("after a minute: lab-c asked %d times", n)
	}
}

func TestListFanoutCoalesces(t *testing.T) {
	release := make(chan struct{})
	var asked atomic.Int32
	slow := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		<-release
		writeJSON(w, http.StatusOK, []target.Status{{Name: "lab-c/board"}})
	})
	e := newEdge(t, map[string]http.Handler{"lab-c": slow})
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bs := e.s.Fanout.Boards(context.Background(), auth.Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "alice"}})
			if len(bs) != 1 {
				t.Errorf("boards: %+v", bs)
			}
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for asked.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := asked.Load(); n != 1 {
		t.Fatalf("five concurrent lists asked lab-c %d times", n)
	}
}

func TestListSlowHubDoesNotBlock(t *testing.T) {
	owner, _ := ownerServer(t)
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(10 * time.Second):
		case <-r.Context().Done():
		}
	})
	labD := Hub{Name: "lab-d", Path: []string{"lab-d"}}
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler(), "lab-d": slow}, labC, labD)
	start := time.Now()
	list := e.listOf(aliceToken)
	if d := time.Since(start); d > 3500*time.Millisecond {
		t.Fatalf("the list took %v", d)
	}
	if !slices.Equal(names(list), []string{"board-01", "lab-c/board"}) {
		t.Fatalf("list: %v", names(list))
	}
	resp, b := e.do("GET", "/api/v1/mesh/hubs", aliceToken, "")
	var hubs []HubState
	if err := json.Unmarshal(b, &hubs); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("hubs: %d %s", resp.StatusCode, b)
	}
	states := map[string]string{}
	for _, h := range hubs {
		states[h.Name] = h.State
	}
	if states["lab-c"] != "ok" || states["lab-d"] != "no_answer" {
		t.Fatalf("hubs: %s", b)
	}
}

func TestMeshHubsHidesIDs(t *testing.T) {
	owner, _ := ownerServer(t)
	conflict := Hub{
		Name: "lab-x", ID: "aaaa1111aaaa1111aaaa1111aaaa1111", Path: []string{"lab-b", "lab-x"}, Conflict: true,
		Claims: []HubClaim{{ID: "aaaa1111aaaa1111aaaa1111aaaa1111", Via: "lab-b"}, {ID: "bbbb2222bbbb2222bbbb2222bbbb2222", Via: "lab-d"}},
	}
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()}, conflict, labC)

	resp, b := e.do("GET", "/api/v1/mesh/hubs", watcherToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hubs: %d %s", resp.StatusCode, b)
	}
	for _, secret := range []string{`"id"`, `"claims"`, "aaaa1111", "bbbb2222", "c0ffee00"} {
		if bytes.Contains(b, []byte(secret)) {
			t.Errorf("the agent watcher sees %s: %s", secret, b)
		}
	}
	var hubs []HubState
	if err := json.Unmarshal(b, &hubs); err != nil {
		t.Fatal(err)
	}
	if len(hubs) != 2 || hubs[0].Name != "lab-x" || hubs[0].State != "conflict" || hubs[0].Error == "" || hubs[1].State != "ok" {
		t.Fatalf("hubs for watcher: %s", b)
	}

	resp, b = e.do("GET", "/api/v1/mesh/hubs", aliceToken, "")
	if err := json.Unmarshal(b, &hubs); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("hubs for the owner: %d %s", resp.StatusCode, b)
	}
	if hubs[1].ID != labC.ID || hubs[0].State != "conflict" ||
		!strings.Contains(hubs[0].Error, "aaaa1111 via lab-b") || !strings.Contains(hubs[0].Error, "bbbb2222 via lab-d") {
		t.Fatalf("hubs for the owner: %s", b)
	}
	// A hub in conflict is not asked for boards.
	e.listOf(aliceToken)
	if n := e.remote.count("lab-x", "GET /api/v1/targets"); n != 0 {
		t.Fatalf("lab-x was asked %d times", n)
	}

	// Without a mesh there are no other hubs.
	s := meshServer(t)
	s.Remote = nil
	r := httptest.NewRequest("GET", "/api/v1/mesh/hubs", nil)
	r.Header.Set("Authorization", "Bearer "+watcherToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("hubs without a mesh: %d %s", w.Code, w.Body)
	}
}

func TestOddRemoteNames(t *testing.T) {
	owner, _ := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	resp, b := e.do("GET", "/api/v1/targets/lab-a%2Fboard-01", aliceToken, "")
	var st target.Status
	if err := json.Unmarshal(b, &st); err != nil || resp.StatusCode != http.StatusOK || st.Name != "board-01" {
		t.Fatalf("own prefix: %d %s", resp.StatusCode, b)
	}
	resp, b = e.do("GET", "/api/v1/targets/lab-a%2Fboard-01/consoles/uart/read", aliceToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("own prefix, a console: %d %s", resp.StatusCode, b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, name := range []string{"lab-c%2F", "%2Fboard", "lab-c%2Fx%2Fy", "LAB-C%2Fx", "lab-a%2F"} {
		resp, b := e.do("GET", "/api/v1/targets/"+name, aliceToken, "")
		if resp.StatusCode != http.StatusNotFound || bodyError(t, b).Code != "not_found" {
			t.Errorf("REST %s: %d %s", name, resp.StatusCode, b)
		}
		resp, b = e.do("POST", "/api/v1/targets/"+name+"/control/acquire", aliceToken, "")
		if resp.StatusCode != http.StatusNotFound || bodyError(t, b).Code != "not_found" {
			t.Errorf("REST %s acquire: %d %s", name, resp.StatusCode, b)
		}
		_, wresp, err := e.dial(ctx, aliceToken, name+"/consoles/uart", nil)
		if err == nil || wresp == nil || wresp.StatusCode != http.StatusNotFound {
			t.Errorf("WebSocket %s: %v %v", name, err, wresp)
			continue
		}
		wb, _ := io.ReadAll(wresp.Body)
		if bodyError(t, wb).Code != "not_found" {
			t.Errorf("WebSocket %s: %s", name, wb)
		}
	}
	if n := e.remote.total(); n != 0 {
		t.Fatalf("the owner got %d requests", n)
	}
}

func TestOwnPrefixWebSocket(t *testing.T) {
	owner, _ := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := e.dial(ctx, aliceToken, "lab-a%2Fboard-01/consoles/uart", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	hello := next(ctx, t, c, isType("hello"))
	if hello.You == nil || hello.You.Name != "alice" || hello.You.Origin != "" {
		t.Fatalf("hello: %+v", hello)
	}
	if n := e.remote.total(); n != 0 {
		t.Fatalf("the owner got %d requests", n)
	}
}

func TestWhoamiHub(t *testing.T) {
	e := newEdge(t, nil)
	_, b := e.do("GET", "/api/v1/whoami", aliceToken, "")
	var who struct {
		Hub   *string `json:"hub"`
		HubID *string `json:"hub_id"`
	}
	if err := json.Unmarshal(b, &who); err != nil || who.Hub == nil || *who.Hub != "lab-a" || who.HubID == nil || *who.HubID != hubA {
		t.Fatalf("whoami: %s", b)
	}
	s := meshServer(t)
	s.Remote = nil
	r := httptest.NewRequest("GET", "/api/v1/whoami", nil)
	r.Header.Set("Authorization", "Bearer "+watcherToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	who.Hub, who.HubID = nil, nil
	if err := json.Unmarshal(w.Body.Bytes(), &who); err != nil || who.Hub == nil || *who.Hub != "" || who.HubID == nil || *who.HubID != "" {
		t.Fatalf("whoami without a mesh: %s", w.Body)
	}
}

func TestAgentGroupCores(t *testing.T) {
	for tail, want := range map[string]string{
		"/probe/cores/net/flash":     groupFlash,
		"/probe/cores/net/erase":     groupFlash,
		"/probe/cores/net%2Fx/flash": groupFlash,
		"/probe/cores/net/halt":      "",
		"/probe/cores/net":           "",
	} {
		got, _ := agentGroup(tail)
		if got != want {
			t.Errorf("agentGroup(%q) = %q, want %q", tail, got, want)
		}
	}
}

func TestEdgeFlashSwitchCoversCores(t *testing.T) {
	owner, _ := ownerServer(t)
	e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
	e.agentsMayFlash.Store(false)
	for _, path := range []string{"probe/cores/net/flash", "probe/cores/net/erase", "probe/cores/%6Eet/flash"} {
		resp, b := e.do("POST", "/api/v1/targets/lab-c%2Fboard/"+path, agentToken, `{"file_id":"x"}`)
		if resp.StatusCode != http.StatusForbidden || bodyError(t, b).Code != "tool_off" {
			t.Fatalf("agent %s with the edge refusing: %d %s", path, resp.StatusCode, b)
		}
	}
	if n := e.remote.total(); n != 0 {
		t.Fatalf("the owner got %d requests", n)
	}
}

func TestOlderHubAnswersCoreRoutes(t *testing.T) {
	// An older hub has no core routes: its router answers 404 in plain
	// text. A JSON 404 is a current hub's answer and passes as it is.
	older := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/json/") {
			writeJSON(w, http.StatusNotFound, ErrorBody{Error: "no such thing", Code: "not_found"})
			return
		}
		http.NotFound(w, r)
	})
	e := newEdge(t, map[string]http.Handler{"lab-c": older})
	resp, b := e.do("POST", "/api/v1/targets/lab-c%2Fboard/probe/cores/net/halt", aliceToken, "")
	body := bodyError(t, b)
	if resp.StatusCode != http.StatusNotFound || body.Code != "no_such_core" || body.Error != "hub lab-c does not support cores; update it" {
		t.Fatalf("a core route on an older hub: %d %s", resp.StatusCode, b)
	}
	resp, b = e.do("GET", "/api/v1/targets/lab-c%2Fboard/probe/cores/json/log", aliceToken, "")
	if resp.StatusCode != http.StatusNotFound || bodyError(t, b).Code != "not_found" {
		t.Fatalf("a JSON 404 on a core route: %d %s", resp.StatusCode, b)
	}
	// Other routes keep the owner's answer.
	resp, b = e.do("GET", "/api/v1/targets/lab-c%2Fboard/nothing", aliceToken, "")
	if resp.StatusCode != http.StatusNotFound || strings.Contains(string(b), "no_such_core") {
		t.Fatalf("another route: %d %s", resp.StatusCode, b)
	}
}

// coresProbe is a stub probe with the core "net".
type coresProbe struct{ stubProbe }

func (coresProbe) Core(name string) (target.Probe, bool) { return stubProbe{}, name == "net" }
func (coresProbe) CoreNames() []string                   { return []string{target.MainCore, "net"} }

func TestStaleHubAgentRefusedOnCoreFlash(t *testing.T) {
	for _, tc := range []struct {
		version, path string
		refused       bool
	}{
		{"v0.10.1", "probe/cores/net/flash", true},
		{"v0.10.1", "probe/cores/net/erase", true},
		{"dev", "probe/cores/main/flash", true},
		{"v0.11.0", "probe/cores/net/flash", false},
		{"v0.10.1", "probe/flash", false},
	} {
		owner, _ := ownerServer(t)
		board, _ := owner.Registry.Get("board")
		board.SetProbe(coresProbe{})
		owner.Remote = &fakeRemote{self: "lab-c", hubs: []Hub{{Name: "lab-a", ID: hubA, Path: []string{"lab-a"}, Version: tc.version}}}
		e := newEdge(t, map[string]http.Handler{"lab-c": owner.MeshHandler()})
		resp, b := e.do("POST", "/api/v1/targets/lab-c%2Fboard/"+tc.path, agentToken, `{"file_id":"x"}`)
		body := bodyError(t, b)
		refused := body.Code == "tool_off" && strings.Contains(body.Error, "hub lab-a is too old to apply its flash setting to cores; update it")
		if refused != tc.refused || resp.StatusCode == http.StatusForbidden && !refused {
			t.Errorf("%s from a hub at %s: %d %s", tc.path, tc.version, resp.StatusCode, b)
		}
		// A person of that hub is not an agent: the setting is about agents.
		if resp, b := e.do("POST", "/api/v1/targets/lab-c%2Fboard/"+tc.path, aliceToken, `{"file_id":"x"}`); bodyError(t, b).Code == "tool_off" {
			t.Errorf("a person was refused %s: %d %s", tc.path, resp.StatusCode, b)
		}
	}
}
