package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/bluetooth"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

const (
	aliceToken  = "alice-token-0123456789"
	claudeToken = "claude-token-0123456789"
)

// testMeshErr is a mesh error as internal/mesh gives it: it is known only
// by its MeshCode method.
type testMeshErr struct{ code, msg string }

func (e testMeshErr) Error() string    { return e.msg }
func (e testMeshErr) MeshCode() string { return e.code }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// ownerCall is a request an owning hub got, and what it answered.
type ownerCall struct {
	host, path string
	header     http.Header
	body       []byte
	reply      []byte
	replyType  string
}

// fakeRemote is the mesh as the edge sees it. Each owner runs behind an
// httptest.Server; Transport carries a request there with the user in
// mesh headers, and the owner's side builds the principal from them as
// the owner's dispatcher would.
type fakeRemote struct {
	self    string
	hubs    []api.Hub
	errs    map[string]error // from Transport, before any I/O
	servers map[string]*httptest.Server

	mu  sync.Mutex
	got map[string][]ownerCall
}

func newFakeRemote(t *testing.T, self string, hubs []api.Hub, owners map[string]http.Handler) *fakeRemote {
	t.Helper()
	f := &fakeRemote{self: self, hubs: hubs, errs: map[string]error{}, servers: map[string]*httptest.Server{}, got: map[string][]ownerCall{}}
	for hub, h := range owners {
		srv := httptest.NewServer(f.ownerSide(hub, h))
		t.Cleanup(srv.Close)
		f.servers[hub] = srv
	}
	return f
}

func (f *fakeRemote) Self() string    { return f.self }
func (f *fakeRemote) SelfID() string  { return "id-" + f.self }
func (f *fakeRemote) Hubs() []api.Hub { return f.hubs }
func (f *fakeRemote) calls(hub string) []ownerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got[hub])
}

// teeWriter keeps a copy of what a handler answers.
type teeWriter struct {
	http.ResponseWriter
	buf bytes.Buffer
}

func (w *teeWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	return w.ResponseWriter.Write(p)
}

func (w *teeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *teeWriter) Flush() {
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

// ownerSide records each request and its answer, and puts the user the
// mesh headers name into the context, of the hub the link proves: the
// headers never say which hub a request is from.
func (f *fakeRemote) ownerSide(hub string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		p := auth.Principal{Actor: target.Actor{
			Kind: target.Kind(r.Header.Get("Benchhub-Mesh-Kind")), ID: r.Header.Get("Benchhub-Mesh-Agent"),
			Name: r.Header.Get("Benchhub-Mesh-Name"), OriginID: hubA, Origin: f.self,
		}}
		tw := &teeWriter{ResponseWriter: w}
		h.ServeHTTP(tw, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		f.mu.Lock()
		f.got[hub] = append(f.got[hub], ownerCall{host: r.Host, path: r.URL.Path, header: r.Header.Clone(), body: body,
			reply: tw.buf.Bytes(), replyType: w.Header().Get("Content-Type")})
		f.mu.Unlock()
	})
}

func (f *fakeRemote) Transport(p auth.Principal, hub string) (http.RoundTripper, error) {
	if err := f.errs[hub]; err != nil {
		return nil, err
	}
	if p.Name == "" || p.OriginID != "" {
		return nil, testMeshErr{"forbidden", "not sent on"}
	}
	srv, ok := f.servers[hub]
	if !ok {
		return nil, testMeshErr{"mesh_unreachable", fmt.Sprintf("hub %q is unreachable", hub)}
	}
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		out := r.Clone(r.Context())
		out.URL.Scheme = "http"
		out.URL.Host = srv.Listener.Addr().String()
		out.Header.Set("Benchhub-Mesh-Name", p.Name)
		out.Header.Set("Benchhub-Mesh-Kind", string(p.Kind))
		out.Header.Set("Benchhub-Mesh-Agent", p.ID)
		return http.DefaultTransport.RoundTrip(out)
	}), nil
}

// newBoard is a board with one console "uart" that has shown out, which
// users of other hubs may operate.
func newBoard(name, out string) *target.Target {
	c := stream.NewConsole(stream.ConsoleOptions{Name: "uart"})
	c.Ring().Write([]byte(out))
	tg := target.New(name, "", []target.ConsoleSpec{{Console: c}}, target.NewEventLog(0))
	tg.SetAccess(target.Access{Agents: target.LevelOperate, Others: target.LevelOperate})
	return tg
}

// hubA is the ID of the edge lab-a; claudeID is its agent claude's.
const (
	hubA     = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	claudeID = "c1a0dec1a0dec1a0dec1a0dec1a0dec1"
)

// testUsers is a hub owned by alice, with the agent claude.
func testUsers() *auth.Auth {
	return auth.New(auth.Owner{Name: "alice", Token: aliceToken},
		[]auth.Agent{{ID: claudeID, Name: "claude", Token: claudeToken}})
}

// ownerOptions are the options of lab-c's mesh MCP handler, with the
// board "board".
func ownerOptions() Options {
	return Options{
		Registry:    target.NewRegistry(newBoard("board", "owner says hi\r\n")),
		Auth:        testUsers(),
		Version:     "test",
		FromContext: true,
		Hub:         func() string { return "lab-c" },
	}
}

// meshOwner is the owning hub lab-c as the mesh dispatcher reaches it:
// /mcp is its mesh MCP handler, and /api/v1/targets lists its boards as
// a user of another hub sees them. A user in refuse gets the dispatcher's
// claim refusal.
func meshOwner(opts Options, refuse ...string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", Handler(opts))
	mux.HandleFunc("GET /api/v1/targets", func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.From(r.Context())
		out := []target.Status{}
		for _, tg := range opts.Registry.Visible(p.Actor) {
			st := tg.StatusFor(p.Actor)
			st.Name = "lab-c/" + st.Name
			out = append(out, st)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.From(r.Context())
		if slices.Contains(refuse, p.Name) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(api.ErrorBody{Error: "lab-c does not let lab-b speak for " + p.Name + " here", Code: "forbidden"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// allBut is every group except the given ones.
func allBut(off ...string) []string {
	var out []string
	for _, g := range Groups {
		if !slices.Contains(off, g) {
			out = append(out, g)
		}
	}
	return out
}

// meshEdge is the edge lab-a with the board "board-01", linked to lab-c
// (which offers every group but the probe's) and to lab-d, which does not
// answer. The edge's owner turned the power tools off. owners replaces
// the hubs' handlers.
func meshEdge(t *testing.T, owners map[string]http.Handler) (*httptest.Server, *fakeRemote) {
	t.Helper()
	if owners == nil {
		owners = map[string]http.Handler{"lab-c": meshOwner(ownerOptions(), "alice")}
	}
	hubs := []api.Hub{
		{Name: "lab-c", ID: "c", Path: []string{"lab-b", "lab-c"}, Groups: allBut(GroupProbe), Version: "test"},
		{Name: "lab-d", ID: "d", Path: []string{"lab-d"}, Groups: Groups, Version: "test"},
	}
	for name := range owners {
		if !slices.ContainsFunc(hubs, func(h api.Hub) bool { return h.Name == name }) {
			hubs = append(hubs, api.Hub{Name: name, ID: name, Path: []string{name}, Groups: Groups, Version: "test"})
		}
	}
	remote := newFakeRemote(t, "lab-a", hubs, owners)
	remote.errs["lab-d"] = testMeshErr{"mesh_unreachable", `hub "lab-d" did not answer`}
	srv := httptest.NewServer(Handler(Options{
		Registry: target.NewRegistry(newBoard("board-01", "edge output\r\n")),
		Auth:     testUsers(),
		Version:  "test",
		Groups:   func() []string { return allBut(GroupPower) },
		Remote:   remote,
		Fanout:   api.NewFanout(remote),
	}))
	t.Cleanup(srv.Close)
	return srv, remote
}

// callTool calls a tool the way a 2026-07-28 client does, and returns the
// result's text and whether it is an error.
func callTool(t *testing.T, url, token, name string, args map[string]any) (string, bool) {
	t.Helper()
	code, reply := rpc(t, url, token, ForwardProtocol, "tools/call", map[string]any{"name": name, "arguments": args})
	return resultText(t, code, reply)
}

func resultText(t *testing.T, code int, reply map[string]any) (string, bool) {
	t.Helper()
	result, _ := reply["result"].(map[string]any)
	if code != http.StatusOK || result == nil {
		t.Fatalf("status %d, reply %v", code, reply)
	}
	var b strings.Builder
	content, _ := result["content"].([]any)
	for _, c := range content {
		if s, ok := c.(map[string]any)["text"].(string); ok {
			b.WriteString(s)
		}
	}
	isErr, _ := result["isError"].(bool)
	return b.String(), isErr
}

// withPrincipal serves h with p in the context, as the mesh dispatcher
// does.
func withPrincipal(h http.Handler, p *auth.Principal) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p != nil {
			r = r.WithContext(auth.WithPrincipal(r.Context(), *p))
		}
		h.ServeHTTP(w, r)
	})
}

func remoteClaude() *auth.Principal {
	return &auth.Principal{Actor: target.Actor{Kind: target.KindAgent, ID: claudeID, Name: "claude", OriginID: hubA, Origin: "lab-a"}}
}

// The spec's decision 7: the owner's stateless handler answers one
// tools/call without initialize, as JSON, so the edge needs one round trip.
func TestMeshHandlerAnswersOneCallWithoutInitialize(t *testing.T) {
	srv := httptest.NewServer(withPrincipal(Handler(ownerOptions()), remoteClaude()))
	t.Cleanup(srv.Close)
	code, header, reply := rpcHeader(t, srv.URL, "", ForwardProtocol, "tools/call",
		map[string]any{"name": "list_targets", "arguments": map[string]any{}})
	if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type %q, reply %v", ct, reply)
	}
	out, isErr := resultText(t, code, reply)
	if isErr || !strings.Contains(out, `"lab-c/board"`) {
		t.Fatalf("error %v, text %s", isErr, out)
	}
}

func TestFromContextIgnoresBearer(t *testing.T) {
	list := map[string]any{"name": "list_targets", "arguments": map[string]any{}}
	t.Run("token without a principal", func(t *testing.T) {
		srv := httptest.NewServer(withPrincipal(Handler(ownerOptions()), nil))
		t.Cleanup(srv.Close)
		if code, reply := rpc(t, srv.URL, claudeToken, ForwardProtocol, "tools/call", list); code != http.StatusUnauthorized {
			t.Fatalf("status %d, reply %v", code, reply)
		}
	})
	t.Run("principal without a token", func(t *testing.T) {
		srv := httptest.NewServer(withPrincipal(Handler(ownerOptions()), remoteClaude()))
		t.Cleanup(srv.Close)
		code, reply := rpc(t, srv.URL, "", ForwardProtocol, "tools/call", list)
		out, isErr := resultText(t, code, reply)
		if isErr || !strings.HasPrefix(out, "you are agent:claude@lab-a\n") {
			t.Fatalf("error %v, text %s", isErr, out)
		}
	})
}

func TestForwardRefusesBLE(t *testing.T) {
	srv, remote := meshEdge(t, nil)
	out, isErr := callTool(t, srv.URL, claudeToken, "ble_scan", map[string]any{"target": "lab-c/board"})
	if !isErr || out != "[bad_request] Bluetooth is that of the hub you are connected to" {
		t.Fatalf("error %v, text %q", isErr, out)
	}
	if n := len(remote.calls("lab-c")); n != 0 {
		t.Fatalf("the owner got %d calls", n)
	}
}

func TestForwardToolOff(t *testing.T) {
	srv, remote := meshEdge(t, nil)
	for _, tc := range []struct{ tool, want string }{
		{"probe_halt", "[tool_off] lab-c does not offer the probe tools to agents: they are turned off there, or its benchhub is too old and needs an update"},
		{"power_cycle", "[tool_off] the power tools are turned off for agents on this hub"},
	} {
		out, isErr := callTool(t, srv.URL, claudeToken, tc.tool, map[string]any{"target": "lab-c/board"})
		if !isErr || out != tc.want {
			t.Errorf("%s: error %v, text %q", tc.tool, isErr, out)
		}
	}
	if n := len(remote.calls("lab-c")); n != 0 {
		t.Fatalf("the owner got %d calls", n)
	}
}

func TestForwardUnreachable(t *testing.T) {
	t.Run("no route", func(t *testing.T) {
		srv, _ := meshEdge(t, nil)
		out, isErr := callTool(t, srv.URL, claudeToken, "console_read", map[string]any{"target": "lab-d/board"})
		if !isErr || out != `[mesh_unreachable] hub "lab-d" did not answer` {
			t.Fatalf("error %v, text %q", isErr, out)
		}
	})
	t.Run("link lost mid-call", func(t *testing.T) {
		// The owner's end of the stream breaks before it answers.
		lost := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			c, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = c.Close()
			}
		})
		srv, _ := meshEdge(t, map[string]http.Handler{"lab-c": meshOwner(ownerOptions()), "lab-e": lost})
		out, isErr := callTool(t, srv.URL, claudeToken, "console_read", map[string]any{"target": "lab-e/board"})
		if !isErr || out != "[mesh_unreachable] link to lab-e lost" {
			t.Fatalf("error %v, text %q", isErr, out)
		}
	})
	t.Run("owner answers no MCP", func(t *testing.T) {
		garbage := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("not json"))
		})
		srv, _ := meshEdge(t, map[string]http.Handler{"lab-c": meshOwner(ownerOptions()), "lab-e": garbage})
		out, isErr := callTool(t, srv.URL, claudeToken, "console_read", map[string]any{"target": "lab-e/board"})
		if !isErr || !strings.HasPrefix(out, "[mesh_unreachable] lab-e ") {
			t.Fatalf("error %v, text %q", isErr, out)
		}
	})
}

func TestForwardOwnerErrorBody(t *testing.T) {
	srv, _ := meshEdge(t, nil)
	out, isErr := callTool(t, srv.URL, aliceToken, "console_read", map[string]any{"target": "lab-c/board"})
	if !isErr || out != "[forbidden] lab-c does not let lab-b speak for alice here" {
		t.Fatalf("error %v, text %q", isErr, out)
	}
}

func TestForwardToolCall(t *testing.T) {
	srv, remote := meshEdge(t, nil)
	out, isErr := callTool(t, srv.URL, claudeToken, "console_read", map[string]any{"target": "lab-c/board", "console": "uart"})
	if isErr || !strings.Contains(out, "owner says hi") {
		t.Fatalf("error %v, text %q", isErr, out)
	}
	calls := remote.calls("lab-c")
	if len(calls) != 1 {
		t.Fatalf("the owner got %d calls", len(calls))
	}
	c := calls[0]
	if c.host != "lab-c.mesh" || c.path != "/mcp" {
		t.Errorf("request to %s%s", c.host, c.path)
	}
	for k, want := range map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "application/json, text/event-stream",
		"Mcp-Protocol-Version": ForwardProtocol,
		"Mcp-Method":           "tools/call",
		"Mcp-Name":             "console_read",
		"Authorization":        "",
	} {
		if got := c.header.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	var sent struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Meta      map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if err := json.Unmarshal(c.body, &sent); err != nil {
		t.Fatalf("%v: %s", err, c.body)
	}
	if sent.JSONRPC != "2.0" || sent.ID != 1 || sent.Method != "tools/call" || sent.Params.Name != "console_read" {
		t.Errorf("sent %s", c.body)
	}
	if sent.Params.Arguments["target"] != "board" || sent.Params.Arguments["console"] != "uart" {
		t.Errorf("arguments %v", sent.Params.Arguments)
	}
	info, _ := sent.Params.Meta["io.modelcontextprotocol/clientInfo"].(map[string]any)
	if sent.Params.Meta["io.modelcontextprotocol/protocolVersion"] != ForwardProtocol || info["name"] != "benchhub" || info["version"] != "test" {
		t.Errorf("_meta %v", sent.Params.Meta)
	}
	if _, ok := sent.Params.Meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any); !ok {
		t.Errorf("_meta %v", sent.Params.Meta)
	}
	// What the edge returns is the owner's result as the owner gave it.
	if !strings.HasPrefix(c.replyType, "application/json") {
		t.Fatalf("the owner answered %q", c.replyType)
	}
	var reply map[string]any
	if err := json.Unmarshal(c.reply, &reply); err != nil {
		t.Fatal(err)
	}
	if ownerText, _ := resultText(t, http.StatusOK, reply); ownerText != out {
		t.Fatalf("the edge gave %q, the owner %q", out, ownerText)
	}
}

// An owner's error result comes back as it was: code, text and partial
// output are the owner's.
func TestForwardOwnerErrorResult(t *testing.T) {
	srv, _ := meshEdge(t, nil)
	out, isErr := callTool(t, srv.URL, claudeToken, "console_read", map[string]any{"target": "lab-c/nope"})
	if !isErr || out != `[not_found] unknown target "lab-c/nope"` {
		t.Fatalf("error %v, text %q", isErr, out)
	}
}

func TestForwardMalformedAddress(t *testing.T) {
	srv, remote := meshEdge(t, nil)
	for _, name := range []string{"lab-c/", "Lab C/board", "lab-c/a/b", "/board"} {
		out, isErr := callTool(t, srv.URL, claudeToken, "console_read", map[string]any{"target": name})
		if want := fmt.Sprintf("[not_found] unknown target %q", name); !isErr || out != want {
			t.Errorf("%q: error %v, text %q", name, isErr, out)
		}
	}
	if n := len(remote.calls("lab-c")); n != 0 {
		t.Fatalf("the owner got %d calls", n)
	}
}

func TestOwnPrefixIsLocal(t *testing.T) {
	srv, remote := meshEdge(t, nil)
	out, isErr := callTool(t, srv.URL, claudeToken, "console_read", map[string]any{"target": "lab-a/board-01"})
	if isErr || !strings.Contains(out, "edge output") {
		t.Fatalf("error %v, text %q", isErr, out)
	}
	if n := len(remote.calls("lab-c")); n != 0 {
		t.Fatalf("the owner got %d calls", n)
	}
}

func TestListTargetsMergesRemote(t *testing.T) {
	srv, _ := meshEdge(t, nil)
	out, isErr := callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{})
	if isErr {
		t.Fatal(out)
	}
	local, remote := strings.Index(out, `"name": "board-01"`), strings.Index(out, `"name": "lab-c/board"`)
	if local < 0 || remote < local || !strings.Contains(out, `"hub": "lab-c"`) {
		t.Fatalf("list: %s", out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if last := lines[len(lines)-1]; last != "unreachable hubs: lab-d (no_answer)" {
		t.Fatalf("last line %q of %s", last, out)
	}
}

// list_targets can be narrowed, and asks only the hubs it needs; brief
// gives one line per board.
func TestListTargetsFilters(t *testing.T) {
	srv, remote := meshEdge(t, nil)
	out, isErr := callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{"local": true})
	if isErr || !strings.Contains(out, `"name": "board-01"`) || strings.Contains(out, "lab-c/board") || strings.Contains(out, "unreachable") {
		t.Fatalf("local: %s", out)
	}
	if n := len(remote.calls("lab-c")); n != 0 {
		t.Fatalf("a local listing asked lab-c %d times", n)
	}
	out, isErr = callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{"hub": "lab-c"})
	if isErr || strings.Contains(out, `"name": "board-01"`) || !strings.Contains(out, `"name": "lab-c/board"`) || strings.Contains(out, "lab-d") {
		t.Fatalf("hub lab-c: %s", out)
	}
	// The hub that does not answer is named when it was asked.
	out, _ = callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{"hub": "lab-d"})
	if !strings.HasSuffix(out, "unreachable hubs: lab-d (no_answer)") {
		t.Fatalf("hub lab-d: %s", out)
	}
	out, _ = callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{"match": "LAB-C"})
	if strings.Contains(out, `"name": "board-01"`) || !strings.Contains(out, "lab-c/board") {
		t.Fatalf("match: %s", out)
	}

	// A filter that leaves nothing says why: a hub name that no hub has
	// comes with the names there are, anything else with the way out.
	for _, brief := range []bool{false, true} {
		out, isErr = callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{"hub": "lab-x", "brief": brief})
		if isErr || !strings.HasSuffix(out, "\nno hub is called \"lab-x\"; the hubs are lab-a (this one), lab-c, lab-d") {
			t.Fatalf("unknown hub, brief %v: %s", brief, out)
		}
		out, isErr = callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{"match": "no such board", "local": true, "brief": brief})
		if isErr || !strings.HasSuffix(out, "\nno board passes the filter; call list_targets without it to see every board") {
			t.Fatalf("no match, brief %v: %s", brief, out)
		}
	}
	out, _ = callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{"local": true})
	if strings.Contains(out, "no board") || strings.Contains(out, "no hub") {
		t.Fatalf("a listing with boards: %s", out)
	}

	if out, isErr := callTool(t, srv.URL, claudeToken, "acquire_control", map[string]any{"target": "board-01"}); isErr {
		t.Fatal(out)
	}
	out, isErr = callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{"brief": true})
	if isErr {
		t.Fatal(out)
	}
	// The fixture's console never opens its port, and the line says so.
	lines := strings.Split(out, "\n")
	if len(lines) != 4 || lines[0] != "you are agent:claude" ||
		lines[1] != "board-01: connected, operate; consoles uart (closed, held by you)" ||
		!strings.HasPrefix(lines[2], "lab-c/board: ") ||
		lines[3] != "unreachable hubs: lab-d (no_answer)" {
		t.Fatalf("brief:\n%s", out)
	}
}

// The owner names its boards hub/board in what it prints.
func TestOwnerQualifiesNames(t *testing.T) {
	srv := httptest.NewServer(withPrincipal(Handler(ownerOptions()), remoteClaude()))
	t.Cleanup(srv.Close)
	if out, isErr := callTool(t, srv.URL, "", "acquire_control", map[string]any{"target": "board"}); isErr {
		t.Fatal(out)
	}
	for _, tool := range []string{"list_targets", "status", "connect", "disconnect"} {
		args := map[string]any{"target": "board"}
		if tool == "list_targets" {
			args = map[string]any{}
		}
		out, isErr := callTool(t, srv.URL, "", tool, args)
		if isErr || !strings.Contains(out, `"name": "lab-c/board"`) {
			t.Errorf("%s: error %v, text %s", tool, isErr, out)
		}
	}
	out, isErr := callTool(t, srv.URL, "", "status", map[string]any{"target": "other"})
	if !isErr || out != `[not_found] unknown target "lab-c/other"` {
		t.Errorf("unknown board: error %v, text %q", isErr, out)
	}
	// Its own name as the prefix is its board; another hub's is unknown.
	if out, isErr := callTool(t, srv.URL, "", "status", map[string]any{"target": "lab-c/board"}); isErr {
		t.Errorf("own prefix: %s", out)
	}
	if out, isErr := callTool(t, srv.URL, "", "status", map[string]any{"target": "lab-x/board"}); !isErr || out != `[not_found] unknown target "lab-x/board"` {
		t.Errorf("other prefix: error %v, text %q", isErr, out)
	}
}

// inUseConnector is a disconnected board whose port another device has.
type inUseConnector struct{}

func (inUseConnector) Connect(target.Actor, bool) error {
	return &target.InUseError{Resource: "COM5", Device: "other"}
}
func (inUseConnector) Disconnect()     {}
func (inUseConnector) Connected() bool { return false }

// The owner names the board in the way hub/board, as REST does: an agent
// of another hub that disconnects "other" would act on its own namesake.
func TestOwnerQualifiesBoardInUse(t *testing.T) {
	opts := ownerOptions()
	board := newBoard("board", "")
	board.SetConnector(inUseConnector{})
	opts.Registry = target.NewRegistry(board, newBoard("other", ""))
	srv := httptest.NewServer(withPrincipal(Handler(opts), remoteClaude()))
	t.Cleanup(srv.Close)
	if out, isErr := callTool(t, srv.URL, "", "acquire_control", map[string]any{"target": "board"}); isErr {
		t.Fatal(out)
	}
	out, isErr := callTool(t, srv.URL, "", "connect", map[string]any{"target": "board"})
	if !isErr || !strings.Contains(out, "in use by device lab-c/other;") {
		t.Fatalf("error %v, text %q", isErr, out)
	}
}

// stubProbe is a probe that only reports a status.
type stubProbe struct{ target.Probe }

func (stubProbe) Status() target.ProbeStatus { return target.ProbeStatus{} }

// The owner leaves its GDB port out of what it prints for another hub:
// localhost:<port> there is a board of the caller's own hub.
func TestOwnerHidesGDBPort(t *testing.T) {
	opts := ownerOptions()
	board, _ := opts.Registry.Get("board")
	board.SetProbe(stubProbe{})
	board.SetDebugPort("", 3331)
	srv := httptest.NewServer(withPrincipal(Handler(opts), remoteClaude()))
	t.Cleanup(srv.Close)
	for _, tool := range []string{"list_targets", "status"} {
		args := map[string]any{"target": "board"}
		if tool == "list_targets" {
			args = map[string]any{}
		}
		out, isErr := callTool(t, srv.URL, "", tool, args)
		if isErr || !strings.Contains(out, `"probe"`) || strings.Contains(out, "gdb_port") {
			t.Errorf("%s: error %v, text %s", tool, isErr, out)
		}
	}
}

// Without a target the owner does not list its boards either.
func TestOwnerNeedsATarget(t *testing.T) {
	opts := ownerOptions()
	opts.Registry = target.NewRegistry(newBoard("board", ""), newBoard("other", ""))
	srv := httptest.NewServer(withPrincipal(Handler(opts), remoteClaude()))
	t.Cleanup(srv.Close)
	out, isErr := callTool(t, srv.URL, "", "status", map[string]any{})
	if !isErr || out != "[not_found] not found: target name required" {
		t.Fatalf("error %v, text %q", isErr, out)
	}
}

func TestInstructionsMentionMesh(t *testing.T) {
	instructions := func(opts Options) string {
		t.Helper()
		st, ct := mcp.NewInMemoryTransports()
		ctx := context.Background()
		ss, err := NewServer(opts).Connect(ctx, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer ss.Close()
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer cs.Close()
		return cs.InitializeResult().Instructions
	}
	const want = "Boards of other hubs are named hub/board."
	with := instructions(Options{Registry: target.NewRegistry(), Remote: &fakeRemote{self: "lab-a"}})
	if !strings.HasSuffix(with, "\n\n"+meshInstructions[2:]) || !strings.Contains(with, want) {
		t.Fatalf("with a mesh: %s", with)
	}
	if without := instructions(Options{Registry: target.NewRegistry()}); strings.Contains(without, want) {
		t.Fatalf("without a mesh: %s", without)
	}
	// Agents view or operate; nothing offers them manage.
	if strings.Contains(with, "manage") {
		t.Fatalf("the instructions offer agents manage: %s", with)
	}
}

// An owner may answer as a stream of server-sent events; the reply is the
// last one.
func TestForwardReadsEventStream(t *testing.T) {
	sse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progressToken\":1,\"progress\":1}}\n\n"+
			"event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"[timeout] no prompt\"}],\"isError\":true}}\n\n")
	})
	srv, _ := meshEdge(t, map[string]http.Handler{"lab-c": meshOwner(ownerOptions()), "lab-e": sse})
	out, isErr := callTool(t, srv.URL, claudeToken, "console_exec", map[string]any{"target": "lab-e/board", "cmd": "ls"})
	if !isErr || out != "[timeout] no prompt" {
		t.Fatalf("error %v, text %q", isErr, out)
	}
}

// The agent hears progress while a forwarded call waits for the owner.
func TestForwardKeepsProgress(t *testing.T) {
	old := progressEvery
	progressEvery = 20 * time.Millisecond
	t.Cleanup(func() { progressEvery = old })
	owner := meshOwner(ownerOptions())
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		owner.ServeHTTP(w, r)
	})
	srv, _ := meshEdge(t, map[string]http.Handler{"lab-c": slow})

	var progress atomic.Int32
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(context.Context, *mcp.ProgressNotificationClientRequest) { progress.Add(1) },
	})
	bearer := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+claudeToken)
		return http.DefaultTransport.RoundTrip(r)
	})
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: srv.URL, MaxRetries: -1, HTTPClient: &http.Client{Transport: bearer},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	params := &mcp.CallToolParams{Name: "console_read", Arguments: map[string]any{"target": "lab-c/board"}}
	params.SetProgressToken("forwarded")
	res, err := cs.CallTool(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); !ok || res.IsError || !strings.Contains(tc.Text, "owner says hi") {
		t.Fatalf("result %+v", res.Content)
	}
	if progress.Load() == 0 {
		t.Fatal("no progress while the owner was working")
	}
}

// An owner's protocol error is passed on as the owner's, not as a lost
// link: here the owner does not have a tool the edge thinks it offers.
func TestForwardOwnerProtocolError(t *testing.T) {
	opts := ownerOptions()
	opts.Groups = func() []string { return allBut(GroupLine) }
	srv, remote := meshEdge(t, map[string]http.Handler{"lab-c": meshOwner(opts)})
	out, isErr := callTool(t, srv.URL, claudeToken, "console_break", map[string]any{"target": "lab-c/board"})
	if !isErr || out != `[bad_request] lab-c: unknown tool "console_break"` {
		t.Fatalf("error %v, text %q", isErr, out)
	}
	if n := len(remote.calls("lab-c")); n != 1 {
		t.Fatalf("the owner got %d calls", n)
	}
}

// Only tools the edge knows to take a board are forwarded, so the edge's
// switches always apply: a tool without a target, and a tool the edge
// does not know, are answered here.
func TestForwardOnlyKnownBoardTools(t *testing.T) {
	srv, remote := meshEdge(t, nil)
	if out, isErr := callTool(t, srv.URL, claudeToken, "list_targets", map[string]any{"target": "lab-c/board"}); !isErr || strings.Contains(out, "lab-c:") {
		t.Errorf("list_targets: error %v, text %q", isErr, out)
	}
	code, reply := rpc(t, srv.URL, claudeToken, ForwardProtocol, "tools/call",
		map[string]any{"name": "gdb_attach", "arguments": map[string]any{"target": "lab-c/board"}})
	if e, _ := reply["error"].(map[string]any); e == nil || !strings.Contains(fmt.Sprint(e["message"]), `unknown tool "gdb_attach"`) {
		t.Errorf("gdb_attach: status %d, reply %v", code, reply)
	}
	if n := len(remote.calls("lab-c")); n != 0 {
		t.Fatalf("the owner got %d calls", n)
	}
}

// The owner's handler fails closed if it is ever reached with a
// principal that did not come over the mesh: one of this hub's own.
func TestFromContextRefusesLocalPrincipals(t *testing.T) {
	list := map[string]any{"name": "list_targets", "arguments": map[string]any{}}
	for name, p := range map[string]*auth.Principal{
		"agent":            {Actor: target.Actor{Kind: target.KindAgent, ID: claudeID, Name: "claude"}},
		"owner":            {Actor: target.Actor{Kind: target.KindHuman, Name: "alice"}},
		"origin name only": {Actor: target.Actor{Kind: target.KindHuman, Name: "alice", Origin: "lab-a"}},
	} {
		srv := httptest.NewServer(withPrincipal(Handler(ownerOptions()), p))
		if code, reply := rpc(t, srv.URL, "", ForwardProtocol, "tools/call", list); code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, reply %v", name, code, reply)
		}
		srv.Close()
	}
}

// boardTool knows exactly the tools that take a target.
func TestBoardToolsAreThoseWithATarget(t *testing.T) {
	hub := bluetooth.New(fakedev.NewRadio())
	defer hub.Close()
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := NewServer(Options{Registry: target.NewRegistry(), Bluetooth: hub}, Groups...).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		b, _ := json.Marshal(tool.InputSchema)
		var schema struct {
			Properties map[string]any `json:"properties"`
		}
		_ = json.Unmarshal(b, &schema)
		_, hasTarget := schema.Properties["target"]
		// Bluetooth tools have no target but are refused with one.
		if want := hasTarget || toolGroup[tool.Name] == GroupBLE; boardTool(tool.Name) != want {
			t.Errorf("%s: boardTool %v, takes a target %v", tool.Name, boardTool(tool.Name), hasTarget)
		}
	}
}

// olderHub is the MCP of a hub from before cores: its probe_halt takes no
// core, and ran tells whether it ever ran.
func olderHub(ran *atomic.Bool) http.Handler {
	s := mcp.NewServer(&mcp.Implementation{Name: "benchhub", Version: "v0.10.1"}, nil)
	type haltIn struct {
		Target string `json:"target,omitempty"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "probe_halt"}, func(context.Context, *mcp.CallToolRequest, haltIn) (*mcp.CallToolResult, any, error) {
		ran.Store(true)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "halted the main core"}}}, nil, nil
	})
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true}))
	return mux
}

func TestForwardedCoreToOlderHub(t *testing.T) {
	var ran atomic.Bool
	srv, _ := meshEdge(t, map[string]http.Handler{"lab-old": olderHub(&ran)})
	out, isErr := callTool(t, srv.URL, claudeToken, "probe_halt", map[string]any{"target": "lab-old/dk", "core": "net"})
	if !isErr || out != "[no_such_core] lab-old does not support cores; update it" {
		t.Fatalf("a core on an older hub: %v %q", isErr, out)
	}
	if ran.Load() {
		t.Fatal("the older hub ran the call on its main core")
	}
	// Without a core the call is the older hub's to answer.
	if out, isErr := callTool(t, srv.URL, claudeToken, "probe_halt", map[string]any{"target": "lab-old/dk"}); isErr || !ran.Load() {
		t.Fatalf("a main-core call to an older hub: %v %q", isErr, out)
	}
}

// A hub from before log searches must not answer one with the plain log of
// today.
func TestForwardedLogSearchToOlderHub(t *testing.T) {
	s := mcp.NewServer(&mcp.Implementation{Name: "benchhub", Version: "v0.14.0"}, nil)
	type logIn struct {
		Target string `json:"target,omitempty"`
		Limit  int    `json:"limit,omitempty"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "get_log"}, func(context.Context, *mcp.CallToolRequest, logIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "today"}}}, nil, nil
	})
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true}))
	srv, _ := meshEdge(t, map[string]http.Handler{"lab-old": mux})
	out, isErr := callTool(t, srv.URL, claudeToken, "get_log", map[string]any{"target": "lab-old/dk", "since": "2h", "pattern": "x", "with": []string{"lab-old/dk2"}})
	if !isErr || !strings.HasPrefix(out, "[unsupported] lab-old cannot search its log yet; update it") {
		t.Fatalf("a search on an older hub: %v %q", isErr, out)
	}
	if out, isErr := callTool(t, srv.URL, claudeToken, "get_log", map[string]any{"target": "lab-old/dk", "limit": 5}); isErr || out != "today" {
		t.Fatalf("a plain read on an older hub: %v %q", isErr, out)
	}
	if out, isErr := callTool(t, srv.URL, claudeToken, "watch", map[string]any{"target": "lab-old/dk"}); !isErr || !strings.HasPrefix(out, "[unsupported] lab-old has no watch yet; update it") {
		t.Fatalf("a watch on an older hub: %v %q", isErr, out)
	}
}
