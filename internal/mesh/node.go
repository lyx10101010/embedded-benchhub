package mesh

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

const (
	// batchEvery is how often route changes go to the neighbours.
	batchEvery = 200 * time.Millisecond
	// groupsEvery is how often this hub's own MCP groups are read again.
	groupsEvery = time.Second
	// defaultFullTableEvery is how often every neighbour gets the full
	// table, changed or not.
	defaultFullTableEvery = 5 * time.Minute
	// maxLost bounds the hubs remembered as lost.
	maxLost = 1024
)

// rnd is the jitter source of the dial backoff.
var rnd = rand.Float64

// Options are what a Node needs from the rest of benchhub.
type Options struct {
	// Version is this hub's benchhub version, sent to neighbours.
	Version string
	// Auth throttles failed handshakes, and builds the principals of
	// users of other hubs.
	Auth *auth.Auth
	// Groups returns the MCP tool groups of this hub's own hardware,
	// which it announces. It is polled every second.
	Groups func() []string
	// OnEvent receives the mesh activity log.
	OnEvent func(Event)
	// Logger is the log; nil discards.
	Logger *slog.Logger
	// FullTableEvery is how often every neighbour gets the full route
	// table, changed or not; 0 means every 5 minutes.
	FullTableEvery time.Duration
}

// LinkStatus is the state of one configured link, for Settings → Mesh.
type LinkStatus struct {
	// Hub is the hub the link is to.
	Hub string `json:"hub"`
	// Address is where this side dials it; empty when it only accepts.
	Address string `json:"address,omitempty"`
	// Users are the users the other hub may speak for here; empty is all.
	Users []string `json:"users,omitempty"`
	// State is connected, dialing, waiting (for the next attempt, or for
	// the other hub to dial), refused or off.
	State string `json:"state"`
	// Dialed is set when the live link was dialed by this hub.
	Dialed bool `json:"dialed,omitempty"`
	// Error is why the link is not connected, when known.
	Error string `json:"error,omitempty"`
	// Since is when State last changed.
	Since time.Time `json:"since"`
	// Version is the other hub's benchhub version, as last seen.
	Version string `json:"version,omitempty"`
}

// linkState is one configured link and its live session, if any.
type linkState struct {
	cfg     config.Link
	gen     int                // changes with every change of cfg
	stop    context.CancelFunc // stops the dial loop
	sess    *session
	state   string
	err     string
	since   time.Time
	version string
	dialed  bool
}

// Node is this hub's place in the mesh: its links, its route table, and
// the streams that carry requests to other hubs.
type Node struct {
	opts  Options
	log   *slog.Logger
	epoch int64
	table *table
	// protoVersion is the protocol this node speaks; tests change it.
	protoVersion atomic.Int64
	// fullTablesIn counts the full tables received, for tests.
	fullTablesIn atomic.Int64
	inbound      atomic.Pointer[http.Handler]
	// refusals rate-limits refused claims in the activity log.
	refusals refusalLog
	// http carries every request to another hub, from this hub as the
	// edge and in transit.
	http *http.Transport

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// tcMu orders tableChanged calls, so the newest table wins.
	tcMu sync.Mutex

	mu        sync.Mutex
	self      peer
	links     map[string]*linkState
	nextGen   int
	running   bool
	closed    bool
	groups    []string
	seen      map[string]bool      // hubs ever reached
	lostSince map[string]time.Time // seen hubs without a route now
	conflicts map[string]bool      // names in conflict now
}

// New returns the node of a hub with the mesh configuration cfg. A zero
// configuration is a hub not in a mesh: it has no links and refuses every
// handshake. Call Run to start it.
func New(cfg config.Mesh, opts Options) (*Node, error) {
	m, err := checkConfig(cfg)
	if err != nil {
		return nil, err
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.FullTableEvery <= 0 {
		opts.FullTableEvery = defaultFullTableEvery
	}
	n := &Node{
		opts:      opts,
		log:       opts.Logger,
		epoch:     time.Now().Unix(),
		table:     newTable(m.Name, m.ID),
		self:      peer{Name: m.Name, ID: m.ID},
		links:     map[string]*linkState{},
		seen:      map[string]bool{},
		lostSince: map[string]time.Time{},
		conflicts: map[string]bool{},
	}
	n.http = n.newHTTPTransport()
	n.protoVersion.Store(Proto)
	n.ctx, n.cancel = context.WithCancel(context.Background())
	n.pollGroups(true)
	for _, l := range m.Links {
		n.links[l.Hub] = n.newLinkLocked(l)
	}
	return n, nil
}

// checkConfig validates cfg as the config file is, on a copy.
func checkConfig(cfg config.Mesh) (config.Mesh, error) {
	c := config.Config{Mesh: cfg.Clone()}
	if err := c.CheckMesh(); err != nil {
		return config.Mesh{}, err
	}
	m := *c.Mesh
	if m.Name != "" && m.ID == "" {
		return config.Mesh{}, errors.New("mesh: this hub has a name but no id")
	}
	return m, nil
}

// newLinkLocked returns the state of a newly configured link. n.mu is
// held, or n is not shared yet.
func (n *Node) newLinkLocked(l config.Link) *linkState {
	n.nextGen++
	return &linkState{cfg: l, gen: n.nextGen, state: idleState(l.Off), since: time.Now()}
}

// idleState is the state of a link without a session.
func idleState(off bool) string {
	if off {
		return "off"
	}
	return "waiting"
}

// setStateLocked changes a link's state; Since moves when the state does.
func (n *Node) setStateLocked(ls *linkState, state, err string) {
	if ls.state != state {
		ls.since = time.Now()
	}
	ls.state, ls.err = state, err
}

// startDialLocked starts the dial loop of a link that has an address.
func (n *Node) startDialLocked(ls *linkState) {
	if !n.running || n.closed || n.self.Name == "" || ls.cfg.Off || ls.cfg.Address == "" {
		return
	}
	ctx, cancel := context.WithCancel(n.ctx)
	ls.stop = cancel
	hub, gen := ls.cfg.Hub, ls.gen
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.dialLoop(ctx, hub, gen)
	}()
}

// spawn runs f on its own goroutine, unless the node is closed.
func (n *Node) spawn(f func()) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return false
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		f()
	}()
	return true
}

// SetInbound sets the handler of the requests for this hub that
// neighbours send over the links. The dispatcher stands in front of it:
// it refuses claims the link does not allow and requests that loop,
// sends requests for other hubs on, and gives h only requests for this
// hub, with the user's principal (auth.Remote) in the context.
func (n *Node) SetInbound(h http.Handler) { n.inbound.Store(&h) }

// inboundHandler serves every request that arrives over a link: the
// dispatcher.
func (n *Node) inboundHandler() http.Handler { return http.HandlerFunc(n.dispatch) }

// ownerHandler is the handler SetInbound set, for requests for this hub.
func (n *Node) ownerHandler() http.Handler {
	if h := n.inbound.Load(); h != nil && *h != nil {
		return *h
	}
	return http.NotFoundHandler()
}

// Run dials the links that have an address, and sends route changes,
// until ctx ends or Close is called; then it closes the node.
func (n *Node) Run(ctx context.Context) {
	n.mu.Lock()
	if n.running || n.closed {
		n.mu.Unlock()
		return
	}
	n.running = true
	for _, ls := range n.links {
		n.startDialLocked(ls)
	}
	n.mu.Unlock()

	batch := time.NewTicker(batchEvery)
	defer batch.Stop()
	full := time.NewTicker(n.opts.FullTableEvery)
	defer full.Stop()
	groups := time.NewTicker(groupsEvery)
	defer groups.Stop()
	for {
		select {
		case <-ctx.Done():
			n.Close()
			return
		case <-n.ctx.Done():
			return
		case <-batch.C:
			n.kickAll(false)
		case <-full.C:
			n.kickAll(true)
		case <-groups.C:
			n.pollGroups(false)
		}
	}
}

// pollGroups reads this hub's MCP groups and, when they changed or with
// force, sets the route it announces about itself.
func (n *Node) pollGroups(force bool) {
	var g []string
	if n.opts.Groups != nil {
		g = slices.Clone(n.opts.Groups())
	}
	n.mu.Lock()
	changed := force || !slices.Equal(g, n.groups)
	n.groups = g
	n.mu.Unlock()
	if changed {
		n.table.setOrigin(g, n.opts.Version, n.epoch)
	}
}

// kickAll asks every link's writer to send what changed, or with full the
// whole table.
func (n *Node) kickAll(full bool) {
	n.mu.Lock()
	var ss []*session
	for _, ls := range n.links {
		if ls.sess != nil {
			ss = append(ss, ls.sess)
		}
	}
	n.mu.Unlock()
	for _, s := range ss {
		s.kickNow(full)
	}
}

// tableChanged follows the table after it changed: hubs that lost their
// last route start counting for Lost, and names newly in conflict are
// recorded.
func (n *Node) tableChanged() {
	n.tcMu.Lock()
	defer n.tcMu.Unlock()
	hubs := n.table.hubs()
	now := time.Now()
	n.mu.Lock()
	present := map[string]bool{}
	conflicts := map[string]bool{}
	for _, h := range hubs {
		if h.Name == n.self.Name && !h.Conflict {
			continue
		}
		present[h.Name] = true
		if h.Conflict {
			conflicts[h.Name] = true
		}
	}
	for name := range present {
		if name != n.self.Name {
			n.seen[name] = true
		}
		delete(n.lostSince, name)
	}
	for name := range n.seen {
		if _, ok := n.lostSince[name]; !ok && !present[name] {
			n.lostSince[name] = now
		}
	}
	n.pruneLostLocked()
	var newly []string
	for name := range conflicts {
		if !n.conflicts[name] {
			newly = append(newly, name)
		}
	}
	n.conflicts = conflicts
	n.mu.Unlock()
	slices.Sort(newly)
	for _, name := range newly {
		if _, _, err := n.table.lookup(name); err != nil {
			n.emit("conflict", name, err.Error())
		}
	}
}

// pruneLostLocked forgets the hubs lost longest ago when too many are
// remembered, so a neighbour announcing ever new names cannot grow it.
func (n *Node) pruneLostLocked() {
	for len(n.lostSince) > maxLost {
		var oldest string
		var at time.Time
		for name, t := range n.lostSince {
			if oldest == "" || t.Before(at) {
				oldest, at = name, t
			}
		}
		delete(n.lostSince, oldest)
		delete(n.seen, oldest)
	}
}

// SetConfig applies a new mesh configuration. A link whose entry changed
// (address, secret, users or off) is closed and set up again; a removed
// link is closed; a new name or ID closes every link.
func (n *Node) SetConfig(cfg config.Mesh) error {
	m, err := checkConfig(cfg)
	if err != nil {
		return err
	}
	type down struct {
		s      *session
		reason string
	}
	var downs []down
	detach := func(ls *linkState, reason string) {
		if ls.stop != nil {
			ls.stop()
			ls.stop = nil
		}
		if s := ls.sess; s != nil {
			ls.sess = nil
			ls.dialed = false
			n.table.forget(s.hub)
			downs = append(downs, down{s, reason})
		}
	}

	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return errStopped
	}
	renamed := m.Name != n.self.Name || m.ID != n.self.ID
	if renamed {
		for _, ls := range n.links {
			detach(ls, "this hub's name changed")
		}
		n.self = peer{Name: m.Name, ID: m.ID}
		n.table.SetSelf(m.Name, m.ID)
		delete(n.seen, m.Name)
		delete(n.lostSince, m.Name)
	}
	want := map[string]config.Link{}
	for _, l := range m.Links {
		want[l.Hub] = l
	}
	for hub, ls := range n.links {
		l, ok := want[hub]
		switch {
		case !ok:
			detach(ls, "the link was removed")
			delete(n.links, hub)
		case renamed || !sameLink(ls.cfg, l):
			detach(ls, "the link's settings changed")
			n.nextGen++
			ls.cfg, ls.gen = l, n.nextGen
			ls.state, ls.err, ls.since = idleState(l.Off), "", time.Now()
			n.startDialLocked(ls)
		}
	}
	for hub, l := range want {
		if _, ok := n.links[hub]; !ok {
			ls := n.newLinkLocked(l)
			n.links[hub] = ls
			n.startDialLocked(ls)
		}
	}
	n.mu.Unlock()

	for _, d := range downs {
		go d.s.farewell(d.reason)
		n.emit("link_down", d.s.hub, "link to "+d.s.hub+" down: "+d.reason)
	}
	n.tableChanged()
	return nil
}

// sameLink reports whether two entries of one link are alike.
func sameLink(a, b config.Link) bool {
	return a.Hub == b.Hub && a.Address == b.Address && a.Secret == b.Secret &&
		a.Off == b.Off && slices.Equal(a.Users, b.Users)
}

// secret returns the decoded secret of the enabled link to hub, and the
// configuration it belongs to.
func (n *Node) secret(hub string) ([]byte, int, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	ls := n.links[hub]
	if ls == nil || ls.cfg.Off {
		return nil, 0, false
	}
	key, err := config.DecodeLinkSecret(ls.cfg.Secret)
	if err != nil {
		return nil, 0, false
	}
	return key, ls.gen, true
}

// selfPeer is this hub's name and ID.
func (n *Node) selfPeer() peer {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.self
}

// gen is the configuration generation of the link to hub.
func (n *Node) gen(hub string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if ls := n.links[hub]; ls != nil {
		return ls.gen
	}
	return 0
}

// Self returns this hub's mesh name; empty when it is not in a mesh.
func (n *Node) Self() string { return n.selfPeer().Name }

// ID returns this hub's ID.
func (n *Node) ID() string { return n.selfPeer().ID }

// Hubs lists the hubs this one can reach, and names in conflict.
func (n *Node) Hubs() []Hub { return n.table.hubs() }

// Reachable reports whether requests for hub have a route: it is known
// and not in conflict.
func (n *Node) Reachable(hub string) bool {
	_, _, err := n.table.lookup(hub)
	return err == nil
}

// Lost lists the hubs this one reached once and has had no route to for
// longer than longer, counted from when the last route went.
func (n *Node) Lost(longer time.Duration) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for name, t := range n.lostSince {
		if name != n.self.Name && time.Since(t) > longer {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Links returns the state of every configured link, by hub name.
func (n *Node) Links() []LinkStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]LinkStatus, 0, len(n.links))
	for _, ls := range n.links {
		out = append(out, LinkStatus{
			Hub:     ls.cfg.Hub,
			Address: ls.cfg.Address,
			Users:   slices.Clone(ls.cfg.Users),
			State:   ls.state,
			Dialed:  ls.dialed,
			Error:   ls.err,
			Since:   ls.since,
			Version: ls.version,
		})
	}
	slices.SortFunc(out, func(a, b LinkStatus) int { return cmp.Compare(a.Hub, b.Hub) })
	return out
}

// Close closes every link and stops the node. It waits for the node's
// goroutines.
func (n *Node) Close() {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		n.wg.Wait()
		return
	}
	n.closed = true
	var ss []*session
	for _, ls := range n.links {
		if ls.stop != nil {
			ls.stop()
		}
		if ls.sess != nil {
			ss = append(ss, ls.sess)
		}
	}
	n.mu.Unlock()
	// Say goodbye on every link at once, briefly, before the WebSockets
	// below them are cancelled.
	var bye sync.WaitGroup
	for _, s := range ss {
		bye.Add(1)
		go func() {
			defer bye.Done()
			s.farewell("this hub is stopping")
		}()
	}
	bye.Wait()
	n.cancel()
	n.wg.Wait()
}
