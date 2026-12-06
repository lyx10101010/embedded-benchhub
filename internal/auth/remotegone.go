package auth

import (
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// maxRemoteGone bounds the gone agents of other hubs remembered, and
// maxRemoteGonePerHub those of one hub, which sends at most as many at
// once: one hub cannot make another's be forgotten. Past either, the
// one noted first is forgotten: its connections ended when it was noted,
// and a note of it sent again ends only what its own sequence covers.
const (
	maxRemoteGone       = 1024
	maxRemoteGonePerHub = 64
)

// remoteGone is the sequence the agent's hub gave its note, and the count
// of notes here when it was noted.
type remoteGone struct {
	seq   int64
	local uint64
}

// RemoteAgentGone notes that the hub originID removed its agent agentID
// or gave it a new token, in its note numbered seq: a hub numbers its
// notes in increasing order. Every principal of that agent built before,
// from a request its hub sent before that note (target.Actor.GoneSeq
// below seq), is no longer current (Current), and the connections
// watching Changed check theirs at once. Principals built after, and
// those its hub sent after the note, as with the agent's new token,
// are. It reports whether the note is new: the same note sent again, or
// an older one, changes nothing.
func (a *Auth) RemoteAgentGone(originID, agentID string, seq int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	hub := a.gone[originID]
	if e, ok := hub[agentID]; ok && seq <= e.seq {
		return false
	}
	if a.gone == nil {
		a.gone = map[string]map[string]remoteGone{}
	}
	if hub == nil {
		hub = map[string]remoteGone{}
		a.gone[originID] = hub
	}
	a.goneSeq++
	hub[agentID] = remoteGone{seq: seq, local: a.goneSeq}
	if len(hub) > maxRemoteGonePerHub {
		a.forgetFirstGoneLocked(originID)
	}
	total := 0
	for _, h := range a.gone {
		total += len(h)
	}
	if total > maxRemoteGone {
		a.forgetFirstGoneLocked("")
	}
	close(a.changed)
	a.changed = make(chan struct{})
	return true
}

// forgetFirstGoneLocked forgets the gone agent noted first: of the hub
// originID, or of every hub when it is empty. a.mu is held.
func (a *Auth) forgetFirstGoneLocked(originID string) {
	var hub, agent string
	var first uint64
	for h, agents := range a.gone {
		if originID != "" && h != originID {
			continue
		}
		for id, e := range agents {
			if first == 0 || e.local < first {
				hub, agent, first = h, id, e.local
			}
		}
	}
	if first == 0 {
		return
	}
	delete(a.gone[hub], agent)
	if len(a.gone[hub]) == 0 {
		delete(a.gone, hub)
	}
}

// remoteGoneLocked reports whether p, a caller of another hub, is an
// agent its hub said was gone after p was built here, in a note later
// than the requests p came from. a.mu is held.
func (a *Auth) remoteGoneLocked(p Principal) bool {
	if p.Kind != target.KindAgent {
		return false
	}
	e, ok := a.gone[p.OriginID][p.ID]
	return ok && e.local > p.epoch && p.GoneSeq < e.seq
}
