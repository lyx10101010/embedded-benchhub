package mesh

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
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
	// Auth throttles failed handshakes, and builds the principals of the
	// owners and agents of other hubs.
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
	// OnLinkName is called when the hub of a link comes up presenting
	// a name other than the link's saved one, so the name can be saved.
	// It runs without the node's locks held, and may call SetConfig: a
	// link whose only change is its name stays up.
	OnLinkName func(id, name string)
	// OnAgentGone is called when the hub originID, called origin, says
	// in its note numbered seq that its agent agentID was removed or got
	// a new token: what that agent got here with requests its hub sent
	// before the note is released, and those streams end. The hub is the
	// one whose key the link or the tunnel the note came over proved;
	// it numbers its notes in increasing order.
	OnAgentGone func(originID, origin, agentID string, seq int64)
	// GoneKeep is how long this hub keeps telling hubs it reaches later
	// that one of its agents is gone (AgentGone): the time after which
	// they would release that agent's control anyway. Nil or 0 means
	// config.DefaultAgentIdleRelease.
	GoneKeep func() time.Duration
	// Discovery is how LAN discovery reaches the network; the zero value
	// is the real network. Tests replace it so that they never
	// broadcast.
	Discovery DiscoveryNet
}

// LinkStatus is the state of one configured link, for Settings → Mesh.
type LinkStatus struct {
	// ID is the ID of the hub the link is to.
	ID string `json:"id"`
	// Name is the name that hub presents: on the live link, or the last
	// one it presented; empty before first contact.
	Name string `json:"name,omitempty"`
	// State is connected, connecting (a dial is in flight), pending (the
	// other hub has no link to this one yet), listening (no address to
	// dial: waiting for the other hub), unreachable, refused or off.
	State string `json:"state"`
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
	name    string // the name the hub last presented
	// seen is where the hub was last found: the source IP of its last
	// session here, with the web port it presented, or the address of
	// its request; the link dials it when it has no address of its own.
	seen string
	// bad are addresses, other than the configured one, where a hub with
	// another key answered, and until when they are skipped.
	bad map[string]time.Time
	// wake makes the dial loop look again at once: an address became
	// known, or a session came up.
	wake chan struct{}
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
	// refusals rate-limits refused tunnels in the activity log, and
	// handshakeRefusals refused handshakes, per hub ID or, before the
	// ID is known, per address.
	refusals          refusalLog
	handshakeRefusals refusalLog
	// reqs are the link requests of hubs without a link here.
	reqs requests
	// http carries every request of this hub to another hub.
	http *http.Transport
	// webPort is this hub's web port, which it tells the hubs it links
	// with so they can dial back; 0 while it is not known.
	webPort atomic.Int64
	// announceNow makes discovery announce this hub at once: its web
	// port changed.
	announceNow chan struct{}

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// tcMu orders tableChanged calls, so the newest table wins.
	tcMu sync.Mutex

	// tmu guards the tunnels: those this hub opened, by the ID of the
	// hub they go to; those other hubs opened to this one, by the ID of
	// that hub; and the tunnels being opened, closed when done. relayed
	// counts the tunnels this hub passes on, by the neighbour that asked
	// and the one they go on to. tclosed is set when the node closes.
	tmu           sync.Mutex
	tunnelsOut    map[string]*tunnel
	tunnelsIn     map[string]*tunnel
	tunnelDialing map[string]chan struct{}
	relayed       map[relayKey]int
	tclosed       bool

	// goneMu guards gone, the agents of this hub other hubs are told are
	// gone (gone.go); goneNow wakes the loop that tells them.
	goneMu   sync.Mutex
	gone     []*goneEntry
	goneLast int64
	goneNow  chan struct{}

	mu   sync.Mutex
	self peer
	// key is this hub's key, nil when it is in no mesh.
	key     ed25519.PrivateKey
	ignored map[string]bool
	// links are the configured links by the other hub's ID; byName the
	// live ones by the name their hub presented, which routes use.
	links     map[string]*linkState
	byName    map[string]*session
	nextGen   int
	running   bool
	closed    bool
	groups    []string
	seen      map[string]string    // hubs ever reached: their last name by ID
	lostSince map[string]time.Time // seen hubs without a route now, by ID
	conflicts map[string]bool      // names in conflict now
	// webLAN says the web port is on the LAN, not loopback only;
	// discoveryOn that mesh.discovery is not off. Discovery runs, and
	// stopDiscovery stops it, only with both.
	webLAN      bool
	discoveryOn bool
	// local tells whether a host is this machine, so that a web port on
	// loopback only is still presented to it; tests replace it.
	local         func(host string) bool
	stopDiscovery context.CancelFunc
	// nearby are the hubs discovery heard, by ID and address.
	nearby []Nearby
}

// New returns the node of a hub with the mesh configuration cfg, whose
// key it takes. A configuration without a key or a name is a hub not in
// a mesh: it has no links and refuses every handshake. Call Run to start
// it.
func New(cfg config.Mesh, opts Options) (*Node, error) {
	m, key, id, err := checkConfig(cfg)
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
		table:     newTable(m.Name, id),
		self:      peer{Name: m.Name, ID: id},
		key:       key,
		ignored:   idSet(m.Ignored),
		links:     map[string]*linkState{},
		byName:    map[string]*session{},
		seen:      map[string]string{},
		lostSince: map[string]time.Time{},
		conflicts: map[string]bool{},

		tunnelsOut:    map[string]*tunnel{},
		tunnelsIn:     map[string]*tunnel{},
		tunnelDialing: map[string]chan struct{}{},
		relayed:       map[relayKey]int{},
		goneNow:       make(chan struct{}, 1),

		announceNow: make(chan struct{}, 1),
		discoveryOn: m.DiscoveryOn(),
		local:       isLoopbackHost,
	}
	n.http = n.newHTTPTransport()
	n.protoVersion.Store(Proto)
	n.ctx, n.cancel = context.WithCancel(context.Background())
	n.pollGroups(true)
	for _, l := range m.Links {
		n.links[l.ID] = n.newLinkLocked(l)
	}
	return n, nil
}

// checkConfig validates cfg as the config file is, on a copy, and
// returns it with this hub's key and ID; no key is a hub in no mesh.
func checkConfig(cfg config.Mesh) (config.Mesh, ed25519.PrivateKey, string, error) {
	c := config.Config{Mesh: cfg.Clone()}
	if err := c.CheckMesh(); err != nil {
		return config.Mesh{}, nil, "", err
	}
	m := *c.Mesh
	if strings.TrimSpace(m.Key) == "" {
		if m.Name != "" || len(m.Links) > 0 {
			return config.Mesh{}, nil, "", errors.New("mesh: this hub has no key; benchhub makes one when it loads its configuration")
		}
		return m, nil, "", nil
	}
	key, id, err := m.Identity()
	if err != nil {
		return config.Mesh{}, nil, "", err
	}
	return m, key, id, nil
}

// idSet is a set of hub IDs.
func idSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

// newLinkLocked returns the state of a newly configured link. n.mu is
// held, or n is not shared yet.
func (n *Node) newLinkLocked(l config.Link) *linkState {
	n.nextGen++
	ls := &linkState{cfg: l, gen: n.nextGen, since: time.Now(), name: l.Name, wake: make(chan struct{}, 1)}
	ls.state = n.idleStateLocked(ls)
	return ls
}

// idleStateLocked is the state of a link without a session: off,
// listening when it has no address to dial, or connecting, as its dial
// loop will.
func (n *Node) idleStateLocked(ls *linkState) string {
	switch {
	case ls.cfg.Off:
		return "off"
	case len(n.addressesLocked(ls)) == 0:
		return "listening"
	}
	return "connecting"
}

// badFor is how long an address where a hub with another key answered is
// skipped.
const badFor = 5 * time.Minute

// addressesLocked are the addresses to dial the hub of ls at, in order:
// the configured address, where the hub was last found, and where
// discovery saw it. Addresses other than the configured one are skipped
// for a while once a hub with another key answered there.
func (n *Node) addressesLocked(ls *linkState) []string {
	now := time.Now()
	var out []string
	add := func(a string, skippable bool) {
		if a == "" || slices.Contains(out, a) || (skippable && now.Before(ls.bad[a])) {
			return
		}
		out = append(out, a)
	}
	add(ls.cfg.Address, false)
	add(ls.seen, true)
	// Anyone on the LAN can announce any ID: only the newest few heard
	// are tried, so that made-up ones cannot hold up the real one.
	tried := 0
	for _, a := range n.discovered(ls.cfg.ID) {
		if tried == maxDiscoveredTried {
			break
		}
		before := len(out)
		add(a, true)
		if len(out) > before {
			tried++
		}
	}
	return out
}

// markBadLocked skips address for the link ls for a while: a hub with
// another key answered there.
func (n *Node) markBadLocked(ls *linkState, address string) {
	if address == ls.cfg.Address {
		return
	}
	if ls.bad == nil {
		ls.bad = map[string]time.Time{}
	}
	now := time.Now()
	for a, until := range ls.bad {
		if now.After(until) {
			delete(ls.bad, a)
		}
	}
	ls.bad[address] = now.Add(badFor)
}

// wakeLocked makes the dial loop of ls look again at once.
func wakeLocked(ls *linkState) {
	select {
	case ls.wake <- struct{}{}:
	default:
	}
}

// DialNow dials the hub of the link to id at address at once, as when an
// admin accepted its request: address is where the request came from.
// The dial checks the hub's key like every other, and an address where
// another hub answers is skipped for a while.
func (n *Node) DialNow(id, address string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	ls := n.links[id]
	if ls == nil || ls.cfg.Off {
		return
	}
	if address != "" {
		ls.seen = address
		delete(ls.bad, address)
	}
	if ls.sess == nil && !failedState(ls.state) {
		n.setStateLocked(ls, n.idleStateLocked(ls), ls.err)
	}
	wakeLocked(ls)
}

// setStateLocked changes a link's state; Since moves when the state does.
func (n *Node) setStateLocked(ls *linkState, state, err string) {
	if ls.state != state {
		ls.since = time.Now()
	}
	ls.state, ls.err = state, err
}

// startDialLocked starts the dial loop of a link. A link with no address
// to dial waits in it for one.
func (n *Node) startDialLocked(ls *linkState) {
	if !n.running || n.closed || n.self.Name == "" || n.key == nil || ls.cfg.Off {
		return
	}
	ctx, cancel := context.WithCancel(n.ctx)
	ls.stop = cancel
	id, gen := ls.cfg.ID, ls.gen
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		n.dialLoop(ctx, id, gen)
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

// SetInbound sets the handler of the requests that other hubs send over
// the links and the tunnels. The dispatcher stands in front of it: it
// refuses requests of a link or tunnel that is no longer live, carries
// tunnels for other hubs, and gives h the requests for this hub, with
// the caller's principal (auth.Remote) in the context.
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

// Run dials the links, and sends route changes,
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
	n.syncDiscoveryLocked()
	n.mu.Unlock()
	n.spawn(n.goneLoop)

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
	// By ID: a hub that is renamed is still the hub its callers came
	// from, and is not lost.
	present := map[string]string{}
	conflicts := map[string]bool{}
	for _, h := range hubs {
		if h.Name == n.self.Name && !h.Conflict {
			continue
		}
		present[h.ID] = h.Name
		for _, c := range h.Claims {
			present[c.ID] = h.Name
		}
		if h.Conflict {
			conflicts[h.Name] = true
		}
	}
	// A hub reached for the first time, or again, is told of the agents
	// of this hub that are gone.
	reached := false
	for id := range present {
		if _, known := n.seen[id]; !known {
			reached = true
		} else if _, lost := n.lostSince[id]; lost {
			reached = true
		}
	}
	for id, name := range present {
		if id != n.self.ID {
			n.seen[id] = name
		}
		delete(n.lostSince, id)
	}
	for id := range n.seen {
		if _, ok := n.lostSince[id]; !ok && present[id] == "" {
			n.lostSince[id] = now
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
	if reached {
		n.kickGone()
	}
}

// pruneLostLocked forgets the hubs lost longest ago when too many are
// remembered, so a neighbour announcing ever new hubs cannot grow it.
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

// SetConfig applies a new mesh configuration. A link whose address or
// off changed is closed and set up again; one whose saved name changed
// stays up. A removed link is closed; a new name or key closes every
// link.
func (n *Node) SetConfig(cfg config.Mesh) error {
	m, key, id, err := checkConfig(cfg)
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
			if n.byName[s.hub] == s {
				delete(n.byName, s.hub)
			}
			n.table.forget(s.hub)
			downs = append(downs, down{s, reason})
		}
	}

	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return errStopped
	}
	renamed := m.Name != n.self.Name || id != n.self.ID
	if renamed {
		for _, ls := range n.links {
			detach(ls, "this hub's name changed")
		}
		n.self = peer{Name: m.Name, ID: id}
		n.key = key
		n.table.SetSelf(m.Name, id)
		delete(n.seen, id)
		delete(n.lostSince, id)
	}
	n.ignored = idSet(m.Ignored)
	ignored := n.ignored
	n.discoveryOn = m.DiscoveryOn()
	n.syncDiscoveryLocked()
	want := map[string]config.Link{}
	for _, l := range m.Links {
		want[l.ID] = l
	}
	for id, ls := range n.links {
		l, ok := want[id]
		switch {
		case !ok:
			detach(ls, "the link was removed")
			delete(n.links, id)
		case renamed || !sameLink(ls.cfg, l):
			detach(ls, "the link's settings changed")
			n.nextGen++
			ls.cfg, ls.gen = l, n.nextGen
			ls.state, ls.err, ls.since = n.idleStateLocked(ls), "", time.Now()
			n.startDialLocked(ls)
		default:
			// A learned name: the link stays as it is.
			ls.cfg = l
		}
	}
	for id, l := range want {
		if _, ok := n.links[id]; !ok {
			ls := n.newLinkLocked(l)
			n.links[id] = ls
			n.startDialLocked(ls)
		}
	}
	n.mu.Unlock()
	// A hub linked or ignored now is no request any more.
	n.reqs.dropWhere(func(id string) bool { _, linked := want[id]; return linked || ignored[id] })
	// A tunnel proved the key this hub had; one with a hub ignored now
	// ends.
	n.closeTunnels(func(t *tunnel) bool { return renamed || ignored[t.id] })

	for _, d := range downs {
		go d.s.farewell(d.reason)
		n.emit("link_down", d.s.hub, "link to "+d.s.hub+" down: "+d.reason)
	}
	n.tableChanged()
	return nil
}

// sameLink reports whether two entries of one link may share its
// session. The name is left out: it is what the other hub presented,
// which the link learns and saves without starting again.
func sameLink(a, b config.Link) bool {
	return a.ID == b.ID && a.Address == b.Address && a.Off == b.Off
}

// selfPeer is this hub's name and ID.
func (n *Node) selfPeer() peer {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.self
}

// gen is the configuration generation of the link to the hub with the ID
// id.
func (n *Node) gen(id string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if ls := n.links[id]; ls != nil {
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

// LostHub is a hub this one reached once and reaches no more.
type LostHub struct {
	// ID is the hub's ID; Name the name it had when last reached.
	ID, Name string
}

// Lost lists the hubs this one reached once and has had no route to for
// longer than longer, counted from when the last route went, by name.
func (n *Node) Lost(longer time.Duration) []LostHub {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []LostHub
	for id, t := range n.lostSince {
		if id != n.self.ID && time.Since(t) > longer {
			out = append(out, LostHub{ID: id, Name: n.seen[id]})
		}
	}
	slices.SortFunc(out, func(a, b LostHub) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	return out
}

// Links returns the state of every configured link, by name and ID.
func (n *Node) Links() []LinkStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]LinkStatus, 0, len(n.links))
	for _, ls := range n.links {
		name := cmp.Or(ls.name, ls.cfg.Name)
		if ls.sess != nil {
			name = ls.sess.hub
		}
		out = append(out, LinkStatus{
			ID:      ls.cfg.ID,
			Name:    name,
			State:   ls.state,
			Error:   ls.err,
			Since:   ls.since,
			Version: ls.version,
		})
	}
	slices.SortFunc(out, func(a, b LinkStatus) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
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
	n.syncDiscoveryLocked()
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
	n.tmu.Lock()
	n.tclosed = true
	n.tmu.Unlock()
	n.closeTunnels(func(*tunnel) bool { return true })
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
