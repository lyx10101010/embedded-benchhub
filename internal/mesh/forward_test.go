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

// lineOpts changes the links of a line before it starts.
type lineOpts struct {
	cFromB, bFromA []string // the link's users
	cUsers         []auth.User
}

func newLine(t *testing.T, o lineOpts) *meshLine {
	t.Helper()
	l := &meshLine{a: newHub(t, "lab-a", 1), b: newHub(t, "lab-b", 2), c: newHub(t, "lab-c", 3)}
	l.recA, l.recB, l.recC = &recorder{}, &recorder{}, &recorder{}
	if o.cUsers != nil {
		l.c.tweak = func(opts *Options) { opts.Auth.SetUsers(o.cUsers) }
	}
	cb := l.c.to(l.b, false)
	cb.Users = o.cFromB
	l.cn = l.c.start(t, cb)
	ba := l.b.to(l.a, false)
	ba.Users = o.bFromA
	l.bn = l.b.start(t, ba, l.b.to(l.c, true))
	l.an = l.a.start(t, l.a.to(l.b, true))
	l.an.SetInbound(l.recA)
	l.bn.SetInbound(l.recB)
	l.cn.SetInbound(l.recC)
	eventually(t, "lab-a and lab-c reach each other", func() bool {
		return l.an.Reachable("lab-c") && l.cn.Reachable("lab-a")
	})
	return l
}

func principalOf(kind, name string) auth.Principal {
	var p auth.Principal
	p.Kind, p.Name = "human", name
	if kind == "agent" {
		p.Kind = "agent"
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
	if p == nil || p.Kind != "human" || p.Name != "alice" || p.Origin != "lab-a" || p.Admin || p.BLE {
		t.Fatalf("principal at lab-c: %+v", p)
	}
	if rec.Path != "/api/v1/targets/board" {
		t.Errorf("path %q", rec.Path)
	}
	if via := rec.Header.Get(HeaderVia); via != "lab-a,lab-b" {
		t.Errorf("Via %q", via)
	}
	if rec.Local {
		t.Error("a request over the mesh counts as the bench machine's browser")
	}
	if n := l.recB.hits.Load(); n != 0 {
		t.Errorf("lab-b's own handler got %d requests in transit", n)
	}

	// The bench browser of lab-a arrives as local@lab-a, no admin.
	rt, err = l.an.Transport(auth.LocalAdmin(), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	_, b = get(t, rt, "/x", nil)
	p = decodeRecorded(t, b).Principal
	if p == nil || p.Name != "local@lab-a" || p.Admin || p.BLE || p.Origin != "lab-a" {
		t.Fatalf("lab-a's bench browser at lab-c: %+v", p)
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
	h.Set(HeaderUser, "boss")
	h.Set(HeaderOrigin, "lab-x")
	resp, b := get(t, rt, "/ws/targets/board/consoles/uart?ticket=x&keep=1", h)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	rec := decodeRecorded(t, b)
	for _, k := range []string{"Authorization", "Cookie", "X-Benchhub-Local", "Proxy-Authorization"} {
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
	if p := rec.Principal; p == nil || p.Name != "alice" || p.Origin != "lab-a" {
		t.Errorf("principal %+v", p)
	}
}

func TestClaimRefusedAtOwnerAndTransit(t *testing.T) {
	t.Run("owner", func(t *testing.T) {
		l := newLine(t, lineOpts{cFromB: []string{"alice"}})
		rt, err := l.an.Transport(principalOf("human", "bob"), "lab-c")
		if err != nil {
			t.Fatal(err)
		}
		resp, b := get(t, rt, "/x", nil)
		msg, code := decodeErr(t, b)
		if resp.StatusCode != http.StatusForbidden || code != "forbidden" || msg != "lab-c does not let lab-b speak for bob here" {
			t.Fatalf("bob at lab-c: %d %q %q", resp.StatusCode, code, msg)
		}
		if l.recC.hits.Load() != 0 {
			t.Error("lab-c's handler ran for a refused claim")
		}
		evs := l.c.eventsOf("claim_refused")
		if len(evs) != 1 || evs[0].Hub != "lab-b" || !strings.Contains(evs[0].Detail, "lab-c does not let lab-b speak for bob here") {
			t.Fatalf("claim_refused events on lab-c: %+v", evs)
		}
		// alice is allowed.
		rt, _ = l.an.Transport(principalOf("human", "alice"), "lab-c")
		if resp, b := get(t, rt, "/x", nil); resp.StatusCode != http.StatusOK {
			t.Fatalf("alice at lab-c: %d %s", resp.StatusCode, b)
		}
	})
	t.Run("transit", func(t *testing.T) {
		l := newLine(t, lineOpts{bFromA: []string{"alice"}})
		rt, err := l.an.Transport(principalOf("human", "bob"), "lab-c")
		if err != nil {
			t.Fatal(err)
		}
		resp, b := get(t, rt, "/x", nil)
		msg, code := decodeErr(t, b)
		if resp.StatusCode != http.StatusForbidden || code != "forbidden" || msg != "lab-b does not let lab-a speak for bob here" {
			t.Fatalf("bob through lab-b: %d %q %q", resp.StatusCode, code, msg)
		}
		if n := l.recC.hits.Load(); n != 0 {
			t.Fatalf("lab-c's handler got %d requests refused at lab-b", n)
		}
		if evs := l.b.eventsOf("claim_refused"); len(evs) != 1 || evs[0].Hub != "lab-a" {
			t.Fatalf("claim_refused events on lab-b: %+v", evs)
		}
	})
}

// Narrowing a live link's users applies to its next request at once,
// and the link stays up: no stream on it is dropped.
func TestUsersEditAppliesToLiveLink(t *testing.T) {
	l := newLine(t, lineOpts{})
	since := linkTo(l.cn, l.b.id).Since
	rt, err := l.an.Transport(principalOf("human", "bob"), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	if resp, b := get(t, rt, "/x", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("bob before the edit: %d %s", resp.StatusCode, b)
	}
	cb := l.c.to(l.b, false)
	cb.Users = []string{"alice"}
	if err := l.cn.SetConfig(l.c.config(cb)); err != nil {
		t.Fatal(err)
	}
	resp, b := get(t, rt, "/x", nil)
	if msg, code := decodeErr(t, b); resp.StatusCode != http.StatusForbidden || code != "forbidden" ||
		msg != "lab-c does not let lab-b speak for bob here" {
		t.Fatalf("bob after lab-c narrowed the link: %d %q %q", resp.StatusCode, code, msg)
	}
	rt, _ = l.an.Transport(principalOf("human", "alice"), "lab-c")
	if resp, b := get(t, rt, "/x", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("alice after the edit: %d %s", resp.StatusCode, b)
	}
	if st := linkTo(l.cn, l.b.id); st.State != "connected" || !st.Since.Equal(since) || len(l.c.eventsOf("link_down")) != 0 {
		t.Fatalf("the users edit restarted lab-c's link to lab-b: %+v", st)
	}
	if n := l.recC.hits.Load(); n != 2 {
		t.Fatalf("lab-c's handler ran %d times, want 2 (bob before, alice after)", n)
	}
}

// A page or an agent polling a board list it may not see makes one
// refused claim every few seconds. Each is refused, but the activity log
// gets one entry per neighbour and user in claimWindow, and the next one
// counts those it left out.
func TestClaimRefusedRateLimited(t *testing.T) {
	l := newLine(t, lineOpts{cFromB: []string{"alice"}})
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	l.cn.refusals.setClock(func() time.Time { return now })
	refused := func(user string) {
		t.Helper()
		rt, err := l.an.Transport(principalOf("human", user), "lab-c")
		if err != nil {
			t.Fatal(err)
		}
		resp, b := get(t, rt, "/x", nil)
		if msg, _ := decodeErr(t, b); resp.StatusCode != http.StatusForbidden || msg != "lab-c does not let lab-b speak for "+user+" here" {
			t.Fatalf("%s at lab-c: %d %s", user, resp.StatusCode, b)
		}
	}
	for range 5 {
		refused("bob")
	}
	if evs := l.c.eventsOf("claim_refused"); len(evs) != 1 {
		t.Fatalf("5 refusals of bob in a row logged %d events: %+v", len(evs), evs)
	}
	refused("carol") // another user has an entry of their own
	if evs := l.c.eventsOf("claim_refused"); len(evs) != 2 || !strings.Contains(evs[1].Detail, "carol") {
		t.Fatalf("carol: %+v", evs)
	}
	if n := l.recC.hits.Load(); n != 0 {
		t.Fatalf("lab-c's handler ran %d times for refused claims", n)
	}
	now = now.Add(claimWindow)
	refused("bob")
	evs := l.c.eventsOf("claim_refused")
	if len(evs) != 3 || !strings.Contains(evs[2].Detail, "bob") || !strings.Contains(evs[2].Detail, "4 more refused") {
		t.Fatalf("bob after the window: %+v", evs)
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

func claimHeaders(user, kind, origin, via string) map[string]string {
	return map[string]string{
		HeaderTo: "lab-c", HeaderUser: user, HeaderKind: kind, HeaderOrigin: origin, HeaderVia: via,
	}
}

func TestClaimNames(t *testing.T) {
	l := newLine(t, lineOpts{cUsers: []auth.User{{Name: "boss", Kind: "human", Admin: true, BLE: true, Token: "boss-token-0123456789"}}})
	refused := []struct{ user, kind, origin string }{
		{"local", "human", "lab-a"},
		{"benchhub", "human", "lab-a"},
		{"Bad Name", "human", "lab-a"},
		{"", "human", "lab-a"},
		{"local@lab-x", "human", "lab-a"},
		{"alice", "admin", "lab-a"},
		{"alice", "human", "Lab A"},
		// No user of another hub signed in to this one.
		{"alice", "human", "lab-c"},
		{"local@lab-c", "human", "lab-c"},
	}
	for _, c := range refused {
		resp, b := rawRequest(t, l.bn, "lab-c", claimHeaders(c.user, c.kind, c.origin, "lab-a,lab-b"))
		if _, code := decodeErr(t, b); resp.StatusCode != http.StatusForbidden || code != "forbidden" {
			t.Errorf("claim %+v: %d %s", c, resp.StatusCode, b)
		}
	}
	if n := l.recC.hits.Load(); n != 0 {
		t.Fatalf("lab-c's handler ran %d times for refused names", n)
	}

	h := claimHeaders("local@lab-a", "human", "lab-a", "lab-a,lab-b")
	h["X-Benchhub-Local"] = "1"
	h["Benchhub-Mesh-Admin"] = "true"
	resp, b := rawRequest(t, l.bn, "lab-c", h)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("local@lab-a: %d %s", resp.StatusCode, b)
	}
	rec := decodeRecorded(t, b)
	if p := rec.Principal; p == nil || p.Name != "local@lab-a" || p.Admin || p.BLE || p.Origin != "lab-a" {
		t.Fatalf("local@lab-a: %+v", p)
	}
	if rec.Local {
		t.Fatal("a stream with X-Benchhub-Local and Host localhost counts as the bench machine's browser")
	}

	// An administrator of lab-c, claimed from another hub, is no
	// administrator here.
	_, b = rawRequest(t, l.bn, "lab-c", claimHeaders("boss", "human", "lab-a", "lab-a,lab-b"))
	if p := decodeRecorded(t, b).Principal; p == nil || p.Name != "boss" || p.Admin || p.BLE {
		t.Fatalf("boss claimed from lab-a: %+v", p)
	}
}

func TestClaimedKindIgnoredForKnownAgent(t *testing.T) {
	l := newLine(t, lineOpts{cUsers: []auth.User{{Name: "claude", Kind: "agent", Token: "claude-token-0123456789"}}})
	rt, err := l.an.Transport(principalOf("human", "claude"), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	_, b := get(t, rt, "/x", nil)
	if p := decodeRecorded(t, b).Principal; p == nil || p.Kind != "agent" || p.Name != "claude" {
		t.Fatalf("claude claimed human at lab-c: %+v", p)
	}
}

func TestViaLoop(t *testing.T) {
	l := newLine(t, lineOpts{})
	resp, b := rawRequest(t, l.bn, "lab-c", claimHeaders("alice", "human", "lab-a", "lab-a,lab-c,lab-b"))
	if _, code := decodeErr(t, b); resp.StatusCode != http.StatusLoopDetected || code != "mesh_loop" {
		t.Fatalf("Via with lab-c: %d %s", resp.StatusCode, b)
	}
	var hubs []string
	for i := range 16 {
		hubs = append(hubs, fmt.Sprintf("hub-%d", i))
	}
	resp, b = rawRequest(t, l.bn, "lab-c", claimHeaders("alice", "human", "lab-a", strings.Join(hubs, ",")))
	if _, code := decodeErr(t, b); resp.StatusCode != http.StatusLoopDetected || code != "mesh_loop" {
		t.Fatalf("Via of 16: %d %s", resp.StatusCode, b)
	}
	if n := l.recC.hits.Load(); n != 0 {
		t.Fatalf("lab-c's handler ran %d times for loops", n)
	}
	// Fifteen is fine.
	resp, b = rawRequest(t, l.bn, "lab-c", claimHeaders("alice", "human", "lab-a", strings.Join(hubs[:15], ",")))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Via of 15: %d %s", resp.StatusCode, b)
	}
	// A request for a hub that lab-c cannot reach answers that.
	h := claimHeaders("alice", "human", "lab-a", "lab-a,lab-b")
	h[HeaderTo] = "lab-z"
	resp, b = rawRequest(t, l.bn, "lab-c", h)
	if _, code := decodeErr(t, b); resp.StatusCode != http.StatusBadGateway || code != "mesh_unreachable" {
		t.Fatalf("To lab-z at lab-c: %d %s", resp.StatusCode, b)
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
	remote.Origin = "lab-x"
	_, err = l.an.Transport(remote, "lab-c")
	if !errors.As(err, &me) || me.MeshCode() != "forbidden" {
		t.Fatalf("Transport for a user of another hub: %v", err)
	}
	_, err = l.an.Transport(principalOf("human", ""), "lab-c")
	if !errors.As(err, &me) || me.MeshCode() != "forbidden" {
		t.Fatalf("Transport for nobody: %v", err)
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

// The mesh header names are the wire protocol; api strips the same names
// from public requests without importing this package.
func TestHeaderNames(t *testing.T) {
	want := []string{"Benchhub-Mesh-To", "Benchhub-Mesh-User", "Benchhub-Mesh-Kind", "Benchhub-Mesh-Origin", "Benchhub-Mesh-Via"}
	got := []string{HeaderTo, HeaderUser, HeaderKind, HeaderOrigin, HeaderVia}
	for i := range want {
		if got[i] != want[i] || http.CanonicalHeaderKey(got[i]) != got[i] {
			t.Errorf("header %d: %q, want %q", i, got[i], want[i])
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

// Only the live session of a link serves claims: a session that lost to
// a duplicate, or was detached from its link, speaks for nobody even
// while it is still closing.
func TestClaimNeedsTheLinksSession(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a, false))
	an := a.start(t, a.to(b, true))
	eventually(t, "connected", func() bool { return connected(an) && connected(bn) })
	s := bn.current("lab-a")
	if s == nil {
		t.Fatal("b has no session with lab-a")
	}
	if why, ok := bn.checkClaim(s, "alice"); !ok {
		t.Fatalf("the live session is refused: %s", why)
	}
	other := &session{n: bn, id: a.id, hub: "lab-a", gen: s.gen}
	if why, ok := bn.checkClaim(other, "alice"); ok || why == "" {
		t.Fatalf("a session that is not the link's served a claim (%q)", why)
	}
}
