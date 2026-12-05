package mesh

import (
	"fmt"
	"slices"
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
	// HeaderUser names the user the request is for: a user name, or
	// local@<edge> for the browser on the edge's bench machine.
	HeaderUser = "Benchhub-Mesh-User"
	// HeaderKind is the user's kind as the edge knows it: human or agent.
	HeaderKind = "Benchhub-Mesh-Kind"
	// HeaderOrigin names the edge: the hub the user signed in to.
	HeaderOrigin = "Benchhub-Mesh-Origin"
	// HeaderVia lists the hubs the request passed so far, edge first,
	// separated by commas.
	HeaderVia = "Benchhub-Mesh-Via"
)

// maxUserText bounds a claimed user name in messages and logs.
const maxUserText = 64

// checkClaim reports whether the link s came over lets its hub speak for
// user here: the link's users list holds user, or is empty. Only the
// link's live session speaks for anyone: one whose link is gone or off,
// or one that lost to a duplicate or was detached and is still closing,
// speaks for nobody. When refused, refusal is
// the text for the caller and the activity log.
func (n *Node) checkClaim(s *session, user string) (refusal string, ok bool) {
	n.mu.Lock()
	self := n.self.Name
	ls := n.links[s.id]
	ok = ls != nil && ls.sess == s && !ls.cfg.Off && (len(ls.cfg.Users) == 0 || slices.Contains(ls.cfg.Users, user))
	n.mu.Unlock()
	if ok {
		return "", true
	}
	return fmt.Sprintf("%s does not let %s speak for %s here", self, s.hub, printable(user, maxUserText)), false
}

// claimWindow is how often the activity log gets a refused claim of one
// neighbour for one user. A browser page or an agent polling boards it
// may not see is refused every few seconds; one entry per window keeps
// the log for link events.
const claimWindow = 10 * time.Minute

// maxRefusalKeys bounds the (neighbour, user) pairs remembered. Past it,
// the refusals of a neighbour's further users share one entry.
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
