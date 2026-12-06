package mesh

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

// chain is hubs in a line, each linked to the one before it and the one
// after, each with a recorder as its inbound handler.
type chain struct {
	hubs  []*testHub
	nodes []*Node
	recs  []*recorder
}

// newChain starts hubs called names in a line, and waits until the ends
// reach each other. Each hub dials the next.
func newChain(t *testing.T, names ...string) *chain {
	t.Helper()
	c := &chain{}
	for i, name := range names {
		c.hubs = append(c.hubs, newHub(t, name, i+1))
	}
	c.nodes = make([]*Node, len(names))
	for i := len(names) - 1; i >= 0; i-- {
		h := c.hubs[i]
		cfg := h.config()
		if i > 0 {
			cfg.Links = append(cfg.Links, h.to(c.hubs[i-1], false))
		}
		if i < len(names)-1 {
			cfg.Links = append(cfg.Links, h.to(c.hubs[i+1], true))
		}
		c.nodes[i] = h.start(t, cfg.Links...)
		rec := &recorder{}
		c.recs = append([]*recorder{rec}, c.recs...)
		c.nodes[i].SetInbound(rec)
	}
	first, last := c.nodes[0], c.nodes[len(names)-1]
	eventually(t, "the ends reach each other", func() bool {
		return first.Reachable(names[len(names)-1]) && last.Reachable(names[0])
	})
	return c
}

// connect sends a CONNECT for a tunnel to the hub with ID id over a stream
// that from opens to its neighbour, as having passed hops hubs, and reads
// the answer. On 200 the stream stays open for the tunnel.
func connect(t *testing.T, from *Node, neighbour, id string, hops int) (*http.Response, []byte, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := from.openStream(context.Background(), neighbour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := writeConnect(conn, id, hops); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	var b []byte
	if resp.StatusCode != http.StatusOK {
		b, _ = io.ReadAll(resp.Body)
	}
	conn.SetDeadline(time.Time{})
	return resp, b, conn, br
}

// A request through two relays reaches the hub at the end as from the
// hub at the start, with its upgrades and bodies, and the relays' own
// handlers see nothing of it. It works the other way round too.
func TestTunnelThroughTwoRelays(t *testing.T) {
	c := newChain(t, "lab-a", "lab-b", "lab-c", "lab-d")
	a, d := c.nodes[0], c.nodes[3]
	rt, err := a.Transport(principalOf("agent", "claude"), "lab-d")
	if err != nil {
		t.Fatal(err)
	}
	resp, b := get(t, rt, "/api/v1/targets", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	p := decodeRecorded(t, b).Principal
	if p == nil || p.Kind != "agent" || p.ID != agentID || p.Name != "claude" || p.OriginID != c.hubs[0].id || p.Origin != "lab-a" {
		t.Fatalf("principal at lab-d: %+v", p)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws://edge.example/ws/echo", &websocket.DialOptions{HTTPClient: &http.Client{Transport: rt}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if err := ws.Write(ctx, websocket.MessageText, []byte("hello lab-d")); err != nil {
		t.Fatal(err)
	}
	if _, back, err := ws.Read(ctx); err != nil || string(back) != "hello lab-d" {
		t.Fatalf("echo: %q %v", back, err)
	}
	ws.Close(websocket.StatusNormalClosure, "")

	for i, name := range []string{"lab-b", "lab-c"} {
		if n := c.recs[i+1].hits.Load(); n != 0 {
			t.Errorf("%s's own handler got %d requests in transit", name, n)
		}
	}
	// One tunnel serves every request of lab-a to lab-d.
	get(t, rt, "/again", nil)
	a.tmu.Lock()
	tunnels := len(a.tunnelsOut)
	a.tmu.Unlock()
	if tunnels != 1 {
		t.Fatalf("lab-a has %d tunnels", tunnels)
	}

	back, err := d.Transport(principalOf("human", "dora"), "lab-a")
	if err != nil {
		t.Fatal(err)
	}
	_, b = get(t, back, "/x", nil)
	if p := decodeRecorded(t, b).Principal; p == nil || p.Name != "dora" || p.OriginID != c.hubs[3].id || p.Origin != "lab-d" {
		t.Fatalf("principal at lab-a: %+v", p)
	}
}

// A middle hub can no longer act as the hub behind it: what it sends over
// its link is its own, and a tunnel it opens is its own too, because the
// hub at the end sees its key. It cannot answer a tunnel as the hub
// behind it either: the hub that opened the tunnel wants that hub's key.
func TestMiddleHubCannotActAsTheHubBehindIt(t *testing.T) {
	l := newLine(t, lineOpts{})

	// lab-b opens a tunnel to lab-c over its link, saying it is lab-a.
	resp, b, conn, br := connect(t, l.bn, "lab-c", l.c.id, 1)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT for lab-c at lab-c: %d %s", resp.StatusCode, b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _, err := dialHandshake(ctx, &bufConn{Conn: conn, r: br}, l.b.key, l.c.id, helloAs("lab-a"))
	var re *refusedError
	if !errors.As(err, &re) || !strings.Contains(re.msg, "it links here directly") {
		t.Fatalf("lab-b as lab-a through a tunnel: %v", err)
	}
	eventually(t, "lab-c logs the refusal", func() bool { return len(l.c.eventsOf("tunnel_refused")) == 1 })
	if n := l.recC.hits.Load(); n != 0 {
		t.Fatalf("lab-c's handler ran %d times", n)
	}
	// With lab-a's ID but not its key, the handshake fails in TLS: lab-b
	// has nothing to present. The key decides, as on a link.

	// lab-b answers lab-a's tunnel to lab-c itself, with its own key.
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		sr := bufio.NewReader(server)
		if _, err := http.ReadRequest(sr); err != nil {
			return
		}
		io.WriteString(server, "HTTP/1.1 200 OK\r\n\r\n")
		self := helloLine{Name: "lab-c", Proto: Proto}
		acceptHandshake(ctx, &bufConn{Conn: server, r: sr}, l.b.key, self, answer(decision{Result: resultAccepted}))
	}()
	_, err = l.an.startTunnel(ctx, client, l.c.id, "lab-c", "lab-b")
	var me *Error
	if !errors.As(err, &me) || me.Code != "forbidden" || !strings.Contains(me.Msg, "another ID") {
		t.Fatalf("a tunnel lab-b answered as lab-c: %v", err)
	}
}

// A relay refuses a malformed tunnel, one for a hub it has no route to,
// one that would go back to the hub it came from, and one past MaxPath
// hubs; a tunnel does not carry another.
func TestRelayRefusesLoopsAndUnknownTargets(t *testing.T) {
	c := newChain(t, "lab-a", "lab-b", "lab-c", "lab-d")
	a, b := c.nodes[0], c.nodes[1]
	refused := func(what, id string, hops int, code string) {
		t.Helper()
		resp, body, _, _ := connect(t, b, "lab-c", id, hops)
		if _, got := decodeErr(t, body); resp.StatusCode != statusOf(code) || got != code {
			t.Fatalf("%s: %d %s", what, resp.StatusCode, body)
		}
	}
	refused("an unknown hub", id(77), 1, "mesh_unreachable")
	refused("lab-b, back where it came from", c.hubs[1].id, 1, "mesh_loop")
	refused("lab-a, through lab-b", c.hubs[0].id, 1, "mesh_loop")
	refused("lab-d past MaxPath", c.hubs[3].id, MaxPath-1, "mesh_loop")
	refused("malformed hops", c.hubs[3].id, 0, "forbidden")
	// lab-c relays to lab-d with one hub to spare.
	if resp, body, _, _ := connect(t, b, "lab-c", c.hubs[3].id, MaxPath-2); resp.StatusCode != http.StatusOK {
		t.Fatalf("lab-d at MaxPath: %d %s", resp.StatusCode, body)
	}
	if evs := c.hubs[2].eventsOf("tunnel_refused"); len(evs) == 0 || evs[0].Hub != "lab-b" {
		t.Fatalf("lab-c's activity: %+v", evs)
	}

	// Inside a tunnel, a CONNECT is refused.
	rt, err := a.Transport(principalOf("human", "alice"), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodConnect, "http://x", nil)
	req.Host = c.hubs[3].id + tunnelSuffix
	req.Header.Set(HeaderHops, "1")
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if _, code := decodeErr(t, body); resp.StatusCode != http.StatusForbidden || code != "forbidden" {
		t.Fatalf("CONNECT in a tunnel: %d %s", resp.StatusCode, body)
	}
}

// openTunnelVia opens a tunnel from from to the hub with ID id, called
// hub, through its neighbour, without keeping it as from's tunnel.
func openTunnelVia(t *testing.T, from *Node, neighbour, id, hub string) (*tunnel, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := from.openStream(ctx, neighbour)
	if err != nil {
		t.Fatal(err)
	}
	tn, err := from.startTunnel(ctx, conn, id, hub, neighbour)
	if err != nil {
		conn.Close()
		return nil, err
	}
	t.Cleanup(func() { tn.ys.Close() })
	return tn, nil
}

// The hub at the end of a tunnel refuses a hub it ignores, and keeps one
// tunnel per hub: a new one replaces the old.
func TestTunnelEndRefusesIgnoredAndReplaces(t *testing.T) {
	l := newLine(t, lineOpts{})
	first, err := openTunnelVia(t, l.an, "lab-b", l.c.id, "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openTunnelVia(t, l.an, "lab-b", l.c.id, "lab-c"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first tunnel closes", func() bool { return first.ys.IsClosed() })

	ignoring := l.c.config(l.c.to(l.b, false))
	ignoring.Ignored = []string{l.a.id}
	if err := l.cn.SetConfig(ignoring); err != nil {
		t.Fatal(err)
	}
	_, err = openTunnelVia(t, l.an, "lab-b", l.c.id, "lab-c")
	var me *Error
	if !errors.As(err, &me) || me.Code != "forbidden" || !strings.Contains(me.Msg, "does not accept links from it") {
		t.Fatalf("an ignored hub's tunnel: %v", err)
	}
	// The tunnel it had ended when it was ignored.
	l.cn.tmu.Lock()
	in := len(l.cn.tunnelsIn)
	l.cn.tmu.Unlock()
	if in != 0 {
		t.Fatalf("lab-c keeps %d tunnels in", in)
	}
}

// A tunnel from a hub the end has no route to is refused there.
func TestTunnelFromAHubWithoutRouteRefused(t *testing.T) {
	l := newLine(t, lineOpts{})
	// lab-b sends its routes again only when they change: lab-c stays
	// without a route to lab-a.
	l.cn.table.forget("lab-b")
	_, err := openTunnelVia(t, l.an, "lab-b", l.c.id, "lab-c")
	var me *Error
	if !errors.As(err, &me) || me.Code != "forbidden" || !strings.Contains(me.Msg, "no route to it") {
		t.Fatalf("a tunnel from a hub without a route: %v", err)
	}
}

// The streams of a tunnel are bounded like those of a link, and a tunnel
// takes one stream on each link it passes.
func TestTunnelStreamsBounded(t *testing.T) {
	old := maxStreams
	maxStreams = 2 // before any node starts
	t.Cleanup(func() { maxStreams = old })
	l := newLine(t, lineOpts{})
	ctx := context.Background()
	tn, err := l.an.tunnelTo(ctx, l.c.id, "lab-c", "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	s1, err := tn.open()
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	s2, err := tn.open()
	if err != nil {
		t.Fatal(err)
	}
	var me *Error
	if _, err := tn.open(); !errors.As(err, &me) || me.Code != "mesh_busy" {
		t.Fatalf("a third stream in the tunnel: %v", err)
	}
	servedIn := func(n int64) func() bool {
		return func() bool {
			l.cn.tmu.Lock()
			defer l.cn.tmu.Unlock()
			in := l.cn.tunnelsIn[l.a.id]
			return in != nil && in.streams.Load() == n
		}
	}
	eventually(t, "lab-c serves two streams", servedIn(2))
	s2.Close()
	// lab-c counts the stream closed only once it sees it close.
	eventually(t, "lab-c serves one stream", servedIn(1))
	s3, err := tn.open()
	if err != nil {
		t.Fatalf("after closing one: %v", err)
	}
	defer s3.Close()

	// Past lab-a's own count, as a misbehaving hub would: lab-c closes
	// the stream without an answer.
	eventually(t, "lab-c serves two streams again", servedIn(2))
	st, err := tn.ys.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(st, "GET / HTTP/1.1\r\nHost: lab-c.mesh\r\n"+ownerHeaders()+"\r\n")
	if _, err := http.ReadResponse(bufio.NewReader(st), nil); err == nil {
		t.Fatal("a stream past lab-c's limit got an answer")
	}

	// lab-b's link to lab-c carries the tunnel: one stream is left.
	c1, err := l.bn.openStream(ctx, "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	if _, err := l.bn.openStream(ctx, "lab-c"); !errors.As(err, &me) || me.Code != "mesh_busy" {
		t.Fatalf("a stream past the tunnel and one more: %v", err)
	}
}

// A tunnel with no stream open is closed after a while, and opened again
// when a request needs it.
func TestIdleTunnelCloses(t *testing.T) {
	old := tunnelIdle
	tunnelIdle = 200 * time.Millisecond
	t.Cleanup(func() { tunnelIdle = old })
	l := newLine(t, lineOpts{})
	rt, err := l.an.Transport(principalOf("human", "alice"), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	get(t, rt, "/one", nil)
	l.an.tmu.Lock()
	first := l.an.tunnelsOut[l.c.id]
	l.an.tmu.Unlock()
	if first == nil {
		t.Fatal("no tunnel")
	}
	eventually(t, "the idle tunnel closes", func() bool { return first.ys.IsClosed() })
	eventually(t, "lab-c forgets it", func() bool {
		l.cn.tmu.Lock()
		defer l.cn.tmu.Unlock()
		return len(l.cn.tunnelsIn) == 0
	})
	if resp, b := get(t, rt, "/two", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("after the tunnel closed: %d %s", resp.StatusCode, b)
	}
}

// A hub of protocol 3, which took the hubs in between at their word, is
// refused like any other protocol.
func TestProtoThreeRefused(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	bn := b.start(t, b.to(a, false))
	bn.protoVersion.Store(3)
	an := a.start(t, a.to(b, true))
	eventually(t, "a sees the refusal", func() bool {
		l := an.Links()[0]
		return l.State == "refused" && l.Error == fmt.Sprintf("lab-b refused the link: another mesh protocol (%d)", Proto)
	})
}

// fakeTunnel has lab-b of l announce a made-up hub called name, with the
// key of seed, to lab-c, and open a tunnel to lab-c as that hub. It
// returns the session of the tunnel, or the error of the handshake.
func fakeTunnel(t *testing.T, l *meshLine, seed byte, name string) (*yamux.Session, error) {
	t.Helper()
	key := meshKey(seed)
	l.cn.table.learn("lab-b", []Route{route(name, idOf(key), "lab-b", name)}, false)
	resp, b, conn, br := connect(t, l.bn, "lab-c", l.c.id, 1)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT for lab-c: %d %s", resp.StatusCode, b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tc, _, err := dialHandshake(ctx, &bufConn{Conn: conn, r: br}, key, l.c.id, helloAs(name))
	if err != nil {
		return nil, err
	}
	ys, err := yamux.Client(tc, yamuxConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ys.Close() })
	return ys, nil
}

// tunnelsIn is the number of tunnels in at n.
func tunnelsIn(n *Node) int {
	n.tmu.Lock()
	defer n.tmu.Unlock()
	return len(n.tunnelsIn)
}

// A neighbour that announces made-up hubs and opens a tunnel as each of
// them cannot take the tunnel places of a hub: past its share, a new
// tunnel replaces the one idle longest, so a real hub behind it still
// gets in. Only when every tunnel carries a stream is a new one refused.
func TestTunnelPlacesCannotBeExhausted(t *testing.T) {
	oldIn, oldLink := maxTunnelsIn, maxTunnelsPerLink
	maxTunnelsIn, maxTunnelsPerLink = 4, 2
	t.Cleanup(func() { maxTunnelsIn, maxTunnelsPerLink = oldIn, oldLink })
	l := newLine(t, lineOpts{})

	var fakes []*yamux.Session
	for i := range 3 {
		ys, err := fakeTunnel(t, l, byte(40+i), fmt.Sprintf("fake-%d", i))
		if err != nil {
			t.Fatalf("fake tunnel %d: %v", i, err)
		}
		fakes = append(fakes, ys)
		time.Sleep(10 * time.Millisecond) // their idle times differ
	}
	eventually(t, "the first fake tunnel makes room", func() bool { return fakes[0].IsClosed() })
	if n := tunnelsIn(l.cn); n != maxTunnelsPerLink {
		t.Fatalf("lab-c keeps %d tunnels from lab-b", n)
	}

	// lab-a, behind the same neighbour, still gets in.
	rt, err := l.an.Transport(principalOf("human", "alice"), "lab-c")
	if err != nil {
		t.Fatal(err)
	}
	if resp, b := get(t, rt, "/real", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("lab-a past the fake tunnels: %d %s", resp.StatusCode, b)
	}
	eventually(t, "the second fake tunnel makes room", func() bool { return fakes[1].IsClosed() })

	// With a stream open on each tunnel kept, a new one is refused.
	l.an.tmu.Lock()
	out := l.an.tunnelsOut[l.c.id]
	l.an.tmu.Unlock()
	held, err := out.open()
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	st, err := fakes[2].OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Write([]byte("G"))
	eventually(t, "lab-c sees both streams", func() bool {
		l.cn.tmu.Lock()
		defer l.cn.tmu.Unlock()
		for _, tn := range l.cn.tunnelsIn {
			if tn.idle() {
				return false
			}
		}
		return true
	})
	_, err = fakeTunnel(t, l, 50, "fake-busy")
	var re *refusedError
	if !errors.As(err, &re) || !strings.Contains(re.msg, "too many tunnels") {
		t.Fatalf("a tunnel past busy ones: %v", err)
	}
}

// The limit of all tunnels is kept also when tunnels come from several
// neighbours, and is checked again as a tunnel is kept.
func TestTunnelLimitCheckedOnInsert(t *testing.T) {
	oldIn, oldLink := maxTunnelsIn, maxTunnelsPerLink
	maxTunnelsIn, maxTunnelsPerLink = 2, 2
	t.Cleanup(func() { maxTunnelsIn, maxTunnelsPerLink = oldIn, oldLink })
	l := newLine(t, lineOpts{})
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fakeTunnel(t, l, byte(60+i), fmt.Sprintf("race-%d", i))
		}()
	}
	wg.Wait()
	if n := tunnelsIn(l.cn); n > maxTunnelsIn {
		t.Fatalf("lab-c keeps %d tunnels in, past %d", n, maxTunnelsIn)
	}
}

// A tunnel in that carries no stream is closed after a while, so a hub
// that opens tunnels only to hold them keeps none.
func TestIdleTunnelInCloses(t *testing.T) {
	old := tunnelIdle
	tunnelIdle = 100 * time.Millisecond
	t.Cleanup(func() { tunnelIdle = old })
	l := newLine(t, lineOpts{})
	ys, err := fakeTunnel(t, l, 40, "fake-idle")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "lab-c closes the idle tunnel", func() bool { return ys.IsClosed() && tunnelsIn(l.cn) == 0 })
}

// One neighbour may have a relay pass on at most half the streams of the
// link to the next hop as tunnels, so the link stays usable for others.
func TestRelayBoundsTunnelsPerNeighbour(t *testing.T) {
	old := maxStreams
	maxStreams = 4 // before any node starts
	t.Cleanup(func() { maxStreams = old })
	c := newChain(t, "lab-a", "lab-b", "lab-c", "lab-d")
	b, d := c.nodes[1], c.hubs[3]
	for i := range maxRelayed() {
		if resp, body, _, _ := connect(t, b, "lab-c", d.id, 1); resp.StatusCode != http.StatusOK {
			t.Fatalf("tunnel %d through lab-c: %d %s", i, resp.StatusCode, body)
		}
	}
	resp, body, _, _ := connect(t, b, "lab-c", d.id, 1)
	if _, code := decodeErr(t, body); resp.StatusCode != http.StatusServiceUnavailable || code != "mesh_busy" {
		t.Fatalf("a tunnel past lab-b's share: %d %s", resp.StatusCode, body)
	}
	// lab-c's own requests to lab-d still have streams.
	conn, err := c.nodes[2].openStream(context.Background(), "lab-d")
	if err != nil {
		t.Fatalf("lab-c to lab-d: %v", err)
	}
	conn.Close()
}

// The hub at the end of a tunnel cannot open streams back to the hub
// that opened it: they are reset, and they do not keep the tunnel open.
func TestTunnelOutRefusesStreamsFromTheEnd(t *testing.T) {
	old := tunnelIdle
	tunnelIdle = 200 * time.Millisecond
	t.Cleanup(func() { tunnelIdle = old })
	l := newLine(t, lineOpts{})
	tn, err := l.an.tunnelTo(context.Background(), l.c.id, "lab-c", "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	var in *tunnel
	eventually(t, "lab-c has the tunnel", func() bool {
		l.cn.tmu.Lock()
		defer l.cn.tmu.Unlock()
		in = l.cn.tunnelsIn[l.a.id]
		return in != nil
	})
	st, err := in.ys.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(st, "GET / HTTP/1.1\r\nHost: lab-a.mesh\r\n\r\n")
	if _, err := st.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("a stream lab-c opened in the tunnel: %v", err)
	}
	eventually(t, "the tunnel still idles out", func() bool { return tn.ys.IsClosed() })
}

// A tunnel is taken out of its map only when idle, and then before it
// closes, so a request never gets a tunnel that idled out.
func TestIdleTunnelForgottenBeforeClose(t *testing.T) {
	l := newLine(t, lineOpts{})
	tn, err := l.an.tunnelTo(context.Background(), l.c.id, "lab-c", "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	s, err := tn.open()
	if err != nil {
		t.Fatal(err)
	}
	if tn.forgetIfIdle() {
		t.Fatal("a tunnel with a stream open was forgotten")
	}
	s.Close()
	if !tn.forgetIfIdle() {
		t.Fatal("an idle tunnel was kept")
	}
	l.an.tmu.Lock()
	kept := l.an.tunnelsOut[l.c.id]
	l.an.tmu.Unlock()
	if kept != nil {
		t.Fatal("the idle tunnel is still handed out")
	}
	if got, err := l.an.tunnelTo(context.Background(), l.c.id, "lab-c", "lab-b"); err != nil || got == tn {
		t.Fatalf("after the idle tunnel was forgotten: %v, same %v", err, got == tn)
	}
}

// A tunnel's hub is shown by the name its routes give it, not by the
// name it presents in the tunnel's handshake.
func TestTunnelNameFromRoutes(t *testing.T) {
	l := newLine(t, lineOpts{})
	resp, b, conn, br := connect(t, l.bn, "lab-c", l.c.id, 1)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: %d %s", resp.StatusCode, b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// lab-a's key, presenting the name of another hub.
	tc, _, err := dialHandshake(ctx, &bufConn{Conn: conn, r: br}, l.a.key, l.c.id, helloAs("lab-z"))
	if err != nil {
		t.Fatal(err)
	}
	ys, err := yamux.Client(tc, yamuxConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer ys.Close()
	st, err := ys.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(st, "GET /who HTTP/1.1\r\nHost: lab-c.mesh\r\n"+ownerHeaders()+"\r\n")
	r, err := http.ReadResponse(bufio.NewReader(st), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r.Body)
	if p := decodeRecorded(t, body).Principal; p == nil || p.Origin != "lab-a" || p.OriginID != l.a.id {
		t.Fatalf("principal at lab-c: %+v", p)
	}
}
