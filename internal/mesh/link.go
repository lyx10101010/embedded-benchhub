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
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// Proto is the version of the mesh protocol: the handshake, the control
// stream and the requests carried on the other streams. Hubs of
// different versions do not link.
const Proto = 1

// HeaderHub names the dialing hub on the request that opens a link.
const HeaderHub = "Benchhub-Mesh-Hub"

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

// refusedError is a link that one side refused: a wrong name, a wrong
// secret, another protocol. It shows as the link's state "refused".
type refusedError struct{ msg string }

// Error returns the reason.
func (e *refusedError) Error() string { return e.msg }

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
// from the bench machine.
type Addr struct{ Hub string }

// Network returns "mesh".
func (a Addr) Network() string { return "mesh" }

// String returns the hub's name.
func (a Addr) String() string { return a.Hub }

type neighbourKey struct{}

// neighbourOf returns the neighbour an inbound request came from.
func neighbourOf(ctx context.Context) string {
	s, _ := ctx.Value(neighbourKey{}).(string)
	return s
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
	closeMsg struct {
		Type   string `json:"type"`
		Reason string `json:"reason"`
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
	}
)

// session is one live link to a neighbour: a yamux session over TLS over
// a WebSocket.
type session struct {
	n      *Node
	hub    string // the neighbour
	gen    int    // the link configuration it was made for
	dialed bool   // this hub dialed it
	// dialerID is the ID of the hub that dialed: when two links to one
	// hub come up, the one dialed by the lower ID stays.
	dialerID string
	from     string // the address dialed, or the address it came from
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

	reasonMu sync.Mutex
	reason   string
	done     chan struct{} // closed once the session has ended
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
		cur := s.n.table.announce(s.hub)
		msg, ok := routesUpdate(s.last, cur, full)
		if !ok {
			continue
		}
		if err := s.write(msg, controlWriteTimeout); err != nil {
			s.close("control stream: " + err.Error())
			return
		}
		s.last = cur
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

// streamListener hands the streams the neighbour opens to the link's
// HTTP server. Streams past maxStreams are closed at once.
type streamListener struct{ s *session }

// Accept returns the next stream the neighbour opened.
func (l streamListener) Accept() (net.Conn, error) {
	s := l.s
	for {
		st, err := s.ys.AcceptStream()
		if err != nil {
			// Not wrapped: http.Server would retry an error that says
			// it is temporary, for ever.
			return nil, fmt.Errorf("the link to %s closed: %v", s.hub, err)
		}
		if s.accepted.Add(1) > int64(maxStreams) {
			s.accepted.Add(-1)
			st.Close()
			continue
		}
		return &streamConn{
			Stream:  st,
			local:   Addr{Hub: s.self.Name},
			remote:  Addr{Hub: s.hub},
			release: func() { s.accepted.Add(-1) },
		}, nil
	}
}

// Close does nothing: the streams end with the session.
func (l streamListener) Close() error { return nil }

// Addr names this hub.
func (l streamListener) Addr() net.Addr { return Addr{Hub: l.s.self.Name} }

// openStream opens a stream to the neighbour, for one HTTP exchange. It
// fails with mesh_unreachable when there is no link to it, and mesh_busy
// when the link has maxStreams open.
func (n *Node) openStream(ctx context.Context, neighbour string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := n.current(neighbour)
	if s == nil {
		return nil, unreachable(neighbour)
	}
	if s.opened.Add(1) > int64(maxStreams) {
		s.opened.Add(-1)
		return nil, busy(neighbour)
	}
	st, err := s.ys.OpenStream()
	if err != nil {
		s.opened.Add(-1)
		return nil, unreachable(neighbour)
	}
	return &streamConn{
		Stream:  st,
		local:   Addr{Hub: s.self.Name},
		remote:  Addr{Hub: neighbour},
		release: func() { s.opened.Add(-1) },
	}, nil
}

// dial opens a link to hub at address, as this hub (self) with the
// link's secret, and registers it.
func (n *Node) dial(ctx context.Context, hub, address string, secret []byte, self peer, gen int) (*session, error) {
	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	c, _, err := websocket.Dial(hctx, "ws://"+address+LinkPath, &websocket.DialOptions{
		HTTPHeader:      http.Header{HeaderHub: {self.Name}},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w", address, err)
	}
	raw := websocket.NetConn(n.ctx, c, websocket.MessageBinary)
	c.SetReadLimit(wsReadLimit)
	tc, p, err := oldDialHandshake(hctx, raw, self, hub, secret)
	if err != nil {
		raw.Close()
		var re *refusedError
		switch {
		case errors.As(err, &re):
			return nil, err
		case websocket.CloseStatus(err) == websocket.StatusPolicyViolation:
			return nil, &refusedError{fmt.Sprintf("%s refused the link: the secrets differ, or %s has no link to %s, or has it off", hub, hub, self.Name)}
		}
		return nil, err
	}
	return n.startSession(tc, p, self, true, gen, address)
}

// Accept serves GET /mesh/v1/link: another hub opens a link. Every
// failed handshake is answered alike, by closing the WebSocket with
// status 1008, and recorded with the address and the claimed name.
// Handshakes are throttled like password logins: each one waits for its
// turn first, and a failure from an address, or for a claimed name,
// delays the next.
func (n *Node) Accept(w http.ResponseWriter, r *http.Request) {
	if n.ctx.Err() != nil {
		http.Error(w, errStopped.Error(), http.StatusServiceUnavailable)
		return
	}
	claimed := r.Header.Get(HeaderHub)
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	from := r.RemoteAddr
	if host, _, err := net.SplitHostPort(from); err == nil {
		from = host
	}
	hub, label := claimed, claimed
	if config.CheckHubName(claimed) != nil {
		hub, label = "", "an invalid name"
	}
	refuse := func(why string) {
		n.emit("handshake_refused", hub, fmt.Sprintf("handshake refused from %s claiming %s: %s", from, label, why))
		c.Close(websocket.StatusPolicyViolation, "refused")
	}
	done := func(bool) {}
	if n.opts.Auth != nil {
		d, err := n.opts.Auth.LinkTurn(from, claimed)
		if err != nil {
			refuse("too many failed handshakes")
			return
		}
		done = d
	}
	raw := websocket.NetConn(n.ctx, c, websocket.MessageBinary)
	c.SetReadLimit(wsReadLimit)
	self := n.selfPeer()
	var gen int
	secretFor := func(hub string) ([]byte, bool) {
		key, g, ok := n.secret(hub)
		gen = g
		return key, ok
	}
	tc, p, err := oldAcceptHandshake(n.ctx, raw, self, claimed, secretFor)
	if err != nil {
		done(false)
		why := err.Error()
		var rf *refusal
		if errors.As(err, &rf) {
			why = rf.why
		}
		refuse(why)
		return
	}
	done(true)
	if _, err := n.startSession(tc, p, self, false, gen, from); err != nil {
		var re *refusedError
		if errors.As(err, &re) {
			n.linkRefused(p.Name, gen, re.msg)
			return
		}
		n.log.Debug("mesh: link not set up", "hub", p.Name, "from", from, "err", err)
	}
}

// startSession runs yamux over a proven TLS connection to p, exchanges
// hellos on the control stream, and registers the link.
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
		n: n, hub: p.Name, gen: gen, dialed: dialed, from: from, self: self,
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
			return context.WithValue(ctx, neighbourKey{}, s.hub)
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
// drop). The other is closed with reason "duplicate".
func (n *Node) register(s *session) error {
	n.mu.Lock()
	ls := n.links[s.hub]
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
	ls.sess = s
	ls.version = s.version
	ls.dialed = s.dialed
	n.setStateLocked(ls, "connected", "")
	keeper := n.dialerName(s)
	n.mu.Unlock()

	if loser != nil {
		loser.farewell("duplicate")
		n.emit("link_down", s.hub, fmt.Sprintf("duplicate link to %s closed; the one %s dialed stays", s.hub, keeper))
	}
	for _, f := range []func(){s.reader, s.writer, func() { s.srv.Serve(streamListener{s}) }} {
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
	ls := n.links[s.hub]
	up := ls != nil && ls.sess == s
	if up {
		ls.sess = nil
		ls.dialed = false
		n.table.forget(s.hub)
		n.setStateLocked(ls, idleState(ls.cfg.Off), reason)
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
func (n *Node) learn(s *session, routes []Route, full bool) (dropped int, ok bool) {
	n.mu.Lock()
	if ok = n.isCurrentLocked(s); ok {
		dropped = n.table.learn(s.hub, routes, full)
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
	ls := n.links[s.hub]
	return ls != nil && ls.sess == s
}

// current returns the link to the neighbour hub, or nil.
func (n *Node) current(hub string) *session {
	n.mu.Lock()
	defer n.mu.Unlock()
	if ls := n.links[hub]; ls != nil {
		return ls.sess
	}
	return nil
}

// dialLoop keeps the link to hub up, for one configuration of it (gen):
// it dials when there is no link, and waits with backoff after a failure.
func (n *Node) dialLoop(ctx context.Context, hub string, gen int) {
	attempt := 0
	for {
		n.mu.Lock()
		ls := n.links[hub]
		if n.closed || ls == nil || ls.gen != gen {
			n.mu.Unlock()
			return
		}
		cur, address, secret, self := ls.sess, ls.cfg.Address, ls.cfg.Secret, n.self
		if cur == nil && ls.state != "refused" {
			n.setStateLocked(ls, "dialing", ls.err)
		}
		n.mu.Unlock()

		if cur != nil {
			select {
			case <-cur.done:
			case <-ctx.Done():
				return
			}
			attempt = 0
			if !sleep(ctx, backoff(0, rnd)) {
				return
			}
			continue
		}
		key, err := config.DecodeLinkSecret(secret)
		var s *session
		if err == nil {
			s, err = n.dial(ctx, hub, address, key, self, gen)
		}
		switch {
		case err == nil:
			select {
			case <-s.done:
			case <-ctx.Done():
				return
			}
			attempt = 0
		case errors.Is(err, errDuplicate):
			continue
		default:
			n.dialFailed(hub, gen, err)
		}
		if !sleep(ctx, backoff(attempt, rnd)) {
			return
		}
		if err != nil {
			attempt++
		}
	}
}

// dialFailed records a failed dial on the link's state.
func (n *Node) dialFailed(hub string, gen int, err error) {
	var re *refusedError
	if errors.As(err, &re) {
		n.linkRefused(hub, gen, re.msg)
		return
	}
	n.mu.Lock()
	if ls := n.links[hub]; ls != nil && ls.gen == gen && ls.sess == nil {
		n.setStateLocked(ls, "waiting", err.Error())
	}
	n.mu.Unlock()
	n.log.Debug("mesh: dial failed", "hub", hub, "err", err)
}

// linkRefused records that the link to hub was refused, by either side.
func (n *Node) linkRefused(hub string, gen int, msg string) {
	n.mu.Lock()
	ls := n.links[hub]
	ok := ls != nil && ls.gen == gen && ls.sess == nil
	if ok {
		n.setStateLocked(ls, "refused", msg)
	}
	n.mu.Unlock()
	if ok {
		n.emit("handshake_refused", hub, fmt.Sprintf("link to %s refused: %s", hub, msg))
	}
}

// sleep waits d, or until ctx ends; it reports whether it waited.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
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
