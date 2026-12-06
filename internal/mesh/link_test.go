package mesh

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/base64"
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
)

// testHub is a hub under test: an HTTP server whose every request goes
// to the node's Accept, and the events the node recorded.
type testHub struct {
	name, id, version string
	key               ed25519.PrivateKey
	groups            []string
	srv               *httptest.Server
	node              atomic.Pointer[Node]
	tweak             func(*Options)
	// webPort is the web port the node tells other hubs; 0 for none.
	webPort int
	// webLAN says that web port is on the LAN, not loopback only.
	webLAN bool
	// remote makes the node take every other hub for one on another
	// machine, as if it were not dialed or reached over loopback.
	remote bool

	mu     sync.Mutex
	events []Event
}

// newHub is a hub called name whose key is made from n: two hubs of one
// n have one key.
func newHub(t *testing.T, name string, n int) *testHub {
	t.Helper()
	key := meshKey(byte(n))
	h := &testHub{name: name, key: key, id: idOf(key), version: fmt.Sprintf("v0.%d.0", n), groups: []string{"console"}}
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
	l := config.Link{ID: other.id}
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

// keyText is key as benchhub.yaml holds it.
func keyText(key ed25519.PrivateKey) string {
	return base64.RawURLEncoding.EncodeToString(key.Seed())
}

func (h *testHub) config(links ...config.Link) config.Mesh {
	return config.Mesh{Name: h.name, Key: keyText(h.key), Links: links}
}

// start builds the node and runs it until the test ends.
func (h *testHub) start(t *testing.T, links ...config.Link) *Node {
	t.Helper()
	a := auth.New(auth.Owner{}, nil)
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
	if h.remote {
		n.local = func(string) bool { return false }
	}
	n.SetWeb(h.webPort, h.webLAN)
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

// linkTo is n's link to the hub with the ID id.
func linkTo(n *Node, id string) LinkStatus {
	for _, l := range n.Links() {
		if l.ID == id {
			return l
		}
	}
	return LinkStatus{}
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
	if l := bn.Links()[0]; l.State != "listening" || l.ID != a.id || l.Name != "" {
		t.Fatalf("b's link before a dials: %+v", l)
	}
	an := a.start(t, a.to(b, true))
	eventually(t, "both sides connected", func() bool { return connected(an) && connected(bn) })

	al, bl := an.Links()[0], bn.Links()[0]
	if s := an.current("lab-b"); s == nil || !s.dialed || s.id != b.id {
		t.Errorf("a's session: %+v", s)
	}
	if s := bn.current("lab-a"); s == nil || s.dialed || s.id != a.id {
		t.Errorf("b's session: %+v", s)
	}
	if al.Version != b.version || bl.Version != a.version {
		t.Errorf("versions: a sees %q, b sees %q", al.Version, bl.Version)
	}
	if al.ID != b.id || al.Name != "lab-b" || al.Error != "" || bl.ID != a.id || bl.Name != "lab-a" {
		t.Errorf("statuses: a %+v, b %+v", al, bl)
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

// rawDial dials h's link endpoint with key and hello, and runs the
// dialer's side of the handshake. The connection is closed when the
// test ends; on success it is returned.
func rawDial(t *testing.T, h *testHub, key ed25519.PrivateKey, hello helloLine) (net.Conn, peer, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, h.wsURL(), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw := websocket.NetConn(context.Background(), c, websocket.MessageBinary)
	t.Cleanup(func() { raw.Close() })
	tc, p, err := dialHandshake(ctx, raw, key, h.id, hello)
	if err != nil {
		return raw, p, err
	}
	return tc, p, nil
}

// helloAs is the hello of a hub called name.
func helloAs(name string) helloLine {
	return helloLine{Name: name, WebPort: 7300, Proto: Proto, Version: "v0.9.0"}
}

func TestUnknownIDIsPendingWithoutSession(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a, false))
	before := bn.Links()

	stranger := meshKey(9)
	raw, p, err := rawDial(t, b, stranger, helloAs("lab-x"))
	var pe *pendingError
	if !errors.As(err, &pe) || !errors.Is(err, errPending) {
		t.Fatalf("a hub without a link: %v", err)
	}
	if p.Name != "lab-b" || p.ID != b.id || !strings.Contains(err.Error(), "lab-b has not accepted this hub yet") {
		t.Fatalf("the dialer learned %+v, %v", p, err)
	}
	// No session follows: lab-b closes the connection after its answer.
	raw.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, raw); err != nil && errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lab-b kept the connection open: %v", err)
	}
	bn.mu.Lock()
	sessions := len(bn.byName)
	bn.mu.Unlock()
	if sessions != 0 || bn.current("lab-x") != nil || bn.Reachable("lab-x") {
		t.Fatalf("a session for a hub without a link: %d", sessions)
	}
	if after := bn.Links(); !slices.Equal(after, before) {
		t.Fatalf("Links() changed: %+v, was %+v", after, before)
	}
	if evs := b.eventsOf("link_up"); len(evs) != 0 {
		t.Fatalf("link_up: %+v", evs)
	}
}

func TestOffLinkRefused(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	off := b.to(a, false)
	off.Off = true
	bn := b.start(t, off)
	an := a.start(t, a.to(b, true))
	eventually(t, "a sees the refusal", func() bool {
		l := an.Links()[0]
		return l.State == "refused" && l.Error == "lab-b refused the link: the link is off here"
	})
	if l := an.Links()[0]; l.Name != "lab-b" {
		t.Errorf("a's link did not learn the name: %+v", l)
	}
	if l := bn.Links()[0]; l.State != "off" {
		t.Errorf("b's off link: %+v", l)
	}
	evs := b.eventsOf("handshake_refused")
	if len(evs) == 0 || !strings.Contains(evs[0].Detail, "127.0.0.1") || !strings.Contains(evs[0].Detail, "lab-a, ID "+config.ShortHubID(a.id)) ||
		!strings.Contains(evs[0].Detail, "the link is off here") {
		t.Fatalf("b's events: %+v", evs)
	}
	for _, e := range append(evs, a.eventsOf("")...) {
		if strings.Contains(e.Detail, keyText(a.key)) || strings.Contains(e.Detail, keyText(b.key)) {
			t.Fatalf("an event shows a key: %+v", e)
		}
	}
	if _, ok := hubNamed(an, "lab-b"); ok {
		t.Error("a learned routes over a refused link")
	}
}

func TestDialerWithOwnNameOrIDRefused(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	twin := meshKey(9)
	b.start(t, config.Link{ID: idOf(twin)})

	// A hub with lab-b's own key: a copied configuration.
	_, _, err := rawDial(t, b, b.key, helloAs("lab-c"))
	var re *refusedError
	if !errors.As(err, &re) || err.Error() != "lab-b refused the link: it has this hub's ID" {
		t.Fatalf("own ID: %v", err)
	}
	// A linked hub that presents lab-b's own name.
	_, _, err = rawDial(t, b, twin, helloAs("lab-b"))
	if !errors.As(err, &re) || err.Error() != "lab-b refused the link: it has this hub's name" {
		t.Fatalf("own name: %v", err)
	}
	if ls := b.node.Load().Links(); len(ls) != 1 || ls[0].State != "refused" || !strings.Contains(ls[0].Error, "it has this hub's name") {
		t.Fatalf("b's link to the twin: %+v", ls)
	}
}

func TestWrongIDAtAddressUnreachable(t *testing.T) {
	// A link to lab-b whose address leads to lab-x.
	a, b, x := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2), newHub(t, "lab-x", 5)
	x.start(t, x.to(a, false))
	an := a.start(t, config.Link{ID: b.id, Address: x.addr()})
	eventually(t, "a finds another hub there", func() bool {
		l := an.Links()[0]
		return l.State == "unreachable" &&
			l.Error == fmt.Sprintf("the hub at %s has another ID (%s)", x.addr(), config.ShortHubID(x.id))
	})
	// lab-x never read a hello: nothing reached its decision.
	if evs := x.eventsOf(""); slices.ContainsFunc(evs, func(e Event) bool { return strings.Contains(e.Detail, "lab-a") }) {
		t.Fatalf("lab-x learned about lab-a: %+v", evs)
	}
}

func TestTwoLinksOneNameRefused(t *testing.T) {
	a1, a2, b := newHub(t, "lab-a", 1), newHub(t, "lab-a", 3), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a1, false), b.to(a2, false))
	an1 := a1.start(t, a1.to(b, true))
	eventually(t, "the first lab-a connected", func() bool {
		return connected(an1) && linkTo(bn, a1.id).State == "connected"
	})
	a2.start(t, a2.to(b, true))
	want := "two linked hubs present the name lab-a"
	eventually(t, "b refuses the second lab-a", func() bool {
		l := linkTo(bn, a2.id)
		return l.State == "refused" && l.Error == want && l.Name == "lab-a"
	})
	time.Sleep(300 * time.Millisecond)
	if l := linkTo(bn, a1.id); l.State != "connected" {
		t.Fatalf("the first lab-a: %+v", l)
	}
	if s := bn.current("lab-a"); s == nil || s.id != a1.id {
		t.Fatalf("lab-a routes to %+v", s)
	}
	if h, ok := hubNamed(bn, "lab-a"); !ok || h.Conflict || h.ID != a1.id {
		t.Fatalf("b's lab-a: %+v", h)
	}
	if !slices.ContainsFunc(b.eventsOf("handshake_refused"), func(e Event) bool { return strings.Contains(e.Detail, want) }) {
		t.Fatalf("no event: %+v", b.eventsOf(""))
	}
}

func TestTwoLinksOneNameDoesNotFlood(t *testing.T) {
	a1, a2, b := newHub(t, "lab-a", 1), newHub(t, "lab-a", 3), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a1, false), b.to(a2, false))
	an1 := a1.start(t, a1.to(b, true))
	eventually(t, "the first lab-a connected", func() bool {
		return connected(an1) && linkTo(bn, a1.id).State == "connected"
	})
	an2 := a2.start(t, a2.to(b, true))
	const want = "two linked hubs present the name lab-a"
	refusals := func() int {
		n := 0
		for _, e := range b.eventsOf("handshake_refused") {
			if strings.Contains(e.Detail, want) {
				n++
			}
		}
		return n
	}
	// Each attempt of the second lab-a comes up on its side and is
	// refused at once by lab-b. The times between its link_up events are
	// measured, not counted in a fixed window: lab-b's refusal can be
	// seen before the second lab-a records its first link_up, and a busy
	// machine only makes the gaps longer. Each link_up comes before the
	// session ends and the backoff starts, so a gap is at least the
	// backoff's shortest wait.
	var ups []time.Time
	deadline := time.Now().Add(20 * time.Second)
	for len(ups) < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("the second lab-a came up %d times in 20s, want 3", len(ups))
		}
		time.Sleep(10 * time.Millisecond)
		ups = ups[:0]
		for _, e := range a2.eventsOf("link_up") {
			ups = append(ups, e.Time)
		}
	}
	// lab-a backs off as after any failure: 1 s, then 2 s, less 20%
	// jitter; not every second.
	for i, least := range []time.Duration{800 * time.Millisecond, 1600 * time.Millisecond} {
		if gap := ups[i+1].Sub(ups[i]); gap < least {
			t.Errorf("attempt %d of the second lab-a came %v after the one before, want at least %v", i+2, gap, least)
		}
	}
	// lab-b says it once, not on every attempt.
	if n := refusals(); n != 1 {
		t.Errorf("lab-b logged the refusal %d times", n)
	}
	// And it is told why.
	eventually(t, "the second lab-a is told why", func() bool {
		l := an2.Links()[0]
		return l.State == "refused" && l.Error == "lab-b refused the link: "+want
	})
}

func TestFailedHandshakesThrottled(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	b.start(t)
	stranger := meshKey(9)
	if _, _, err := rawDial(t, b, stranger, helloAs("lab-x")); !errors.Is(err, errPending) {
		t.Fatal(err)
	}
	start := time.Now()
	if _, _, err := rawDial(t, b, stranger, helloAs("lab-x")); !errors.Is(err, errPending) {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 40*time.Millisecond {
		t.Errorf("the second attempt took %v; the throttle should delay it", took)
	}
}

func TestSimultaneousDialKeepsLowerIDs(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	var an, bn *Node
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); an = a.start(t, a.to(b, true)) }()
	go func() { defer wg.Done(); bn = b.start(t, b.to(a, true)) }()
	wg.Wait()
	// lo is the hub with the lower ID, whose dial stays.
	lo, loN, hi, hiN := a, an, b, bn
	if b.id < a.id {
		lo, loN, hi, hiN = b, bn, a, an
	}
	stable := func() bool {
		ls, hs := loN.current(hi.name), hiN.current(lo.name)
		return connected(an) && connected(bn) && ls != nil && ls.dialed && hs != nil && !hs.dialed
	}
	eventually(t, "one link", func() bool { return connected(an) && connected(bn) })
	// The higher ID's dial may have come up before the lower one dialed
	// at all, for example when its first dial found the other hub not
	// started yet: then the lower one has a link and does not dial. Its
	// dial while that link is up replaces it.
	if s := loN.current(hi.name); s != nil && !s.dialed {
		if _, err := loN.dial(context.Background(), hi.id, hi.addr(), loN.gen(hi.id)); err != nil {
			t.Fatalf("%s dials while %s's link is up: %v", lo.name, hi.name, err)
		}
	}
	eventually(t, "one link, dialed by "+lo.name, stable)
	sinceA, sinceB := an.Links()[0].Since, bn.Links()[0].Since
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if !stable() || !an.Links()[0].Since.Equal(sinceA) || !bn.Links()[0].Since.Equal(sinceB) {
			t.Fatalf("the link changed: a %+v, b %+v", an.Links(), bn.Links())
		}
	}
	// Both dialed at once only sometimes; force the case by dialing as
	// the hub with the higher ID once more while the link is up.
	s, err := hiN.dial(context.Background(), lo.id, lo.addr(), hiN.gen(lo.id))
	if !errors.Is(err, errDuplicate) || s != nil {
		t.Fatalf("a second link from %s: %v", hi.name, err)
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
	eventually(t, "still one link, dialed by "+lo.name, stable)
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
	bn.protoVersion.Store(Proto + 1) // before anyone dials: a speaks the older one
	an := a.start(t, a.to(b, true))
	wantA := fmt.Sprintf("lab-b refused the link: another mesh protocol (%d)", Proto)
	eventually(t, "a sees the refusal", func() bool {
		l := an.Links()[0]
		return l.State == "refused" && l.Error == wantA
	})
	eventually(t, "b shows its refusal on its link", func() bool {
		l := bn.Links()[0]
		return l.State == "refused" && strings.Contains(l.Error, fmt.Sprintf("another mesh protocol (%d)", Proto))
	})
	if _, ok := hubNamed(an, "lab-b"); ok {
		t.Error("a learned routes over a refused link")
	}

	// The other way round: lab-b answers in its protocol, and lab-a, the
	// dialer, refuses.
	c, d := newHub(t, "lab-c", 3), newHub(t, "lab-d", 4)
	d.start(t, d.to(c, false))
	cn := c.start(t)
	cn.protoVersion.Store(Proto + 1)
	if err := cn.SetConfig(c.config(c.to(d, true))); err != nil {
		t.Fatal(err)
	}
	eventually(t, "c refuses d's answer", func() bool {
		l := cn.Links()[0]
		return l.State == "refused"
	})
}

// A hub of protocol 2, the one before hubs were identified by ID in
// forwarded requests, is refused with the reason, not linked and then
// refused request by request.
func TestProtoTwoRefused(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a, false))
	bn.protoVersion.Store(2) // before anyone dials: lab-b is the old hub
	an := a.start(t, a.to(b, true))
	eventually(t, "a sees the refusal", func() bool {
		l := an.Links()[0]
		return l.State == "refused" && l.Error == fmt.Sprintf("lab-b refused the link: another mesh protocol (%d)", Proto)
	})
	if connected(bn) {
		t.Error("lab-b linked with a hub of protocol 2")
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
	if lost := an.Lost(0); !slices.Equal(lost, []LostHub{{ID: c.id, Name: "lab-c"}}) {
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

// meshHeadersFrom are the header lines of a request from the owner of
// lab-a, whose ID is id, for lab-b, as lab-a sends it.
func meshHeadersFrom(id string) string {
	return "Benchhub-Mesh-To: lab-b\r\nBenchhub-Mesh-Name: alice\r\nBenchhub-Mesh-Kind: human\r\n" +
		"Benchhub-Mesh-Origin: " + id + "\r\nBenchhub-Mesh-Origin-Name: lab-a\r\nBenchhub-Mesh-Via: lab-a\r\n"
}

// upLinks connects a to b, a dialing, and waits for both sides.
func upLinks(t *testing.T) (*testHub, *testHub, *Node, *Node) {
	t.Helper()
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a, false))
	an := a.start(t, a.to(b, true))
	eventually(t, "connected", func() bool { return connected(an) && connected(bn) })
	return a, b, an, bn
}

// A neighbour's route to itself must carry the ID its key shows: a
// neighbour cannot announce itself under another hub's ID.
func TestNeighbourRouteCarriesItsID(t *testing.T) {
	_, b, an, _ := upLinks(t)
	eventually(t, "a knows b", func() bool { _, ok := hubNamed(an, "lab-b"); return ok })
	s := an.current("lab-b")
	if dropped, ok := an.learn(s, []Route{route("lab-b", id(99), "lab-b")}, false); !ok || dropped != 1 {
		t.Fatalf("a one-hop route with another ID: dropped %d, current %v", dropped, ok)
	}
	if h, ok := hubNamed(an, "lab-b"); !ok || h.ID != b.id || h.Conflict {
		t.Fatalf("a's lab-b: %+v", h)
	}
	// Routes through it to other hubs carry those hubs' IDs.
	if dropped, _ := an.learn(s, []Route{route("lab-z", id(98), "lab-b", "lab-z")}, false); dropped != 0 {
		t.Fatalf("a route through lab-b dropped")
	}
	if dropped, _ := an.learn(s, []Route{route("lab-b", b.id, "lab-b")}, false); dropped != 0 {
		t.Fatalf("lab-b's own route dropped")
	}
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
	if _, err := io.WriteString(conn, "GET /flood HTTP/1.1\r\nHost: lab-b.mesh\r\n"+meshHeadersFrom(an.ID())+"\r\n"); err != nil {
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
		if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: lab-b.mesh\r\n"+meshHeadersFrom(an.ID())+"\r\n"); err != nil {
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

	// The name the other hub presented is learned, not a setting: saving
	// it leaves the link up.
	cfg := a.config(a.to(b, true))
	cfg.Links[0].Name = "lab-b"
	if err := an.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if l := an.Links()[0]; l.State != "connected" || !l.Since.Equal(since) || len(a.eventsOf("link_down")) != 0 {
		t.Fatalf("a learned name restarted the link: %+v", l)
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
	bad.Links = []config.Link{{ID: keyText(b.key)}}
	if err := an.SetConfig(bad); err == nil || strings.Contains(err.Error(), keyText(b.key)) {
		t.Fatalf("a key as the ID: %v", err)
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
	// lab-b knows lab-a by its ID: the link comes back, and lab-b learns
	// the new name.
	eventually(t, "the link is back under the new name", func() bool {
		return connected(an) && connected(bn) && linkTo(bn, a.id).Name == "lab-z" && bn.Reachable("lab-z")
	})
	eventually(t, "lab-b lost lab-a", func() bool { return !bn.Reachable("lab-a") })
	if downs := a.eventsOf("link_down"); len(downs) == 0 || !strings.Contains(downs[0].Detail, "this hub's name changed") {
		t.Errorf("link_down events: %+v", downs)
	}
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
	key := keyText(meshKey(1))
	other := idOf(meshKey(2))
	cases := map[string]config.Mesh{
		"bad name":       {Name: "Lab A", Key: key},
		"no key":         {Name: "lab-a"},
		"bad key":        {Name: "lab-a", Key: "hunter2"},
		"link to itself": {Name: "lab-a", Key: key, Links: []config.Link{{ID: idOf(meshKey(1))}}},
		"links, no name": {Key: key, Links: []config.Link{{ID: other}}},
		"bad address":    {Name: "lab-a", Key: key, Links: []config.Link{{ID: other, Address: "nope"}}},
		"two links to b": {Name: "lab-a", Key: key, Links: []config.Link{{ID: other}, {ID: config.FormatHubID(other)}}},
		"old link":       {Name: "lab-a", Key: key, Links: []config.Link{{ID: other, OldSecret: "hunter2"}}},
	}
	for name, cfg := range cases {
		if _, err := New(cfg, Options{}); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), key) {
			t.Errorf("%s: the error shows a secret: %v", name, err)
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
