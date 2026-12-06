package auth

import (
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// maxRemoteGone bounds the gone agents of other hubs remembered. Past
// it, the one noted first is forgotten: its connections ended when it
// was noted.
const maxRemoteGone = 1024

// remoteAgent is an agent of another hub: the hub's ID and the agent's.
type remoteAgent struct{ origin, agent string }

// remoteGone is when the agent's hub said it was gone, by that hub's
// clock, and the count of gone agents here then.
type remoteGone struct {
	at  time.Time
	seq uint64
}

// RemoteAgentGone notes that the hub originID removed its agent agentID
// or gave it a new token, at the time at of that hub's clock. Every
// principal of that agent built before is no longer current (Current),
// and the connections watching Changed check theirs at once; principals
// built after, as with the agent's new token, are. It reports whether
// the note is new: the same note sent again, or an older one, changes
// nothing.
func (a *Auth) RemoteAgentGone(originID, agentID string, at time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := remoteAgent{originID, agentID}
	if e, ok := a.gone[k]; ok && !at.After(e.at) {
		return false
	}
	if a.gone == nil {
		a.gone = map[remoteAgent]remoteGone{}
	}
	a.goneSeq++
	a.gone[k] = remoteGone{at: at, seq: a.goneSeq}
	if len(a.gone) > maxRemoteGone {
		var oldest remoteAgent
		var seq uint64
		for key, e := range a.gone {
			if seq == 0 || e.seq < seq {
				oldest, seq = key, e.seq
			}
		}
		delete(a.gone, oldest)
	}
	close(a.changed)
	a.changed = make(chan struct{})
	return true
}

// remoteGoneLocked reports whether p, a caller of another hub, is an
// agent its hub said was gone after p was built. a.mu is held.
func (a *Auth) remoteGoneLocked(p Principal) bool {
	if p.Kind != target.KindAgent {
		return false
	}
	e, ok := a.gone[remoteAgent{p.OriginID, p.ID}]
	return ok && e.seq > p.epoch
}
