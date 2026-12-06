package mesh

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// A tunnel carries the requests of this hub to a hub that is not a
// neighbour. The hub that wants one opens a stream on the link to the
// next hop with a CONNECT for the other hub's ID; each hub in between
// opens the next hop by its route table and only pipes bytes, both ways.
// The two ends then run the link handshake over those bytes: mutual TLS
// with their keys, so each proves to the other that it holds the key of
// its ID, as over a link. Inside it, yamux carries one HTTP exchange per
// stream, as on a link, and the hub at the far end serves them as from
// the hub whose key it saw. The hubs in between see TLS only; they can
// end a tunnel, but cannot read it, change it or speak for either end.
const (
	// tunnelSuffix ends the host of the CONNECT that asks for a tunnel:
	// CONNECT <id>.tunnel.
	tunnelSuffix = ".tunnel"
	// maxTunnelAnswer bounds the error a hub on the way answers a
	// CONNECT with.
	maxTunnelAnswer = 4 << 10
)

// tunnelIdle is how long a tunnel this hub opened stays up with no
// stream open; it is then closed, and opened again when needed. Tests
// lower it.
var tunnelIdle = time.Minute

// maxTunnelsIn is the most tunnels other hubs may have open to this one
// at once, and maxTunnelsPerLink the most of them one neighbour may have
// brought, so that a neighbour announcing made-up hubs takes a share
// only. Each hub has one at most: a new one replaces its older one. When
// a limit is reached, a new tunnel takes the place of the one that has
// been without a stream longest (admitLocked). Tests lower them.
var (
	maxTunnelsIn      = 256
	maxTunnelsPerLink = 64
)

// relayKey is a neighbour that asked this hub for tunnels, and the
// neighbour they go on to.
type relayKey struct{ from, to string }

// maxRelayed is the most tunnels one neighbour may have this hub pass on
// to one other neighbour at once: half the streams of a link, so one
// neighbour cannot make the link to the next hop busy for every other.
func maxRelayed() int { return max(1, maxStreams/2) }

// tunnel is one end of a tunnel: to a hub this hub opened it to (out), or
// from a hub that opened it to this one.
type tunnel struct {
	n *Node
	// id is the ID of the hub at the other end, from its key; hub is the
	// name it presented in its handshake.
	id, hub string
	// self is this hub's name when the tunnel was opened.
	self string
	out  bool
	ys   *yamux.Session
	// streams counts the streams open on it: those this hub opened on a
	// tunnel out, those the other hub opened on a tunnel in.
	streams atomic.Int64
	// A tunnel in only: the server of its streams; via, the ID of the
	// neighbour that brought it; used, when a stream was last opened or
	// closed on it, in Unix nanoseconds.
	srv  *http.Server
	via  string
	used atomic.Int64
}

// idle reports whether no stream is open on t.
func (t *tunnel) idle() bool { return t.streams.Load() == 0 && t.ys.NumStreams() == 0 }

type tunnelKey struct{}

// tunnelOf returns the tunnel an inbound request came over, or nil.
func tunnelOf(ctx context.Context) *tunnel {
	t, _ := ctx.Value(tunnelKey{}).(*tunnel)
	return t
}

// open opens a stream on a tunnel out for one HTTP exchange.
func (t *tunnel) open() (net.Conn, error) {
	return openOn(t.ys, &t.streams, t.self, t.hub)
}

// bufConn is a connection whose first bytes were read into r already.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

// Read reads what r holds first, then the connection.
func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// writeConnect asks the hub at the other end of conn for a tunnel to the
// hub with ID id, which passed hops hubs so far.
func writeConnect(conn io.Writer, id string, hops int) error {
	_, err := fmt.Fprintf(conn, "CONNECT %s%s HTTP/1.1\r\nHost: %s%s\r\n%s: %d\r\n\r\n",
		id, tunnelSuffix, id, tunnelSuffix, HeaderHops, hops)
	return err
}

// parseConnect reads the hub ID and the hops of a CONNECT for a tunnel.
func parseConnect(r *http.Request) (id string, hops int, ok bool) {
	id, ok = strings.CutSuffix(r.Host, tunnelSuffix)
	if !ok || !idPattern.MatchString(id) {
		return "", 0, false
	}
	hops, err := strconv.Atoi(r.Header.Get(HeaderHops))
	if err != nil || hops < 1 {
		return "", 0, false
	}
	return id, hops, true
}

// tunnelTo returns the tunnel to the hub with ID id, called hub, and
// opens one through the neighbour next when there is none. Requests
// that need it at the same time wait for one opening.
func (n *Node) tunnelTo(ctx context.Context, id, hub, next string) (*tunnel, error) {
	for {
		n.tmu.Lock()
		if n.tclosed {
			n.tmu.Unlock()
			return nil, unreachable(hub)
		}
		if t := n.tunnelsOut[id]; t != nil && !t.ys.IsClosed() {
			n.tmu.Unlock()
			return t, nil
		}
		if wait := n.tunnelDialing[id]; wait != nil {
			n.tmu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		done := make(chan struct{})
		n.tunnelDialing[id] = done
		n.tmu.Unlock()

		t, err := n.openTunnel(ctx, id, hub, next)
		n.tmu.Lock()
		delete(n.tunnelDialing, id)
		if err == nil {
			if n.tclosed {
				err = unreachable(hub)
			} else {
				n.tunnelsOut[id] = t
			}
		}
		n.tmu.Unlock()
		close(done)
		if err != nil {
			if t != nil {
				t.ys.Close()
			}
			return nil, err
		}
		if !n.spawn(t.watch) || !n.spawn(t.acceptNone) {
			t.ys.Close()
			return nil, unreachable(hub)
		}
		return t, nil
	}
}

// openTunnel opens a tunnel to the hub with ID id, called hub, through
// the neighbour next.
func (n *Node) openTunnel(ctx context.Context, id, hub, next string) (*tunnel, error) {
	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	conn, err := n.openStream(hctx, next)
	if err != nil {
		return nil, err
	}
	t, err := n.startTunnel(hctx, conn, id, hub, next)
	if err != nil {
		conn.Close()
	}
	return t, err
}

// startTunnel asks for a tunnel to the hub with ID id, called hub, on
// conn, a stream to the neighbour next, and runs the handshake with that
// hub over it. Before it says anything, the hub at the end must show the
// key of id: a hub on the way that answers itself fails the handshake. A
// hub on the way that refuses gives its *Error; one at the end that
// refuses, or that has another key, is forbidden. On failure the caller
// closes conn.
func (n *Node) startTunnel(ctx context.Context, conn net.Conn, id, hub, next string) (*tunnel, error) {
	n.mu.Lock()
	key, self := n.key, n.self
	n.mu.Unlock()
	if key == nil {
		return nil, unreachable(hub)
	}
	br, err := askTunnel(ctx, conn, id, hub)
	if err != nil {
		return nil, err
	}
	raw := &bufConn{Conn: conn, r: br}
	hello := helloLine{Name: self.Name, Proto: int(n.protoVersion.Load()), Version: n.opts.Version}
	tc, p, err := dialHandshake(ctx, raw, key, id, hello)
	if err != nil {
		var w *wrongIDError
		var re *refusedError
		switch {
		case errors.As(err, &w):
			return nil, forbidden(hub, fmt.Sprintf("the hub that answered for %s through %s is not hub %s: %s", hub, next, config.ShortHubID(id), w))
		case errors.As(err, &re):
			return nil, forbidden(hub, re.msg)
		}
		n.log.Debug("mesh: tunnel not opened", "hub", hub, "id", id, "via", next, "err", err)
		return nil, unreachable(hub)
	}
	ys, err := yamux.Client(tc, yamuxConfig())
	if err != nil {
		tc.Close()
		return nil, unreachable(hub)
	}
	return &tunnel{n: n, id: id, hub: p.Name, self: self.Name, out: true, ys: ys}, nil
}

// askTunnel sends the CONNECT for a tunnel to id on conn and reads the
// answer, within ctx. A refusal on the way comes back as the *Error it
// names. It returns the reader the answer was read with: it may hold
// the first bytes of the tunnel.
func askTunnel(ctx context.Context, conn net.Conn, id, hub string) (*bufio.Reader, error) {
	defer withDeadline(ctx, conn)()
	if err := writeConnect(conn, id, 1); err != nil {
		return nil, unreachable(hub)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return nil, unreachable(hub)
	}
	if resp.StatusCode == http.StatusOK {
		return br, nil
	}
	defer resp.Body.Close()
	var e struct{ Error, Code string }
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxTunnelAnswer))
	if json.Unmarshal(b, &e) != nil || e.Code == "" {
		return nil, unreachable(hub)
	}
	return nil, &Error{Code: printable(e.Code, 32), Hub: hub, Msg: printable(e.Error, maxReasonText)}
}

// watch follows a tunnel until it closes, and forgets it then. A tunnel
// out with no stream of this hub open for tunnelIdle is closed; a tunnel
// in with no stream open for twice that, so that the hub that opened it
// normally closes it first, and a hub that opens tunnels only to hold
// them keeps none.
func (t *tunnel) watch() {
	n := t.n
	tick := time.NewTicker(tunnelIdle / 2)
	defer tick.Stop()
	idle, after := 0, 4
	if t.out {
		after = 2
	}
	for {
		select {
		case <-t.ys.CloseChan():
			n.tmu.Lock()
			if t.out && n.tunnelsOut[t.id] == t {
				delete(n.tunnelsOut, t.id)
			}
			if !t.out && n.tunnelsIn[t.id] == t {
				delete(n.tunnelsIn, t.id)
			}
			n.tmu.Unlock()
			if t.srv != nil {
				t.srv.Close()
			}
			return
		case <-tick.C:
			// On a tunnel out, only this hub's own streams count: the
			// other end cannot keep it open (acceptNone).
			busy := t.streams.Load() > 0
			if !t.out {
				busy = !t.idle()
			}
			if busy {
				idle = 0
				continue
			}
			if idle++; idle >= after && t.forgetIfIdle() {
				t.ys.Close()
			}
		}
	}
}

// forgetIfIdle takes t out of its map when no stream of this hub is open
// on it, so that a request looking for a tunnel now opens a new one
// rather than get t as it closes, and reports whether it did. A request
// that got t just before opens its stream on a closed tunnel, and
// dialHub tries once more.
func (t *tunnel) forgetIfIdle() bool {
	n := t.n
	n.tmu.Lock()
	defer n.tmu.Unlock()
	if t.out && t.streams.Load() > 0 || !t.out && !t.idle() {
		return false
	}
	m := n.tunnelsIn
	if t.out {
		m = n.tunnelsOut
	}
	if m[t.id] == t {
		delete(m, t.id)
	}
	return true
}

// acceptNone resets every stream the hub at the other end of a tunnel
// out opens: a tunnel carries the requests of the hub that opened it
// only, and the other end must not hold memory here, nor keep the tunnel
// open, with streams nobody reads.
func (t *tunnel) acceptNone() {
	for {
		st, err := t.ys.AcceptStream()
		if err != nil {
			return
		}
		st.Close()
	}
}

// admitLocked decides whether a tunnel in from the hub with ID id,
// brought by the neighbour with ID via, may be kept. Its own older tunnel
// counts for nothing, as the new one replaces it. Past maxTunnelsPerLink
// tunnels brought by via, the one of them without a stream for longest
// is to be closed for it; past maxTunnelsIn tunnels, the one of all. It
// returns that tunnel, and false when none is without a stream. n.tmu is
// held.
func (n *Node) admitLocked(id, via string) (evict *tunnel, ok bool) {
	old := n.tunnelsIn[id]
	total, fromVia := 0, 0
	for _, t := range n.tunnelsIn {
		if t == old {
			continue
		}
		total++
		if t.via == via {
			fromVia++
		}
	}
	var match func(t *tunnel) bool
	switch {
	case fromVia >= maxTunnelsPerLink:
		match = func(t *tunnel) bool { return t != old && t.via == via }
	case total >= maxTunnelsIn:
		match = func(t *tunnel) bool { return t != old }
	default:
		return nil, true
	}
	for _, t := range n.tunnelsIn {
		if match(t) && t.idle() && (evict == nil || t.used.Load() < evict.used.Load()) {
			evict = t
		}
	}
	return evict, evict != nil
}

// liveTunnel reports whether t is the tunnel in from its hub now.
func (n *Node) liveTunnel(t *tunnel) bool {
	n.tmu.Lock()
	defer n.tmu.Unlock()
	return n.tunnelsIn[t.id] == t
}

// relay serves a CONNECT that the neighbour of s sent: a tunnel for the
// hub with the ID it names. A tunnel for this hub ends here
// (serveTunnel). One for another hub goes on to the next hop for that ID,
// with a stream of the link to it, and this hub then pipes the bytes both
// ways and looks at none of them. A relay needs no rights on either end:
// what goes through is between them. It refuses a malformed request, a
// tunnel that has passed MaxPath hubs with the next one, one for a hub it
// has no route to, and one whose next hop is the neighbour it came from;
// a link with maxStreams open is busy, and so is one that carries
// maxRelayed tunnels of that neighbour already.
func (n *Node) relay(w http.ResponseWriter, r *http.Request, s *session) {
	id, hops, ok := parseConnect(r)
	if !ok {
		n.refuseTunnel(w, s, "", forbidden("", "a malformed tunnel request"))
		return
	}
	self := n.selfPeer()
	if id == self.ID {
		n.serveTunnel(w, r, s, hops)
		return
	}
	shown := "ID " + config.ShortHubID(id)
	if hops+2 > MaxPath {
		n.refuseTunnel(w, s, id, &Error{Code: "mesh_loop", Hub: shown, Msg: fmt.Sprintf("a tunnel to hub %s would pass more than %d hubs", shown, MaxPath)})
		return
	}
	next, _, err := n.table.lookupID(id)
	if err != nil {
		n.refuseTunnel(w, s, id, &Error{Code: "mesh_unreachable", Hub: shown, Msg: fmt.Sprintf("%s has no route to hub %s", self.Name, shown)})
		return
	}
	if next == s.hub {
		n.refuseTunnel(w, s, id, &Error{Code: "mesh_loop", Hub: shown, Msg: fmt.Sprintf("%s reaches hub %s through %s, which asked for the tunnel", self.Name, shown, s.hub)})
		return
	}
	k := relayKey{from: s.id, to: next}
	n.tmu.Lock()
	if n.relayed[k] >= maxRelayed() {
		n.tmu.Unlock()
		n.refuseTunnel(w, s, id, &Error{Code: "mesh_busy", Hub: shown, Msg: fmt.Sprintf("%s passes on as many tunnels of %s to %s as it may", self.Name, s.hub, next)})
		return
	}
	n.relayed[k]++
	n.tmu.Unlock()
	defer func() {
		n.tmu.Lock()
		if n.relayed[k]--; n.relayed[k] <= 0 {
			delete(n.relayed, k)
		}
		n.tmu.Unlock()
	}()
	conn, err := n.openStream(r.Context(), next)
	if err != nil {
		writeMeshErr(w, next, err)
		return
	}
	if err := writeConnect(conn, id, hops+1); err != nil {
		conn.Close()
		writeMeshErr(w, next, unreachable(next))
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		conn.Close()
		writeMeshErr(w, "", unreachable(shown))
		return
	}
	in, brw, err := hj.Hijack()
	if err != nil {
		conn.Close()
		return
	}
	// The answer of the next hop, and then the tunnel, pass as they are.
	pipe(&bufConn{Conn: in, r: brw.Reader}, conn)
}

// refuseTunnel answers a CONNECT from the neighbour of s with e, and
// records the refusal in the activity log, once in a while per neighbour
// and hub.
func (n *Node) refuseTunnel(w http.ResponseWriter, s *session, id string, e *Error) {
	n.noteTunnelRefused(s.hub, id, e.Msg)
	writeMeshErr(w, e.Hub, e)
}

// noteTunnelRefused records in the activity log that a tunnel of the
// neighbour was refused, at most once per neighbour and key in
// refusalWindow, with the number left out since.
func (n *Node) noteTunnelRefused(neighbour, key, why string) {
	if more, log := n.refusals.note(neighbour, key+" "+why); log {
		detail := fmt.Sprintf("tunnel from %s refused: %s", neighbour, why)
		if more > 0 {
			detail += fmt.Sprintf(" (%d more refused since the last entry)", more)
		}
		n.emit("tunnel_refused", neighbour, detail)
	}
}

// pipe copies a to b and b to a until either side ends, then closes
// both.
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyOne := func(dst, src net.Conn) {
		buf := transitBuffers.Get()
		io.CopyBuffer(dst, src, buf)
		transitBuffers.Put(buf)
		a.Close()
		b.Close()
		done <- struct{}{}
	}
	go copyOne(b, a)
	go copyOne(a, b)
	<-done
	<-done
}

// serveTunnel ends a tunnel that the neighbour of s brought here: this
// hub answers the CONNECT, and the two ends run the link handshake. The
// hub at the other end is taken when it is not this hub, nor the
// neighbour itself (which has its link), nor ignored here; when its name
// is valid and not this hub's, it speaks this protocol, and this hub
// has a route to its ID. It is shown by the name of that route, not the
// one it presented. Each hub has at most one tunnel here, and a new one
// replaces the older; past the limits, a new one takes the place of the
// one idle longest, and is refused when every one carries streams
// (admitLocked). On a race the limits are checked again as the tunnel
// is kept.
func (n *Node) serveTunnel(w http.ResponseWriter, r *http.Request, s *session, hops int) {
	if hops+1 > MaxPath {
		n.refuseTunnel(w, s, "", &Error{Code: "mesh_loop", Msg: fmt.Sprintf("a tunnel passed more than %d hubs", MaxPath)})
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeMeshErr(w, "", unreachable(n.Self()))
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
		conn.Close()
		return
	}
	n.mu.Lock()
	key, self, ignored := n.key, n.self, n.ignored
	n.mu.Unlock()
	proto := int(n.protoVersion.Load())
	hello := helloLine{Name: self.Name, Proto: proto, Version: n.opts.Version}
	var routeName string
	decide := func(p peer) decision {
		refused := func(why string) decision { return decision{resultRefused, why} }
		switch {
		case p.ID == self.ID:
			return refused("it has this hub's ID")
		case p.ID == s.id:
			return refused("it links here directly")
		case config.CheckHubName(p.Name) != nil:
			return refused("a malformed name")
		case p.Name == self.Name:
			return refused("it has this hub's name")
		case p.Proto != proto:
			return refused(fmt.Sprintf("another mesh protocol (%d)", p.Proto))
		case ignored[p.ID]:
			return refused("this hub does not accept links from it")
		}
		_, r, err := n.table.lookupID(p.ID)
		if err != nil {
			return refused("this hub has no route to it")
		}
		if r.Hub == self.Name {
			return refused("its routes give it this hub's name")
		}
		routeName = r.Hub
		n.tmu.Lock()
		defer n.tmu.Unlock()
		if _, ok := n.admitLocked(p.ID, s.id); !ok {
			return refused("too many tunnels")
		}
		return decision{Result: resultAccepted}
	}
	tc, p, err := acceptHandshake(n.ctx, &bufConn{Conn: conn, r: brw.Reader}, key, hello, decide)
	if err != nil {
		conn.Close()
		why := err.Error()
		var rf *refusal
		if errors.As(err, &rf) {
			why = rf.why
		}
		who := "a hub"
		if p.ID != "" {
			who = linkLabel(validName(p.Name), p.ID)
		}
		n.noteTunnelRefused(s.hub, p.ID, who+": "+why)
		return
	}
	ys, err := yamux.Server(tc, yamuxConfig())
	if err != nil {
		tc.Close()
		return
	}
	// The name the routes give the hub, which its own routes said; the
	// one it presented is only its word.
	t := &tunnel{n: n, id: p.ID, hub: routeName, self: self.Name, ys: ys, via: s.id}
	t.used.Store(time.Now().UnixNano())
	t.srv = &http.Server{
		Handler: n.inboundHandler(),
		ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
			return context.WithValue(ctx, tunnelKey{}, t)
		},
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(n.log.Handler(), slog.LevelDebug),
	}
	t.srv.SetKeepAlivesEnabled(false)
	n.tmu.Lock()
	if n.tclosed {
		n.tmu.Unlock()
		ys.Close()
		return
	}
	evict, ok := n.admitLocked(p.ID, s.id)
	if !ok {
		n.tmu.Unlock()
		ys.Close()
		n.noteTunnelRefused(s.hub, p.ID, linkLabel(routeName, p.ID)+": too many tunnels")
		return
	}
	if evict != nil {
		delete(n.tunnelsIn, evict.id)
	}
	old := n.tunnelsIn[p.ID]
	n.tunnelsIn[p.ID] = t
	n.tmu.Unlock()
	for _, c := range []*tunnel{old, evict} {
		if c != nil {
			c.ys.Close()
		}
	}
	if evict != nil {
		n.log.Debug("mesh: idle tunnel closed for another", "closed", evict.id, "for", p.ID, "via", s.hub)
	}
	listener := streamListener{ys: ys, count: &t.streams, local: self.Name, remote: t.hub, used: &t.used}
	if !n.spawn(t.watch) || !n.spawn(func() { t.srv.Serve(listener) }) {
		ys.Close()
	}
}

// closeTunnels closes every tunnel for which match is true, out and in.
func (n *Node) closeTunnels(match func(t *tunnel) bool) {
	n.tmu.Lock()
	var ts []*tunnel
	for _, m := range []map[string]*tunnel{n.tunnelsOut, n.tunnelsIn} {
		for _, t := range m {
			if match(t) {
				ts = append(ts, t)
			}
		}
	}
	n.tmu.Unlock()
	for _, t := range ts {
		t.ys.Close()
	}
}
