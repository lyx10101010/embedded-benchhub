package mesh

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// udpPacket is one datagram on a fake socket: what it holds, and where it
// came from or goes to.
type udpPacket struct {
	data []byte
	addr net.Addr
}

// fakeUDP is a discovery socket that never touches the network: the test
// delivers what it reads, and it keeps what it writes.
type fakeUDP struct {
	in       chan udpPacket
	closed   chan struct{}
	once     sync.Once
	writeErr error

	mu  sync.Mutex
	out []udpPacket
	// writes counts WriteTo calls, failed ones included.
	writes int
}

func newFakeUDP(writeErr error) *fakeUDP {
	return &fakeUDP{in: make(chan udpPacket, 64), closed: make(chan struct{}), writeErr: writeErr}
}

// ReadFrom truncates a datagram longer than p, as a UDP socket does.
func (c *fakeUDP) ReadFrom(p []byte) (int, net.Addr, error) {
	select {
	case pk := <-c.in:
		return copy(p, pk.data), pk.addr, nil
	case <-c.closed:
		return 0, nil, net.ErrClosed
	}
}

func (c *fakeUDP) WriteTo(p []byte, addr net.Addr) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes++
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	c.out = append(c.out, udpPacket{data: slices.Clone(p), addr: addr})
	return len(p), nil
}

func (c *fakeUDP) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *fakeUDP) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

func (c *fakeUDP) LocalAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4zero, Port: DiscoveryPort}
}
func (c *fakeUDP) SetDeadline(time.Time) error      { return nil }
func (c *fakeUDP) SetReadDeadline(time.Time) error  { return nil }
func (c *fakeUDP) SetWriteDeadline(time.Time) error { return nil }

func (c *fakeUDP) sent() []udpPacket {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.out)
}

func (c *fakeUDP) writeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writes
}

// deliver hands the node a datagram from the address from.
func (c *fakeUDP) deliver(t *testing.T, data []byte, from string) {
	t.Helper()
	ap, err := net.ResolveUDPAddr("udp", from)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case c.in <- udpPacket{data: data, addr: ap}:
	case <-time.After(5 * time.Second):
		t.Fatal("the node does not read its discovery socket")
	}
}

// fakeLAN is the network a node's discovery sees: every socket it opened,
// and errors to fail with.
type fakeLAN struct {
	mu        sync.Mutex
	socks     []*fakeUDP
	attempts  int
	listenErr error
	writeErr  error
}

// lanTarget is where the fake network's announcements go.
var lanTarget = &net.UDPAddr{IP: net.IPv4bcast, Port: DiscoveryPort}

func (l *fakeLAN) net() DiscoveryNet {
	return DiscoveryNet{
		Listen: func() (net.PacketConn, error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.attempts++
			if l.listenErr != nil {
				return nil, l.listenErr
			}
			c := newFakeUDP(l.writeErr)
			l.socks = append(l.socks, c)
			return c, nil
		},
		Targets: func() []net.Addr { return []net.Addr{lanTarget} },
	}
}

func (l *fakeLAN) setListenErr(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.listenErr = err
}

func (l *fakeLAN) attemptCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.attempts
}

func (l *fakeLAN) opened() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.socks)
}

// open is the socket the node has open now; the test fails without one.
func (l *fakeLAN) open(t *testing.T) *fakeUDP {
	t.Helper()
	var c *fakeUDP
	eventually(t, "the node opens its discovery socket", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		if n := len(l.socks); n > 0 && !l.socks[n-1].isClosed() {
			c = l.socks[n-1]
			return true
		}
		return false
	})
	return c
}

// allClosed reports whether every socket the node opened is closed.
func (l *fakeLAN) allClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.socks {
		if !c.isClosed() {
			return false
		}
	}
	return true
}

// onLAN makes h's node discover over lan.
func (h *testHub) onLAN(lan *fakeLAN) {
	h.tweak = func(o *Options) { o.Discovery = lan.net() }
}

// packet is a discovery packet; fields left out are not sent.
func packet(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// announceOf is the packet h sends with webPort.
func announceOf(t *testing.T, h *testHub, webPort int) []byte {
	return packet(t, map[string]any{"magic": "benchhub-mesh", "v": 1, "id": h.id, "name": h.name, "web_port": webPort, "version": h.version})
}

func nearbyIDs(n *Node) []string {
	var out []string
	for _, e := range n.Nearby() {
		out = append(out, e.ID)
	}
	return out
}

func TestDiscoveryIgnoresSelfAndMalformed(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	lan := &fakeLAN{}
	b.onLAN(lan)
	bn := b.start(t)
	bn.SetWeb(b.port(), true)
	sock := lan.open(t)

	good := map[string]any{"magic": "benchhub-mesh", "v": 1, "id": a.id, "name": "lab-a", "web_port": 7300, "version": "v1"}
	with := func(k string, v any) []byte {
		m := map[string]any{}
		for k, v := range good {
			m[k] = v
		}
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return packet(t, m)
	}
	big := with("pad", strings.Repeat("x", 600))
	if len(big) < 600 {
		t.Fatalf("the big packet has %d bytes", len(big))
	}
	bad := map[string][]byte{
		"wrong magic":   with("magic", "benchhub"),
		"no magic":      with("magic", nil),
		"wrong v":       with("v", 2),
		"bad JSON":      []byte(`{"magic":"benchhub-mesh","v":1,`),
		"not an object": []byte(`["benchhub-mesh"]`),
		"bad ID":        with("id", "not-an-id"),
		"upper-case ID": with("id", strings.ToUpper(a.id)),
		"short ID":      with("id", a.id[:31]),
		"bad name":      with("name", "Lab A"),
		"no name":       with("name", nil),
		"port 0":        with("web_port", 0),
		"port 70000":    with("web_port", 70000),
		"port -1":       with("web_port", -1),
		"600 bytes":     big,
		"own ID":        announceOf(t, b, 7300),
	}
	for _, p := range bad {
		sock.deliver(t, p, "192.0.2.10:7300")
	}
	// Datagrams are read in order: once the good one is in, every bad one
	// before it was looked at.
	sock.deliver(t, packet(t, good), "192.0.2.11:7300")
	eventually(t, "the good packet is in", func() bool { return len(bn.Nearby()) > 0 })
	got := bn.Nearby()
	if len(got) != 1 || got[0].ID != a.id || got[0].Address != "192.0.2.11:7300" {
		t.Fatalf("nearby: %+v", got)
	}
}

func TestDiscoveryHostFromSource(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	lan := &fakeLAN{}
	b.onLAN(lan)
	bn := b.start(t)
	bn.SetWeb(b.port(), true)
	sock := lan.open(t)

	before := time.Now()
	// The packet names other hosts: only where it came from counts.
	sock.deliver(t, packet(t, map[string]any{
		"magic": "benchhub-mesh", "v": 1, "id": a.id, "name": "lab-a", "web_port": 7310,
		"version": "v1.2.3\x1b[31m", "host": "198.51.100.7", "address": "198.51.100.7:80",
	}), "192.0.2.10:40000")
	eventually(t, "lab-a is nearby", func() bool { return len(bn.Nearby()) == 1 })
	e := bn.Nearby()[0]
	if e.ID != a.id || e.Name != "lab-a" || e.Address != "192.0.2.10:7310" || e.Version != "v1.2.3[31m" {
		t.Fatalf("entry: %+v", e)
	}
	if e.Seen.Before(before) || e.Seen.After(time.Now()) {
		t.Fatalf("seen %v", e.Seen)
	}
	if got := bn.discovered(a.id); !slices.Equal(got, []string{"192.0.2.10:7310"}) {
		t.Fatalf("discovered: %v", got)
	}
}

func TestNearbyExpiryAndCap(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	n, err := New(b.config(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	src := func(i int) net.Addr { return &net.UDPAddr{IP: net.IPv4(192, 0, 2, byte(i)), Port: 7300} }
	ann := func(i int) []byte {
		return packet(t, map[string]any{"magic": "benchhub-mesh", "v": 1, "id": fmt.Sprintf("%032x", i+1),
			"name": fmt.Sprintf("hub-%d", i), "web_port": 7300, "version": "v1"})
	}
	t0 := time.Now()
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	for i := range maxNearby {
		if !n.noteAnnouncement(ann(i), src(i), at(i)) {
			t.Fatalf("announcement %d dropped", i)
		}
	}
	if got := len(n.nearbyAt(at(maxNearby))); got != maxNearby {
		t.Fatalf("%d entries, want %d", got, maxNearby)
	}
	// One more: the oldest goes.
	n.noteAnnouncement(ann(maxNearby), src(maxNearby), at(maxNearby))
	list := n.nearbyAt(at(maxNearby))
	ids := map[string]bool{}
	for _, e := range list {
		ids[e.ID] = true
	}
	if len(list) != maxNearby || ids[fmt.Sprintf("%032x", 1)] || !ids[fmt.Sprintf("%032x", maxNearby+1)] {
		t.Fatalf("after the cap: %d entries, oldest kept %v", len(list), ids[fmt.Sprintf("%032x", 1)])
	}
	// A repeat refreshes its entry and adds none.
	n.noteAnnouncement(ann(1), src(1), at(80))
	if got := len(n.nearbyAt(at(80))); got != maxNearby {
		t.Fatalf("a repeat made %d entries", got)
	}
	// 90 s after it was last seen an entry is gone.
	list = n.nearbyAt(at(maxNearby + 90))
	if len(list) != 1 || list[0].ID != fmt.Sprintf("%032x", 2) || !list[0].Seen.Equal(at(80)) {
		t.Fatalf("after expiry: %+v", list)
	}
	if len(n.nearbyAt(at(169))) != 1 || len(n.nearbyAt(at(170))) != 0 {
		t.Fatal("an entry does not expire 90 s after it was last seen")
	}

	// One hub seen at two addresses: both are candidates, newest first.
	n2, err := New(b.config(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer n2.Close()
	n2.noteAnnouncement(ann(7), src(20), time.Now().Add(-2*time.Second))
	n2.noteAnnouncement(ann(7), src(21), time.Now().Add(-time.Second))
	if got := n2.discovered(fmt.Sprintf("%032x", 8)); !slices.Equal(got, []string{"192.0.2.21:7300", "192.0.2.20:7300"}) {
		t.Fatalf("discovered: %v", got)
	}
}

// announcement reads a packet the node sent.
func announcement(t *testing.T, p udpPacket) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(p.data, &m); err != nil {
		t.Fatalf("not JSON: %q", p.data)
	}
	if len(p.data) > 512 {
		t.Fatalf("a %d-byte announcement", len(p.data))
	}
	return m
}

func TestDiscoverySilentOnLoopbackOrOff(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	lan := &fakeLAN{}
	b.onLAN(lan)
	bn := b.start(t)
	quiet := func(what string) {
		t.Helper()
		time.Sleep(200 * time.Millisecond)
		if !lan.allClosed() {
			t.Fatalf("%s: discovery is on", what)
		}
	}
	quiet("no web port yet")
	bn.SetWeb(7310, false)
	quiet("on loopback only")
	off := false
	cfg := b.config()
	cfg.Discovery = &off
	if err := bn.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	bn.SetWeb(7310, true)
	quiet("turned off")
	if lan.opened() != 0 {
		t.Fatalf("%d sockets opened while discovery was off", lan.opened())
	}

	// On: it announces this hub at once, to the broadcast targets.
	if err := bn.SetConfig(b.config()); err != nil {
		t.Fatal(err)
	}
	sock := lan.open(t)
	eventually(t, "an announcement", func() bool { return len(sock.sent()) > 0 })
	p := sock.sent()[0]
	if p.addr.String() != lanTarget.String() {
		t.Fatalf("sent to %v", p.addr)
	}
	m := announcement(t, p)
	want := map[string]any{"magic": "benchhub-mesh", "v": 1.0, "id": b.id, "name": "lab-b", "web_port": 7310.0, "version": b.version}
	if len(m) != len(want) {
		t.Fatalf("announcement %v", m)
	}
	for k, v := range want {
		if m[k] != v {
			t.Fatalf("announcement %v: %s is %v, want %v", m, k, m[k], v)
		}
	}
	sock.deliver(t, announceOf(t, newHub(t, "lab-a", 1), 7300), "192.0.2.10:7300")
	eventually(t, "lab-a nearby", func() bool { return len(bn.Nearby()) == 1 })

	// Off again: the socket closes and what was seen is forgotten.
	if err := bn.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the socket closed", lan.allClosed)
	if got := bn.Nearby(); len(got) != 0 {
		t.Fatalf("nearby while off: %+v", got)
	}
	// On, then the web page moves to loopback, then to port 0.
	if err := bn.SetConfig(b.config()); err != nil {
		t.Fatal(err)
	}
	lan.open(t)
	bn.SetWeb(7310, false)
	eventually(t, "closed on loopback", lan.allClosed)
	bn.SetWeb(0, true)
	quiet("no web port")
	bn.SetWeb(7311, true)
	sock = lan.open(t)
	eventually(t, "an announcement of the new port", func() bool {
		for _, p := range sock.sent() {
			if announcement(t, p)["web_port"] == 7311.0 {
				return true
			}
		}
		return false
	})
	// Stopping the hub closes it too.
	bn.Close()
	if !lan.allClosed() {
		t.Fatal("the socket outlived the node")
	}
}

func TestSpoofedCandidateMarkedBad(t *testing.T) {
	a, b, x := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2), newHub(t, "lab-x", 5)
	xn := x.start(t)
	lan := &fakeLAN{}
	b.onLAN(lan)
	bn := b.start(t, b.to(a, false))
	bn.SetWeb(b.port(), true)
	sock := lan.open(t)

	// Someone announces lab-a's ID at lab-x's port.
	spoof := announceOf(t, a, x.port())
	sock.deliver(t, spoof, "127.0.0.1:7300")
	want := fmt.Sprintf("the hub at %s has another ID (%s)", x.addr(), config.ShortHubID(x.id))
	eventually(t, "b finds another hub there", func() bool {
		l := linkTo(bn, a.id)
		return l.State == "unreachable" && l.Error == want
	})
	if reqs := xn.Pending(); len(reqs) != 0 {
		t.Fatalf("lab-x heard from lab-b: %+v", reqs)
	}
	bn.mu.Lock()
	until := bn.links[a.id].bad[x.addr()]
	bn.mu.Unlock()
	if left := time.Until(until); left < 4*time.Minute || left > 5*time.Minute {
		t.Fatalf("the spoofed address is skipped for %v", left)
	}
	// Announcing it again does not make it a candidate again.
	sock.deliver(t, spoof, "127.0.0.1:7300")
	time.Sleep(100 * time.Millisecond)
	bn.mu.Lock()
	again := bn.links[a.id].bad[x.addr()]
	addresses := bn.addressesLocked(bn.links[a.id])
	bn.mu.Unlock()
	if !again.Equal(until) || len(addresses) != 0 {
		t.Fatalf("after a repeat: skipped until %v (was %v), addresses %v", again, until, addresses)
	}

	// The real lab-a dialing in still links.
	an := a.start(t, a.to(b, true))
	eventually(t, "both connected", func() bool { return connected(an) && connected(bn) })
}

func TestDynamicLinkDialsDiscoveredAddress(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)

	// The order of the addresses: configured, last found, discovered
	// (newest first); a skipped one is left out, unless configured.
	n, err := New(b.config(config.Link{ID: a.id, Address: "192.0.2.1:7300"}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	now := time.Now()
	n.noteAnnouncement(announceOf(t, a, 7300), &net.UDPAddr{IP: net.IPv4(192, 0, 2, 3), Port: 9}, now.Add(-2*time.Second))
	n.noteAnnouncement(announceOf(t, a, 7300), &net.UDPAddr{IP: net.IPv4(192, 0, 2, 4), Port: 9}, now.Add(-time.Second))
	n.noteAnnouncement(announceOf(t, a, 7300), &net.UDPAddr{IP: net.IPv4(192, 0, 2, 5), Port: 9}, now)
	n.mu.Lock()
	ls := n.links[a.id]
	ls.seen = "192.0.2.2:7300"
	n.markBadLocked(ls, "192.0.2.5:7300")
	n.markBadLocked(ls, "192.0.2.1:7300")
	got := n.addressesLocked(ls)
	n.mu.Unlock()
	if want := []string{"192.0.2.1:7300", "192.0.2.2:7300", "192.0.2.4:7300", "192.0.2.3:7300"}; !slices.Equal(got, want) {
		t.Fatalf("addresses %v, want %v", got, want)
	}

	// Neither hub has the other's address: discovery finds it.
	an := a.start(t, a.to(b, false))
	lan := &fakeLAN{}
	b.onLAN(lan)
	bn := b.start(t, b.to(a, false))
	bn.SetWeb(b.port(), true)
	sock := lan.open(t)
	eventually(t, "b listens", func() bool { return linkTo(bn, a.id).State == "listening" })
	// A link with no address looks again every 5 s: coming up sooner is
	// the announcement waking it.
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	sock.deliver(t, announceOf(t, a, a.port()), "127.0.0.1:7300")
	eventually(t, "both connected", func() bool { return connected(an) && connected(bn) })
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("connected %v after the announcement", took)
	}
	if s := bn.current("lab-a"); s == nil || !s.dialed {
		t.Fatalf("b's session: %+v", s)
	}
}

// discoveryEvents are h's discovery entries in the activity log.
func discoveryEvents(h *testHub) []Event { return h.eventsOf("discovery") }

func TestDiscoveryBindFailureIsLogged(t *testing.T) {
	old := rebindEvery
	rebindEvery = 10 * time.Millisecond
	t.Cleanup(func() { rebindEvery = old })
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	lan := &fakeLAN{listenErr: errors.New("listen udp4 :7300: bind: address already in use")}
	b.onLAN(lan)
	bn := b.start(t, b.to(a, false))
	bn.SetWeb(b.port(), true)
	eventually(t, "binding is tried again", func() bool { return lan.attemptCount() >= 5 })
	evs := discoveryEvents(b)
	if len(evs) != 1 || !strings.Contains(evs[0].Detail, "UDP port 7300") || !strings.Contains(evs[0].Detail, "address already in use") {
		t.Fatalf("discovery events: %+v", evs)
	}
	// The hub works on.
	an := a.start(t, a.to(b, true))
	eventually(t, "connected", func() bool { return connected(an) && connected(bn) })
	if evs := discoveryEvents(b); len(evs) != 1 {
		t.Fatalf("discovery events: %+v", evs)
	}
	// Once the port is free, discovery works, and says so.
	lan.setListenErr(nil)
	lan.open(t)
	eventually(t, "discovery says it works", func() bool { return len(discoveryEvents(b)) == 2 })
	if d := discoveryEvents(b)[1].Detail; !strings.Contains(d, "works") {
		t.Fatalf("second discovery event: %q", d)
	}
}

func TestDiscoverySendFailureIsLoggedOnce(t *testing.T) {
	old := announceEvery
	announceEvery = 10 * time.Millisecond
	t.Cleanup(func() { announceEvery = old })
	b := newHub(t, "lab-b", 2)
	lan := &fakeLAN{writeErr: errors.New("sendto: network is unreachable")}
	b.onLAN(lan)
	bn := b.start(t)
	bn.SetWeb(b.port(), true)
	sock := lan.open(t)
	eventually(t, "announcements are tried again", func() bool { return sock.writeCount() >= 5 })
	evs := discoveryEvents(b)
	if len(evs) != 1 || !strings.Contains(evs[0].Detail, "network is unreachable") {
		t.Fatalf("discovery events: %+v", evs)
	}
	// It still listens.
	sock.deliver(t, announceOf(t, newHub(t, "lab-a", 1), 7300), "192.0.2.10:7300")
	eventually(t, "lab-a nearby", func() bool { return len(bn.Nearby()) == 1 })
}

func TestDiscoverySocketSharesPort(t *testing.T) {
	// Loopback only, and no packet sent: the socket options let a second
	// benchhub on this machine listen on the same port.
	first, err := listenDiscoveryAt("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := listenDiscoveryAt(first.LocalAddr().String())
	if err != nil {
		t.Fatalf("a second socket on %s: %v", first.LocalAddr(), err)
	}
	second.Close()
}

// One host on the LAN cannot fill the nearby list: it keeps at most
// maxNearbyPerIP entries, its newest, whatever IDs and ports it
// announces, and the other hosts' entries stay.
func TestNearbyCapsEntriesPerSourceIP(t *testing.T) {
	b := newHub(t, "lab-b", 2)
	n, err := New(b.config(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	t0 := time.Now()
	honest := packet(t, map[string]any{"magic": "benchhub-mesh", "v": 1, "id": fmt.Sprintf("%032x", 999), "name": "lab-c", "web_port": 7300, "version": "v1"})
	n.noteAnnouncement(honest, &net.UDPAddr{IP: net.IPv4(192, 0, 2, 9), Port: 7300}, t0)
	flooder := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 66), Port: 7300}
	for i := range 2 * maxNearby {
		p := packet(t, map[string]any{"magic": "benchhub-mesh", "v": 1, "id": fmt.Sprintf("%032x", i+1),
			"name": fmt.Sprintf("hub-%d", i), "web_port": 7301 + i, "version": "v1"})
		n.noteAnnouncement(p, flooder, t0.Add(time.Duration(i+1)*time.Millisecond))
	}
	var fromFlooder []string
	honestKept := false
	check := func(at time.Time) {
		fromFlooder, honestKept = nil, false
		for _, e := range n.nearbyAt(at) {
			if strings.HasPrefix(e.Address, "192.0.2.66:") {
				fromFlooder = append(fromFlooder, e.ID)
			}
			honestKept = honestKept || e.Name == "lab-c"
		}
		slices.Sort(fromFlooder)
	}
	check(t0.Add(time.Second))
	want := []string{fmt.Sprintf("%032x", 2*maxNearby-1), fmt.Sprintf("%032x", 2*maxNearby)}
	if !slices.Equal(fromFlooder, want) || !honestKept {
		t.Fatalf("from one host: %v (want its newest %v); the other host's entry kept: %v", fromFlooder, want, honestKept)
	}
	// One ID at many ports is capped too.
	id := fmt.Sprintf("%032x", 5000)
	for i := range 10 {
		p := packet(t, map[string]any{"magic": "benchhub-mesh", "v": 1, "id": id, "name": "lab-x", "web_port": 8000 + i, "version": "v1"})
		n.noteAnnouncement(p, flooder, t0.Add(time.Second+time.Duration(i)*time.Millisecond))
	}
	var addrs []string
	for _, e := range n.nearbyAt(t0.Add(2 * time.Second)) {
		if strings.HasPrefix(e.Address, "192.0.2.66:") {
			addrs = append(addrs, e.Address)
		}
	}
	slices.Sort(addrs)
	if !slices.Equal(addrs, []string{"192.0.2.66:8008", "192.0.2.66:8009"}) {
		t.Fatalf("one ID at many ports: %v", addrs)
	}
}

// A dynamic link tries at most maxDiscoveredTried addresses discovery
// heard for its ID in one attempt, the newest.
func TestDiscoveredCandidatesCapped(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	n, err := New(b.config(config.Link{ID: a.id}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	now := time.Now()
	for i := range 8 {
		n.noteAnnouncement(announceOf(t, a, 7300), &net.UDPAddr{IP: net.IPv4(192, 0, 2, byte(10+i)), Port: 9}, now.Add(time.Duration(i-8)*time.Second))
	}
	n.mu.Lock()
	ls := n.links[a.id]
	n.markBadLocked(ls, "192.0.2.17:7300")
	got := n.addressesLocked(ls)
	n.mu.Unlock()
	if want := []string{"192.0.2.16:7300", "192.0.2.15:7300", "192.0.2.14:7300", "192.0.2.13:7300"}; !slices.Equal(got, want) {
		t.Fatalf("addresses %v, want %v", got, want)
	}
}

// An announcement wakes a waiting link only when it brings a source IP
// not heard for that ID yet: a host repeating it, or varying its port,
// cannot cut the link's backoff.
func TestAnnouncementWakesOnlyForNewSourceIP(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	n, err := New(b.config(config.Link{ID: a.id}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	n.mu.Lock()
	wake := n.links[a.id].wake
	n.mu.Unlock()
	woken := func() bool {
		select {
		case <-wake:
			return true
		default:
			return false
		}
	}
	from := func(last byte) net.Addr { return &net.UDPAddr{IP: net.IPv4(192, 0, 2, last), Port: 9} }
	now := time.Now()
	n.noteAnnouncement(announceOf(t, a, 7300), from(10), now)
	if !woken() {
		t.Fatal("the first address heard did not wake the link")
	}
	for i := range 5 {
		n.noteAnnouncement(announceOf(t, a, 7301+i), from(10), now.Add(time.Duration(i+1)*time.Millisecond))
		if woken() {
			t.Fatalf("announcement %d from the same host woke the link", i)
		}
	}
	n.noteAnnouncement(announceOf(t, a, 7300), from(11), now.Add(time.Second))
	if !woken() {
		t.Fatal("a new host did not wake the link")
	}
}
