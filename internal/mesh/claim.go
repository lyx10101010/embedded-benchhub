package mesh

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// The headers of a request between hubs. The edge sets them, every hop
// checks them, and the public HTTP port deletes them from every request,
// so a browser or an agent cannot send them through.
const (
	// HeaderTo names the hub the request is for.
	HeaderTo = "Benchhub-Mesh-To"
	// HeaderOrigin is the ID of the edge: the hub whose owner or agent
	// the request is for. It says who the caller belongs to; the hubs
	// check it hop by hop (Node.dispatch).
	HeaderOrigin = "Benchhub-Mesh-Origin"
	// HeaderOriginName is the edge's name, shown only.
	HeaderOriginName = "Benchhub-Mesh-Origin-Name"
	// HeaderKind is who the request is for: human for the edge's owner,
	// agent for one of its agents.
	HeaderKind = "Benchhub-Mesh-Kind"
	// HeaderAgent is the agent's ID on the edge; absent for the owner.
	HeaderAgent = "Benchhub-Mesh-Agent"
	// HeaderName is the owner's or the agent's name, shown only.
	HeaderName = "Benchhub-Mesh-Name"
	// HeaderVia lists the hubs the request passed so far, edge first,
	// separated by commas.
	HeaderVia = "Benchhub-Mesh-Via"
)

// maxUserText bounds a claimed name or ID in messages and logs.
const maxUserText = 64

// checkClaim reports whether the link s came over may send requests here,
// and that the request is for someone its path can vouch for. Only the
// link's live session sends anything: one whose link is gone or off, or
// one that lost to a duplicate or was detached and is still closing,
// sends nothing. Via must end with the neighbour, which every hop adds
// itself to. A request that comes straight from its edge (its Via names
// one hub) must be for that hub's own owner or agents: origin is then the
// neighbour's ID, which its handshake proved. A request that passed other
// hubs is taken only for a hub the neighbour routes for: one this hub has
// no live link with, whose shortest routes here include the neighbour's.
// That is all a hop can check; the neighbour is trusted to say who it
// forwards for. Nothing ever arrives here for this hub itself. When
// refused, refusal is the text for the caller and the activity log.
func (n *Node) checkClaim(s *session, origin string, via []string) (refusal string, ok bool) {
	n.mu.Lock()
	self, selfID := n.self.Name, n.self.ID
	ls := n.links[s.id]
	live := ls != nil && ls.sess == s && !ls.cfg.Off
	direct := false
	if o := n.links[origin]; o != nil && o.sess != nil && !o.cfg.Off {
		direct = true
	}
	n.mu.Unlock()
	shown := printable(origin, maxUserText)
	switch {
	case !live:
		return fmt.Sprintf("%s does not take requests from %s now", self, s.hub), false
	case origin == selfID:
		return fmt.Sprintf("%s does not take requests for its own owner or agents from another hub", self), false
	case len(via) == 0 || via[len(via)-1] != s.hub:
		return fmt.Sprintf("%s sent a request that does not name it as the last hub it passed", s.hub), false
	case len(via) == 1 && origin != s.id:
		return fmt.Sprintf("%s sent a request for hub %s as its own", s.hub, shown), false
	case len(via) == 1:
		return "", true
	case direct:
		return fmt.Sprintf("%s sent a request for hub %s, which links here directly", s.hub, shown), false
	case !n.table.routesFor(s.hub, origin):
		return fmt.Sprintf("%s sent a request for hub %s, which this hub does not reach through it", s.hub, shown), false
	}
	return "", true
}

// claimWindow is how often the activity log gets a refused request of
// one neighbour for one origin. A page or an agent polling is refused
// every few seconds; one entry per window keeps the log for link events.
const claimWindow = 10 * time.Minute

// maxRefusalKeys bounds the (neighbour, origin) pairs remembered. Past
// it, the refusals of a neighbour's further origins share one entry.
const maxRefusalKeys = 1024

// refusalLog decides which refused claims, or refused handshakes, reach
// the activity log: one entry per pair in claimWindow.
type refusalLog struct {
	mu   sync.Mutex
	now  func() time.Time
	seen map[refusalKey]*refusalEntry
}

type refusalKey struct{ neighbour, user string }

type refusalEntry struct {
	logged time.Time // when the last entry was logged
	more   int       // refusals left out since
}

// setClock replaces the clock, for tests.
func (r *refusalLog) setClock(now func() time.Time) {
	r.mu.Lock()
	r.now = now
	r.mu.Unlock()
}

// note records one refused claim and reports whether to log it, with the
// number of refusals of the same pair left out of the log before it.
func (r *refusalLog) note(neighbour, user string) (more int, log bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	if r.seen == nil {
		r.seen = map[refusalKey]*refusalEntry{}
	}
	// Clipped: a neighbour may send a name as long as a header allows.
	k := refusalKey{neighbour, printable(user, maxUserText)}
	e := r.seen[k]
	if e == nil && len(r.seen) >= maxRefusalKeys {
		for key, old := range r.seen {
			if now.Sub(old.logged) >= claimWindow {
				delete(r.seen, key)
			}
		}
		if len(r.seen) >= maxRefusalKeys {
			k = refusalKey{neighbour: neighbour}
			e = r.seen[k]
		}
	}
	if e == nil {
		r.seen[k] = &refusalEntry{logged: now}
		return 0, true
	}
	if now.Sub(e.logged) < claimWindow {
		e.more++
		return 0, false
	}
	more = e.more
	e.logged, e.more = now, 0
	return more, true
}

// splitVia parses a Via header: the hubs a request passed so far.
func splitVia(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
}
