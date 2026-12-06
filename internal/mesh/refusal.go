package mesh

import (
	"sync"
	"time"
)

// The headers of a request between hubs. The edge sets them, and the
// public HTTP port deletes every header that starts with Benchhub-Mesh-
// from every request, so a browser or an agent cannot send them through.
// None of them says which hub a request is from: that is the hub whose
// key the link or the tunnel it arrives on proved.
const (
	// HeaderKind is who the request is for: human for the owner of the
	// hub it comes from, agent for one of its agents.
	HeaderKind = "Benchhub-Mesh-Kind"
	// HeaderAgent is the agent's ID on its hub; absent for the owner.
	HeaderAgent = "Benchhub-Mesh-Agent"
	// HeaderName is the owner's or the agent's name, shown only.
	HeaderName = "Benchhub-Mesh-Name"
	// HeaderGone is, for an agent, the number of the last note its hub
	// sent that it was gone (AgentGone); absent for none. A note that
	// number or lower does not end what the request gets.
	HeaderGone = "Benchhub-Mesh-Gone"
	// HeaderHops is on the CONNECT that opens a tunnel: how many hubs
	// the tunnel passed so far, the hub that opens it included.
	HeaderHops = "Benchhub-Mesh-Hops"
)

// maxUserText bounds a name or an ID from another hub in messages and
// logs.
const maxUserText = 64

// refusalWindow is how often the activity log gets a refusal of one
// neighbour for one reason. A page or an agent polling is refused every
// few seconds; one entry per window keeps the log for link events.
const refusalWindow = 10 * time.Minute

// maxRefusalKeys bounds the (neighbour, reason) pairs remembered. Past
// it, the refusals of a neighbour for further reasons share one entry.
const maxRefusalKeys = 1024

// refusalLog decides which refused tunnels, or refused handshakes, reach
// the activity log: one entry per pair in refusalWindow.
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

// note records one refusal and reports whether to log it, with the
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
			if now.Sub(old.logged) >= refusalWindow {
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
	if now.Sub(e.logged) < refusalWindow {
		e.more++
		return 0, false
	}
	more = e.more
	e.logged, e.more = now, 0
	return more, true
}
