package mesh

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// ask dials h as the hub of key with hello, as rawDial does, and when it
// is not accepted waits until h closed the connection: h has recorded
// what the attempt left by then.
func ask(t *testing.T, h *testHub, key ed25519.PrivateKey, hello helloLine) error {
	t.Helper()
	raw, _, err := rawDial(t, h, key, hello)
	if err != nil {
		raw.SetReadDeadline(time.Now().Add(5 * time.Second))
		io.Copy(io.Discard, raw)
	}
	return err
}

// port is the port h's server listens on.
func (h *testHub) port() int {
	_, p, _ := net.SplitHostPort(h.addr())
	n, _ := strconv.Atoi(p)
	return n
}

func TestRequestCap(t *testing.T) {
	var q requests
	for i := range maxRequests {
		_, fresh, ok := q.note(id(i+1), "lab-x", fmt.Sprintf("192.0.2.%d", i+1), 7300)
		if !fresh || !ok {
			t.Fatalf("request %d: fresh %v, recorded %v", i+1, fresh, ok)
		}
	}
	// Full: a new ID is not recorded, and the first ones stay.
	if _, _, ok := q.note(id(99), "lab-y", "198.51.100.1", 7300); ok {
		t.Fatal("the 17th request was recorded")
	}
	all := q.all()
	if len(all) != maxRequests || all[0].ID != id(1) || all[maxRequests-1].ID != id(maxRequests) {
		t.Fatalf("after the 17th: %d requests, first %+v", len(all), all[0])
	}
	// A repeat of a recorded one still counts while full.
	if _, fresh, ok := q.note(id(3), "lab-z", "192.0.2.3", 7301); fresh || !ok {
		t.Fatalf("a repeat while full: fresh %v, recorded %v", fresh, ok)
	}
	if r, _ := q.get(id(3)); r.Name != "lab-z" || r.Address != "192.0.2.3:7301" {
		t.Fatalf("the repeat did not update the request: %+v", r)
	}

	// At most two per source IP.
	var p requests
	for i := range 2 {
		if _, _, ok := p.note(id(i+1), "lab-x", "192.0.2.10", 7300); !ok {
			t.Fatalf("request %d from one IP not recorded", i+1)
		}
	}
	if _, _, ok := p.note(id(3), "lab-x", "192.0.2.10", 7300); ok {
		t.Fatal("the third request from one IP was recorded")
	}
	if _, _, ok := p.note(id(3), "lab-x", "192.0.2.11", 7300); !ok {
		t.Fatal("a request from another IP was not recorded")
	}
	if got := len(p.all()); got != 3 {
		t.Fatalf("%d requests, want 3", got)
	}
}

func TestRequestExpiry(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	q := requests{now: func() time.Time { return now }}
	q.note(id(1), "lab-x", "192.0.2.10", 7300)
	first := now

	// A repeat 14 minutes later moves Last: the request lives on.
	now = now.Add(14 * time.Minute)
	if _, fresh, ok := q.note(id(1), "lab-x", "192.0.2.10", 7300); fresh || !ok {
		t.Fatalf("repeat: fresh %v, recorded %v", fresh, ok)
	}
	now = now.Add(requestTTL - time.Second)
	r, ok := q.get(id(1))
	if !ok || !r.First.Equal(first) || !r.Last.Equal(first.Add(14*time.Minute)) {
		t.Fatalf("15 minutes after its last attempt but one second: %+v, %v", r, ok)
	}
	// 15 minutes after the last attempt it is gone.
	now = now.Add(time.Second)
	if _, ok := q.get(id(1)); ok || len(q.all()) != 0 {
		t.Fatalf("expired request still listed: %+v", q.all())
	}
	// And an expired request frees its place.
	for i := range maxRequests {
		q.note(id(i+10), "lab-x", fmt.Sprintf("192.0.2.%d", i+1), 7300)
	}
	now = now.Add(requestTTL + time.Second)
	if _, fresh, ok := q.note(id(99), "lab-y", "198.51.100.1", 7300); !fresh || !ok {
		t.Fatal("no room after every request expired")
	}
}

func TestRequestNameClipped(t *testing.T) {
	var q requests
	long := strings.Repeat("a", 40) + "\x1b[31m\n"
	r, _, _ := q.note(id(1), long, "192.0.2.10", 0)
	if strings.ContainsAny(r.Name, "\x1b\n") || utf8.RuneCountInString(r.Name) > maxRequestName+1 ||
		!strings.HasPrefix(r.Name, strings.Repeat("a", maxRequestName)) {
		t.Fatalf("name %q", r.Name)
	}
	// A hub with no web port has no address to dial back.
	if r.Address != "" {
		t.Fatalf("address %q for web port 0", r.Address)
	}
	if got, _ := q.get(id(1)); got.Name != r.Name {
		t.Fatalf("stored name %q", got.Name)
	}
}

func TestLinkRequestedActivity(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	bn := b.start(t)
	x := meshKey(9)
	xid := idOf(x)
	if err := ask(t, b, x, helloAs("lab-x")); !errors.Is(err, errPending) {
		t.Fatal(err)
	}
	want := "lab-x (ID " + config.ShortHubID(xid) + ") at 127.0.0.1 asks to link with this hub"
	evs := b.eventsOf("link_requested")
	if len(evs) != 1 || evs[0].Hub != "lab-x" || evs[0].Detail != want {
		t.Fatalf("link_requested events: %+v", evs)
	}
	reqs := bn.Pending()
	if len(reqs) != 1 || reqs[0].ID != xid || reqs[0].Name != "lab-x" || reqs[0].Address != "127.0.0.1:7300" ||
		!reqs[0].First.Equal(reqs[0].Last) {
		t.Fatalf("requests: %+v", reqs)
	}

	// A repeat updates the request and says nothing new.
	hello := helloAs("lab-y")
	hello.WebPort = 7301
	if err := ask(t, b, x, hello); !errors.Is(err, errPending) {
		t.Fatal(err)
	}
	if evs := b.eventsOf("link_requested"); len(evs) != 1 {
		t.Fatalf("a repeat was logged again: %+v", evs)
	}
	reqs = bn.Pending()
	if len(reqs) != 1 || reqs[0].Name != "lab-y" || reqs[0].Address != "127.0.0.1:7301" || !reqs[0].Last.After(reqs[0].First) {
		t.Fatalf("after a repeat: %+v", reqs)
	}

	// Forgotten, the next attempt is a new request.
	bn.Forget(xid)
	if reqs := bn.Pending(); len(reqs) != 0 {
		t.Fatalf("after Forget: %+v", reqs)
	}
	if err := ask(t, b, x, helloAs("lab-x")); !errors.Is(err, errPending) {
		t.Fatal(err)
	}
	if evs := b.eventsOf("link_requested"); len(evs) != 2 {
		t.Fatalf("a new request after Forget: %+v", evs)
	}
}

func TestIgnoredIDLeavesNoRequest(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	bn := b.start(t)
	stranger, other := meshKey(9), meshKey(10)
	cfg := b.config()
	cfg.Ignored = []string{idOf(stranger)}
	if err := bn.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	err := ask(t, b, stranger, helloAs("lab-x"))
	var re *refusedError
	if !errors.As(err, &re) || err.Error() != "lab-b refused the link: this hub does not accept links from it" {
		t.Fatalf("an ignored hub: %v", err)
	}
	if reqs := bn.Pending(); len(reqs) != 0 {
		t.Fatalf("requests: %+v", reqs)
	}
	if evs := b.eventsOf("link_requested"); len(evs) != 0 {
		t.Fatalf("link_requested: %+v", evs)
	}

	// A request recorded before its hub is ignored goes when it is.
	if err := ask(t, b, other, helloAs("lab-y")); !errors.Is(err, errPending) {
		t.Fatal(err)
	}
	if reqs := bn.Pending(); len(reqs) != 1 {
		t.Fatalf("requests: %+v", reqs)
	}
	cfg.Ignored = append(cfg.Ignored, idOf(other))
	if err := bn.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if reqs := bn.Pending(); len(reqs) != 0 {
		t.Fatalf("requests after ignoring it: %+v", reqs)
	}
	if err := ask(t, b, other, helloAs("lab-y")); !errors.As(err, &re) {
		t.Fatalf("the newly ignored hub: %v", err)
	}
}

func TestRefusedHandshakesRateLimited(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	bn := b.start(t)
	stranger := meshKey(9)
	cfg := b.config()
	cfg.Ignored = []string{idOf(stranger)}
	if err := bn.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := ask(t, b, stranger, helloAs("lab-x")); err == nil {
			t.Fatal("accepted")
		}
	}
	if evs := b.eventsOf("handshake_refused"); len(evs) != 1 {
		t.Fatalf("one ignored hub refused 3 times gave %d entries: %+v", len(evs), evs)
	}
	// Another reason is told.
	if err := ask(t, b, stranger, helloAs("lab-b")); err == nil {
		t.Fatal("accepted")
	}
	if evs := b.eventsOf("handshake_refused"); len(evs) != 2 || !strings.Contains(evs[1].Detail, "it has this hub's name") {
		t.Fatalf("a new reason: %+v", evs)
	}
}

func TestRequestFloodThrottled(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	a := auth.New(auth.Owner{}, nil)
	a.SetLoginBackoff(200*time.Millisecond, 2*time.Second)
	b.tweak = func(o *Options) { o.Auth = a }
	bn := b.start(t)
	pending := func(key int) {
		t.Helper()
		if err := ask(t, b, meshKey(byte(key)), helloAs("lab-x")); !errors.Is(err, errPending) {
			t.Fatal(err)
		}
	}
	// A hub asking again while its request is recorded is not slowed
	// down beyond what its first, new request cost: about 200 ms each,
	// where counted failures would wait 200, 400 and 800 ms.
	pending(20)
	start := time.Now()
	for range 3 {
		pending(20)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("3 repeats of a recorded request took %v", took)
	}
	// Every new request counts as a failed handshake, recorded or not
	// (the third from one address is not): 200, 400 and 800 ms.
	start = time.Now()
	for key := 21; key <= 23; key++ {
		pending(key)
	}
	if took := time.Since(start); took < 1200*time.Millisecond {
		t.Errorf("3 new requests took %v; each should slow down the next", took)
	}
	if reqs := bn.Pending(); len(reqs) != 2 {
		t.Errorf("%d requests from one address, want 2", len(reqs))
	}
}

func TestPendingStateNotRefused(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t)
	an := a.start(t, a.to(b, true))
	eventually(t, "a waits for b", func() bool {
		l := an.Links()[0]
		return l.State == "pending" && l.Name == "lab-b" && l.Error == "lab-b has not accepted this hub yet"
	})
	eventually(t, "b holds a request", func() bool { return len(bn.Pending()) == 1 })
	// Pending, never refused, and retried every 5 s, not after 1 s.
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if l := an.Links()[0]; l.State != "pending" {
			t.Fatalf("a's link left pending: %+v", l)
		}
		time.Sleep(20 * time.Millisecond)
	}
	r := bn.Pending()[0]
	if r.ID != a.id || r.Name != "lab-a" || r.Address != "" || !r.Last.Equal(r.First) {
		t.Fatalf("b's request: %+v", r)
	}
	if evs := a.eventsOf("handshake_refused"); len(evs) != 0 {
		t.Fatalf("a logged a refusal: %+v", evs)
	}
}

func TestPendingRetry(t *testing.T) {
	cases := []struct {
		pending time.Duration
		rnd     float64
		want    time.Duration
	}{
		{0, 0.5, 5 * time.Second},
		{0, 0, 4 * time.Second},
		{0, 1, 6 * time.Second},
		{10*time.Minute - time.Second, 0.5, 5 * time.Second},
		{10 * time.Minute, 0.5, 30 * time.Second},
		{time.Hour, 0, 24 * time.Second},
		{time.Hour, 1, 36 * time.Second},
	}
	for _, c := range cases {
		if got := pendingRetry(c.pending, func() float64 { return c.rnd }); got != c.want {
			t.Errorf("pendingRetry(%v, %v) = %v, want %v", c.pending, c.rnd, got, c.want)
		}
	}
}

// accept does on n what an admin's Add does: it links the hub of the
// request r and dials it back.
func accept(t *testing.T, h *testHub, n *Node, r Request) {
	t.Helper()
	if err := n.SetConfig(h.config(config.Link{ID: r.ID, Name: r.Name})); err != nil {
		t.Fatal(err)
	}
	// By then the new link's dial loop waits for an address: the dial
	// back must wake it.
	time.Sleep(100 * time.Millisecond)
	n.DialNow(r.ID, r.Address)
}

func TestAcceptDialsBack(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	a.webPort = a.port()
	bn := b.start(t)
	an := a.start(t, a.to(b, true))
	eventually(t, "b holds a's request", func() bool { return len(bn.Pending()) == 1 })
	eventually(t, "a waits", func() bool { return an.Links()[0].State == "pending" })
	r := bn.Pending()[0]
	if r.Address != a.addr() {
		t.Fatalf("request address %q, want %q", r.Address, a.addr())
	}
	// a asks again 4 to 6 s after each pending answer. Accept right after
	// one, which b records as the request's last attempt: coming up
	// sooner than 4 s after it is b's dial back, not a's retry.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if reqs := bn.Pending(); len(reqs) == 1 && reqs[0].Last.After(r.Last) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a did not ask again within 10 s")
		}
	}
	r = bn.Pending()[0]
	accept(t, b, bn, r)
	eventually(t, "both connected", func() bool { return connected(an) && connected(bn) })
	if took := time.Since(r.Last); took > 3500*time.Millisecond {
		t.Errorf("connected %v after a's last request", took)
	}
	eventually(t, "b logs its link up", func() bool { return len(b.eventsOf("link_up")) > 0 })
	if ups := b.eventsOf("link_up"); len(ups) != 1 || ups[0].Detail != "link to lab-a up (dialed)" {
		t.Errorf("b's link_up: %+v", ups)
	}
	if reqs := bn.Pending(); len(reqs) != 0 {
		t.Errorf("the request stayed: %+v", reqs)
	}
}

func TestDialBackChecksID(t *testing.T) {
	a, b, x := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2), newHub(t, "lab-x", 5)
	xn := x.start(t)
	// lab-a presents lab-x's port: a dial back goes to lab-x.
	a.webPort = x.port()
	bn := b.start(t)
	a.start(t, a.to(b, true))
	eventually(t, "b holds a's request", func() bool { return len(bn.Pending()) == 1 })
	r := bn.Pending()[0]
	if r.Address != x.addr() {
		t.Fatalf("request address %q", r.Address)
	}
	accept(t, b, bn, r)
	want := fmt.Sprintf("the hub at %s has another ID (%s)", x.addr(), config.ShortHubID(x.id))
	eventually(t, "b finds another hub there", func() bool {
		l := linkTo(bn, a.id)
		return l.State == "unreachable" && l.Error == want
	})
	// lab-x never got a hello from lab-b: it would have recorded a
	// request.
	if reqs := xn.Pending(); len(reqs) != 0 {
		t.Fatalf("lab-x heard from lab-b: %+v", reqs)
	}
	// The address is not tried again for 5 minutes.
	bn.mu.Lock()
	until := bn.links[a.id].bad[x.addr()]
	bn.mu.Unlock()
	if left := time.Until(until); left < 4*time.Minute || left > 5*time.Minute {
		t.Fatalf("the wrong hub's address is skipped for %v", left)
	}
}

func TestLearnedNameReported(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	var mu sync.Mutex
	var learned []string
	b.tweak = func(o *Options) {
		o.OnLinkName = func(id, name string) {
			mu.Lock()
			learned = append(learned, id+"="+name)
			mu.Unlock()
			// What the app does: save it, and hand the node the new
			// configuration. No node lock is held here.
			if err := b.node.Load().SetConfig(b.config(config.Link{ID: id, Name: name})); err != nil {
				t.Error(err)
			}
		}
	}
	bn := b.start(t, b.to(a, false))
	an := a.start(t, a.to(b, true))
	eventually(t, "connected", func() bool { return connected(an) && connected(bn) })
	eventually(t, "b logs its link up", func() bool { return len(b.eventsOf("link_up")) > 0 })
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	got := slices.Clone(learned)
	mu.Unlock()
	if !slices.Equal(got, []string{a.id + "=lab-a"}) {
		t.Fatalf("learned %v", got)
	}
	if ups, downs := b.eventsOf("link_up"), b.eventsOf("link_down"); len(ups) != 1 || len(downs) != 0 || !connected(bn) {
		t.Fatalf("the saved name restarted the link: up %+v, down %+v", ups, downs)
	}
	bn.mu.Lock()
	saved := bn.links[a.id].cfg.Name
	bn.mu.Unlock()
	if saved != "lab-a" {
		t.Fatalf("the node's link has name %q", saved)
	}
}

// A hub whose web page listens on loopback only cannot be dialed back
// from another machine: it presents no web port to a hub there, whose
// request then has no address and waits for it to ask again. On the LAN,
// or to a hub on this machine, it presents its port.
func TestLoopbackWebPortNotPresented(t *testing.T) {
	for _, tc := range []struct {
		name        string
		lan, remote bool
		present     bool
	}{
		{"loopback web, hub on another machine", false, true, false},
		{"LAN web, hub on another machine", true, true, true},
		{"loopback web, hub on this machine", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
			a.webPort, a.webLAN, a.remote = 7399, tc.lan, tc.remote
			// Discovery runs on a LAN web port: never on the real one.
			a.onLAN(&fakeLAN{})
			bn := b.start(t)
			a.start(t, a.to(b, true))
			eventually(t, "b holds a's request", func() bool { return len(bn.Pending()) == 1 })
			want := ""
			if tc.present {
				want = "127.0.0.1:7399"
			}
			if got := bn.Pending()[0].Address; got != want {
				t.Fatalf("request address %q, want %q", got, want)
			}
		})
	}
}

func TestPresentPort(t *testing.T) {
	for _, tc := range []struct {
		lan  bool
		host string
		want int
	}{
		{true, "192.0.2.20", 7300},
		{false, "192.0.2.20", 0},
		{false, "127.0.0.1", 7300},
		{false, "127.0.0.2", 7300},
		{false, "::1", 7300},
		{false, "localhost", 7300},
		{false, "lab-b.example", 0},
		{false, "", 0},
	} {
		if got := presentPort(7300, tc.lan, tc.host, isLoopbackHost); got != tc.want {
			t.Errorf("presentPort(7300, %v, %q) = %d, want %d", tc.lan, tc.host, got, tc.want)
		}
	}
}
