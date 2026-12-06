package mesh

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// Proto is the version of the mesh protocol: the handshake, the control
// stream and the requests carried on the other streams. Hubs of
// different versions do not link. Version 4 carries the requests for a
// hub that is not a neighbour through an end-to-end tunnel, so the hub
// a request comes from is always the one whose key a handshake proved;
// version 3 had the hubs in between say which hub a request came from;
// version 2 named a user and its hub's name; version 1 had shared
// secrets.
const Proto = 4

// LinkPath is the path of the request that opens a link.
const LinkPath = "/mesh/v1/link"

// maxStreams is the most streams open at once on one link in each
// direction. Tests lower it.
var maxStreams = 256

const (
	// wsReadLimit is the largest WebSocket message a link takes.
	wsReadLimit = 64 << 10
	// maxControlLine is the longest control stream message.
	maxControlLine = 256 << 10
	// helloTimeout bounds the wait for the control stream and its hello.
	helloTimeout = 10 * time.Second
	// stableAfter is how long a link must stay up for its end to count
	// as a link that worked: one that ends sooner is a failed attempt,
	// and the next dial waits longer.
	stableAfter = 5 * time.Second
	// refusedCloseDelay is how long a link refused after its hellos
	// stays open, so the other side reads why before it closes.
	refusedCloseDelay = time.Second
	// controlWriteTimeout bounds one control stream write;
	// closeWriteTimeout the farewell sent before a link is closed.
	controlWriteTimeout = 30 * time.Second
	closeWriteTimeout   = time.Second
)

// beforeRegister, when set, runs on every session just before it is
// registered. Tests use it to end a session at that moment.
var beforeRegister func(*session)

// errDuplicate says a second link to the same hub was closed in favour of
// the first.
var errDuplicate = errors.New("duplicate link")

// errStopped says the node was closed.
var errStopped = errors.New("the mesh is stopped")

// refusedError is a link that one side refused, with the reason: the
// link is off there, another protocol, a name it may not have. It shows
// as the link's state "refused".
type refusedError struct{ msg string }

// Error returns the reason.
func (e *refusedError) Error() string { return e.msg }

// nameTakenError is a link refused here because another linked hub
// already presents its name. register records it on the link.
type nameTakenError struct{ name string }

// Error names the name.
func (e *nameTakenError) Error() string {
	return "two linked hubs present the name " + e.name
}

// yamuxConfig is the stream multiplexer's configuration of every link.
func yamuxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.AcceptBacklog = 256
	c.EnableKeepAlive = true
	c.KeepAliveInterval = 15 * time.Second
	c.ConnectionWriteTimeout = 30 * time.Second
	c.MaxStreamWindowSize = 256 << 10
	c.StreamOpenTimeout = 5 * time.Second
	c.LogOutput = io.Discard
	c.Logger = nil
	return c
}

// Addr is the address of a hub at the other end of a stream. It is no IP
// address, so a request that came over the mesh is never taken for one
// from this machine (auth.IsLocal).
type Addr struct{ Hub string }

// Network returns "mesh".
func (a Addr) Network() string { return "mesh" }

// String returns the hub's name.
func (a Addr) String() string { return a.Hub }

type neighbourKey struct{}

// sessionOf returns the link an inbound request came over, or nil.
func sessionOf(ctx context.Context) *session {
	s, _ := ctx.Value(neighbourKey{}).(*session)
	return s
}

// neighbourOf returns the name of the neighbour an inbound request came
// from.
func neighbourOf(ctx context.Context) string {
	if s := sessionOf(ctx); s != nil {
		return s.hub
	}
	return ""
}

// Control stream messages. Each is one JSON line.
type (
	helloMsg struct {
		Type    string `json:"type"`
		Hub     string `json:"hub"`
		ID      string `json:"id"`
		Proto   int    `json:"proto"`
		Version string `json:"version"`
	}
	routesMsg struct {
		Type   string  `json:"type"`
		Full   bool    `json:"full"`
		Routes []Route `json:"routes"`
	}
	withdrawMsg struct {
		Type string   `json:"type"`
		Hubs []string `json:"hubs"`
	}
	// closeMsg says why a link closes; Refused marks a link the sender
	// refused, which the other side then shows as refused.
	closeMsg struct {
		Type    string `json:"type"`
		Reason  string `json:"reason"`
		Refused bool   `json:"refused,omitempty"`
	}
	// controlMsg is any control message, as read.
	controlMsg struct {
		Type    string   `json:"type"`
		Hub     string   `json:"hub"`
		ID      string   `json:"id"`
		Proto   int      `json:"proto"`
		Version string   `json:"version"`
		Full    bool     `json:"full"`
		Routes  []Route  `json:"routes"`
		Hubs    []string `json:"hubs"`
		Reason  string   `json:"reason"`
		Refused bool     `json:"refused"`
	}
)

// session is one live link to a neighbour: a yamux session over TLS over
// a WebSocket.
type session struct {
	n      *Node
	id     string // the neighbour's hub ID, from its key
	hub    string // the neighbour's name, as it presented it
	gen    int    // the link configuration it was made for
	dialed bool   // this hub dialed it
	// dialerID is the ID of the hub that dialed: when two links to one
	// hub come up, the one dialed by the lower ID stays.
	dialerID string
	from     string // the address dialed, or the address it came from
	webPort  int    // the web port the neighbour presented; 0 for none
	version  string // the neighbour's benchhub version
	self     peer

	ys   *yamux.Session
	ctrl *yamux.Stream
	scan *bufio.Scanner
	srv  *http.Server
	wmu  sync.Mutex // control stream writes

	opened, accepted atomic.Int64

	kick     chan struct{}
	wantFull atomic.Bool
	last     []Route // what the neighbour was last sent; the writer's own
	lastGen  uint64  // the table's generation of last; the writer's own

	reasonMu sync.Mutex
	reason   string
	// refused is set when the other hub closed the link because it
	// refused it.
	refused atomic.Bool
	// up is when the session was registered; zero if it never was.
	up   time.Time
	done chan struct{} // closed once the session has ended
}

// setReason keeps the first reason the session closes for.
func (s *session) setReason(reason string) {
	s.reasonMu.Lock()
	defer s.reasonMu.Unlock()
	if s.reason == "" {
		s.reason = reason
	}
}

func (s *session) reasonText() string {
	s.reasonMu.Lock()
	defer s.reasonMu.Unlock()
	if s.reason == "" {
		return "connection lost"
	}
	return s.reason
}

// close ends the session. Closing the WebSocket below may wait for the
// other side, so it runs on its own.
func (s *session) close(reason string) {
	s.setReason(reason)
	go s.ys.Close()
}

// write sends one control message.
func (s *session) write(v any, timeout time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.ctrl.SetWriteDeadline(time.Now().Add(timeout))
	_, err = s.ctrl.Write(append(b, '\n'))
	return err
}

// farewell tells the neighbour why the link closes, then closes it. When
// a write is under way the farewell is skipped rather than waited for.
func (s *session) farewell(reason string) {
	s.setReason(reason)
	if s.wmu.TryLock() {
		b, _ := json.Marshal(closeMsg{Type: "close", Reason: reason})
		s.ctrl.SetWriteDeadline(time.Now().Add(closeWriteTimeout))
		s.ctrl.Write(append(b, '\n'))
		s.wmu.Unlock()
	}
	s.close(reason)
}

// refuse tells the neighbour that this hub refused the link, and why,
// and closes it a moment later: the neighbour reads the reason only once
// it has registered its side.
func (s *session) refuse(reason string) {
	s.setReason(reason)
	if s.wmu.TryLock() {
		b, _ := json.Marshal(closeMsg{Type: "close", Reason: reason, Refused: true})
		s.ctrl.SetWriteDeadline(time.Now().Add(closeWriteTimeout))
		s.ctrl.Write(append(b, '\n'))
		s.wmu.Unlock()
	}
	time.AfterFunc(refusedCloseDelay, func() { s.close(reason) })
}

// kickNow asks the writer to send what changed, or the full table.
func (s *session) kickNow(full bool) {
	if full {
		s.wantFull.Store(true)
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// writer sends route changes to the neighbour when kicked.
func (s *session) writer() {
	for {
		select {
		case <-s.kick:
		case <-s.ys.CloseChan():
			return
		}
		full := s.wantFull.Swap(false)
		since := s.lastGen
		if full || s.last == nil {
			since = 0
		}
		cur, gen, changed := s.n.table.announceSince(s.hub, since)
		if !changed {
			continue
		}
		msg, ok := routesUpdate(s.last, cur, full)
		if !ok {
			s.lastGen = gen
			continue
		}
		if err := s.write(msg, controlWriteTimeout); err != nil {
			s.close("control stream: " + err.Error())
			return
		}
		s.last, s.lastGen = cur, gen
	}
}

// routesUpdate is the message that brings a neighbour from old to cur: a
// withdraw when all that changed is hubs with no route left, else the
// full table. ok is false when nothing changed and full is not asked.
func routesUpdate(old, cur []Route, full bool) (msg any, ok bool) {
	if !full {
		was, now := keyed(old), keyed(cur)
		if old != nil && maps2Equal(was, now) {
			return nil, false
		}
		if gone, only := onlyRemovals(was, now); only && old != nil {
			return withdrawMsg{Type: "withdraw", Hubs: gone}, true
		}
	}
	if cur == nil {
		cur = []Route{}
	}
	return routesMsg{Type: "routes", Full: true, Routes: cur}, true
}

// keyed maps routes by hub and ID to their JSON, to compare them.
func keyed(rs []Route) map[ribKey]string {
	m := make(map[ribKey]string, len(rs))
	for _, r := range rs {
		b, _ := json.Marshal(r)
		m[ribKey{r.Hub, r.ID}] = string(b)
	}
	return m
}

func maps2Equal(a, b map[ribKey]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// onlyRemovals reports whether now is was with some hubs removed
// entirely, and which.
func onlyRemovals(was, now map[ribKey]string) ([]string, bool) {
	left := map[string]bool{}
	for k, v := range now {
		if w, ok := was[k]; !ok || w != v {
			return nil, false
		}
		left[k.hub] = true
	}
	var gone []string
	for k := range was {
		if _, ok := now[k]; ok {
			continue
		}
		if left[k.hub] {
			return nil, false
		}
		if !slices.Contains(gone, k.hub) {
			gone = append(gone, k.hub)
		}
	}
	slices.Sort(gone)
	return gone, len(gone) > 0
}

// reader applies what the neighbour sends on the control stream.
func (s *session) reader() {
	for s.scan.Scan() {
		var m controlMsg
		if err := json.Unmarshal(s.scan.Bytes(), &m); err != nil {
			s.close("a malformed control message")
			return
		}
		switch m.Type {
		case "routes":
			if dropped, ok := s.n.learn(s, m.Routes, m.Full); ok && dropped > 0 {
				s.n.log.Debug("mesh: dropped routes", "from", s.hub, "count", dropped)
			}
		case "withdraw":
			s.n.withdraw(s, m.Hubs)
		case "close":
			if m.Refused {
				s.refused.Store(true)
				s.close(s.hub + " refused the link: " + printable(m.Reason, maxReasonText))
				return
			}
			s.close("closed by " + s.hub + ": " + printable(m.Reason, 200))
			return
		}
	}
	reason := "connection lost"
	if err := s.scan.Err(); err != nil && !s.ys.IsClosed() {
		reason = "control stream: " + err.Error()
	}
	s.close(reason)
}

// streamConn is one stream of a link, as a net.Conn whose addresses name
// the hubs.
type streamConn struct {
	*yamux.Stream
	local, remote Addr
	once          sync.Once
	release       func()
}

// LocalAddr names this hub.
func (c *streamConn) LocalAddr() net.Addr { return c.local }

// RemoteAddr names the neighbour.
func (c *streamConn) RemoteAddr() net.Addr { return c.remote }

// Read reads from the stream. Once the other end has closed it, writes
// fail at once: nobody would open the window again, and a writer would
// wait for ever.
func (c *streamConn) Read(p []byte) (int, error) {
	n, err := c.Stream.Read(p)
	if errors.Is(err, io.EOF) {
		c.Stream.SetWriteDeadline(time.Unix(1, 0))
	}
	return n, err
}

// Close closes the stream and frees its place in the link's limit.
func (c *streamConn) Close() error {
	err := c.Stream.Close()
	c.once.Do(c.release)
	return err
}

// streamListener hands the streams the other end of a link or a tunnel
// opens to the HTTP server that serves them. Streams past maxStreams are
// closed at once.
type streamListener struct {
	ys *yamux.Session
	// count is the number of streams accepted and not yet closed.
	count *atomic.Int64
	// local and remote name this hub and the hub at the other end.
	local, remote string
	// used, when set, gets the time in Unix nanoseconds whenever a
	// stream is accepted or closed: how long a tunnel was idle.
	used *atomic.Int64
}

// Accept returns the next stream the other end opened.
func (l streamListener) Accept() (net.Conn, error) {
	for {
		st, err := l.ys.AcceptStream()
		if err != nil {
			// Not wrapped: http.Server would retry an error that says
			// it is temporary, for ever.
			return nil, fmt.Errorf("the link to %s closed: %v", l.remote, err)
		}
		if l.count.Add(1) > int64(maxStreams) {
			l.count.Add(-1)
			st.Close()
			continue
		}
		count, used := l.count, l.used
		if used != nil {
			used.Store(time.Now().UnixNano())
		}
		return &streamConn{
			Stream: st,
			local:  Addr{Hub: l.local},
			remote: Addr{Hub: l.remote},
			release: func() {
				count.Add(-1)
				if used != nil {
					used.Store(time.Now().UnixNano())
				}
			},
		}, nil
	}
}

// Close does nothing: the streams end with the session.
func (l streamListener) Close() error { return nil }

// Addr names this hub.
func (l streamListener) Addr() net.Addr { return Addr{Hub: l.local} }

// openOn opens a stream on ys for one HTTP exchange or one tunnel, as
// long as fewer than maxStreams counted by count are open. It fails with
// mesh_busy for hub when they are, and mesh_unreachable when ys is
// closed.
func openOn(ys *yamux.Session, count *atomic.Int64, local, hub string) (net.Conn, error) {
	if count.Add(1) > int64(maxStreams) {
		count.Add(-1)
		return nil, busy(hub)
	}
	st, err := ys.OpenStream()
	if err != nil {
		count.Add(-1)
		return nil, unreachable(hub)
	}
	return &streamConn{
		Stream:  st,
		local:   Addr{Hub: local},
		remote:  Addr{Hub: hub},
		release: func() { count.Add(-1) },
	}, nil
}

// openStream opens a stream to the neighbour, for one HTTP exchange or
// one tunnel. It fails with mesh_unreachable when there is no link to
// it, and mesh_busy when the link has maxStreams open.
func (n *Node) openStream(ctx context.Context, neighbour string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := n.current(neighbour)
	if s == nil {
		return nil, unreachable(neighbour)
	}
	return openOn(s.ys, &s.opened, s.self.Name, neighbour)
}

// dial opens a link to the hub with the ID id at address, and registers
// it. Before that the other hub must show the key of id: a hub with
// another key at that address gets no hello. A pending or refused answer
// keeps the name the other hub presented on the link.
func (n *Node) dial(ctx context.Context, id, address string, gen int) (*session, error) {
	n.mu.Lock()
	key, self := n.key, n.self
	n.mu.Unlock()
	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	c, _, err := websocket.Dial(hctx, "ws://"+address+LinkPath, &websocket.DialOptions{
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w", address, err)
	}
	raw := websocket.NetConn(n.ctx, c, websocket.MessageBinary)
	c.SetReadLimit(wsReadLimit)
	host, _, _ := net.SplitHostPort(address)
	hello := helloLine{Name: self.Name, WebPort: n.presentedPort(host), Proto: int(n.protoVersion.Load()), Version: n.opts.Version}
	tc, p, err := dialHandshake(hctx, raw, key, id, hello)
	if err != nil {
		raw.Close()
		n.notePeerName(id, gen, p.Name)
		var w *wrongIDError
		switch {
		case errors.As(err, &w):
			w.at = address
			return nil, w
		case websocket.CloseStatus(err) == websocket.StatusPolicyViolation:
			return nil, fmt.Errorf("the hub at %s turned the link away before its handshake: it is in no mesh, or too many handshakes from this address failed", address)
		}
		return nil, err
	}
	if p.Name == self.Name {
		tc.Close()
		return nil, &refusedError{fmt.Sprintf("the hub at %s presents this hub's name, %s", address, p.Name)}
	}
	return n.startSession(tc, p, self, true, gen, address)
}

// notePeerName keeps the name the hub of a link presented, when it is a
// valid one, so the link shows it before the link comes up.
func (n *Node) notePeerName(id string, gen int, name string) {
	if name == "" {
		return
	}
	n.mu.Lock()
	if ls := n.links[id]; ls != nil && ls.gen == gen {
		ls.name = name
	}
	n.mu.Unlock()
}

// Accept serves GET /mesh/v1/link: another hub opens a link. The TLS
// handshake shows the other hub's key, and so its ID; a hub with no link
// here is answered pending, and gets no session. A refusal is recorded
// in the activity log with the address and, once known, the hub's name
// and ID. Handshakes are throttled like password logins: each one waits
// for its turn first, and a failure from an address delays the next.
func (n *Node) Accept(w http.ResponseWriter, r *http.Request) {
	if n.ctx.Err() != nil {
		http.Error(w, errStopped.Error(), http.StatusServiceUnavailable)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	from := r.RemoteAddr
	if host, _, err := net.SplitHostPort(from); err == nil {
		from = host
	}
	n.mu.Lock()
	key, self := n.key, n.self
	n.mu.Unlock()
	refuse := func(p peer, why string) {
		// Closing waits for the other side's close, so it comes last.
		defer c.Close(websocket.StatusPolicyViolation, "refused")
		who, key := "", "address "+from
		if p.ID != "" {
			who = fmt.Sprintf(" (%s, ID %s)", orOtherHub(p.Name), config.ShortHubID(p.ID))
			key = p.ID
		}
		// Said once a while per hub and reason: a refused hub keeps
		// trying, with backoff, and each attempt is refused alike.
		more, log := n.handshakeRefusals.note(key, why)
		if !log {
			return
		}
		detail := fmt.Sprintf("handshake refused from %s%s: %s", from, who, why)
		if more > 0 {
			detail += fmt.Sprintf(" (%d more refused since the last entry)", more)
		}
		n.emit("handshake_refused", p.Name, detail)
	}
	if key == nil || self.Name == "" {
		refuse(peer{}, "this hub is in no mesh")
		return
	}
	done := func(auth.LinkResult) {}
	if n.opts.Auth != nil {
		d, err := n.opts.Auth.LinkTurn(from, "")
		if err != nil {
			refuse(peer{}, "too many failed handshakes")
			return
		}
		done = d
	}
	raw := websocket.NetConn(n.ctx, c, websocket.MessageBinary)
	c.SetReadLimit(wsReadLimit)
	proto := int(n.protoVersion.Load())
	hello := helloLine{Name: self.Name, WebPort: n.presentedPort(from), Proto: proto, Version: n.opts.Version}
	var gen int
	var linked bool
	decide := func(p peer) decision {
		n.mu.Lock()
		defer n.mu.Unlock()
		// Noted before deciding: a linked hub refused for its name or
		// protocol shows that on its link too.
		if ls := n.links[p.ID]; ls != nil {
			gen, linked = ls.gen, true
		}
		return decideLink(peer{Name: self.Name, ID: self.ID, Proto: proto}, p,
			func(id string) bool { return n.ignored[id] },
			func(id string) (off, ok bool) {
				ls := n.links[id]
				if ls == nil {
					return false, false
				}
				return ls.cfg.Off, true
			})
	}
	tc, p, err := acceptHandshake(n.ctx, raw, key, hello, decide)
	if err != nil {
		if errors.Is(err, errPending) {
			// A new request counts as a failed handshake, so a flood of
			// new keys from one address slows down; a hub asking again
			// while its request waits for an admin does not.
			if n.noteRequest(p, from) {
				done(auth.LinkUncounted)
			} else {
				done(auth.LinkFailed)
			}
			// Last: closing waits for the other side's close.
			raw.Close()
			return
		}
		done(auth.LinkFailed)
		why := err.Error()
		var rf *refusal
		if errors.As(err, &rf) {
			why = rf.why
		}
		if linked {
			n.refusedHere(p.ID, gen, p.Name, "this hub refused it: "+why)
		}
		refuse(p, why)
		return
	}
	done(auth.LinkSucceeded)
	if _, err := n.startSession(tc, p, self, false, gen, from); err != nil {
		n.log.Debug("mesh: link not set up", "hub", p.Name, "id", p.ID, "from", from, "err", err)
	}
}

// refusedHere shows on the link to id that this hub refused its hub, as
// long as the link has no session and is not off, with the name the hub
// presented when it is valid.
func (n *Node) refusedHere(id string, gen int, name, msg string) {
	n.mu.Lock()
	if ls := n.links[id]; ls != nil && ls.gen == gen && ls.sess == nil && !ls.cfg.Off {
		n.setStateLocked(ls, "refused", msg)
		if name != "" {
			ls.name = name
		}
	}
	n.mu.Unlock()
}

// startSession runs yamux over an authenticated TLS connection to p,
// exchanges hellos on the control stream, and registers the link.
func (n *Node) startSession(tc *tls.Conn, p, self peer, dialed bool, gen int, from string) (*session, error) {
	var ys *yamux.Session
	var err error
	if dialed {
		ys, err = yamux.Client(tc, yamuxConfig())
	} else {
		ys, err = yamux.Server(tc, yamuxConfig())
	}
	if err != nil {
		tc.Close()
		return nil, err
	}
	s := &session{
		n: n, id: p.ID, hub: p.Name, gen: gen, dialed: dialed, from: from, webPort: p.WebPort, self: self,
		ys: ys, kick: make(chan struct{}, 1), done: make(chan struct{}),
	}
	s.dialerID = p.ID
	if dialed {
		s.dialerID = self.ID
	}
	s.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.inboundHandler().ServeHTTP(w, r)
		}),
		ConnContext: func(ctx context.Context, _ net.Conn) context.Context {
			return context.WithValue(ctx, neighbourKey{}, s)
		},
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(n.log.Handler(), slog.LevelDebug),
	}
	// One exchange per stream: the stream count is the request count.
	s.srv.SetKeepAlivesEnabled(false)
	if !n.spawn(func() { <-ys.CloseChan(); n.sessionEnded(s) }) {
		ys.Close()
		return nil, errStopped
	}
	fail := func(why string, err error) (*session, error) {
		s.close(why)
		return nil, err
	}
	if dialed {
		s.ctrl, err = ys.OpenStream()
	} else {
		ctx, cancel := context.WithTimeout(n.ctx, helloTimeout)
		s.ctrl, err = ys.AcceptStreamWithContext(ctx)
		cancel()
	}
	if err != nil {
		return fail("no control stream", fmt.Errorf("no control stream: %w", err))
	}
	s.scan = bufio.NewScanner(s.ctrl)
	s.scan.Buffer(make([]byte, 4<<10), maxControlLine)
	proto := int(n.protoVersion.Load())
	hello := helloMsg{Type: "hello", Hub: self.Name, ID: self.ID, Proto: proto, Version: n.opts.Version}
	if err := s.write(hello, helloTimeout); err != nil {
		return fail("no hello", fmt.Errorf("sending hello: %w", err))
	}
	s.ctrl.SetReadDeadline(time.Now().Add(helloTimeout))
	var h controlMsg
	if !s.scan.Scan() || json.Unmarshal(s.scan.Bytes(), &h) != nil || h.Type != "hello" || h.Hub != p.Name || h.ID != p.ID {
		return fail("no hello", errors.New("the other hub sent no hello"))
	}
	s.ctrl.SetReadDeadline(time.Time{})
	if h.Proto != proto {
		msg := fmt.Sprintf("the other hub speaks mesh protocol %d; this hub speaks protocol %d", h.Proto, proto)
		s.close(msg)
		return nil, &refusedError{msg}
	}
	s.version = printable(h.Version, 64)
	if beforeRegister != nil {
		beforeRegister(s)
	}
	if err := n.register(s); err != nil {
		return nil, err
	}
	return s, nil
}

// register makes s the link to its hub. When there is one already, the
// one dialed by the lower ID stays, or the newer when both were dialed
// by the same hub (it reconnected before this side saw the old one
// drop). The other is closed with reason "duplicate". A session whose
// hub presents a name another linked hub has now is refused: names
// route requests, so two neighbours of one name cannot both be up.
func (n *Node) register(s *session) error {
	n.mu.Lock()
	ls := n.links[s.id]
	if n.closed || ls == nil || ls.gen != s.gen || ls.cfg.Off || n.self.Name == "" {
		n.mu.Unlock()
		s.farewell("the link is no longer configured here")
		return errors.New("the link changed while it was set up")
	}
	old := ls.sess
	var loser *session
	if old != nil {
		if old.dialerID == s.dialerID || s.dialerID < old.dialerID {
			loser = old
		} else {
			loser = s
		}
	}
	if loser == s {
		keeper := n.dialerName(old)
		n.mu.Unlock()
		s.farewell("duplicate")
		n.emit("link_down", s.hub, fmt.Sprintf("duplicate link to %s closed; the one %s dialed stays", s.hub, keeper))
		return errDuplicate
	}
	if other := n.byName[s.hub]; other != nil && other != old {
		err := &nameTakenError{name: s.hub}
		// Said once: the other hub keeps trying, with backoff, and each
		// attempt is refused alike.
		shown := old == nil && (ls.state != "refused" || ls.err != err.Error())
		if old == nil {
			ls.name = s.hub
			n.setStateLocked(ls, "refused", err.Error())
		}
		n.mu.Unlock()
		// The other hub is told why, but not which hub has the name.
		s.refuse(err.Error())
		if shown {
			n.emit("handshake_refused", s.hub, fmt.Sprintf("link to %s (ID %s) refused: %s", s.hub, config.ShortHubID(s.id), err))
		}
		return err
	}
	// yamux marks a session closed before its watcher runs sessionEnded,
	// which takes n.mu: a session open here is one sessionEnded will find
	// registered. One already closed would stay "connected" for ever.
	// This comes after the duplicate check: the other side may already
	// have closed a duplicate it lost, and this side must still see it
	// as one.
	if s.ys.IsClosed() {
		n.mu.Unlock()
		return errors.New("the link closed while it was set up")
	}
	renamed := false
	if old != nil {
		if n.byName[old.hub] == old {
			delete(n.byName, old.hub)
		}
		if old.hub != s.hub {
			// The neighbour came back under another name before its
			// old link was seen to drop.
			n.table.forget(old.hub)
			renamed = true
		}
	}
	s.up = time.Now()
	ls.sess = s
	ls.version = s.version
	ls.name = s.hub
	if !s.dialed && s.webPort > 0 {
		// Where to dial it back once this session ends, when the link
		// has no address of its own.
		ls.seen = net.JoinHostPort(s.from, fmt.Sprint(s.webPort))
		delete(ls.bad, ls.seen)
	}
	learned := s.hub != ls.cfg.Name
	n.byName[s.hub] = s
	n.setStateLocked(ls, "connected", "")
	if !s.dialed {
		// The dial loop, perhaps waiting out a backoff, now waits for
		// this session instead.
		wakeLocked(ls)
	}
	keeper := n.dialerName(s)
	n.mu.Unlock()

	if renamed {
		n.tableChanged()
	}
	// Before the session starts: once routes flow, people may name the
	// link by this name.
	if learned && n.opts.OnLinkName != nil {
		n.opts.OnLinkName(s.id, s.hub)
	}
	if loser != nil {
		loser.farewell("duplicate")
		n.emit("link_down", s.hub, fmt.Sprintf("duplicate link to %s closed; the one %s dialed stays", s.hub, keeper))
	}
	for _, f := range []func(){s.reader, s.writer, func() { s.srv.Serve(streamListener{ys: s.ys, count: &s.accepted, local: s.self.Name, remote: s.hub}) }} {
		if !n.spawn(f) {
			s.close(errStopped.Error())
			return errStopped
		}
	}
	s.kickNow(true)
	how := "dialed"
	if !s.dialed {
		how = "accepted from " + s.from
	}
	n.emit("link_up", s.hub, fmt.Sprintf("link to %s up (%s)", s.hub, how))
	return nil
}

// dialerName is the name of the hub that dialed s. n.mu is held.
func (n *Node) dialerName(s *session) string {
	if s.dialed {
		return n.self.Name
	}
	return s.hub
}

// sessionEnded cleans up after a session: if it was the link to its hub,
// the hub's routes go and the link is down.
func (n *Node) sessionEnded(s *session) {
	reason := s.reasonText()
	n.mu.Lock()
	ls := n.links[s.id]
	up := ls != nil && ls.sess == s
	if up {
		ls.sess = nil
		if n.byName[s.hub] == s {
			delete(n.byName, s.hub)
		}
		n.table.forget(s.hub)
		state := n.idleStateLocked(ls)
		if s.refused.Load() && !ls.cfg.Off {
			state = "refused"
		}
		n.setStateLocked(ls, state, reason)
	}
	n.mu.Unlock()
	if s.srv != nil {
		s.srv.Close()
	}
	if up {
		n.tableChanged()
		n.emit("link_down", s.hub, fmt.Sprintf("link to %s down: %s", s.hub, reason))
	}
	close(s.done)
}

// learn takes routes the neighbour of s sent, if s is still its link.
// The neighbour's route to itself must carry the ID its key showed: it
// may not announce itself as another hub.
func (n *Node) learn(s *session, routes []Route, full bool) (dropped int, ok bool) {
	kept := routes[:0:0]
	for _, r := range routes {
		if len(r.Path) == 1 && r.Path[0] == s.hub && r.ID != s.id {
			dropped++
			continue
		}
		kept = append(kept, r)
	}
	n.mu.Lock()
	if ok = n.isCurrentLocked(s); ok {
		dropped += n.table.learn(s.hub, kept, full)
	}
	n.mu.Unlock()
	if ok {
		if full {
			n.fullTablesIn.Add(1)
		}
		n.tableChanged()
	}
	return dropped, ok
}

// withdraw removes routes the neighbour of s withdrew, if s is still its
// link.
func (n *Node) withdraw(s *session, hubs []string) {
	n.mu.Lock()
	ok := n.isCurrentLocked(s)
	if ok {
		n.table.withdraw(s.hub, hubs)
	}
	n.mu.Unlock()
	if ok {
		n.tableChanged()
	}
}

func (n *Node) isCurrentLocked(s *session) bool {
	ls := n.links[s.id]
	return ls != nil && ls.sess == s
}

// current returns the live link to the neighbour called hub, or nil.
func (n *Node) current(hub string) *session {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.byName[hub]
}

// dialLoop keeps the link to the hub with the ID id up, for one
// configuration of it (gen): it dials when there is no link, and waits
// with backoff after a failure. A hub that answered pending is asked
// again every 5 s, and every 30 s after 10 minutes. With no address to
// dial the link listens: it waits for the other hub, or for an address.
func (n *Node) dialLoop(ctx context.Context, id string, gen int) {
	attempt := 0
	var pendingSince time.Time
	for {
		n.mu.Lock()
		ls := n.links[id]
		if n.closed || ls == nil || ls.gen != gen {
			n.mu.Unlock()
			return
		}
		cur, addresses, wake := ls.sess, n.addressesLocked(ls), ls.wake
		// What woke the loop before now is in what it reads here.
		select {
		case <-wake:
		default:
		}
		if cur == nil && !failedState(ls.state) {
			state := "connecting"
			if len(addresses) == 0 {
				state = "listening"
			}
			n.setStateLocked(ls, state, ls.err)
		}
		n.mu.Unlock()

		if cur != nil {
			pendingSince = time.Time{}
			select {
			case <-cur.done:
			case <-ctx.Done():
				return
			}
			if lasted(cur) {
				attempt = 0
			}
			if !sleep(ctx, backoff(attempt, rnd), nil) {
				return
			}
			if !lasted(cur) {
				attempt++
			}
			continue
		}
		if len(addresses) == 0 {
			// Looked at again now and then: an address to skip may be
			// due again, or discovery may have seen the hub.
			if !sleep(ctx, listenRecheck, wake) {
				return
			}
			continue
		}
		s, err := n.dialAny(ctx, id, addresses, gen)
		failed := err != nil
		wait := time.Duration(0)
		switch {
		case err == nil:
			pendingSince = time.Time{}
			select {
			case <-s.done:
			case <-ctx.Done():
				return
			}
			// A link that ends at once, such as one the other hub
			// refuses after its hellos, is a failed attempt: dialing
			// it again every second would flood both activity logs.
			if lasted(s) {
				attempt = 0
			} else {
				failed = true
			}
		case errors.Is(err, errDuplicate):
			continue
		case errors.Is(err, errPending):
			n.dialFailed(id, gen, err)
			if pendingSince.IsZero() {
				pendingSince = time.Now()
			}
			wait = pendingRetry(time.Since(pendingSince), rnd)
			failed = false
		default:
			pendingSince = time.Time{}
			n.dialFailed(id, gen, err)
		}
		if wait == 0 {
			wait = backoff(attempt, rnd)
		}
		// Woken early when the other hub links first, or an address
		// becomes known.
		if !sleep(ctx, wait, wake) {
			return
		}
		if failed {
			attempt++
		}
	}
}

// listenRecheck is how often a link with no address to dial looks for
// one again.
const listenRecheck = 5 * time.Second

// dialAny dials the hub with the ID id at each address in turn, until one
// answers as that hub: it links, or says it is pending or refuses. An
// address where a hub with another key answers is skipped for a while,
// unless it is the configured one. When none answers, the error is the
// first address's.
func (n *Node) dialAny(ctx context.Context, id string, addresses []string, gen int) (*session, error) {
	var first error
	for _, address := range addresses {
		s, err := n.dial(ctx, id, address, gen)
		if err == nil || answered(err) {
			return s, err
		}
		var w *wrongIDError
		if errors.As(err, &w) {
			n.mu.Lock()
			if ls := n.links[id]; ls != nil && ls.gen == gen {
				n.markBadLocked(ls, address)
			}
			n.mu.Unlock()
		}
		if first == nil {
			first = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, first
}

// answered reports whether a failed dial reached the hub it was for, which
// gave its answer: there is no point in dialing it at another address.
func answered(err error) bool {
	var re *refusedError
	var nt *nameTakenError
	return errors.Is(err, errPending) || errors.Is(err, errDuplicate) || errors.As(err, &re) || errors.As(err, &nt)
}

// lasted reports whether a session that ended stayed up for stableAfter.
// s.up is set under n.mu before s is registered and never changes after,
// and s has ended, so it is read without the lock.
func lasted(s *session) bool {
	return !s.up.IsZero() && time.Since(s.up) >= stableAfter
}

// failedState reports whether a link's state says why its last dial
// failed. A new dial keeps it until it fails or succeeds, so the reason
// stays in view between attempts.
func failedState(state string) bool {
	return state == "refused" || state == "pending" || state == "unreachable"
}

// dialFailed records a failed dial on the link's state: pending when the
// other hub has no link to this one yet, refused when it refused, and
// unreachable for everything else, a hub with another key included.
func (n *Node) dialFailed(id string, gen int, err error) {
	var re *refusedError
	var nt *nameTakenError
	switch {
	case errors.As(err, &nt):
		return // register recorded it
	case errors.As(err, &re):
		n.linkRefused(id, gen, re.msg)
		return
	}
	state := "unreachable"
	if errors.Is(err, errPending) {
		state = "pending"
	}
	n.mu.Lock()
	if ls := n.links[id]; ls != nil && ls.gen == gen && ls.sess == nil {
		n.setStateLocked(ls, state, err.Error())
	}
	n.mu.Unlock()
	n.log.Debug("mesh: dial failed", "id", id, "err", err)
}

// linkRefused records that the hub of the link to id refused it.
func (n *Node) linkRefused(id string, gen int, msg string) {
	n.mu.Lock()
	ls := n.links[id]
	ok := ls != nil && ls.gen == gen && ls.sess == nil
	var name string
	if ok {
		n.setStateLocked(ls, "refused", msg)
		name = ls.name
	}
	n.mu.Unlock()
	if ok {
		n.emit("handshake_refused", name, fmt.Sprintf("link to %s refused: %s", linkLabel(name, id), msg))
	}
}

// linkLabel names a link's hub for people: its name and short ID, or the
// short ID alone before it presented a name.
func linkLabel(name, id string) string {
	if name == "" {
		return "hub " + config.ShortHubID(id)
	}
	return fmt.Sprintf("%s (ID %s)", name, config.ShortHubID(id))
}

// sleep waits d, or until wake (nil for none) fires, or until ctx ends;
// it reports whether ctx is still on.
func sleep(ctx context.Context, d time.Duration, wake <-chan struct{}) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-wake:
		return true
	case <-ctx.Done():
		return false
	}
}

// pendingRetry is the wait before asking again a hub that has answered
// pending for pendingFor: 5 s for the first 10 minutes, then 30 s, with
// ±20% jitter from rnd (0 to 1).
func pendingRetry(pendingFor time.Duration, rnd func() float64) time.Duration {
	d := 5 * time.Second
	if pendingFor >= 10*time.Minute {
		d = 30 * time.Second
	}
	f := 0.8 + 0.4*max(0, min(1, rnd()))
	return time.Duration(float64(d) * f)
}

// backoff is the wait before dial attempt+1: 1 s doubling to 60 s, with
// ±20% jitter from rnd (0 to 1).
func backoff(attempt int, rnd func() float64) time.Duration {
	d := 60 * time.Second
	if attempt < 6 {
		d = min(d, time.Second<<attempt)
	}
	f := 0.8 + 0.4*max(0, min(1, rnd()))
	return time.Duration(float64(d) * f)
}
