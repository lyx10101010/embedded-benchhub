package mesh

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

var (
	testSecret  = base64.RawURLEncoding.EncodeToString(keyAB)
	wrongSecret = base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("w", 32)))
)

// testHub is a hub under test: an HTTP server whose every request goes
// to the node's Accept, and the events the node recorded.
type testHub struct {
	name, id, version string
	groups            []string
	srv               *httptest.Server
	node              atomic.Pointer[Node]
	tweak             func(*Options)

	mu     sync.Mutex
	events []Event
}

func newHub(t *testing.T, name string, n int) *testHub {
	t.Helper()
	h := &testHub{name: name, id: id(n), version: fmt.Sprintf("v0.%d.0", n), groups: []string{"console"}}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := h.node.Load(); n != nil {
			n.Accept(w, r)
			return
		}
		http.Error(w, "not started", http.StatusServiceUnavailable)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *testHub) addr() string { return h.srv.Listener.Addr().String() }

func (h *testHub) wsURL() string {
	return "ws" + strings.TrimPrefix(h.srv.URL, "http") + "/mesh/v1/link"
}

// to is a link from this hub to other: dialed when dial is set.
func (h *testHub) to(other *testHub, dial bool) config.Link {
	l := config.Link{Hub: other.name, Secret: testSecret}
	if dial {
		l.Address = other.addr()
	}
	return l
}

func (h *testHub) record(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, e)
}

func (h *testHub) eventsOf(kind string) []Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Event
	for _, e := range h.events {
		if kind == "" || e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func (h *testHub) config(links ...config.Link) config.Mesh {
	return config.Mesh{Name: h.name, ID: h.id, Links: links}
}

// start builds the node and runs it until the test ends.
func (h *testHub) start(t *testing.T, links ...config.Link) *Node {
	t.Helper()
	a := auth.New(nil)
	a.SetLoginBackoff(50*time.Millisecond, 50*time.Millisecond)
	groups := h.groups
	opts := Options{
		Version: h.version,
		Auth:    a,
		Groups:  func() []string { return groups },
		OnEvent: h.record,
	}
	if h.tweak != nil {
		h.tweak(&opts)
	}
	n, err := New(h.config(links...), opts)
	if err != nil {
		t.Fatal(err)
	}
	h.node.Store(n)
	ctx, cancel := context.WithCancel(context.Background())
	go n.Run(ctx)
	t.Cleanup(func() {
		cancel()
		n.Close()
	})
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("not within 5s: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func connected(n *Node) bool {
	ls := n.Links()
	return len(ls) == 1 && ls[0].State == "connected"
}

func hubNamed(n *Node, name string) (Hub, bool) {
	for _, h := range n.Hubs() {
		if h.Name == name {
			return h, true
		}
	}
	return Hub{}, false
}

func TestLinkComesUp(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	b.groups = []string{"console", "probe"}
	bn := b.start(t, b.to(a, false))
	an := a.start(t, a.to(b, true))
	eventually(t, "both sides connected", func() bool { return connected(an) && connected(bn) })

	al, bl := an.Links()[0], bn.Links()[0]
	if !al.Dialed || bl.Dialed {
		t.Errorf("Dialed: a %v, b %v", al.Dialed, bl.Dialed)
	}
	if al.Version != b.version || bl.Version != a.version {
		t.Errorf("versions: a sees %q, b sees %q", al.Version, bl.Version)
	}
	if al.Address != b.addr() || al.Hub != "lab-b" || al.Error != "" {
		t.Errorf("a's status: %+v", al)
	}
	eventually(t, "lab-b in a's hubs", func() bool {
		h, ok := hubNamed(an, "lab-b")
		return ok && slices.Equal(h.Path, []string{"lab-b"}) && slices.Equal(h.Groups, b.groups) &&
			h.Version == b.version && h.ID == b.id
	})
	if !an.Reachable("lab-b") || an.Reachable("lab-x") {
		t.Error("Reachable")
	}
	if an.Self() != "lab-a" || an.ID() != a.id {
		t.Errorf("Self %q ID %q", an.Self(), an.ID())
	}
	ups := a.eventsOf("link_up")
	if len(ups) != 1 || ups[0].Detail != "link to lab-b up (dialed)" || ups[0].Hub != "lab-b" {
		t.Errorf("a's link_up events: %+v", ups)
	}
	if ups := b.eventsOf("link_up"); len(ups) != 1 || !strings.Contains(ups[0].Detail, "127.0.0.1") {
		t.Errorf("b's link_up events: %+v", ups)
	}
}

// rawDial dials h's link endpoint as self and runs the dialer's side of
// the handshake.
func rawDial(t *testing.T, h *testHub, self peer, secret string) (time.Duration, error) {
	t.Helper()
	key, err := config.DecodeLinkSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	c, _, err := websocket.Dial(ctx, h.wsURL(), &websocket.DialOptions{
		HTTPHeader: http.Header{HeaderHub: {self.Name}},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := websocket.NetConn(ctx, c, websocket.MessageBinary)
	defer raw.Close()
	_, _, err = oldDialHandshake(ctx, raw, self, h.name, key)
	return time.Since(start), err
}

var base64Proof = regexp.MustCompile(`[A-Za-z0-9_-]{43}`)

func TestRefusalsLookAlike(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	off := config.Link{Hub: "lab-c", Secret: testSecret, Off: true}
	b.start(t, config.Link{Hub: "lab-a", Secret: testSecret}, off)

	attempts := []struct {
		self   peer
		secret string
	}{
		{peer{Name: "lab-a", ID: id(1)}, wrongSecret}, // wrong secret
		{peer{Name: "lab-x", ID: id(9)}, testSecret},  // unknown hub
		{peer{Name: "lab-c", ID: id(3)}, testSecret},  // link off
	}
	var errs []error
	var took []time.Duration
	for _, a := range attempts {
		d, err := rawDial(t, b, a.self, a.secret)
		errs = append(errs, err)
		took = append(took, d)
	}
	for i, err := range errs {
		if err == nil {
			t.Fatalf("attempt %d succeeded", i)
		}
		if s := websocket.CloseStatus(err); s != websocket.StatusPolicyViolation {
			t.Errorf("attempt %d: close status %v (%v)", i, s, err)
		}
		if err.Error() != errs[0].Error() {
			t.Errorf("attempt %d: %q, attempt 0: %q", i, err, errs[0])
		}
	}
	if took[1] < 40*time.Millisecond {
		t.Errorf("the second attempt took %v; the throttle should delay it", took[1])
	}
	// The right secret from a known hub still gets in.
	if _, err := rawDial(t, b, peer{Name: "lab-a", ID: id(1)}, testSecret); err != nil {
		t.Fatalf("good handshake after refusals: %v", err)
	}

	refused := b.eventsOf("handshake_refused")
	if len(refused) != 3 {
		t.Fatalf("handshake_refused events: %+v", refused)
	}
	for i, e := range refused {
		claimed := attempts[i].self.Name
		if !strings.Contains(e.Detail, "127.0.0.1") || !strings.Contains(e.Detail, claimed) {
			t.Errorf("event %d %q lacks the address or %s", i, e.Detail, claimed)
		}
		if strings.Contains(e.Detail, testSecret) || strings.Contains(e.Detail, wrongSecret) || base64Proof.MatchString(e.Detail) {
			t.Errorf("event %d shows a secret or a proof: %q", i, e.Detail)
		}
	}
}

func TestOwnNameRefused(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	b.start(t, config.Link{Hub: "lab-a", Secret: testSecret})
	_, unknown := rawDial(t, b, peer{Name: "lab-x", ID: id(9)}, testSecret)
	_, own := rawDial(t, b, peer{Name: "lab-b", ID: id(9)}, testSecret)
	if unknown == nil || own == nil || unknown.Error() != own.Error() {
		t.Fatalf("own name %v, unknown hub %v", own, unknown)
	}

	// A link to lab-b whose address leads to lab-x.
	a, x := newHub(t, "lab-a", 1), newHub(t, "lab-x", 5)
	x.start(t, config.Link{Hub: "lab-a", Secret: testSecret})
	an := a.start(t, config.Link{Hub: "lab-b", Address: x.addr(), Secret: testSecret})
	eventually(t, "a refuses lab-x", func() bool {
		l := an.Links()[0]
		return l.State == "refused" && strings.Contains(l.Error, "expected lab-b, got lab-x")
	})
}

func TestSimultaneousDialKeepsLowerIDs(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2) // a has the lower ID
	var an, bn *Node
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); an = a.start(t, a.to(b, true)) }()
	go func() { defer wg.Done(); bn = b.start(t, b.to(a, true)) }()
	wg.Wait()
	stable := func() bool {
		al, bl := an.Links(), bn.Links()
		return len(al) == 1 && len(bl) == 1 && al[0].State == "connected" && bl[0].State == "connected" &&
			al[0].Dialed && !bl[0].Dialed
	}
	eventually(t, "one link, dialed by lab-a", stable)
	sinceA, sinceB := an.Links()[0].Since, bn.Links()[0].Since
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if !stable() || !an.Links()[0].Since.Equal(sinceA) || !bn.Links()[0].Since.Equal(sinceB) {
			t.Fatalf("the link changed: a %+v, b %+v", an.Links(), bn.Links())
		}
	}
	// Both dialed at once only sometimes; force the case by dialing as
	// lab-b once more while the link is up.
	bn.mu.Lock()
	secret := bn.links["lab-a"].cfg.Secret
	bn.mu.Unlock()
	key, _ := config.DecodeLinkSecret(secret)
	s, err := bn.dial(context.Background(), "lab-a", a.addr(), key, bn.selfPeer(), bn.gen("lab-a"))
	if !errors.Is(err, errDuplicate) || s != nil {
		t.Fatalf("a second link from lab-b: %v", err)
	}
	found := false
	for _, h := range []*testHub{a, b} {
		for _, e := range h.eventsOf("") {
			found = found || strings.Contains(e.Detail, "duplicate")
		}
	}
	if !found {
		t.Errorf("no event names the duplicate: a %+v, b %+v", a.eventsOf(""), b.eventsOf(""))
	}
	eventually(t, "still one link, dialed by lab-a", stable)
}

func TestSessionEndedBeforeRegisterIsNotKept(t *testing.T) {
	// The first link lab-a dials dies after the hellos, before it is
	// registered.
	var once atomic.Bool
	beforeRegister = func(s *session) {
		if s.dialed && once.CompareAndSwap(false, true) {
			s.ys.Close()
			<-s.done
		}
	}
	t.Cleanup(func() { beforeRegister = nil })
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a, false))
	an := a.start(t, a.to(b, true))
	live := func(n *Node, hub string) bool {
		s := n.current(hub)
		return s != nil && !s.ys.IsClosed() && connected(n)
	}
	eventually(t, "lab-a redials and both sides have a live link", func() bool {
		return once.Load() && live(an, "lab-b") && live(bn, "lab-a") && an.Reachable("lab-b")
	})
}

func TestProtoMismatchRefused(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a, false))
	bn.protoVersion.Store(2) // before anyone dials: a starts below
	an := a.start(t, a.to(b, true))
	eventually(t, "a refuses the link", func() bool {
		l := an.Links()[0]
		return l.State == "refused" && strings.Contains(l.Error, "protocol 2")
	})
	if l := an.Links()[0]; l.Error != "the other hub speaks mesh protocol 2; this hub speaks protocol 1" {
		t.Errorf("a's error: %q", l.Error)
	}
	eventually(t, "b refuses the link", func() bool {
		l := bn.Links()[0]
		return l.State == "refused" && strings.Contains(l.Error, "protocol 1")
	})
	if _, ok := hubNamed(an, "lab-b"); ok {
		t.Error("a learned routes over a refused link")
	}
}

func TestRoutesAcrossThree(t *testing.T) {
	a, b, c := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2), newHub(t, "lab-c", 3)
	c.groups = []string{"console", "power"}
	cn := c.start(t, c.to(b, false))
	b.start(t, b.to(a, false), b.to(c, true))
	an := a.start(t, a.to(b, true))
	eventually(t, "lab-c through lab-b", func() bool {
		h, ok := hubNamed(an, "lab-c")
		return ok && slices.Equal(h.Path, []string{"lab-b", "lab-c"}) && slices.Equal(h.Groups, c.groups)
	})
	if !an.Reachable("lab-c") || len(an.Lost(0)) != 0 {
		t.Fatalf("Reachable %v, Lost %v", an.Reachable("lab-c"), an.Lost(0))
	}
	cn.Close()
	eventually(t, "lab-c unreachable", func() bool { return !an.Reachable("lab-c") })
	if lost := an.Lost(0); !slices.Equal(lost, []string{"lab-c"}) {
		t.Fatalf("Lost(0) = %v", lost)
	}
	if lost := an.Lost(time.Hour); len(lost) != 0 {
		t.Fatalf("Lost(1h) = %v", lost)
	}
	if !an.Reachable("lab-b") {
		t.Fatal("lab-b went too")
	}
}

func TestFullTableResent(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	a.tweak = func(o *Options) { o.FullTableEvery = 50 * time.Millisecond }
	bn := b.start(t, b.to(a, false))
	an := a.start(t, a.to(b, true))
	eventually(t, "connected", func() bool { return connected(an) && connected(bn) })
	first := bn.fullTablesIn.Load()
	eventually(t, "lab-b gets the full table again", func() bool { return bn.fullTablesIn.Load() >= first+2 })

	// With the default of 5 minutes, nothing is resent while nothing
	// changes.
	got := an.fullTablesIn.Load()
	time.Sleep(500 * time.Millisecond)
	if an.fullTablesIn.Load() != got {
		t.Errorf("lab-a got %d full tables in 500ms without a change", an.fullTablesIn.Load()-got)
	}
}

// meshHeadersFromA are the header lines of a request from alice on lab-a
// for lab-b, as lab-a sends it.
const meshHeadersFromA = "Benchhub-Mesh-To: lab-b\r\nBenchhub-Mesh-User: alice\r\nBenchhub-Mesh-Kind: human\r\n" +
	"Benchhub-Mesh-Origin: lab-a\r\nBenchhub-Mesh-Via: lab-a\r\n"

// upLinks connects a to b, a dialing, and waits for both sides.
func upLinks(t *testing.T) (*testHub, *testHub, *Node, *Node) {
	t.Helper()
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a, false))
	an := a.start(t, a.to(b, true))
	eventually(t, "connected", func() bool { return connected(an) && connected(bn) })
	return a, b, an, bn
}

func TestStreamBackpressure(t *testing.T) {
	_, _, an, bn := upLinks(t)
	var written atomic.Int64
	handlerDone := make(chan struct{})
	bn.SetInbound(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		if got := r.RemoteAddr; got != "lab-a" {
			t.Errorf("RemoteAddr %q", got)
		}
		if got := neighbourOf(r.Context()); got != "lab-a" {
			t.Errorf("neighbour %q", got)
		}
		buf := make([]byte, 32<<10)
		f := w.(http.Flusher)
		for written.Load() < 4<<20 {
			n, err := w.Write(buf)
			written.Add(int64(n))
			if err != nil {
				return
			}
			f.Flush()
		}
	}))
	conn, err := an.openStream(context.Background(), "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET /flood HTTP/1.1\r\nHost: lab-b.mesh\r\n"+meshHeadersFromA+"\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if n := written.Load(); n > 256<<10+64<<10 || n == 0 {
		t.Fatalf("the handler wrote %d bytes to a reader that reads nothing", n)
	}
	// Reading lets it go on.
	before := written.Load()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(io.Discard, resp.Body, 1<<20); err != nil {
		t.Fatal(err)
	}
	if written.Load() <= before {
		t.Fatal("reading did not let the handler write")
	}
	conn.Close()
	select {
	case <-handlerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler did not end after the stream closed")
	}
}

func TestStreamLimit(t *testing.T) {
	old := maxStreams
	maxStreams = 2
	t.Cleanup(func() { maxStreams = old })
	_, _, an, _ := upLinks(t)
	ctx := context.Background()
	c1, err := an.openStream(ctx, "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := an.openStream(ctx, "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	_, err = an.openStream(ctx, "lab-b")
	var me *Error
	if !errors.As(err, &me) || me.MeshCode() != "mesh_busy" {
		t.Fatalf("third stream: %v", err)
	}
	c1.Close()
	c3, err := an.openStream(ctx, "lab-b")
	if err != nil {
		t.Fatalf("after closing one: %v", err)
	}
	c2.Close()
	c3.Close()
	if _, err := an.openStream(ctx, "lab-x"); !errors.As(err, &me) || me.MeshCode() != "mesh_unreachable" {
		t.Fatalf("stream to no neighbour: %v", err)
	}
}

func TestAcceptedStreamsPastTheLimitAreClosed(t *testing.T) {
	old := maxStreams
	maxStreams = 2 // before any node starts
	t.Cleanup(func() { maxStreams = old })
	_, _, an, bn := upLinks(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	bn.SetInbound(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-release
	}))
	get := func(c io.ReadWriter) error {
		if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: lab-b.mesh\r\n"+meshHeadersFromA+"\r\n"); err != nil {
			return err
		}
		_, err := http.ReadResponse(bufio.NewReader(c), nil)
		return err
	}
	for range 2 {
		c, err := an.openStream(context.Background(), "lab-b")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := get(c); err != nil {
			t.Fatal(err)
		}
	}
	// A third stream, opened past lab-a's own count as a misbehaving
	// hub would.
	s := an.current("lab-b")
	if s == nil {
		t.Fatal("no session")
	}
	c, err := s.ys.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := get(c); err == nil {
		t.Fatal("a stream past lab-b's limit got an answer")
	}
}

func TestSetConfigClosesChangedLink(t *testing.T) {
	a, b, an, _ := upLinks(t)
	since := an.Links()[0].Since

	cfg := a.config(a.to(b, true))
	cfg.Links[0].Users = []string{"alice"}
	if err := an.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the link comes back", func() bool {
		l := an.Links()[0]
		return l.State == "connected" && l.Since.After(since) && slices.Equal(l.Users, []string{"alice"})
	})
	if downs := a.eventsOf("link_down"); len(downs) == 0 {
		t.Error("no link_down event")
	}

	cfg.Links[0].Off = true
	if err := an.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	eventually(t, "off", func() bool { return an.Links()[0].State == "off" })
	eventually(t, "lab-b gone from the hubs", func() bool { return !an.Reachable("lab-b") })
	time.Sleep(300 * time.Millisecond)
	if l := an.Links()[0]; l.State != "off" {
		t.Fatalf("an off link came up: %+v", l)
	}

	cfg.Links = nil
	if err := an.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if ls := an.Links(); len(ls) != 0 {
		t.Fatalf("Links() = %+v", ls)
	}

	bad := cfg
	bad.Links = []config.Link{{Hub: "lab-b", Secret: "short"}}
	if err := an.SetConfig(bad); err == nil || strings.Contains(err.Error(), "short") {
		t.Fatalf("a short secret: %v", err)
	}
}

func TestSetConfigRename(t *testing.T) {
	a, b, an, bn := upLinks(t)
	cfg := a.config(a.to(b, true))
	cfg.Name = "lab-z"
	if err := an.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if an.Self() != "lab-z" {
		t.Fatalf("Self() = %q", an.Self())
	}
	// lab-b knows no lab-z, so the renamed hub is refused.
	eventually(t, "lab-b refuses the renamed hub", func() bool {
		return len(b.eventsOf("handshake_refused")) > 0 && an.Links()[0].State != "connected"
	})
	eventually(t, "lab-b lost lab-a", func() bool { return !bn.Reachable("lab-a") })
}

func TestConflictEventRecorded(t *testing.T) {
	a := newHub(t, "lab-a", 1)
	an := a.start(t)
	an.table.learn("lab-b", []Route{route("dup", id(10), "lab-b", "dup")}, true)
	an.tableChanged()
	if evs := a.eventsOf("conflict"); len(evs) != 0 {
		t.Fatalf("conflict before there is one: %+v", evs)
	}
	an.table.learn("lab-c", []Route{route("dup", id(11), "lab-c", "dup")}, true)
	an.tableChanged()
	an.tableChanged()
	evs := a.eventsOf("conflict")
	if len(evs) != 1 || evs[0].Hub != "dup" || !strings.Contains(evs[0].Detail, `two hubs are called "dup"`) {
		t.Fatalf("conflict events: %+v", evs)
	}
}

func TestMeshAddrIsNeverLocal(t *testing.T) {
	addr := Addr{Hub: "lab-b"}
	if addr.Network() != "mesh" || addr.String() != "lab-b" {
		t.Fatalf("Addr: %s %s", addr.Network(), addr.String())
	}
	r := httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/targets", nil)
	r.RemoteAddr = addr.String()
	r.Host = "localhost"
	r.Header.Set("X-Benchhub-Local", "1")
	if auth.IsLocal(r) {
		t.Fatal("a mesh stream counts as the bench machine's browser")
	}
}

func TestNewRefusesBadConfig(t *testing.T) {
	cases := map[string]config.Mesh{
		"bad name":       {Name: "Lab A", ID: id(1)},
		"no id":          {Name: "lab-a"},
		"short secret":   {Name: "lab-a", ID: id(1), Links: []config.Link{{Hub: "lab-b", Secret: "hunter2"}}},
		"link to itself": {Name: "lab-a", ID: id(1), Links: []config.Link{{Hub: "lab-a", Secret: testSecret}}},
		"links, no name": {ID: id(1), Links: []config.Link{{Hub: "lab-b", Secret: testSecret}}},
		"bad address":    {Name: "lab-a", ID: id(1), Links: []config.Link{{Hub: "lab-b", Address: "nope", Secret: testSecret}}},
		"two links to b": {Name: "lab-a", ID: id(1), Links: []config.Link{{Hub: "lab-b", Secret: testSecret}, {Hub: "lab-b", Secret: testSecret}}},
	}
	for name, cfg := range cases {
		if _, err := New(cfg, Options{}); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the error shows the secret: %v", name, err)
		}
	}
	n, err := New(config.Mesh{}, Options{})
	if err != nil {
		t.Fatalf("a zero config: %v", err)
	}
	defer n.Close()
	if n.Self() != "" || len(n.Links()) != 0 {
		t.Fatal("a zero config has a name or links")
	}
}
