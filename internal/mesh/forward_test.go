package mesh

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
)

// recorded is what a recorder saw of one request.
type recorded struct {
	Principal *auth.Principal `json:"principal"`
	Path      string          `json:"path"`
	Query     string          `json:"query"`
	Header    http.Header     `json:"header"`
	Local     bool            `json:"local"`
}

// recorder is the inbound handler of a hub in these tests: it answers
// with what it saw, echoes a WebSocket at /ws/echo and hashes the body
// of POST /upload.
type recorder struct{ hits atomic.Int64 }

func (rec *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec.hits.Add(1)
	switch r.URL.Path {
	case "/ws/echo":
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(4 << 20)
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, b); err != nil {
				return
			}
		}
	case "/upload":
		h := sha256.New()
		n, err := io.Copy(h, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"n": n, "sha256": hex.EncodeToString(h.Sum(nil))})
		return
	}
	out := recorded{Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header, Local: auth.IsLocal(r)}
	if p, ok := auth.From(r.Context()); ok {
		out.Principal = &p
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// meshLine is three hubs in a line, lab-a — lab-b — lab-c, each with a
// recorder as its inbound handler.
type meshLine struct {
	a, b, c          *testHub
	an, bn, cn       *Node
	recA, recB, recC *recorder
}

// lineOpts changes a line before it starts; nothing yet.
type lineOpts struct{}

func newLine(t *testing.T, o lineOpts) *meshLine {
	t.Helper()
	l := &meshLine{a: newHub(t, "lab-a", 1), b: newHub(t, "lab-b", 2), c: newHub(t, "lab-c", 3)}
	_ = o
	l.recA, l.recB, l.recC = &recorder{}, &recorder{}, &recorder{}
	l.cn = l.c.start(t, l.c.to(l.b, false))
	l.bn = l.b.start(t, l.b.to(l.a, false), l.b.to(l.c, true))
	l.an = l.a.start(t, l.a.to(l.b, true))
	l.an.SetInbound(l.recA)
	l.bn.SetInbound(l.recB)
	l.cn.SetInbound(l.recC)
	eventually(t, "lab-a and lab-c reach each other", func() bool {
		return l.an.Reachable("lab-c") && l.cn.Reachable("lab-a")
	})
	return l
}

// agentID is the ID of the agents of these tests.
const agentID = "a9e47a9e47a9e47a9e47a9e47a9e47a9"

// principalOf is the owner (kind human) or an agent of this hub, called
// name.
func principalOf(kind, name string) auth.Principal {
	var p auth.Principal
	p.Kind, p.Name = "human", name
	if kind == "agent" {
		p.Kind, p.ID = "agent", agentID
	}
	return p
}

// get sends a GET for path through rt and returns the response and its
// body.
func get(t *testing.T, rt http.RoundTripper, path string, h http.Header) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://edge.example"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range h {
		req.Header[k] = v
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

func decodeRecorded(t *testing.T, b []byte) recorded {
	t.Helper()
	var rec recorded
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return rec
}

func decodeErr(t *testing.T, b []byte) (msg, code string) {
	t.Helper()
	var e struct{ Error, Code string }
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return e.Error, e.Code
}

func TestRequestReachesOwnerTwoHops(t *testing.T) {
	l := newLine(t, lineOpts{})
	rt, err := l.an.Transport(principalOf("human", "alice"), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	resp, b := get(t, rt, "/api/v1/targets/board", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	rec := decodeRecorded(t, b)
	p := rec.Principal
	if p == nil || p.Kind != "human" || p.Name != "alice" || p.OriginID != l.a.id || p.Origin != "lab-a" || p.IsOwner() || p.MayUseBLE() {
		t.Fatalf("principal at lab-c: %+v", p)
	}
	// An agent arrives with its ID.
	rt, _ = l.an.Transport(principalOf("agent", "claude"), "lab-c")
	_, b = get(t, rt, "/x", nil)
	if p := decodeRecorded(t, b).Principal; p == nil || p.Kind != "agent" || p.ID != agentID || p.Name != "claude" || p.OriginID != l.a.id {
		t.Fatalf("agent at lab-c: %+v", p)
	}
	if rec.Path != "/api/v1/targets/board" {
		t.Errorf("path %q", rec.Path)
	}
	for k := range rec.Header {
		if strings.HasPrefix(k, meshHeaderPrefix) && !slices.Contains(meshHeaders, k) {
			t.Errorf("lab-c got the header %s", k)
		}
	}
	if rec.Local {
		t.Error("a request over the mesh counts as the bench machine's browser")
	}
	if n := l.recB.hits.Load(); n != 0 {
		t.Errorf("lab-b's own handler got %d requests in transit", n)
	}

	// The person on a loopback GDB port did not sign in and goes nowhere
	// else.
	if _, err := l.an.Transport(auth.LocalAdmin(), "lab-c"); err == nil {
		t.Fatal("the person on a GDB port was sent to another hub")
	}
	// Nor is benchhub itself, by its ID, whatever it is called.
	sys := auth.System()
	sys.Name = "alice"
	if _, err := l.an.Transport(sys, "lab-c"); err == nil {
		t.Fatal("benchhub itself was sent to another hub")
	}
}

func TestTransportSendsNoCredentials(t *testing.T) {
	l := newLine(t, lineOpts{})
	rt, err := l.an.Transport(principalOf("human", "alice"), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer alice-token-0123456789")
	h.Set("Cookie", "benchhub_session=s3cr3t")
	h.Set("X-Benchhub-Local", "1")
	h.Set("Proxy-Authorization", "Basic YWxpY2U6cGFzcw==")
	// Forged mesh headers from the edge request are replaced.
	h.Set(HeaderName, "boss")
	h.Set(HeaderAgent, agentID)
	h.Set("Benchhub-Mesh-Origin", "00000000000000000000000000000009")
	h.Set("Benchhub-Mesh-Something", "x")
	resp, b := get(t, rt, "/ws/targets/board/consoles/uart?ticket=x&keep=1", h)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	rec := decodeRecorded(t, b)
	for _, k := range []string{"Authorization", "Cookie", "X-Benchhub-Local", "Proxy-Authorization", "Benchhub-Mesh-Origin", "Benchhub-Mesh-Something"} {
		if v := rec.Header.Values(k); len(v) != 0 {
			t.Errorf("lab-c got %s: %q", k, v)
		}
	}
	if strings.Contains(rec.Query, "ticket") || rec.Query != "keep=1" {
		t.Errorf("query at lab-c %q", rec.Query)
	}
	if strings.Contains(string(b), "s3cr3t") || strings.Contains(string(b), "alice-token") {
		t.Errorf("a credential reached lab-c: %s", b)
	}
	if p := rec.Principal; p == nil || p.Name != "alice" || p.ID != "" || p.OriginID != l.a.id || p.Origin != "lab-a" {
		t.Errorf("principal %+v", p)
	}
}

// rawRequest sends one request over a stream lab-b opens to lab-c, with
// the given headers as they are: what a misbehaving lab-b could send.
func rawRequest(t *testing.T, from *Node, to string, h map[string]string) (*http.Response, []byte) {
	t.Helper()
	conn, err := from.openStream(context.Background(), to)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var sb strings.Builder
	sb.WriteString("GET /x HTTP/1.1\r\nHost: localhost\r\n")
	for k, v := range h {
		fmt.Fprintf(&sb, "%s: %s\r\n", k, v)
	}
	sb.WriteString("\r\n")
	if _, err := io.WriteString(conn, sb.String()); err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// callerHeaders are the mesh headers of a request from the owner (agent
// empty) or an agent of the hub that sends it, with extra headers as a
// misbehaving hub could add.
func callerHeaders(kind, agent, name string, extra ...string) map[string]string {
	h := map[string]string{HeaderKind: kind, HeaderName: name}
	if agent != "" {
		h[HeaderAgent] = agent
	}
	for i := 0; i+1 < len(extra); i += 2 {
		h[extra[i]] = extra[i+1]
	}
	return h
}

func TestCallerNames(t *testing.T) {
	l := newLine(t, lineOpts{})
	refused := []struct{ kind, agent, name string }{
		{"human", "", "local"},
		{"human", "", "benchhub"},
		{"human", "", ""},
		{"human", agentID, "alice"},
		{"agent", "", "claude"},
		{"agent", "nope", "claude"},
		{"agent", agentID, "Bad Name"},
		{"admin", "", "alice"},
	}
	for _, c := range refused {
		resp, b := rawRequest(t, l.bn, "lab-c", callerHeaders(c.kind, c.agent, c.name))
		if _, code := decodeErr(t, b); resp.StatusCode != http.StatusForbidden || code != "forbidden" {
			t.Errorf("caller %+v: %d %s", c, resp.StatusCode, b)
		}
	}
	if n := l.recC.hits.Load(); n != 0 {
		t.Fatalf("lab-c's handler ran %d times for refused names", n)
	}

	h := callerHeaders("human", "", "bob", "X-Benchhub-Local", "1", "Benchhub-Mesh-Admin", "true")
	resp, b := rawRequest(t, l.bn, "lab-c", h)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("lab-b's owner: %d %s", resp.StatusCode, b)
	}
	rec := decodeRecorded(t, b)
	if p := rec.Principal; p == nil || p.Name != "bob" || p.IsOwner() || p.MayUseBLE() || p.OriginID != l.b.id || p.Origin != "lab-b" {
		t.Fatalf("lab-b's owner: %+v", p)
	}
	if rec.Local {
		t.Fatal("a stream with X-Benchhub-Local and Host localhost counts as the bench machine's browser")
	}
}

// A neighbour speaks for itself only: whatever a request over its link
// says, it is for the neighbour's own owner or agents, whose hub the
// link's handshake proved. The headers that said which hub a request
// came from, and which hubs it passed, before protocol 4 change nothing.
func TestNeighbourCannotSpeakForAnotherHub(t *testing.T) {
	l := newLine(t, lineOpts{})
	for _, origin := range []string{l.a.id, l.c.id, "00000000000000000000000000000009"} {
		h := callerHeaders("human", "", "mallory",
			"Benchhub-Mesh-Origin", origin, "Benchhub-Mesh-Origin-Name", "lab-a",
			"Benchhub-Mesh-Via", "lab-a,lab-b", "Benchhub-Mesh-To", "lab-c")
		resp, b := rawRequest(t, l.bn, "lab-c", h)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("lab-b's request: %d %s", resp.StatusCode, b)
		}
		if p := decodeRecorded(t, b).Principal; p == nil || p.OriginID != l.b.id || p.Origin != "lab-b" {
			t.Fatalf("lab-b claiming hub %s arrived as %+v", origin, p)
		}
	}
}

func TestTransportErrors(t *testing.T) {
	l := newLine(t, lineOpts{})
	var me *Error
	_, err := l.an.Transport(principalOf("human", "alice"), "nope")
	if !errors.As(err, &me) || me.MeshCode() != "mesh_unreachable" {
		t.Fatalf("Transport to nope: %v", err)
	}
	_, err = l.an.Transport(principalOf("human", auth.SystemName), "lab-c")
	if !errors.As(err, &me) || me.MeshCode() != "forbidden" {
		t.Fatalf("Transport for benchhub: %v", err)
	}
	remote := principalOf("human", "alice")
	remote.OriginID, remote.Origin = "00000000000000000000000000000009", "lab-x"
	_, err = l.an.Transport(remote, "lab-c")
	if !errors.As(err, &me) || me.MeshCode() != "forbidden" {
		t.Fatalf("Transport for a user of another hub: %v", err)
	}
	_, err = l.an.Transport(principalOf("human", ""), "lab-c")
	if !errors.As(err, &me) || me.MeshCode() != "forbidden" {
		t.Fatalf("Transport for nobody: %v", err)
	}
	noID := principalOf("agent", "claude")
	noID.ID = ""
	if _, err = l.an.Transport(noID, "lab-c"); !errors.As(err, &me) || me.MeshCode() != "forbidden" {
		t.Fatalf("Transport for an agent without an ID: %v", err)
	}
	_, err = l.an.Transport(principalOf("human", "alice"), "lab-a")
	if !errors.As(err, &me) || me.MeshCode() != "mesh_unreachable" {
		t.Fatalf("Transport to this hub itself: %v", err)
	}

	// A hub that goes away after the transport was made: the request
	// fails with the mesh error too.
	rt, err := l.an.Transport(principalOf("human", "alice"), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	l.bn.Close()
	eventually(t, "lab-c unreachable", func() bool { return !l.an.Reachable("lab-c") })
	req, _ := http.NewRequest(http.MethodGet, "http://edge.example/x", nil)
	resp, err := rt.RoundTrip(req)
	if err == nil {
		resp.Body.Close()
	}
	if !errors.As(err, &me) || me.MeshCode() != "mesh_unreachable" {
		t.Fatalf("a request to a hub gone away: %v", err)
	}
}

func TestTransitCarriesUpgradeAndBody(t *testing.T) {
	l := newLine(t, lineOpts{})
	rt, err := l.an.Transport(principalOf("human", "alice"), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://edge.example/ws/echo", &websocket.DialOptions{HTTPClient: &http.Client{Transport: rt}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	c.SetReadLimit(4 << 20)
	msg := make([]byte, 1<<20)
	rand.Read(msg)
	if err := c.Write(ctx, websocket.MessageBinary, msg); err != nil {
		t.Fatal(err)
	}
	_, back, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back, msg) {
		t.Fatalf("the echo of 1 MiB came back as %d other bytes", len(back))
	}
	c.Close(websocket.StatusNormalClosure, "")

	body := make([]byte, 5<<20)
	rand.Read(body)
	sum := sha256.Sum256(body)
	req, _ := http.NewRequest(http.MethodPost, "http://edge.example/upload", bytes.NewReader(body))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		N      int64  `json:"n"`
		SHA256 string `json:"sha256"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.N != int64(len(body)) || got.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("lab-c got %d bytes, sha256 %s", got.N, got.SHA256)
	}
}

// The mesh header names are the wire protocol; api strips every header
// of the prefix from public requests without importing this package.
func TestHeaderNames(t *testing.T) {
	want := []string{"Benchhub-Mesh-Kind", "Benchhub-Mesh-Agent", "Benchhub-Mesh-Name", "Benchhub-Mesh-Gone"}
	if !slices.Equal(meshHeaders, want) {
		t.Errorf("headers %q, want %q", meshHeaders, want)
	}
	for _, h := range append(slices.Clone(meshHeaders), HeaderHops) {
		if http.CanonicalHeaderKey(h) != h || !strings.HasPrefix(h, meshHeaderPrefix) {
			t.Errorf("header %q", h)
		}
	}
}

// A neighbour may send a user name as long as a header allows; the
// refusals remembered keep only a clipped copy of it.
func TestRefusalLogClipsUserNames(t *testing.T) {
	var r refusalLog
	long := strings.Repeat("x", 60<<10)
	if _, log := r.note("lab-b", long); !log {
		t.Fatal("the first refusal was not logged")
	}
	if _, log := r.note("lab-b", long); log {
		t.Fatal("the same name again was logged")
	}
	for k := range r.seen {
		if len(k.user) > 4*maxUserText+8 {
			t.Fatalf("kept a user name of %d bytes", len(k.user))
		}
	}
}

// Only the live session of a link serves requests: a session that lost
// to a duplicate, or was detached from its link, speaks for nobody even
// while it is still closing.
func TestRequestsNeedTheLinksSession(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a, false))
	an := a.start(t, a.to(b, true))
	eventually(t, "connected", func() bool { return connected(an) && connected(bn) })
	s := bn.current("lab-a")
	if s == nil {
		t.Fatal("b has no session with lab-a")
	}
	if !bn.liveSession(s) {
		t.Fatal("the live session is refused")
	}
	other := &session{n: bn, id: a.id, hub: "lab-a", gen: s.gen}
	if bn.liveSession(other) {
		t.Fatal("a session that is not the link's serves requests")
	}
}
